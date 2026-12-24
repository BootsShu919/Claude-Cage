package projectenv

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
	"github.com/Lee-xeo/Claude-Cage/internal/projectexit"
)

// Two real host gates and their authenticated sockets. Only the observations
// are synthetic. No node, VM, or public destination is contacted.
type testExit struct {
	profile, ip string
	gate        *cage.EgressGate
	client      *cage.GateClient
	stop        func()
}

func exitGate(t *testing.T, p Pool, id, ip string, port ...int) *testExit {
	t.Helper()
	dir, err := p.Resolve(id)
	must(t, err)
	proxy, err := managedproxy.Load(dir)
	must(t, err)
	if proxy.Selected == "" {
		must(t, proxy.Import("test", "", []byte(`proxies: [{name: sample, type: socks5, server: 203.0.113.10, port: 1080}]`), "test", 0, ""))
		if len(port) > 0 {
			proxy.Port = port[0]
		}
		proxy.Revision, proxy.Selected = id, proxy.Sources[0].Nodes[0].ID
		must(t, proxy.Save(dir))
	}
	cfg := cage.DefaultConfig()
	cfg.ProxyURL, cfg.ProxyRevision = proxy.Endpoint(), proxy.Revision
	cfg.ExitPolicy = cage.ExitPolicy{Mode: "static", Scope: "country", IP: ip}
	path := filepath.Join(dir, "config.json")
	must(t, host.WritePrivateJSON(path, cfg))
	cfg, err = cage.Load(path)
	must(t, err)
	gate, err := cage.NewEgressGate(cfg)
	must(t, err)
	stop, err := cage.StartGateControl(path, dir, gate)
	must(t, err)
	t.Cleanup(stop)
	c, err := cage.OpenGateClient(dir)
	must(t, err)
	return &testExit{dir, ip, gate, c, stop}
}

func (x *testExit) sample() cage.ProjectExitSample {
	return cage.ProjectExitSample{Project: filepath.Base(x.profile), Host: x.ip, Terminal: x.ip, Browser: x.ip, Started: time.Now().UTC()}
}
func (x *testExit) begin(t *testing.T) cage.SafetyReport {
	t.Helper()
	s, err := x.client.BeginCheck(t.Context())
	must(t, err)
	r := cage.SafetyReport{Policy: cage.SafetyPolicyVersion, ID: "synthetic", RunID: s.RunID, CheckID: s.CheckID, Configuration: s.Configuration, CreatedAt: time.Now().UTC()}
	for _, id := range []string{"egress_policy", "proxy_transport", "dns_transport", "guest_settings", "browser_settings", "filesystem_boundary", "management_boundary", "fail_closed", "udp_policy", "ipv6_policy", "exit_consistency"} {
		r.Checks = append(r.Checks, cage.SafetyCheck{ID: id, Title: id, Critical: true, State: cage.CheckPassed, Evidence: "synthetic test evidence", CheckedAt: r.CreatedAt})
	}
	return r
}
func (x *testExit) open(t *testing.T) cage.GateStatus {
	t.Helper()
	r := x.begin(t)
	s, err := x.client.GrantProject(t.Context(), r, x.sample())
	must(t, err)
	if s.Mode != cage.GateOpen || s.ExitVerifiedAt.IsZero() {
		t.Fatal("missing grant")
	}
	must(t, projectexit.Verify(x.profile, x.ip, s.ExitGeneration))
	return s
}
func (x *testExit) check(t *testing.T, open bool) {
	t.Helper()
	allowed := func(proto, dst string) bool { return x.gate.Allows(proto, netip.MustParseAddrPort(dst)) }
	if allowed("tcp", "8.8.8.8:443") != open || allowed("tcp", cage.DiagnosticAddress) != open || allowed("tcp", "192.168.1.1:80") || allowed("tcp", "127.0.0.1:1080") || allowed("tcp", "[2606:4700:4700::1111]:443") || allowed("udp", "8.8.8.8:53") {
		t.Fatal("unexpected gate policy", x.gate.Status().Mode, x.gate.Status().Reason)
	}
}
func TestProjectExitCompetingGrants(t *testing.T) {
	p, da, db := fixture(t)
	a, b := create(t, p, request(da, 1)), create(t, p, request(db, 2))
	x, y := exitGate(t, p, a.ID, "8.8.8.8"), exitGate(t, p, b.ID, "8.8.8.8")
	start := make(chan struct{})
	result := make(chan error, 2)
	grant := func(ctx context.Context, x *testExit, r cage.SafetyReport) {
		<-start
		_, err := x.client.GrantProject(ctx, r, x.sample())
		result <- err
	}
	go grant(t.Context(), x, x.begin(t))
	go grant(t.Context(), y, y.begin(t))
	close(start)
	e1, e2 := <-result, <-result
	if (e1 == nil) == (e2 == nil) {
		t.Fatal("expected a single winner", e1, e2)
	}
	if x.gate.Status().Mode != cage.GateOpen {
		x, y = y, x
	}
	x.check(t, true)
	y.check(t, false)
	x.stop()
	_, err := y.client.BeginCheck(t.Context())
	denied(t, err)
	x = exitGate(t, p, filepath.Base(x.profile), x.ip)
	old := x.open(t)
	x.stop()
	must(t, p.Update(filepath.Base(x.profile), "Archived", true, 2))
	_, err = projectexit.Inspect(y.profile, x.ip)
	if !errors.Is(err, projectexit.ErrTaken) || old.ExitGeneration == "" {
		t.Fatal("archived exit lost", err)
	}
}

