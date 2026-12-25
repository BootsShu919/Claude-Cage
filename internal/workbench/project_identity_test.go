package workbench

import (
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/projectenv"
)

func identityPair(t *testing.T) (*Server, *Server) {
	t.Helper()
	parent := "/tmp"
	if runtime.GOOS == "windows" {
		parent, _ = os.UserHomeDir()
	}
	home, err := os.MkdirTemp(parent, "id-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(home); err != nil {
			t.Error(err)
		}
	})
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	root := filepath.Join(home, "r")
	if err = host.EnsurePrivateDir(root); err != nil {
		t.Fatal(err)
	}
	t.Setenv(host.ConfigEnv, filepath.Join(root, "config.json"))
	pool := projectenv.Pool{Root: root}
	setup := func(name string, rev uint64) *Server {
		dir := filepath.Join(home, name)
		if e := os.Mkdir(dir, 0700); e != nil {
			t.Fatal(e)
		}
		item, e := pool.Create(t.Context(), projectenv.CreateRequest{Name: name, Workspace: dir, Revision: rev, RequestID: randomToken()[:32]})
		if e != nil {
			t.Fatal(e)
		}
		profile, e := pool.Resolve(item.ID)
		if e != nil {
			t.Fatal(e)
		}
		s := &Server{profile: profile, configPath: filepath.Join(profile, "config.json"), account: &localAccount{}, ready: true}
		s.account.setKey(make([]byte, 32))
		t.Cleanup(s.account.lock)
		s.desktopAction = func(_ context.Context, id string, a claudeAccount, action string) error {
			if id != a.BrowserInstanceID || action != "browser" {
				return errProjectChoice
			}
			return nil
		}
		s.browserDelivery = func(_ context.Context, a claudeAccount, link browserLink) error {
			if a.BrowserInstanceID != link.Account {
				return errProjectChoice
			}
			return nil
		}
		return s
	}
	return setup("A", 0), setup("B", 1)
}

func testProjectMail(t *testing.T, s *Server, email string) projectIdentity {
	t.Helper()
	p, err := s.enrollProject(email)
	if err != nil {
		t.Fatal(err)
	}
	req := projectAccountRequest{Action: "confirm", Email: email, Account: p.Account.ID, Browser: p.Account.BrowserInstanceID}
	change := func() error { return s.changeProjectAccount(t.Context(), req) }
	if change() == nil {
		t.Fatal("mail never opened")
	}
	req.Action, req.URL = "mail", "http://mail.example.org/"
	if change() == nil {
		t.Fatal("insecure mail URL")
	}
	req.URL = "https://mail.example.org/"
	if err = change(); err != nil {
		t.Fatal(err)
	}
	req.Action, req.Email = "confirm", "different@example.org"
	if change() == nil {
		t.Fatal("wrong confirmation")
	}
	req.Email = email
	if err = change(); err != nil {
		t.Fatal(err)
	}
	p, err = s.projectIdentity()
	if err != nil || p.Confirmed.IsZero() || p.Subject != "" {
		t.Fatal("confirmation confused with Code", err)
	}
	return p
}

