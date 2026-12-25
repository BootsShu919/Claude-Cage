package workbench

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/durable"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
	sp "github.com/Lee-xeo/Claude-Cage/internal/storagepath"
)

const projectIdentityMarker = "project-account.initialized"
const projectIdentityFile = "project-account.json"
const projectMailFile = "project-mailboxes.json"

var (
	errProjectAccount   = errors.New("请先在项目账号中登记并确认邮箱，再授权 Claude Code")
	errProjectIdentity  = errors.New("项目账号或浏览器登记无法核实，请检查项目资料")
	errProjectDuplicate = errors.New("该邮箱已在其他项目中登记")
	errProjectMismatch  = errors.New("Claude Code 邮箱或组织与项目不符，请用原账号重新授权")
	errProjectChoice    = errors.New("隔离项目仅允许已登记的 Claude 账号和浏览器")
)

type projectIdentity struct {
	Version    int           `json:"version"`
	Project    string        `json:"project"`
	Expected   string        `json:"expected"`
	Correction string        `json:"pending_correction,omitempty"`
	MailOpened time.Time     `json:"mail_opened,omitzero"`
	Confirmed  time.Time     `json:"confirmed,omitzero"`
	Subject    string        `json:"subject,omitempty"`
	Account    claudeAccount `json:"account"`
}
type projectMailClaim struct {
	Digest  string `json:"digest"`
	Account string `json:"account"`
	Browser string `json:"browser"`
}
type projectMailRegistry struct {
	Version int                         `json:"version"`
	Owner   string                      `json:"owner"`
	Claims  map[string]projectMailClaim `json:"claims"`
	Sum     string                      `json:"sum,omitempty"`
}

func (r projectMailRegistry) checksum() string {
	r.Sum = ""
	b, _ := json.Marshal(r)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}
func projectGuestConfig(id, config string) bool {
	home, rest, ok := strings.Cut(strings.TrimPrefix(config, "/home/"), "/")
	if !validClaudeID(id) || !strings.HasPrefix(config, "/home/") || !ok || home == "" || home == "." || home == ".." {
		return false
	}
	suffix := "/claude-accounts/" + id + "/config"
	rest = strings.TrimSuffix(rest, "/")
	return rest == ".local/share/workbench"+suffix || rest == ".local/share/cage"+suffix
}
func projectHistoryMatches(pinned claudeSelection, record *mobileRecord) bool {
	return record != nil && record.Terminal && record.Switch == nil && record.ResumeTranscript == "" &&
		record.Account == pinned && validClaudeID(pinned.ID) && pinned.GuestID == pinned.ID && validClaudeSubject(pinned.Subject) &&
		(record.Launcher == "" || record.Launcher == "claude") &&
		(record.GuestConfig == "" || projectGuestConfig(pinned.GuestID, record.GuestConfig))
}

func projectEmail(raw string) string {
	if len(raw) > 320 || strings.ContainsAny(raw, "\r\n\x00") {
		return ""
	}
	return (claudeGuestSnapshot{LoggedIn: true, Email: raw}).email()
}
func (p projectIdentity) claim() projectMailClaim {
	return projectMailClaim{claudeIdentityHash(p.Expected, ""), p.Account.ID, p.Account.BrowserInstanceID}
}
func (p projectIdentity) canCorrect() bool {
	return p.Expected != "" && p.Confirmed.IsZero() && p.Subject == "" &&
		p.Account.Status == "signed_out" && p.Account.CheckedAt == 0
}
func (p projectIdentity) roster() claudeAccountList {
	l := claudeAccountList{Accounts: []claudeAccount{}, DefaultDesktopRemoved: true, Scheduling: claudeScheduling{Mode: "sequential", SwitchPolicy: "wait", ManualUsageOnly: true}}
	if p.Account.ID != "" {
		l.DefaultAccount = p.Account.ID
		l.Accounts = append(l.Accounts, p.Account)
		l.LastNumber = 1
	}
	return l
}
func (s *Server) managedProject() bool { return sp.Managed(s.profile) }

