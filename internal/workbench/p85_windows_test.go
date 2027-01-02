//go:build !cage_cloud

package workbench

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/cli"
	"github.com/Lee-xeo/Claude-Cage/internal/guestprofile"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/storagepath"
	"github.com/Lee-xeo/Claude-Cage/internal/templatestore"
	"github.com/google/uuid"
)

// Use an existing *lab* seal only. All writes, account setup and boots
// belong to a new temporary pool, with no uplink or shared directories.
func TestP85OfflinePair(t *testing.T) {
	source := os.Getenv("CAGE_P85_LAB_TEMPLATE_ROOT")
	if source == "" {
		t.Skip("requires dedicated lab template and WHPX")
	}
	a, b := identityPair(t)
	pool := newProjectDirectory(storagepath.PoolRoot(a.profile), "")
	if free, ok := host.FreeGiB(pool.Root); !ok || free < 16 {
		t.Fatal("need 16 GiB of lab disk space")
	}
	recipe, err := cli.DesktopRecipe()
	labCheck(t, err)
	disks := []*os.File{}
	for _, s := range []*Server{a, b} {
		if !s.usesProjectMemory() {
			t.Fatal("missing managed project policy")
		}
		labCheck(t, writePrivate(cage.ResourceAllocationPath(s.configPath), cage.ResourceAllocation{MemoryGiB: 2.5, CPUs: 1}))
		f, e := os.OpenFile(filepath.Join(s.profile, "disk.qcow2"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		labCheck(t, e)
		t.Cleanup(func() { f.Close() })
		disks = append(disks, f)
	}
	labCheck(t, templatestore.Use(t.Context(), source, recipe, func(v templatestore.Verified) error {
		if _, err := io.Copy(io.MultiWriter(disks[0], disks[1]), v); err != nil {
			return err
		}
		for _, disk := range disks {
			if err := disk.Close(); err != nil {
				return err
			}
			f, err := os.Open(disk.Name())
			if err != nil {
				return err
			}
			h := sha256.New()
			n, err := io.Copy(h, f)
			f.Close()
			if err != nil || n != v.Size || string(h.Sum(nil)) != string(v.Digest[:]) {
				return fmt.Errorf("private clone mismatch")
			}
		}
		return nil
	}))
	t.Log("both private copies verified")
	sample := func(phase string) {
		v := pool.Budget()
		if v.RemainingMiB == nil || v.OverheadMiB != 512 {
			t.Fatal("no Windows capacity sample")
		}
		t.Logf("%s: remaining=%d MiB additional=%d", phase, *v.RemainingMiB, *v.RemainingMiB/(2560+v.OverheadMiB))
	}
	type guest struct {
		server                *Server
		name, uid, mac, setup string
		identity              []string
	}
	prepare := func(s *Server, name string) *guest {
		user := strings.ReplaceAll(name, "-", "")
		p, e := guestprofile.Create(s.profile, guestprofile.Options{Hostname: name, Username: user, BrowserUsername: user + "browser"})
		labCheck(t, e)
		cfg := cage.DefaultConfig()
		cfg.GuestProfile = p
		// B restarts while A stays live. Replay an interrupted component
		// update on the private disk, without installing Claude Code.
		setup := cfg.CloneChecks() + "\ncd \"$HOME\"\nif [[ ! -f /var/lib/p7-owner ]]; then\n" + cfg.ProjectSetupScript() + `
hostname > "$HOME/project-marker"
sudo touch /etc/workbench/components.updating
else
test -f /etc/workbench/components.updating
(
` + cfg.ProjectStartScript() + `
)
test ! -e /etc/workbench/components.updating
grep -Fq '"revision":"` + cage.RequiredGuestManifest().Revision + `"' /etc/workbench/components.json
test -x /usr/local/libexec/project-code
fi
test "$(cat "$HOME/project-marker")" = "$(hostname)"
test ! -e "$HOME/.claude"
test ! -e "$HOME/.local/bin/claude"
sudo -H -u ` + user + `browser bash -ec 'cd "$HOME"; timeout 50 firefox-esr --headless --screenshot "$HOME/check.png" about:blank; test -s "$HOME/check.png"'
sudo systemd-run --unit=p85-tick /bin/bash -ec 'while true; do echo "P85_TICK $(hostname)" >/dev/ttyS1; sleep 1; done'
`
		mac := uuid.New()
		addr := net.HardwareAddr(append([]byte{2}, mac[:5]...))
		return &guest{server: s, name: name, uid: uuid.NewString(), mac: addr.String(), setup: setup}
	}
	start := func(g *guest) func() {
		t.Helper()
		lease, e := g.server.projectStartup(false)
		labCheck(t, e)
		defer lease.Close()
		phase := "first"
		if g.identity != nil {
			phase = "restart"
		}
		cmd := exec.Command("python", "-B", "p8-guest.py", g.server.profile, g.name, phase, g.uid, g.mac)
		cmd.Dir = "../../scripts"
		host.HideCommandWindow(cmd)
		cmd.Stderr = os.Stderr
		in, e := cmd.StdinPipe()
		labCheck(t, e)
		out, e := cmd.StdoutPipe()
		labCheck(t, e)
		labCheck(t, cage.SampleProjectMemory().Check(2560))
		labCheck(t, cmd.Start())
		stop := func() {
			if cmd.ProcessState != nil {
				return
			}
			in.Close()
			_, _ = io.Copy(io.Discard, out)
			if err := cmd.Wait(); err != nil {
				t.Error(g.name, err)
			}
		}
		t.Cleanup(stop)
		if phase == "first" {
			labCheck(t, json.NewEncoder(in).Encode(g.setup))
		}
		var identity []string
		if err := json.NewDecoder(out).Decode(&identity); err != nil || len(identity) != 5 {
			t.Fatal(g.name, "missing guest confirmation", err)
		}
		for i, prev := range g.identity {
			if (identity[i] == prev) != (i < 4) {
				t.Fatal("restart identity mismatch")
			}
		}
		g.identity = identity
		sample(g.name + " " + phase)
		return stop
	}
	// Request only an admission decision for C. Never allocate a third VM.
	workspace := filepath.Join(os.Getenv("USERPROFILE"), "C")
	labCheck(t, os.Mkdir(workspace, 0700))
	item, err := pool.CreateProject(t.Context(), "C", workspace, randomToken()[:32], 2)
	labCheck(t, err)
	profile, err := pool.Resolve(item.ID)
	labCheck(t, err)
	c := &Server{profile: profile, configPath: filepath.Join(profile, "config.json")}
	labCheck(t, writePrivate(cage.ResourceAllocationPath(c.configPath), cage.ResourceAllocation{MemoryGiB: 4, CPUs: 1}))
	checkC := func() {
		remaining := -1
		c.projectMemorySample = func() cage.ProjectMemory {
			live := cage.SampleProjectMemory()
			if n, _, ok := live.StartupBudgetMiB(); ok {
				remaining = n
			}
			return live
		}
		lease, err := c.projectStartup(false)
		if lease != nil {
			lease.Close()
		}
		if remaining < 0 || (err != nil && !errors.Is(err, cage.ErrProjectMemory)) || (err == nil) != (remaining >= 4096+512) {
			t.Fatalf("C admission disagrees with live budget %d MiB: %v", remaining, err)
		}
		t.Logf("C dry run: remaining=%d MiB admitted=%t", remaining, err == nil)
	}
	ga, gb := prepare(a, "p7-a"), prepare(b, "p7-b")
	sample("before")
	stopA := start(ga)
	stopB := start(gb)
	for i, id := range ga.identity {
		if id == gb.identity[i] {
			t.Fatal("guest identity collision")
		}
	}
	ticks := func() int {
		data, err := os.ReadFile(filepath.Join(a.profile, "p7-a-first.log"))
		labCheck(t, err)
		return strings.Count(string(data), "P85_TICK p7-a")
	}
	checkC()
	stopB()
	sample("B stopped")
	checkC()
	before := ticks()
	time.Sleep(2200 * time.Millisecond)
	if ticks() <= before {
		t.Fatal("A stalled after B stopped")
	}
	before = ticks()
	stopB = start(gb)
	stopB()
	if before == 0 || ticks() <= before {
		t.Fatal("A did not keep working across B restart")
	}
	t.Log("A heartbeat continued across B restart")
	stopA()
	sample("both stopped")
}