func TestProjectIdentityBinding(t *testing.T) {
	a, b := identityPair(t)
	ctx := t.Context()
	if _, err := a.browserForLink(""); err == nil {
		t.Fatal("unbound browser fallback")
	}
	if _, err := a.enrollProject("Alice <alice@example.org>"); err == nil {
		t.Fatal("display name accepted")
	}
	p := testProjectMail(t, a, " Alice@EXAMPLE.org ")
	if _, err := b.enrollProject("alice@example.org"); !errors.Is(err, errProjectDuplicate) {
		t.Fatal("duplicate accepted", err)
	}
	q := testProjectMail(t, b, "bob@example.org")
	if p.Account.ID == q.Account.ID || p.Account.BrowserInstanceID == q.Account.BrowserInstanceID {
		t.Fatal("shared identity")
	}
	if _, err := a.browserForLink(q.Account.BrowserInstanceID); err == nil {
		t.Fatal("cross-project browser")
	}
	if _, err := a.enrollProject("second@example.org"); err == nil {
		t.Fatal("second account")
	}
	if _, err := a.projectSelection(ctx, "", false); err == nil {
		t.Fatal("session before official binding")
	}
	if v, err := a.projectSelection(ctx, p.Account.ID, true); err != nil || v.GuestID != p.Account.ID {
		t.Fatal("wrong login profile", err)
	}
	reading := claudeGuestSnapshot{LoggedIn: true, Email: p.Expected, Organization: "First"}
	var probeErr error
	a.claudeAccounts.probe = func(_ context.Context, id string) (claudeGuestSnapshot, error) {
		if id != p.Account.ID {
			t.Fatal("wrong CLI profile")
		}
		return reading, probeErr
	}
	check := func() (claudeSelection, error) { return a.verifiedCodeAccount(ctx, p.Account.ID, p.Account.ID) }
	pinned, err := check()
	if err != nil || pinned.Subject != reading.subject() {
		t.Fatal("official binding failed", err)
	}
	for _, id := range []string{"auto", "login", q.Account.ID, "default"} {
		if _, err := a.projectSelection(ctx, id, false); err == nil {
			t.Fatal("selector accepted", id)
		}
	}
	for i := 0; i < 2; i++ {
		if got, e := a.projectSelection(ctx, "", false); e != nil || got != pinned {
			t.Fatal(e)
		}
	}
	retry, e := a.enrollProject("alice@example.org")
	if e != nil || retry.Account.ID != p.Account.ID || retry.Account.BrowserInstanceID != p.Account.BrowserInstanceID || retry.Subject != pinned.Subject {
		t.Fatal("retry changed binding", e)
	}
	probeErr = errors.New("temporary")
	if _, err = a.projectSelection(ctx, "", false); err == nil {
		t.Fatal("stale evidence reused")
	}
	saved, _ := a.projectIdentity()
	if saved.Subject != pinned.Subject || saved.Account.Status != "ready" {
		t.Fatal("lost binding")
	}
	probeErr = nil
	for _, wrong := range []claudeGuestSnapshot{{LoggedIn: true, Email: q.Expected, Organization: "First"}, {LoggedIn: true, Email: p.Expected, Organization: "Other"}, {}} {
		reading = wrong
		if _, err = check(); err == nil {
			t.Fatal("accepted mismatched reading")
		}
		saved, err = a.projectIdentity()
		if err != nil || saved.Subject != pinned.Subject || saved.Account.Status == "ready" || !a.networkPaused || b.networkPaused {
			t.Fatal("wrong fault scope", err)
		}
	}
	reading = claudeGuestSnapshot{LoggedIn: true, Email: p.Expected, Organization: "First"}
	if v, e := check(); e != nil || v != pinned {
		t.Fatal("repair failed", e)
	}
	if err = a.saveClaudeAccounts(claudeAccountList{}); err == nil {
		t.Fatal("generic write accepted")
	}
	if err = os.Remove(filepath.Join(a.profile, projectIdentityFile)); err != nil {
		t.Fatal(err)
	}
	if _, err = a.enrollProject(p.Expected); err == nil {
		t.Fatal("missing identity reset")
	}
}

