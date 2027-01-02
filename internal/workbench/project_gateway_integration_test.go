package workbench

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	dc "github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/projectenv"
)

// Opt-in. Exercise serve-desktop -> log-relay -> serve from one build.
// Never start a VM or read an installed desktop profile.
func TestProjectGatewayExecutable(t *testing.T) {
	exe := os.Getenv("CAGE_P2_TEST_EXE")
	if exe == "" {
		t.Skip("set CAGE_P2_TEST_EXE to a freshly built full executable")
	}
	if !filepath.IsAbs(exe) {
		t.Fatal("need absolute executable")
	}
	parent := os.TempDir()
	if runtime.GOOS == "windows" {
		var err error
		parent, err = os.UserHomeDir()
		if err != nil {
			t.Fatal(err)
		}
	}
	if runtime.GOOS == "darwin" {
		parent = "/tmp"
	}
	home, err := os.MkdirTemp(parent, "gw-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(home); err != nil {
			t.Error(err)
		}
	})
	root := filepath.Join(home, "g")
	config := filepath.Join(root, "config.json")
	for k, v := range map[string]string{"HOME": home, "USERPROFILE": home, "CAGE_DESKTOP_OWNER_PID": "", "CAGE_DESKTOP_START_ID": "", host.ConfigEnv: config} {
		t.Setenv(k, v)
	}
	if err = host.EnsurePrivateDir(root); err != nil {
		t.Fatal(err)
	}
	var soak time.Duration
	poll := 80 * time.Millisecond
	if s := os.Getenv("CAGE_P6_SOAK"); s != "" {
		if os.Getenv("CAGE_P6_FAST_POLL") == "1" {
			poll = 12 * time.Millisecond
		}
		soak, err = time.ParseDuration(s)
		if err != nil || soak < 0 || soak > 24*time.Hour {
			t.Fatal("invalid soak duration")
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute+soak)
	defer cancel()
	pool := projectenv.Pool{Root: root}
	create := func(name string, rev uint64) string {
		work := filepath.Join(home, name)
		if err := os.Mkdir(work, 0700); err != nil {
			t.Fatal(err)
		}
		item, err := pool.Create(ctx, projectenv.CreateRequest{Name: name, Workspace: work, RequestID: randomToken()[:32], Revision: rev})
		if err != nil {
			t.Fatal(err)
		}
		dir, err := pool.Resolve(item.ID)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			cleanup, stop := context.WithTimeout(context.Background(), 10*time.Second)
			defer stop()
			local := NewDesktopLocalController(filepath.Join(dir, "config.json"), exe)
			st, e := local.Status(cleanup)
			if e == nil && st.ServiceRunning && st.Known && !st.Running && !st.Busy {
				e = local.Release(cleanup, st, false)
			}
			if e != nil || !dc.ControllerLockFree(dir) {
				t.Errorf("cleanup %s: %v", name, e)
			}
		})
		return item.ID
	}
	a, b := create("A", 0), create("B", 1)
	entry := filepath.Dir(dc.DesktopConfigPath(config))
	if err = host.EnsurePrivateDir(entry); err != nil {
		t.Fatal(err)
	}
	var cmd *exec.Cmd
	var c *dc.Controller
	startEntry := func() {
		t.Helper()
		cmd = exec.CommandContext(ctx, exe, "serve-desktop")
		host.HideCommandWindow(cmd)
		cmd.Dir = entry
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 100; i++ {
			c, err = dc.ConnectController(entry)
			if err == nil {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if err != nil {
			t.Fatal(err)
		}
		if c.Record.PID != cmd.Process.Pid || !c.Launch.DesktopGateway {
			t.Fatal("unexpected gateway")
		}
	}
	defer func() {
		if c != nil && cmd.Process != nil && c.Record.PID == cmd.Process.Pid {
			if err := c.ReleaseEntry(); err != nil {
				t.Error(err)
			}
			c.Close()
		}
		cancel()
		if cmd.Process != nil {
			_ = cmd.Wait()
		}
	}()
	startEntry()
	call := func(path string, in, out any, code int) {
		t.Helper()
		method := "GET"
		if in != nil {
			method = "POST"
		}
		got, reason, e := c.CallReason(ctx, method, "/api/"+path, in, out)
		if got != code || e != nil {
			t.Fatalf("%s: got %d want %d (%s) %v", path, got, code, reason, e)
		}
	}
	u, err := url.Parse(c.Launch.URL)
	if err != nil {
		t.Fatal(err)
	}
	call("session", map[string]string{"token": u.Fragment}, nil, 200)
	call("client/project-envs", nil, nil, 403)
	login := func() {
		t.Helper()
		var launch dc.LaunchResponse
		call("launch", map[string]any{"token": c.Record.Token, "trusted_view": true}, &launch, 200)
		u, err := url.Parse(launch.URL)
		if err != nil {
			t.Fatal(err)
		}
		call("session", map[string]string{"token": u.Fragment}, nil, 200)
	}
	login()
	var capabilities dc.ClientContext
	call("client/context", nil, &capabilities, 200)
	if !capabilities.ProjectManagement || !capabilities.ProjectEnvs {
		t.Fatal("trusted window has no project manager")
	}
	projectCount := 2
	list := func() dc.ProjectList {
		var l dc.ProjectList
		call("client/project-envs", nil, &l, 200)
		if len(l.Projects) != projectCount {
			t.Fatal("missing projects")
		}
		return l
	}
	initial := list()
	if initial.Projects[0].ServiceRunning || initial.Projects[1].ServiceRunning {
		t.Fatal("list launched children")
	}
	selectProject := func(id string, discard bool) dc.ClientContext {
		t.Helper()
		l := list()
		call("client/candidate", dc.SwitchRequest{ConnectionID: l.ConnectionID, Mode: "local", ProjectID: id, Revision: l.Revision}, nil, 202)
		var state dc.ClientContext
		for {
			state = dc.ClientContext{}
			call("client/context", nil, &state, 200)
			if state.Candidate == nil || state.Candidate.ProjectID != id {
				t.Fatal("lost candidate")
			}
			st := state.Candidate.Connection
			if st.State == "connected" {
				break
			}
			if st.State != "connecting" {
				t.Fatal(st.Message)
			}
			time.Sleep(poll)
		}
		action := "commit"
		if discard {
			action = "cancel"
		}
		next := dc.ClientContext{}
		req := dc.SwitchRequest{ConnectionID: l.ConnectionID, CandidateID: state.Candidate.ID}
		code, reason, err := c.CallReason(ctx, "POST", "/api/client/"+action, req, &next)
		if err != nil || code != 200 {
			if err == nil && code == 409 {
				current := list()
				if current.Active != l.Active || current.ConnectionID != l.ConnectionID {
					t.Fatal("rejected switch changed active project or generation")
				}
				t.Log("rejected switch retained active project and generation")
			}
			t.Fatalf("client/%s: got %d want 200 (%s) %v", action, code, reason, err)
		}
		if !discard && (next.ProjectID != id || next.ConnectionID == l.ConnectionID) {
			t.Fatal("commit identity")
		}
		c.ConnectionID = next.ConnectionID
		return next
	}
	createAccount := func(name string) {
		pwd := randomToken()
		var v accountView
		call("account/create", map[string]string{"username": name, "password": pwd, "confirm_password": pwd}, &v, 200)
		if v.Username != name || !v.Unlocked {
			t.Fatal("wrong local account")
		}
	}
	cold := time.Now()
	old := selectProject(a, false)
	startA := time.Since(cold)
	createAccount("Test-A")
	type projectAccountView struct {
		Expected    string `json:"expected"`
		Account     string `json:"account_id"`
		Browser     string `json:"browser_id"`
		Bound       bool   `json:"bound"`
		Correctable bool   `json:"can_correct"`
	}
	var first, retry, second projectAccountView
	var draft projectAccountView
	call("project-account", map[string]string{"action": "register", "email": "typo@example.org"}, &draft, 200)
	correction := map[string]string{"action": "correct", "previous_email": draft.Expected, "email": "Test-A@example.org", "account_id": draft.Account, "browser_id": draft.Browser}
	call("project-account", correction, &first, 200)
	if !draft.Correctable || !first.Correctable || draft.Account != first.Account || draft.Browser != first.Browser {
		t.Fatal("correction changed the project account or browser")
	}
	correction["email"] = "stale@example.org"
	call("project-account", correction, nil, 409)
	call("project-account", map[string]string{"action": "register", "email": "test-a@example.org"}, &retry, 200)
	if first != retry || first.Expected != "test-a@example.org" || first.Bound || !validClaudeID(first.Account) || !validClaudeID(first.Browser) {
		t.Fatal("unstable pending account")
	}
	call("project-account", map[string]string{"action": "register", "email": "test-b@example.org"}, nil, 409)
	call("claude-accounts", map[string]string{"action": "delete", "id": first.Account}, nil, 403)
	call("claude-account-browsers", map[string]string{"account_id": first.Account}, nil, 403)
	call("desktop-instances/"+first.Browser+"/start", map[string]string{}, nil, 403)
	var displays struct {
		Instances []desktopEntry `json:"instances"`
	}
	call("desktop-instances", nil, &displays, 200)
	if len(displays.Instances) != 1 || displays.Instances[0].ID != first.Browser || !displays.Instances[0].BrowserProfile {
		t.Fatal("sole Firefox not exposed before login")
	}
	call("project-account", map[string]string{"action": "confirm", "account_id": first.Account, "browser_id": first.Browser, "email": first.Expected}, nil, 409)
	var proxy struct {
		Exit *projectExitView `json:"project_exit"`
	}
	call("proxy", nil, &proxy, 200)
	if proxy.Exit == nil || proxy.Exit.Configuration == "" || proxy.Exit.Approved != "" || proxy.Exit.Reserved {
		t.Fatal("new project inherited an exit")
	}
	call("proxy/local-configs", nil, nil, 403)
	call("proxy/import-local", map[string]string{"id": "local"}, nil, 403)
	call("proxy/project-exit", map[string]string{"configuration": "stale"}, nil, 409)
	call("proxy/project-exit", map[string]string{"configuration": proxy.Exit.Configuration, "confirm": "127.0.0.1"}, nil, 400)
	call("proxy/project-exit", map[string]string{"configuration": proxy.Exit.Configuration, "confirm": "8.8.8.8"}, nil, 409)
	call("environment/initialization", nil, nil, 200)
	call("environment/initialization", map[string]string{"action": "begin"}, nil, 200)
	call("environment/guest-systems", nil, nil, 200)
	if code, e := c.CallContext(ctx, "DELETE", "/api/environment/guest-systems", nil, nil); e != nil || code != 403 {
		t.Fatal("guest deletion accepted", code, e)
	}
	if selectProject(b, true).ConnectionID != old.ConnectionID || list().Projects[1].ServiceRunning {
		t.Fatal("cancel changed A or leaked B")
	}
	cold = time.Now()
	other := selectProject(b, false)
	startB := time.Since(cold)
	if row := list().Projects[0]; !row.Known || row.Running || row.ServiceRunning {
		t.Fatal("switch left the gateway's own idle A running")
	}
	// Start A independently. Reconnecting, cancelling a candidate and
	// switching away must all preserve a controller owned by another launcher.
	profileA, err := pool.Resolve(a)
	if err != nil {
		t.Fatal(err)
	}
	launchCtx, cancelLaunch := context.WithTimeout(ctx, 15*time.Second)
	independent, started, err := workloadLauncher.StartControllerExecutable(launchCtx, filepath.Join(profileA, "config.json"), exe, "CAGE_DESKTOP_START_ID="+randomToken())
	cancelLaunch()
	if err != nil || !started {
		t.Fatal("independent A", started, err)
	}
	independent.Close()
	createAccount("Test-B")
	call("project-account", map[string]string{"action": "register", "email": "TEST-A@example.org"}, nil, 409)
	call("project-account", map[string]string{"action": "register", "email": "test-b@example.org"}, &second, 200)
	if first.Account == second.Account || first.Browser == second.Browser || second.Bound {
		t.Fatal("wrong project account")
	}
	call("project-account", map[string]string{"action": "verify", "account_id": first.Account, "browser_id": first.Browser}, nil, 409)
	// A valid B connection cannot use the host bridges from ordinary mode,
	// including the live browser profile's own automatic clipboard endpoint.
	for _, path := range []string{
		"browser/files/saved", "browser/history", "browser/preferences",
		"desktop-instances/" + second.Browser + "/clipboard", "proxy/local-configs",
	} {
		call(path, nil, nil, 403)
	}
	call("browser/clipboard", map[string]string{"text": "discarded test paste"}, nil, 403)
	call("browser/files/uploads/unused", map[string]string{}, nil, 403)
	call("desktop-instances/"+second.Browser+"/clipboard", map[string]string{}, nil, 403)
	// Simulate late requests from A, including a request that would otherwise
	// reserve the wrong email on B. No identity fields should change.
	c.ConnectionID = old.ConnectionID
	for _, path := range []string{"account", "terminals", "project-account", "desktop-instances"} {
		call(path, nil, nil, 409)
	}
	call("start", map[string]string{}, nil, 409)
	call("stop", map[string]string{}, nil, 409)
	call("project-account", map[string]string{
		"action": "correct", "previous_email": second.Expected, "email": "late@example.org",
		"account_id": second.Account, "browser_id": second.Browser,
	}, nil, 409)
	c.ConnectionID = other.ConnectionID
	var unchanged projectAccountView
	call("project-account", nil, &unchanged, 200)
	if unchanged != second {
		t.Fatal("stale request changed the active account")
	}
	var view struct {
		Workspace string `json:"workspace"`
	}
	call("status", nil, &view, 200)
	if view.Workspace != filepath.Join(home, "B") {
		t.Fatal("wrong B workspace")
	}
	if checkProjectUpdate(root, true) == nil {
		t.Fatal("update with active controllers")
	}
	// Fail only this test's direct child. The gateway cannot suspend B
	// during a crash. A new gateway must reattach with B locked.
	before := list()
	c.Close()
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	c = nil
	startEntry()
	login()
	after := list()
	if after.Active != "" || after.ConnectionID == before.ConnectionID || after.Projects[1].ControllerID != before.Projects[1].ControllerID || after.Projects[0].ControllerID != before.Projects[0].ControllerID {
		t.Fatal("gateway restart lost or replaced a controller")
	}
	recovered := selectProject(b, false)
	if recovered.ConnectionID == other.ConnectionID || recovered.InstanceID != other.InstanceID || !list().Projects[1].Locked {
		t.Fatal("gateway adopted stale B access")
	}
	other = recovered
	if selectProject(a, true).ConnectionID != other.ConnectionID || !list().Projects[0].ServiceRunning {
		t.Fatal("cancel stopped existing A")
	}
	if other.InstanceID == old.InstanceID {
		t.Fatal("instance collision")
	}
	c.ConnectionID = old.ConnectionID
	call("account", nil, nil, 409)
	again := selectProject(a, false)
	if again.ConnectionID == old.ConnectionID || again.InstanceID != old.InstanceID {
		t.Fatal("reattach changed A")
	}
	var v accountView
	call("account", nil, &v, 200)
	if v.Unlocked || v.Username != "Test-A" {
		t.Fatal("suspend failed or account crossed projects")
	}
	l := list()
	if !l.Projects[1].Locked || !l.Projects[0].ServiceRunning {
		t.Fatal("wrong background state")
	}
	if os.Getenv("CAGE_P6_SOAK") != "" {
		// Keep the same gateway and two real controllers. No VM, network
		// proxy, saved credentials or background tasks outside this fixture.
		ports := map[int]bool{}
		readOwner := func(profile string) dc.ControlFile {
			t.Helper()
			controller, err := dc.OpenController(profile)
			if err != nil {
				t.Fatal("controller record unavailable during soak")
			}
			defer controller.Close()
			return controller.Record
		}
		owners := make(map[string]dc.ControlFile)
		for _, profile := range []string{entry, filepath.Join(root, "p", a), filepath.Join(root, "p", b)} {
			record := readOwner(profile)
			if ports[record.Port] {
				t.Fatal("controller ports overlap or missing")
			}
			ports[record.Port] = true
			owners[profile] = record
		}
		t.Log("three distinct loopback controller ports")
		start := time.Now()
		var samples []time.Duration
		seen := map[string]bool{again.ConnectionID: true}
		for i := 0; i < 100 || i%2 != 0 || time.Since(start) < soak; i++ {
			if len(samples) > 0 && soak > 0 && time.Since(start) < soak {
				select {
				case <-time.After(min(30*time.Second, soak/100)):
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			id, instance, user := b, other.InstanceID, "Test-B"
			if i%2 == 1 {
				id, instance, user = a, old.InstanceID, "Test-A"
			}
			previous := again.ConnectionID
			begin := time.Now()
			again = selectProject(id, false)
			samples = append(samples, time.Since(begin))
			if again.InstanceID != instance || seen[again.ConnectionID] {
				t.Fatal("reused connection or wrong VM identity")
			}
			seen[again.ConnectionID] = true
			c.ConnectionID = previous
			call("account", nil, nil, 409)
			c.ConnectionID = again.ConnectionID
			var got accountView
			call("account", nil, &got, 200)
			if got.Username != user || got.Unlocked {
				t.Fatal("session crossed projects")
			}
			current := list()
			for j, row := range current.Projects {
				if row.ID != l.Projects[j].ID {
					t.Fatal("unexpected project order during soak")
				}
				// ControllerID also changes with jobs, VM owners and terminals.
				profile := filepath.Join(root, "p", row.ID)
				if readOwner(profile) != owners[profile] {
					t.Fatalf("controller record changed for project %d at switch %d", j, i+1)
				}
				if !row.Known || !row.ServiceRunning || row.ControllerID == "" {
					t.Fatalf("controller status unavailable for project %d at switch %d (known=%t running=%t)", j, i+1, row.Known, row.ServiceRunning)
				}
				if row.ControllerID != l.Projects[j].ControllerID {
					t.Fatalf("workload snapshot changed for project %d at switch %d", j, i+1)
				}
			}
			if i%20 == 19 {
				t.Logf("switches=%d elapsed=%v", i+1, time.Since(start).Round(time.Millisecond))
			}
		}
		slices.Sort(samples)
		n := len(samples)
		t.Logf("controller start A=%v B=%v switches=%d p50=%v p95=%v stale_rejected=%d elapsed=%v", startA, startB, n, samples[(n-1)/2], samples[(95*n+99)/100-1], n, time.Since(start))
		l = list()
	}
	stop := func(id, snapshot string, code int) {
		call("client/project-envs/"+id+"/actions", map[string]any{"action": "stop", "connection_id": again.ConnectionID, "revision": l.Revision, "controller_id": snapshot}, nil, code)
	}
	stop(b, l.Projects[0].ControllerID, 409)
	stop(b, l.Projects[1].ControllerID, 200)
	l = list()
	if l.Projects[1].ServiceRunning || !l.Projects[0].ServiceRunning || l.Active != a {
		t.Fatal("stop crossed project")
	}
	// Lose the selected process externally without giving the gateway
	// a disconnect event. Relaunch must reuse only A's private root.
	dir, err := pool.Resolve(a)
	if err != nil {
		t.Fatal(err)
	}
	local := NewDesktopLocalController(filepath.Join(dir, "config.json"), exe)
	if err := local.Release(ctx, l.Projects[0].DesktopLocalStatus, false); err != nil {
		t.Fatal(err)
	}
	var lost dc.ClientContext
	call("client/context", nil, &lost, 200)
	if lost.State.State != "failed" || lost.ProjectID != a {
		t.Fatal("missing lost-controller state")
	}
	previous := again
	again = selectProject(a, false)
	if again.ConnectionID == previous.ConnectionID || again.InstanceID != previous.InstanceID {
		t.Fatal("lost controller recovery")
	}
	stop(a, l.Projects[0].ControllerID, 409)
	l = list()
	stop(a, l.Projects[0].ControllerID, 200)
	last := list()
	if last.Active != "" {
		t.Fatal("stale active project")
	}
	if err = checkProjectUpdate(root, true); err != nil {
		t.Fatal(err)
	}
	dir = filepath.Join(home, "C")
	if err = os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	grant := map[string]any{"workspace": dir, "connection_id": last.ConnectionID, "revision": last.Revision}
	call("client/project-envs", grant, nil, 400)
	call("client/project-envs/grant", grant, nil, 403)
	grant["token"] = c.Record.Token
	var ref struct {
		Ref string `json:"folder_ref"`
	}
	call("client/project-envs/grant", grant, &ref, 200)
	if last.Budget == nil || last.Budget.MinDisk == 0 || last.Budget.MinMemory == 0 {
		t.Fatal("missing project budget")
	}
	pick := func(conn string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, exe, "project-folder", "--json", conn, fmt.Sprint(last.Revision), dir)
		host.HideCommandWindow(cmd)
		return cmd.Output()
	}
	if _, e := pick(again.ConnectionID); e == nil {
		t.Fatal("stale picker reused across stop")
	}
	reply, e := pick(last.ConnectionID)
	if e != nil || json.Unmarshal(reply, &ref) != nil || ref.Ref == "" || strings.Contains(string(reply), "workspace") {
		t.Fatalf("native picker could not obtain a scoped reference: %v %s", e, reply)
	}
	input := map[string]any{"name": "C", "folder_ref": ref.Ref, "request_id": randomToken()[:32], "connection_id": last.ConnectionID, "revision": last.Revision}
	var result struct {
		ID string `json:"id"`
	}
	call("client/project-envs", input, &result, 200)
	id := result.ID
	call("client/project-envs", input, &result, 200)
	if result.ID != id || id == "" {
		t.Fatal("grant lost idempotency")
	}
	input["request_id"] = randomToken()[:32]
	call("client/project-envs", input, nil, 409)
	for i, action := range []string{"rename", "archive", "restore"} {
		rev := last.Revision + 1 + uint64(i)
		body := map[string]any{"action": action, "name": "New C", "revision": rev, "connection_id": last.ConnectionID}
		call("client/project-envs/"+id+"/actions", body, nil, 200)
		call("client/project-envs/"+id+"/actions", body, nil, 409)
		if action == "archive" {
			// Archived rows are absent from normal status probes but must
			// still participate in update admission.
			lock, e := dc.OpenControllerLock(filepath.Join(root, "p", id), os.O_RDWR|os.O_CREATE)
			if e != nil {
				t.Fatal(e)
			}
			if e = dc.LockController(lock); e != nil {
				lock.Close()
				t.Fatal(e)
			}
			blocked := checkProjectUpdate(root, false)
			lock.Close()
			if blocked == nil {
				t.Fatal("upgrade with archived owner")
			}
			if e = checkProjectUpdate(root, false); e != nil {
				t.Fatal(e)
			}
			call("client/candidate", dc.SwitchRequest{Mode: "local", ProjectID: id, Revision: rev + 1, ConnectionID: last.ConnectionID}, nil, 409)
		}
	}
	// Reopening a stopped project can leave only an idle controller at update.
	projectCount++ // C was restored above.
	reopened := selectProject(a, false)
	if reopened.InstanceID != old.InstanceID || reopened.ConnectionID == again.ConnectionID {
		t.Fatal("reopening A lost its identity or retained its old connection")
	}
	// Reopening the same project must not revive pending reads or commands.
	for _, stale := range []string{old.ConnectionID, other.ConnectionID, previous.ConnectionID, again.ConnectionID} {
		c.ConnectionID = stale
		call("terminals", nil, nil, 409)
		call("stop", map[string]string{}, nil, 409)
	}
	c.ConnectionID = reopened.ConnectionID
	var account accountView
	call("account", nil, &account, 200)
	if account.Unlocked || account.Username != "Test-A" {
		t.Fatal("reopened project did not retain its locked account")
	}
	if !list().Projects[0].ServiceRunning {
		t.Fatal("expected idle project controller")
	}
	// Use the matching binary: a go test process has a different controller identity.
	update := exec.CommandContext(ctx, exe, "prepare-update", "--json")
	update.Dir = home
	host.HideCommandWindow(update)
	out, err := update.Output()
	var updateResult struct{ Status string }
	if err != nil || json.Unmarshal(out, &updateResult) != nil || updateResult.Status != "prepared" {
		t.Fatalf("idle update: %v %s", err, out)
	}
	c.Close()
	c = nil
	if st, err := local.Status(ctx); err != nil || !st.Known || st.ServiceRunning {
		t.Fatalf("idle controller remained after gateway exit: %v", err)
	}
}
