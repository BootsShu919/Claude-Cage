package workbench

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	dc "github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/projectenv"
)

// TestDesktopInstallPair is opt-in. Use a dedicated Windows lab with a
// published app and two single-node imports. Never adopt an existing pool.
func TestDesktopInstallPair(t *testing.T) {
	home := os.Getenv("CAGE_P75_LAB")
	if home == "" {
		t.Skip("dedicated desktop lab only")
	}
	root := filepath.Join(home, "r")
	config := filepath.Join(root, "config.json")
	if !filepath.IsAbs(home) || home != os.Getenv("USERPROFILE") || config != os.Getenv(host.ConfigEnv) || host.PrivateDirectory(home, false) != nil {
		t.Fatal("isolated user required")
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatal("lab pool must be absent")
	}
	if err := host.PrivateDirectory(root, true); err != nil {
		t.Fatal(err)
	}
	lab := desktopInstallLab{home: home, root: root, config: config, exe: filepath.Join(home, "app", "resources", "cage.exe")}
	for i, name := range []string{"Lab75A", "Lab75B"} {
		if !t.Run(name, func(t *testing.T) { lab.install(t, i, name) }) {
			return
		}
	}
}

type desktopInstallLab struct {
	home, root, config, exe string
	lastIP                  string
	sealed                  os.FileInfo
	disks                   []os.FileInfo
}