// Only digests and opaque identifiers are shared with the pool. No controller
// has to open a sibling's account, credentials or browser directory.
func projectMailClaims(profile string) (projectMailRegistry, error) {
	root := sp.PoolRoot(profile)
	var r projectMailRegistry
	var catalog sp.Catalog
	if sp.ReadProjectRecord(filepath.Join(root, sp.ProjectCatalog), &catalog) != nil || catalog.Check(root) != nil {
		return r, errProjectIdentity
	}
	known := map[string]bool{}
	for _, item := range catalog.Projects {
		known[item.ID] = true
		if item.ID == filepath.Base(profile) {
			if item.Archived {
				return r, errProjectIdentity
			}
			if _, err := sp.ReadPolicy(profile, catalog, item); err != nil {
				return r, errProjectIdentity
			}
		}
	}
	if !known[filepath.Base(profile)] {
		return r, errProjectIdentity
	}
	path := filepath.Join(root, projectMailFile)
	err := sp.ReadProjectRecord(path, &r)
	if os.IsNotExist(err) {
		// A missing index must never free a previously registered address.
		for id := range known {
			for _, file := range []string{projectIdentityFile, projectIdentityMarker} {
				if _, e := os.Lstat(filepath.Join(root, "p", id, file)); !os.IsNotExist(e) {
					return r, errProjectIdentity
				}
			}
		}
		return projectMailRegistry{Version: 1, Owner: catalog.Owner, Claims: map[string]projectMailClaim{}}, nil
	}
	if err != nil || host.CheckPrivateFile(path) != nil || r.Version != 1 || r.Owner != catalog.Owner || len(r.Claims) == 0 || r.Sum != r.checksum() {
		return r, errProjectIdentity
	}
	seen := map[string]bool{}
	for id, c := range r.Claims {
		if !known[id] || !validClaudeSubject(c.Digest) || !validClaudeID(c.Account) || !validClaudeID(c.Browser) || seen[c.Digest] || seen[c.Account] || seen[c.Browser] || c.Account == c.Browser {
			return r, errProjectIdentity
		}
		seen[c.Digest], seen[c.Account], seen[c.Browser] = true, true, true
	}
	return r, nil
}

func (s *Server) readProjectIdentity(r projectMailRegistry) (projectIdentity, error) {
	var p projectIdentity
	id := filepath.Base(s.profile)
	claim, exists := r.Claims[id]
	path := filepath.Join(s.profile, projectIdentityFile)
	err := sp.ReadProjectRecord(path, &p)
	if os.IsNotExist(err) {
		// The claim is committed first. An interrupted enrollment can retry
		// only the same email, and only before the first confirmation.
		if _, e := os.Lstat(filepath.Join(s.profile, projectIdentityMarker)); os.IsNotExist(e) {
			return projectIdentity{}, nil
		}
		return projectIdentity{}, errProjectIdentity
	}
	// The shared reservation is the commit point. A crash on either side of
	// that write leaves the private record readable using the matching address.
	if p.Correction != "" {
		if !p.canCorrect() || projectEmail(p.Correction) != p.Correction || p.Expected == p.Correction ||
			p.Expected == "" || projectEmail(p.Expected) != p.Expected {
			return projectIdentity{}, errProjectIdentity
		}
		if p.claim() != claim {
			p.Expected, p.MailOpened = p.Correction, time.Time{}
		}
		p.Correction = ""
	}
	a := p.Account
	if err != nil || !exists || host.CheckPrivateFile(path) != nil || p.Version != 1 || p.Project != id ||
		p.Expected == "" || projectEmail(p.Expected) != p.Expected || p.claim() != claim ||
		a.Source != "managed" || a.Enabled || !a.DesktopRemoved || a.guestID() != a.ID || !a.hasBrowser() ||
		a.DesktopInstanceID != "" || a.ProxyNodeID != "" || a.CodeUnlinked || a.Rebind != nil ||
		a.DesktopDedicatedNetwork || a.ArchivedCode || a.Number != 1 || a.HandoffGroup != "" {
		return projectIdentity{}, errProjectIdentity
	}
	if !p.Confirmed.IsZero() {
		var marker struct{ Project string }
		if sp.ReadProjectRecord(filepath.Join(s.profile, projectIdentityMarker), &marker) != nil || marker.Project != id {
			return projectIdentity{}, errProjectIdentity
		}
	}
	if !p.Confirmed.IsZero() && p.MailOpened.IsZero() || p.Subject != a.subject() ||
		p.Subject != "" && (a.Email != p.Expected || p.Confirmed.IsZero()) ||
		p.Subject == "" && (a.Email != "" || a.Organization != "" || a.Status == "ready") {
		return projectIdentity{}, errProjectIdentity
	}
	switch a.Status {
	case "ready", "signed_out", "changed":
	default:
		return projectIdentity{}, errProjectIdentity
	}
	return p, nil
}
func (s *Server) projectIdentity() (projectIdentity, error) {
	r, err := projectMailClaims(s.profile)
	if err != nil {
		return projectIdentity{}, err
	}
	return s.readProjectIdentity(r)
}
func (s *Server) writeProjectIdentity(p projectIdentity) error {
	if err := host.WritePrivateJSON(filepath.Join(s.profile, projectIdentityFile), p); err != nil {
		return errProjectIdentity
	}
	return durable.SyncDir(s.profile)
}

