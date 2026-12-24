package workbench

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/projectenv"
	"github.com/Lee-xeo/Claude-Cage/internal/remotehost"
	"github.com/Lee-xeo/Claude-Cage/internal/storagepath"
)

// Real controllers and clone records, with no VM, network setup or installed
// desktop required. Never discover or release an existing user controller.
func TestProjectEnvironmentDualController(t *testing.T) { dualController(t, false) }
func TestManagedProjectDualController(t *testing.T)     { dualController(t, true) }

func dualController(t *testing.T, managed bool) {
	parent := os.TempDir()
	// Match the short-root convention in TestAppCloneIndependentFirstRun.
	// The standard Windows TEMP prefix overflows Lima's socket budget.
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
	home, err := os.MkdirTemp(parent, "cc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(home); err != nil {
			t.Error(err)
		}
	})
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("CAGE_DESKTOP_OWNER_PID", "")
	t.Setenv("CAGE_TEST_DESKTOP_SESSION", "")
	root := filepath.Join(home, "p")
	if err := host.EnsurePrivateDir(root); err != nil {
		t.Fatal(err)
	}
	t.Setenv(host.ConfigEnv, filepath.Join(root, "config.json"))
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	type side struct {
		controller     desktopclient.DesktopLocalController
		status         desktopclient.DesktopLocalStatus
		session        *remotehost.Session
		transfer, disk string
		pid            int
		done           chan error
	}
	pool := projectenv.Pool{Root: root}
	start := func(name string) *side {
		t.Helper()
		now := time.Now()
		var profile string
		if managed {
			workspace := filepath.Join(home, name)
			if err := os.Mkdir(workspace, 0700); err != nil {
				t.Fatal(err)
			}
			c, err := pool.List()
			if err != nil {
				t.Fatal(err)
			}
			project, err := pool.Create(ctx, projectenv.CreateRequest{Name: name, RequestID: randomToken()[:32], Workspace: workspace, Revision: c.Revision})
			if err != nil {
				t.Fatal(err)
			}
			profile, err = pool.Resolve(project.ID)
			if err != nil {
				t.Fatal(err)
			}
		} else {
			item, err := storagepath.NewClone(name)
			if err != nil {
				t.Fatal(err)
			}
			if err := new(Server).createAppClone(ctx, root, item, false); err != nil {
				t.Fatal(err)
			}
			profile = filepath.Join(root, "clones", item.ID)
			if got, ok := storagepath.ReadClone(profile); !ok || got != item {
				t.Fatal("clone registration failed")
			}
		}
		config := filepath.Join(profile, "config.json")
		c := &side{
			controller: NewDesktopLocalController(config, exe),
			transfer:   cage.EnvironmentDir(profile),
			disk:       filepath.Join(profile, "state", "lima"),
			done:       make(chan error, 1),
		}
		cmd := exec.CommandContext(ctx, exe, "-test.run=^TestServeShutdownHandoff$", "-test.timeout=65s")
		cmd.Env = append(os.Environ(), host.ConfigEnv+"="+config, "CAGE_TEST_SHUTDOWN_CONFIG="+config)
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		c.pid = cmd.Process.Pid
		go func() { c.done <- cmd.Wait(); close(c.done) }()
		t.Cleanup(func() {
			if c.session != nil {
				_ = c.session.Close()
			}
			select {
			case <-c.done:
			case <-time.After(5 * time.Second):
				t.Errorf("%s controller did not exit", name)
			}
		})
		for {
			st, e := c.controller.Status(ctx)
			if e == nil && st.Known && st.ServiceRunning && st.ControllerID != "" {
				c.status = st
				break
			}
			select {
			case err := <-c.done:
				t.Fatalf("%s controller exited early: %v", name, err)
			case <-ctx.Done():
				t.Fatalf("%s not ready: %v %s", name, e, st.Message)
			case <-time.After(60 * time.Millisecond):
			}
		}
		c.session, err = c.controller.Attach(ctx, c.status.ControllerID)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s pid=%d origin=%s ready=%s", name, c.pid, c.session.Origin, time.Since(now).Round(time.Millisecond))
		return c
	}
	account := func(c *side, action string, input map[string]string) accountView {
		t.Helper()
		method := http.MethodGet
		var body io.Reader
		if input != nil {
			method = http.MethodPost
			b, err := json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
			body = bytes.NewReader(b)
		}
		req, err := http.NewRequestWithContext(ctx, method, c.session.Origin+"/api/account"+action, body)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		res, err := c.session.Client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			t.Fatalf("account%s: HTTP %d", action, res.StatusCode)
		}
		var v accountView
		if err := json.NewDecoder(res.Body).Decode(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	prefix := "P0-"
	if managed {
		prefix = "P1-"
	}
	a, b := start(prefix+"A"), start(prefix+"B")
	if a.pid == b.pid || a.status.ControllerID == b.status.ControllerID || a.session.Origin == b.session.Origin ||
		a.session.Manifest.InstanceID == b.session.Manifest.InstanceID || storagepath.Overlap(a.transfer, b.transfer) ||
		storagepath.Overlap(a.disk, b.disk) {
		t.Fatal("controller or storage identity collision")
	}
	if other, err := b.controller.Attach(ctx, a.status.ControllerID); err == nil {
		_ = other.Close()
		t.Fatal("B accepted A's controller identity")
	}
	for i, c := range []*side{a, b} {
		pwd := randomToken()
		name := prefix + []string{"A", "B"}[i]
		if v := account(c, "/create", map[string]string{"username": name, "password": pwd, "confirm_password": pwd}); !v.Unlocked || v.Username != name {
			t.Fatal("unexpected initial account state")
		}
	}
	if managed {
		for _, route := range []string{"projects/client-share", "projects/save", "projects/remove", "host-tools", "host-cli", "clipboard/files", "agent/routes", "app-clones", "mobile-pair", "tailscale", "browser/files/saved"} {
			req, err := http.NewRequestWithContext(ctx, "GET", a.session.Origin+"/api/"+route, nil)
			if err != nil {
				t.Fatal(err)
			}
			res, err := a.session.Client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if res.StatusCode != http.StatusForbidden {
				t.Fatalf("route %s: %d", route, res.StatusCode)
			}
		}
	}
	if account(a, "/suspend", map[string]string{}).Unlocked {
		t.Fatal("A not suspended")
	}
	instance := a.session.Manifest.InstanceID
	if err := a.session.Close(); err != nil {
		t.Fatal(err)
	}
	a.session, err = a.controller.Attach(ctx, a.status.ControllerID)
	if err != nil {
		t.Fatal(err)
	}
	if a.session.Manifest.InstanceID != instance || account(a, "", nil).Unlocked {
		t.Fatal("reattach lost A identity or unlocked its account")
	}
	for _, c := range []*side{a, b} {
		if v := account(b, "", nil); !v.Unlocked || v.Username != prefix+"B" {
			t.Fatal("A affected B")
		}
		if err := c.session.Close(); err != nil {
			t.Fatal(err)
		}
		c.session = nil
		if err := c.controller.Release(ctx, c.status, false); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-c.done:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}