func labCheck(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func (lab *desktopInstallLab) gateway(t *testing.T) (*dc.Controller, func()) {
	config, exe := lab.config, lab.exe
	entry := filepath.Dir(dc.DesktopConfigPath(config))
	labCheck(t, host.PrivateDirectory(entry, true))
	ctx := t.Context()
	cmd := exec.CommandContext(ctx, exe, "serve-desktop")
	cmd.Dir = entry
	host.HideCommandWindow(cmd)
	labCheck(t, cmd.Start())
	var c *dc.Controller
	closeGateway := func() {
		if c != nil && c.Record.PID == cmd.Process.Pid {
			if err := c.ReleaseEntry(); err != nil {
				t.Error(err)
			}
			c.Close()
		}
		wait := make(chan error, 1)
		go func() { wait <- cmd.Wait() }()
		select {
		case <-wait:
		case <-time.After(8 * time.Second):
			t.Error("gateway did not exit")
		}
	}
	for i := 0; i < 150; i++ {
		var err error
		c, err = dc.ConnectController(entry)
		if err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if c == nil || c.Record.PID != cmd.Process.Pid || !c.Launch.DesktopGateway {
		closeGateway()
		t.Fatal("wrong controller")
	}

	return c, closeGateway
}

func (lab *desktopInstallLab) install(t *testing.T, i int, name string) {
	c, closeGateway := lab.gateway(t)
	defer closeGateway()
	ctx := t.Context()
	config, root, exe := lab.config, lab.root, lab.exe
	type M = map[string]any
	call := func(route string, in, out any) {
		t.Helper()
		method := "GET"
		if in != nil {
			method = "POST"
		}
		code, reason, err := c.CallReason(ctx, method, "/api/"+route, in, out)
		if err != nil || code != 200 && (route != "client/candidate" || code != 202) {
			if strings.Contains(route, "proxy/") {
				reason = "proxy request refused"
			}
			t.Fatalf("%s [%d] %v %s", route, code, err, reason)
		}
	}
	var launch dc.LaunchResponse
	call("launch", M{"token": c.Record.Token, "trusted_view": true}, &launch)
	u, err := url.Parse(launch.URL)
	labCheck(t, err)
	call("session", M{"token": u.Fragment}, nil)
	status := func() hostCLIStatus { var s hostCLIStatus; call("status?view=runtime", nil, &s); return s }
	job := func(route string, in any) {
		t.Helper()
		now := time.Now()
		t.Log(route)
		call(route, in, nil)
		for n := 0; ; n++ {
			s := status()
			if !s.Job.Running {
				// On a busy host, wait for the real startup gate. Never
				// bypass it or stop another VM to create headroom.
				if route == "start" && strings.Contains(s.Job.Error, cage.ErrProjectMemory.Error()) && !s.Running && time.Since(now) < 20*time.Minute {
					time.Sleep(10 * time.Second)
					if cage.SampleProjectMemory().Check(cage.MinGuestMemoryGiB*1024) == nil {
						t.Log("retrying after Windows memory pressure")
						call(route, in, nil)
					}
					continue
				}
				if s.Job.Error != "" {
					t.Fatalf("%s %s", route, s.Job.Error)
				}
				t.Log(route, "done", time.Since(now).Round(time.Second))
				return
			}
			if n%30 == 29 {
				t.Log(route, time.Since(now).Round(time.Second), s.Job.Kind)
			}
			time.Sleep(time.Second)
		}
	}
	pool := projectenv.Pool{Root: root}
	var l dc.ProjectList
	call("client/project-envs", nil, &l)
	work := filepath.Join(lab.home, name)
	labCheck(t, host.PrivateDirectory(work, true))
	var project struct{ ID string }
	if len(l.Projects) != i {
		t.Fatal("unexpected registrations")
	}
	ref, err := dc.GrantProjectFolder(config, l.ConnectionID, l.Revision, work)
	labCheck(t, err)
	call("client/project-envs", M{"connection_id": l.ConnectionID, "revision": l.Revision, "folder_ref": ref, "request_id": randomToken()[:32], "name": name}, &project)
	call("client/project-envs", nil, &l)
	profile, err := pool.Resolve(project.ID)
	labCheck(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		local := NewDesktopLocalController(filepath.Join(profile, "config.json"), exe)
		st, err := local.Status(ctx)
		if err != nil || !st.Known || st.Busy {
			t.Error("cannot confirm test controller state", err)
		} else if st.ServiceRunning {
			if err := local.Release(ctx, st, st.Running); err != nil {
				t.Error(err)
			}
		}
	})
	t.Log(name, "registered")
	call("client/candidate", dc.SwitchRequest{ConnectionID: l.ConnectionID, Mode: "local", ProjectID: project.ID, Revision: l.Revision}, nil)
	for {
		var v dc.ClientContext
		call("client/context", nil, &v)
		if v.Candidate == nil || v.Candidate.ProjectID != project.ID {
			t.Fatal("candidate")
		}
		if v.Candidate.Connection.State == "connecting" {
			time.Sleep(200 * time.Millisecond)
			continue
		}
		if v.Candidate.Connection.State != "connected" {
			t.Fatal(v.Candidate.Connection.Message)
		}
		var next dc.ClientContext
		call("client/commit", dc.SwitchRequest{ConnectionID: l.ConnectionID, CandidateID: v.Candidate.ID}, &next)
		if next.ProjectID != project.ID {
			t.Fatal("project switch failed")
		}
		c.ConnectionID = next.ConnectionID
		break
	}
	var account accountView
	call("account", nil, &account)
	if account.Exists {
		t.Fatal("unexpected existing local account")
	}
	pwd := rand.Text() + "a1!"
	call("account/create", M{"username": name, "password": pwd, "confirm_password": pwd}, &account)
	if !account.Unlocked || account.Username != name {
		t.Fatal("lab user not unlocked")
	}
	email := strings.ToLower(name) + "@example.org"
	call("project-account", M{"action": "register", "email": email}, nil)
	type proxyView struct {
		Sources []struct{ Nodes []struct{ ID string } }
		Active  bool
		Running bool
		Exit    *projectExitView `json:"project_exit"`
	}
	proxy := func() proxyView { var p proxyView; call("proxy", nil, &p); return p }
	p := proxy()
	if len(p.Sources) != 0 || p.Active || p.Running {
		t.Fatal("unexpected inherited proxy")
	}
	node, e := os.ReadFile(filepath.Join(lab.home, fmt.Sprintf("n%d", i)))
	labCheck(t, e)
	job("proxy/import", M{"name": name, "content": string(node)})
	p = proxy()
	if len(p.Sources) != 1 || len(p.Sources[0].Nodes) != 1 {
		t.Fatal("expected one dedicated node")
	}
	if !p.Active || !p.Running {
		job("proxy/select", M{"node_id": p.Sources[0].Nodes[0].ID})
		p = proxy()
	}
	if p.Exit == nil || !p.Running {
		t.Fatal("proxy not running")
	}
	if p.Exit.Approved != "" {
		t.Fatal("unexpected inherited exit")
	}
	var check struct{ IP string }
	call("proxy/project-exit", M{"configuration": p.Exit.Configuration}, &check)
	if check.IP == "" || lab.lastIP == check.IP {
		t.Fatal("missing or duplicate egress")
	}
	call("proxy/project-exit", M{"configuration": p.Exit.Configuration, "confirm": check.IP}, nil)
	p = proxy()
	if p.Exit == nil || p.Exit.Approved != check.IP || lab.lastIP == p.Exit.Approved || p.Exit.Conflict {
		t.Fatal("invalid exit")
	}
	lab.lastIP = p.Exit.Approved
	t.Log(name, "exit approved")
	call("environment/initialization", M{"action": "install"}, nil)
	job("start", M{})
	s := status()
	t.Log(name, "ready", s.Ready, "running", s.Running, "open", s.NetworkOpen != nil && *s.NetworkOpen)
	if !s.Ready || !s.Running || s.NetworkOpen == nil || !*s.NetworkOpen {
		t.Fatal("not ready")
	}
	if e := proxy().Exit; e == nil || !e.Reserved || e.Approved != lab.lastIP || e.Conflict {
		t.Fatal("project did not reserve its approved exit")
	}
	call("environment/initialization", M{"action": "complete"}, nil)
	job("stop", M{})
	if status().Running {
		t.Fatal("not stopped")
	}

	lab.checkDisks(t, profile, i == 0)
}
func (lab *desktopInstallLab) checkDisks(t *testing.T, profile string, cold bool) {
	log, err := os.ReadFile(filepath.Join(profile, "logs", "events.jsonl"))
	labCheck(t, err)
	for _, marker := range []string{"Downloading verified desktop inputs", "Desktop template: resolve", "Desktop packages:", "Desktop template: build", "Desktop template: audit"} {
		if bytes.Contains(log, []byte(marker)) != cold {
			t.Fatal("unexpected build trace", marker)
		}
	}
	if !bytes.Contains(log, []byte("Using the private copy of the sealed desktop template")) {
		t.Fatal("missing template clone")
	}
	images, err := filepath.Glob(filepath.Join(lab.root, "templates-v1", "*", "disk.qcow2"))
	labCheck(t, err)
	if len(images) != 1 {
		t.Fatal("expected one published image")
	}
	image, err := os.Stat(images[0])
	labCheck(t, err)
	if lab.sealed != nil && (!os.SameFile(lab.sealed, image) || !lab.sealed.ModTime().Equal(image.ModTime())) {
		t.Fatal("template changed")
	}
	lab.sealed = image
	for _, marker := range []string{"apt-get update:", "apt-get install:", "Updating Debian APT ", "Fetched ", "Get:1 [url]"} {
		if bytes.Contains(log, []byte(marker)) {
			t.Fatal("unexpected package download during first boot", marker)
		}
	}
	paths, err := filepath.Glob(filepath.Join(profile, "state", "lima", "*", "disk"))
	labCheck(t, err)
	if len(paths) != 2 {
		t.Fatal("expected a private base and working disk")
	}
	for _, disk := range paths {
		info, err := os.Stat(disk)
		labCheck(t, err)
		for _, other := range append(lab.disks, lab.sealed) {
			if os.SameFile(info, other) {
				t.Fatal("shared project disk")
			}
		}
		lab.disks = append(lab.disks, info)
		f, err := os.Open(disk)
		labCheck(t, err)
		var header [20]byte
		_, err = f.ReadAt(header[:], 0)
		f.Close()
		labCheck(t, err)
		if string(header[:4]) != "QFI\xfb" || !bytes.Equal(header[8:], make([]byte, 12)) {
			t.Fatal("expected standalone QCOW2 without a backing file")
		}
	}
}