func TestProjectIdentityCorrection(t *testing.T) {
	a, b := identityPair(t)
	ctx := t.Context()
	p, err := a.enrollProject("typo@example.org")
	if err != nil {
		t.Fatal(err)
	}
	q := testProjectMail(t, b, "taken@example.org")
	req := projectAccountRequest{Action: "mail", Account: p.Account.ID, Browser: p.Account.BrowserInstanceID, URL: "https://mail.example.org/"}
	if err := a.changeProjectAccount(ctx, req); err != nil {
		t.Fatal(err)
	}
	req.Action, req.Previous, req.Email = "correct", p.Expected, "Fixed@Example.org"
	for _, key := range []string{"badEmail", "duplicate", "browser", "account", "previous", "same"} {
		bad := req
		switch key {
		case "badEmail":
			bad.Email = "not an email"
		case "duplicate":
			bad.Email = q.Expected
		case "browser":
			bad.Browser = q.Account.BrowserInstanceID
		case "account":
			bad.Account = q.Account.ID
		case "previous":
			bad.Previous = "stale@example.org"
		case "same":
			bad.Email = p.Expected
		}
		if a.changeProjectAccount(ctx, bad) == nil {
			t.Fatal("accepted", key)
		}
	}
	if err := a.changeProjectAccount(ctx, req); err != nil {
		t.Fatal(err)
	}
	n, err := a.projectIdentity()
	if err != nil || n.Expected != "fixed@example.org" || n.Account.ID != p.Account.ID || n.Account.BrowserInstanceID != p.Account.BrowserInstanceID ||
		!n.MailOpened.IsZero() || !n.Confirmed.IsZero() || n.Subject != "" || n.Correction != "" {
		t.Fatal("invalid correction", err)
	}
	req.Email = "again@example.org"
	if a.changeProjectAccount(ctx, req) == nil {
		t.Fatal("stale correction")
	}
	req.Action, req.Email = "confirm", n.Expected
	if a.changeProjectAccount(ctx, req) == nil {
		t.Fatal("reused previous mail opening")
	}
	if _, err := b.enrollProject(n.Expected); !errors.Is(err, errProjectDuplicate) {
		t.Fatal("missing reservation", err)
	}
	if _, err := b.enrollProject(p.Expected); !errors.Is(err, errProjectChoice) {
		t.Fatal("old reservation retained", err)
	}
	testProjectMail(t, a, n.Expected)
	req.Action, req.Previous, req.Email = "correct", n.Expected, "again@example.org"
	if a.changeProjectAccount(ctx, req) == nil {
		t.Fatal("changed confirmed registration")
	}
	if saved, err := b.projectIdentity(); err != nil || saved.Expected != q.Expected || saved.Confirmed != q.Confirmed {
		t.Fatal("peer changed")
	}
}

func TestProjectIdentityCorrectionInterrupted(t *testing.T) {
	a, _ := identityPair(t)
	p, err := a.enrollProject("before@example.org")
	if err != nil {
		t.Fatal(err)
	}
	p.MailOpened = time.Now().UTC()
	p.Correction = "after@example.org"
	if err := a.writeProjectIdentity(p); err != nil {
		t.Fatal(err)
	}
	r, err := projectMailClaims(a.profile)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := a.readProjectIdentity(r); err != nil || got.Expected != p.Expected || got.MailOpened.IsZero() {
		t.Fatal("before reservation commit", err)
	}
	next := p
	next.Expected = p.Correction
	r.Claims[p.Project] = next.claim()
	if got, err := a.readProjectIdentity(r); err != nil || got.Expected != next.Expected || !got.MailOpened.IsZero() {
		t.Fatal("after reservation commit", err)
	}
	next.Expected = "unknown@example.org"
	r.Claims[p.Project] = next.claim()
	if _, err := a.readProjectIdentity(r); err == nil {
		t.Fatal("unrelated reservation accepted")
	}
}