// Only an unconfirmed registration can be corrected. Retain the same project,
// browser and guest, and invalidate the previous webmail acknowledgement flow.
func (s *Server) correctProjectEmail(in projectAccountRequest) error {
	email := projectEmail(in.Email)
	if email == "" {
		return errors.New("请输入有效的 Claude 注册邮箱")
	}
	s.claudeAccounts.mu.Lock()
	defer s.claudeAccounts.mu.Unlock()
	root := sp.PoolRoot(s.profile)
	lock, err := sp.IdentityLease(root)
	if err != nil {
		return errJobBusy
	}
	defer lock.Close()
	lease, err := sp.Lease(s.profile, false)
	if err != nil {
		return errJobBusy
	}
	defer lease.Close()
	r, err := projectMailClaims(s.profile)
	if err != nil {
		return err
	}
	p, err := s.readProjectIdentity(r)
	if err != nil {
		return err
	}
	if !p.canCorrect() || p.Expected != in.Previous || p.Account.ID != in.Account ||
		p.Account.BrowserInstanceID != in.Browser {
		return errors.New("邮箱登记已变更或已确认，请刷新账号管理页")
	}
	if _, e := os.Lstat(filepath.Join(s.profile, projectIdentityMarker)); !os.IsNotExist(e) {
		return errProjectIdentity
	}
	if email == p.Expected {
		return errors.New("请输入与原登记不同的邮箱")
	}
	next := p
	next.Expected, next.MailOpened = email, time.Time{}
	claim := next.claim()
	for _, other := range r.Claims {
		if other.Digest == claim.Digest {
			return errProjectDuplicate
		}
	}
	p.Correction = email
	if err := s.writeProjectIdentity(p); err != nil {
		return err
	}
	r.Claims[p.Project] = claim
	r.Sum = r.checksum()
	if host.WritePrivateJSON(filepath.Join(root, projectMailFile), r) != nil || durable.SyncDir(root) != nil {
		return errProjectIdentity
	}
	s.desktopCatalogRevision.Add(1)
	return s.writeProjectIdentity(next)
}