func TestProjectExitRecovery(t *testing.T) {
	p, da, db := fixture(t)
	a, b := create(t, p, request(da, 1)), create(t, p, request(db, 2))
	x, y := exitGate(t, p, a.ID, "8.8.8.8"), exitGate(t, p, b.ID, "1.1.1.1")
	ctx := t.Context()
	s, bstate := x.open(t), y.open(t)
	next, err := x.client.RenewProject(ctx, s, x.sample())
	must(t, err)
	if next.ExitGeneration != s.ExitGeneration {
		t.Fatal("renew replaced reservation")
	}
	for name, change := range map[string]func(*cage.ProjectExitSample){
		"drift":         func(v *cage.ProjectExitSample) { v.Browser = y.ip },
		"timeout":       func(v *cage.ProjectExitSample) { v.Terminal = "" },
		"sleep":         func(v *cage.ProjectExitSample) { v.Started = time.Now().Add(-2 * cage.GateLease) },
		"wrong-project": func(v *cage.ProjectExitSample) { v.Project = b.ID },
	} {
		sample := x.sample()
		change(&sample)
		started := time.Now()
		_, err = x.client.RenewProject(ctx, next, sample)
		denied(t, err)
		x.check(t, false)
		y.check(t, true)
		t.Logf("%s: refused renewal and closed in %s", name, time.Since(started))
		prev := next
		next = x.open(t)
		_, err = x.client.RenewProject(ctx, prev, x.sample())
		if !errors.Is(err, cage.ErrObservationSuperseded) {
			t.Fatal("accepted stale epoch", err)
		}
		x.check(t, true)
	}
	_, err = x.client.Renew(ctx, next.Report.ID)
	denied(t, err)
	x.check(t, false)
	// Rebind while closed. A failed check cannot free the old reservation.
	path := filepath.Join(x.profile, "config.json")
	cfg, err := cage.Load(path)
	must(t, err)
	cfg.ExitPolicy.IP = "9.9.9.9"
	must(t, host.WritePrivateJSON(path, cfg))
	_, err = x.client.SyncProxyRevision(ctx)
	must(t, err)
	r := x.begin(t)
	_, err = x.client.GrantProject(ctx, r, x.sample())
	denied(t, err)
	must(t, projectexit.Verify(x.profile, x.ip, s.ExitGeneration))
	x.check(t, false)
	x.ip = cfg.ExitPolicy.IP
	changed := x.open(t)
	if changed.ExitGeneration == s.ExitGeneration {
		t.Fatal("version reused")
	}
	_, err = projectexit.Inspect(y.profile, "8.8.8.8")
	must(t, err)
	_, err = y.client.RenewProject(ctx, bstate, y.sample())
	must(t, err)
	// A local route failure cannot close B. A pool-wide loss must close both.
	started := time.Now()
	must(t, os.Rename(path, path+".offline"))
	waitClosed(t, x)
	y.check(t, true)
	t.Log("configuration lost to closed:", time.Since(started))
	must(t, os.Rename(path+".offline", path))
	x.open(t)
	started = time.Now()
	must(t, os.Remove(filepath.Join(p.Root, projectexit.File)))
	waitClosed(t, x)
	waitClosed(t, y)
	t.Log("registry lost to both closed:", time.Since(started))
	_, err = x.client.BeginCheck(ctx)
	denied(t, err)
}

func waitClosed(t *testing.T, x *testExit) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) && x.gate.Status().Mode != cage.GateClosed {
		time.Sleep(10 * time.Millisecond)
	}
	x.check(t, false)
}