func TestProjectIdentityLoginScope(t *testing.T) {
	a, b := identityPair(t)
	p := testProjectMail(t, a, "a@example.org")
	q := testProjectMail(t, b, "b@example.org")
	epoch, _ := a.account.access()
	login := &terminalSession{id: "session", kind: "claude-login", physicalProfile: p.Account.ID, claudeAccountID: p.Account.ID, browserInstanceID: p.Account.BrowserInstanceID, exitOK: true, normalExit: true}
	ticket := &projectLogin{project: p.Project, account: p.Account.ID, browser: p.Account.BrowserInstanceID, epoch: epoch, expires: time.Now().Add(time.Minute)}
	login.projectLogin = ticket
	a.terminals.sessions = map[string]*terminalSession{login.id: login}
	if !a.validProjectLogin(login) || b.validProjectLogin(login) {
		t.Fatal("wrong terminal scope")
	}
	const oauth = "https://claude.ai/oauth/authorize?state=test"
	if _, err := a.openBrowserLink(t.Context(), browserLink{URL: oauth}); err == nil {
		t.Fatal("untargeted authorization")
	}
	if _, err := a.openBrowserLink(t.Context(), browserLink{URL: oauth, origin: login, Account: q.Account.BrowserInstanceID}); err == nil {
		t.Fatal("wrong browser accepted")
	}
	if _, err := a.openBrowserLink(t.Context(), browserLink{URL: oauth, origin: login, Account: ticket.browser}); err != nil {
		t.Fatal("original browser denied", err)
	}
	for _, bad := range []func(){func() { ticket.project = q.Project }, func() { ticket.account = q.Account.ID }, func() { ticket.browser = q.Account.BrowserInstanceID }, func() { ticket.expires = time.Now().Add(-time.Second) }, func() { login.dismissed = true }} {
		old := *ticket
		bad()
		if a.validProjectLogin(login) {
			t.Fatal("invalid callback accepted")
		}
		*ticket = old
		login.dismissed = false
	}
	a.claudeAccounts.probe = func(context.Context, string) (claudeGuestSnapshot, error) {
		delete(a.terminals.sessions, login.id)
		return claudeGuestSnapshot{LoggedIn: true, Email: p.Expected, Organization: "Org"}, nil
	}
	a.finishProjectLogin(login)
	if saved, err := a.projectIdentity(); err != nil || saved.Subject != "" {
		t.Fatal("late result published", err)
	}
	a.terminals.sessions[login.id] = login
	a.claudeAccounts.probe = func(context.Context, string) (claudeGuestSnapshot, error) {
		return claudeGuestSnapshot{LoggedIn: true, Email: p.Expected, Organization: "Org"}, nil
	}
	a.finishProjectLogin(login)
	saved, err := a.projectIdentity()
	if err != nil || saved.Subject == "" {
		t.Fatal("original login not bound", err)
	}
	a.account.lock()
	if a.validProjectLogin(login) {
		t.Fatal("previous unlock epoch accepted")
	}
}

func TestProjectIdentityHistoryAndRoutes(t *testing.T) {
	id := strings.Repeat("1", 24)
	pinned := claudeSelection{ID: id, GuestID: id, Subject: strings.Repeat("a", 64)}
	r := &mobileRecord{Terminal: true, Account: pinned, GuestConfig: "/home/test/.local/share/workbench/claude-accounts/" + id + "/config"}
	if !projectHistoryMatches(pinned, r) {
		t.Fatal("bound history rejected")
	}
	r.Account.Subject = strings.Repeat("b", 64)
	if projectHistoryMatches(pinned, r) {
		t.Fatal("wrong subject")
	}
	r.Account = pinned
	r.ResumeTranscript = "handoff"
	if projectHistoryMatches(pinned, r) {
		t.Fatal("cross-account transcript")
	}
	r.ResumeTranscript = ""
	r.GuestConfig = "/tmp/claude-accounts/" + id + "/config"
	if projectHistoryMatches(pinned, r) {
		t.Fatal("foreign config path")
	}
	r.GuestConfig = "/home/test/.claude"
	if projectHistoryMatches(pinned, r) {
		t.Fatal("default directory")
	}
	for _, path := range []string{"claude-accounts", "desktop-instances", "desktop-instances/" + id + "/start", "claude-account-browsers", "cli/sessions/11111111-1111-1111-1111-111111111111/account", "browser/cookies", "browser/editor"} {
		if managedAPI("POST", "/api/"+path) {
			t.Error("unexpected route", path)
		}
	}
	if !managedAPI("GET", "/api/desktop-instances/"+id+"/vnc") || !managedAPI("POST", "/api/browser/open-link") {
		t.Fatal("browser unavailable")
	}
}