func (s *Server) enrollProject(raw string) (projectIdentity, error) {
	var empty projectIdentity
	email := projectEmail(raw)
	if email == "" {
		return empty, errors.New("请输入有效的 Claude 注册邮箱")
	}
	s.claudeAccounts.mu.Lock()
	defer s.claudeAccounts.mu.Unlock()
	root, id := sp.PoolRoot(s.profile), filepath.Base(s.profile)
	lock, err := sp.IdentityLease(root)
	if err != nil {
		return empty, errJobBusy
	}
	defer lock.Close()
	catalog, err := sp.Lease(s.profile, false)
	if err != nil {
		return empty, err
	}
	defer catalog.Close()
	r, err := projectMailClaims(s.profile)
	if err != nil {
		return empty, err
	}
	digest := claudeIdentityHash(email, "")
	for owner, c := range r.Claims {
		if owner != id && c.Digest == digest {
			return empty, errProjectDuplicate
		}
	}
	claim, exists := r.Claims[id]
	if exists {
		if claim.Digest != digest {
			return empty, errProjectChoice
		}
		if _, err = os.Lstat(filepath.Join(s.profile, projectIdentityFile)); !os.IsNotExist(err) {
			return s.readProjectIdentity(r)
		}
		// Only incomplete initial registration may recreate a private record.
		if _, e := os.Lstat(filepath.Join(s.profile, projectIdentityMarker)); !os.IsNotExist(e) {
			return empty, errProjectIdentity
		}
	} else {
		if _, e := os.Lstat(filepath.Join(s.profile, projectIdentityFile)); !os.IsNotExist(e) {
			return empty, errProjectIdentity
		}
		claim = projectMailClaim{digest, randomToken()[:24], randomToken()[:24]}
		r.Claims[id] = claim
		r.Sum = r.checksum()
		if host.WritePrivateJSON(filepath.Join(root, projectMailFile), r) != nil || durable.SyncDir(root) != nil {
			return empty, errProjectIdentity
		}
	}
	p := projectIdentity{Version: 1, Project: id, Expected: email, Account: claudeAccount{ID: claim.Account, Name: "project", Label: "Claude", Number: 1, Source: "managed", Status: "signed_out", BrowserProfile: true, BrowserInstanceID: claim.Browser, DesktopRemoved: true}}
	if err = s.writeProjectIdentity(p); err != nil {
		return empty, err
	}
	s.desktopCatalogRevision.Add(1)
	return p, nil
}

// Called only with the official guest reading, never data supplied by the UI.
// Lock through validation and publication. A transient read error does not
// erase the pinned subject or make old evidence fresh.
func (s *Server) observeProjectCode(ctx context.Context, guest, account string, reading claudeGuestSnapshot) (claudeSelection, error) {
	var empty claudeSelection
	// Revoke outside the identity lock. Network teardown and terminal
	// cleanup can themselves need to read the account catalog.
	var pause error
	defer func() {
		if pause != nil {
			s.pauseProjectIdentity(pause)
		}
	}()
	s.claudeAccounts.mu.Lock()
	defer s.claudeAccounts.mu.Unlock()
	p, err := s.projectIdentity()
	if err != nil {
		return empty, err
	}
	if p.Confirmed.IsZero() || account != p.Account.ID || guest != p.Account.guestID() {
		return empty, errProjectAccount
	}
	if ctx.Err() != nil {
		return empty, ctx.Err()
	}
	subject := reading.subject()
	if reading.LoggedIn && subject == "" {
		return empty, errProjectIdentity
	}
	mismatch := subject != "" && (reading.email() != p.Expected || p.Subject != "" && subject != p.Subject)
	if mismatch || subject == "" {
		p.Account.Status = "signed_out"
		reason := errClaudeNeedsLogin
		if mismatch {
			p.Account.Status = "changed"
			reason = errProjectMismatch
		}
		p.Account.CheckedAt = time.Now().Unix()
		if mismatch || p.Subject != "" {
			pause = reason
		}
		if err = s.writeProjectIdentity(p); err != nil {
			return empty, err
		}
		return empty, reason
	}
	l := p.roster()
	if err = l.observe(account, reading, time.Now()); err != nil {
		return empty, err
	}
	selected, err := l.explicitCodeAccount(account)
	if err != nil || selected.Subject != subject {
		return empty, errProjectMismatch
	}
	p.Account, p.Subject = l.Accounts[0], subject
	if err = s.writeProjectIdentity(p); err != nil {
		return empty, err
	}
	return selected, nil
}

func (s *Server) pauseProjectIdentity(reason error) {
	_ = s.pauseNetworkNow(reason.Error())
	// A shell may contain unrelated, unsaved work. Only close a shell if
	// it is currently running a managed Claude invocation.
	s.mu.Lock()
	active := make(map[*terminalSession]bool)
	for use := range s.hostCLIUses {
		if use.shell != nil && use.account != "" {
			active[use.shell] = true
		}
	}
	s.mu.Unlock()
	s.terminals.mu.Lock()
	defer s.terminals.mu.Unlock()
	for _, t := range s.terminals.sessions {
		if t.kind == "claude" || active[t] {
			t.requestStop()
		}
	}
}
