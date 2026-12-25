package workbench

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"path/filepath"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/host"
)

type projectAccountRequest struct {
	Action   string `json:"action"`
	Email    string `json:"email"`
	Previous string `json:"previous_email"`
	Account  string `json:"account_id"`
	Browser  string `json:"browser_id"`
	URL      string `json:"url"`
}

func (s *Server) projectAccountAPI(w http.ResponseWriter, r *http.Request) {
	if !s.managedProject() || !s.hasTrustedView(r) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	var in projectAccountRequest
	if r.Method == http.MethodPost && !readJSON(w, r, &in) {
		return
	}
	if r.Method == http.MethodPost {
		if !s.op.TryLock() {
			http.Error(w, errJobBusy.Error(), 409)
			return
		}
		defer s.op.Unlock()
		if s.busy() {
			http.Error(w, errJobBusy.Error(), 409)
			return
		}
		if err := s.changeProjectAccount(r.Context(), in); err != nil {
			http.Error(w, err.Error(), 409)
			return
		}
	}
	p, err := s.projectIdentity()
	if err != nil {
		http.Error(w, err.Error(), 409)
		return
	}
	a := p.Account
	millis := func(t time.Time) int64 {
		if t.IsZero() {
			return 0
		}
		return t.UnixMilli()
	}
	jsonReply(w, map[string]any{
		"project_id": filepath.Base(s.profile), "expected": p.Expected,
		"account_id": a.ID, "browser_id": a.BrowserInstanceID,
		"mail_opened": millis(p.MailOpened), "confirmed": millis(p.Confirmed),
		"status": a.Status, "checked": a.CheckedAt, "bound": p.Subject != "",
		"can_correct":  p.canCorrect(),
		"organization": a.Organization, "login": a.ID != "" && s.claudeLoginActive(a.ID),
	})
}

func (s *Server) changeProjectAccount(ctx context.Context, in projectAccountRequest) error {
	if in.Action == "register" {
		_, err := s.enrollProject(in.Email)
		return err
	}
	p, err := s.projectIdentity()
	if err != nil {
		return err
	}
	if in.Account == "" || in.Account != p.Account.ID || in.Browser != p.Account.BrowserInstanceID {
		return errProjectChoice
	}
	switch in.Action {
	case "correct":
		if s.claudeLoginActive(in.Account) {
			return errProjectChoice
		}
		return s.correctProjectEmail(in)
	case "mail":
		u, e := url.Parse(in.URL)
		if e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
			return errors.New("请输入邮箱服务的 HTTPS 首页地址")
		}
		if _, err = validateBrowserHome(in.URL); err != nil {
			return errProjectChoice
		}
		if err = s.openAccountBrowserPage(ctx, p.Account, browserLink{URL: in.URL, Account: in.Browser}); err != nil {
			return err
		}
		p.MailOpened = time.Now().UTC()
	case "confirm":
		if p.MailOpened.IsZero() || projectEmail(in.Email) != p.Expected {
			return errProjectAccount
		}
		if err = s.markProjectAccountCreated(); err != nil {
			return err
		}
		p.Confirmed = time.Now().UTC()
	case "verify":
		if p.Confirmed.IsZero() || s.claudeLoginActive(in.Account) {
			return errProjectAccount
		}
		_, err = s.verifiedCodeAccount(ctx, p.Account.guestID(), in.Account)
		return err
	default:
		return errProjectChoice
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// Browser startup may race an identity probe. Never write a stale
	// account snapshot back over a newer verification.
	s.claudeAccounts.mu.Lock()
	defer s.claudeAccounts.mu.Unlock()
	current, err := s.projectIdentity()
	if err != nil || current.claim() != p.claim() {
		return errProjectIdentity
	}
	current.MailOpened, current.Confirmed = p.MailOpened, p.Confirmed
	return s.writeProjectIdentity(current)
}

func (s *Server) projectSelection(ctx context.Context, requested string, login bool) (claudeSelection, error) {
	var empty claudeSelection
	p, err := s.projectIdentity()
	if err != nil {
		return empty, err
	}
	if p.Confirmed.IsZero() {
		return empty, errProjectAccount
	}
	if requested != "" && requested != p.Account.ID {
		return empty, errProjectChoice
	}
	if login {
		return claudeSelection{ID: p.Account.ID, GuestID: p.Account.guestID()}, nil
	}
	if p.Subject == "" || p.Account.Status != "ready" || s.claudeLoginActive(p.Account.ID) {
		return empty, errProjectAccount
	}
	return s.verifiedCodeAccount(ctx, p.Account.guestID(), p.Account.ID)
}

// A successful login may be published only by the original PTY in its
// original unlock epoch. A dismissed, replaced or timed-out login is inert.
type projectLogin struct {
	project, account, browser string
	epoch                     context.Context
	expires                   time.Time
}

func (s *Server) validProjectLogin(t *terminalSession) bool {
	if t == nil || t.projectLogin == nil || s.terminals.get(t.id) != t {
		return false
	}
	ticket := t.projectLogin
	p, err := s.projectIdentity()
	if err != nil || p.Project != ticket.project || ticket.account != p.Account.ID || ticket.browser != p.Account.BrowserInstanceID || p.Confirmed.IsZero() {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return !t.dismissed && t.kind == "claude-login" && t.claudeAccountID == ticket.account && t.physicalProfile == p.Account.guestID() && t.browserInstanceID == ticket.browser && ticket.epoch.Err() == nil && time.Now().Before(ticket.expires)
}
func (s *Server) finishProjectLogin(t *terminalSession) {
	if t.projectLogin == nil || s.lockCompletion(t.projectLogin.epoch) != nil {
		return
	}
	defer s.op.Unlock()
	if !s.validProjectLogin(t) {
		return
	}
	t.mu.Lock()
	success := t.normalExit
	t.mu.Unlock()
	if !success {
		return
	}
	ticket := t.projectLogin
	ctx, cancel := context.WithDeadline(ticket.epoch, ticket.expires)
	defer cancel()
	_, err := s.verifiedCodeAccount(context.WithValue(ctx, projectLoginKey{}, t), ticket.account, ticket.account)
	if err != nil {
		t.mu.Lock()
		t.loginNotice = err.Error()
		t.mu.Unlock()
	}
}

type projectLoginKey struct{}

func (s *Server) checkProjectCode(ctx context.Context) {
	if !s.op.TryLock() {
		return
	}
	defer s.op.Unlock()
	s.mu.Lock()
	ready := s.ready && !s.closing && !s.networkPaused
	s.mu.Unlock()
	if !ready || s.busy() {
		return
	}
	p, err := s.projectIdentity()
	if err != nil {
		s.pauseProjectIdentity(errProjectIdentity)
		return
	}
	if p.Subject == "" || p.Account.Status != "ready" || s.claudeLoginActive(p.Account.ID) {
		return
	}
	_, _ = s.verifiedCodeAccount(ctx, p.Account.guestID(), p.Account.ID)
}

func (s *Server) markProjectAccountCreated() error {
	return host.WritePrivateJSON(filepath.Join(s.profile, projectIdentityMarker), struct{ Project string }{filepath.Base(s.profile)})
}