func TestProjectIdentityPTYAndBrowserEvents(t *testing.T) {
	s, _ := identityPair(t)
	p := testProjectMail(t, s, "demo@example.org")
	epoch, _ := s.account.access()
	ticket := &projectLogin{project: p.Project, account: p.Account.ID, browser: p.Account.BrowserInstanceID, epoch: epoch, expires: time.Now().Add(time.Minute)}
	in := terminalRequest{projectLogin: ticket, browserInstanceID: ticket.browser, sessionEnvID: randomToken()[:32]}
	in.BackgroundLogin = true
	s.claudeAccounts.probe = func(_ context.Context, id string) (claudeGuestSnapshot, error) {
		if id != ticket.account {
			return claudeGuestSnapshot{}, errProjectChoice
		}
		return claudeGuestSnapshot{LoggedIn: true, Email: p.Expected, Organization: "demo"}, nil
	}
	sel, err := s.projectSelection(t.Context(), "", true)
	if err != nil {
		t.Fatal(err)
	}
	pty := loginTestPTY{newControlledTerminal(), nil}
	session, err := s.terminals.startReplacing(in, nil, "", "claude-login", sel, s.finishProjectLogin, func() (terminalPTY, error) { return pty, nil })
	if err != nil {
		t.Fatal(err)
	}
	if err = pty.writer.Close(); err != nil {
		t.Fatal(err)
	}
	awaitTerminalSignal(t, session.done)
	s.terminals.workers.Wait()
	saved, err := s.projectIdentity()
	if err != nil || saved.Subject == "" || s.terminals.get(session.id) != nil {
		t.Fatal("background PTY failed to bind or detach", err)
	}
	route, err := s.routeAccountCommand(t.Context(), ticket.account, "true")
	if err != nil || !strings.Contains(route, "LOGIN_OWNER="+ticket.browser+" ") {
		t.Fatal("authorization routed to another display", err)
	}
	shell := &terminalSession{kind: "shell"}
	s.terminals.sessions["unrelated"] = shell
	s.claudeAccounts.probe = func(context.Context, string) (claudeGuestSnapshot, error) {
		return claudeGuestSnapshot{LoggedIn: true, Email: "other@example.org"}, nil
	}
	s.checkProjectCode(t.Context())
	if !s.networkPaused || shell.closed {
		t.Fatal("unexpected interruption scope")
	}
	w := httptest.NewRecorder()
	body := "data: default-tab\n\nevent: clipboard\ndata: default-copy\n\nevent: browser-link\ndata: handle\n\n"
	if err = s.writeBrowserEvents(t.Context(), w, strings.NewReader(body)); err != nil || strings.Contains(w.Body.String(), "default") || !strings.Contains(w.Body.String(), "handle") {
		t.Fatal("wrong event stream", err)
	}
}

// Dispatch and tear down real terminal-manager sessions, substituting a
// controlled PTY and a synthetic CLI identity. No third-party login is needed.
func TestProjectIdentityTwoSessionsPerProject(t *testing.T) {
	a, b := identityPair(t)
	pa := testProjectMail(t, a, "alpha@example.org")
	pb := testProjectMail(t, b, "beta@example.org")
	start := func(s *Server, own, peer projectIdentity) []*terminalSession {
		t.Helper()
		t.Cleanup(s.terminals.closeAll)
		s.claudeAccounts.probe = func(_ context.Context, id string) (claudeGuestSnapshot, error) {
			if id != own.Account.ID {
				return claudeGuestSnapshot{}, errProjectChoice
			}
			return claudeGuestSnapshot{LoggedIn: true, Email: own.Expected, Organization: "test"}, nil
		}
		bound, err := s.verifiedCodeAccount(t.Context(), own.Account.ID, own.Account.ID)
		if err != nil || bound.Subject == "" {
			t.Fatal("initial simulated verification", err)
		}
		if _, err := s.projectSelection(t.Context(), peer.Account.ID, false); err == nil {
			t.Fatal("peer selected")
		}
		var sessions []*terminalSession
		for _, requested := range []string{"", own.Account.ID} {
			selected, err := s.projectSelection(t.Context(), requested, false)
			if err != nil || selected != bound {
				t.Fatal("session lost its bound identity", err)
			}
			session, err := s.terminals.startSessionWithPTY(nil, own.Project, "claude", selected, nil,
				func() (terminalPTY, error) { return loginTestPTY{newControlledTerminal(), nil}, nil })
			if err != nil {
				t.Fatal(err)
			}
			sessions = append(sessions, session)
		}
		return sessions
	}
	left, right := start(a, pa, pb), start(b, pb, pa)
	check := func(own, peer *Server, sessions []*terminalSession) {
		t.Helper()
		for _, session := range sessions {
			if !session.ownsConversation() || own.terminals.get(session.id) != session || peer.terminals.get(session.id) != nil {
				t.Fatal("inactive, misrouted or shared terminal")
			}
		}
	}
	check(a, b, left)
	check(b, a, right)
	// The browser may still be signed in after Code expires.
	a.claudeAccounts.probe = func(context.Context, string) (claudeGuestSnapshot, error) {
		return claudeGuestSnapshot{}, nil
	}
	a.checkProjectCode(t.Context())
	for _, session := range left {
		awaitTerminalSignal(t, session.done)
	}
	if !a.networkPaused || b.networkPaused || b.terminals.counts().Claude != 2 {
		t.Fatal("expiration did not stay local")
	}
	check(b, a, right)
	if _, err := a.projectSelection(t.Context(), "", false); err == nil {
		t.Fatal("new session used expired identity")
	}
	if _, err := b.projectSelection(t.Context(), "", false); err != nil {
		t.Fatal("unaffected project cannot continue", err)
	}
}

func TestProjectIdentityConcurrentEnrollment(t *testing.T) {
	a, b := identityPair(t)
	type result struct {
		s   *Server
		p   projectIdentity
		err error
	}
	results := make(chan result, 2)
	const email = "shared@example.org"
	for _, s := range []*Server{a, b} {
		go func() {
			p, err := s.enrollProject(email)
			results <- result{s, p, err}
		}()
	}
	winner, loser := <-results, <-results
	if winner.err != nil {
		winner, loser = loser, winner
	}
	if winner.err != nil || loser.err == nil {
		t.Fatal("expected one reservation", winner.err, loser.err)
	}
	if _, err := loser.s.enrollProject(email); !errors.Is(err, errProjectDuplicate) {
		t.Fatal("lost reservation", err)
	}
	// Simulate interruption between publishing the claim and the account.
	if err := os.Remove(filepath.Join(winner.s.profile, projectIdentityFile)); err != nil {
		t.Fatal(err)
	}
	if p, err := winner.s.projectIdentity(); err != nil || p.Account.ID != "" {
		t.Fatal("registration cannot resume", err)
	}
	if _, err := winner.s.enrollProject("changed@example.org"); err == nil {
		t.Fatal("replaced incomplete claim")
	}
	if retry, err := winner.s.enrollProject(email); err != nil || retry.claim() != winner.p.claim() {
		t.Fatal("retry changed browser", err)
	}
	registry := filepath.Join(filepath.Dir(filepath.Dir(a.profile)), projectMailFile)
	data, err := os.ReadFile(registry)
	if err != nil || strings.Contains(string(data), email) {
		t.Fatal("registry disclosed email", err)
	}
	if err = os.Remove(registry); err != nil {
		t.Fatal(err)
	}
	if _, err = loser.s.enrollProject(email); err == nil {
		t.Fatal("missing registry released claim")
	}
}
