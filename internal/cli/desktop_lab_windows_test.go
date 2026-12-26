package cli

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/desktopseed"
	"github.com/Lee-xeo/Claude-Cage/internal/guestprofile"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/projectenv"
	"github.com/Lee-xeo/Claude-Cage/internal/state"
	"github.com/Lee-xeo/Claude-Cage/internal/templatestore"
	"github.com/Lee-xeo/Claude-Cage/internal/vm"
)

// The fixture replaces only transport. Both APT signatures and all release
// hashes remain mandatory. No test paths are compiled into Cage.
type labFiles string

func (dir labFiles) RoundTrip(r *http.Request) (*http.Response, error) {
	n := strings.TrimPrefix(r.URL.Path, "/")
	switch {
	case strings.HasSuffix(n, ".qcow2"):
		n = "source.qcow2"
	case strings.HasPrefix(n, "cli/cli/"):
		n = "files/gh.deb"
	case strings.HasPrefix(n, "coder/"):
		n = "files/editor.deb"
	case strings.HasPrefix(n, "jdx/"):
		n = "files/mise.tar.gz"
	case strings.HasPrefix(n, "gpgkey/"):
		n = "files/nodesource.asc"
	default:
		n = "files/" + n
	}
	if !filepath.IsLocal(n) {
		return nil, os.ErrInvalid
	}
	f, err := os.Open(filepath.Join(string(dir), n))
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: 200, Body: f}, nil
}

func TestDesktopPair(t *testing.T) {
	dir := os.Getenv("CAGE_P74_INPUTS")
	live := os.Getenv("CAGE_P74_PUBLIC_DOWNLOAD") == "1"
	if dir == "" || !filepath.IsAbs(dir) {
		t.Skip("dedicated P7.4 lab only")
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	home := filepath.Join(dir, rand.Text()[:6])
	must(os.Mkdir(home, 0700))
	t.Cleanup(func() { must(host.RemoveAllWritable(home)) })
	t.Setenv("USERPROFILE", home)
	root := filepath.Join(home, "r")
	must(host.EnsurePrivateDir(root))
	t.Setenv("AGENT_VM_LIMA_HOME", "")
	t.Setenv("LIMA_HOME", "")
	t.Setenv("LIMA_TEMPLATES_PATH", "")
	t.Setenv("CAGE_LOGICAL_LIMA_HOME", "")
	runtime, err := filepath.Abs("../../../.p0/bin/runtime/qemu")
	must(err)
	r, err := DesktopRecipe()
	must(err)
	b := &desktopseed.Builder{Runtime: runtime, Common: desktopCommon(), Log: os.Stdout, OpenTransport: func(context.Context) (http.RoundTripper, error) {
		if live {
			return &http.Transport{ForceAttemptHTTP2: true}, nil
		}
		return labFiles(dir), nil
	}}
	defer b.Close()
	var disks, scripts []string
	for i, name := range []string{"p7-a", "p7-b"} {
		start := time.Now()
		work := filepath.Join(home, name)
		t.Setenv(cage.ConfigEnv, filepath.Join(root, "config.json"))
		must(host.EnsurePrivateDir(work))
		item, err := (projectenv.Pool{Root: root}).Create(t.Context(), projectenv.CreateRequest{Name: name, Workspace: work, RequestID: fmt.Sprintf("%032x", i+1), Revision: uint64(i)})
		must(err)
		profile := filepath.Join(root, "p", item.ID)
		config := filepath.Join(profile, "config.json")
		t.Setenv(cage.ConfigEnv, config)
		must(host.WritePrivateJSON(config, cage.DefaultConfig()))
		user := strings.ReplaceAll(name, "-", "")
		p, err := guestprofile.Create(profile, guestprofile.Options{Hostname: name, Username: user, BrowserUsername: user + "browser"})
		must(err)
		st := state.Dir(filepath.Join(profile, "state"))
		l, err := vm.NewLima(LimaHome(st), string(st))
		must(err)
		none := []vm.Mount{}
		must(l.Create(t.Context(), building, "template:debian-13", vm.Settings{CPUs: 2, MemoryMiB: 2048, DiskGiB: 16, Mounts: &none, NoContainerd: true}, os.Stdout))
		inst, err := l.Get(t.Context(), building)
		must(err)
		seeded, err := templatestore.PrepareWithBuilder(t.Context(), profile, inst.Dir, r, false, b)
		must(err)
		if !seeded {
			t.Fatal("template not used")
		}
		b.OpenTransport = nil // A second build or download must fail.
		t.Log(name, time.Since(start))
		disks = append(disks, filepath.Join(inst.Dir, "disk"))
		cfg := cage.Config{GuestProfile: p}
		scripts = append(scripts, "trap 'echo \"clone check failed at $LINENO\" >&2' ERR\n"+cfg.CloneChecks()+`
cd "$HOME"
cmp /etc/machine-id /var/lib/dbus/machine-id
trap 'echo "private setup failed at $LINENO" >&2' ERR
if [[ ! -f /var/lib/p7-owner ]]; then
`+cfg.ProjectSetupScript()+`
fi
export PATH="$HOME/.local/bin:$PATH"
mise --version
gh --version
node --version
npm --version
code-server --version
test -x /usr/bin/Xtigervnc
test ! -e "$HOME/.claude"
sudo -H -u `+user+`browser bash -ec 'cd "$HOME"; timeout 50 firefox-esr --headless --screenshot "$HOME/check.png" about:blank; test -s "$HOME/check.png"'
`)
	}
	must(os.Rename(filepath.Join(root, "templates-v1"), filepath.Join(root, "offline")))
	cmd := exec.CommandContext(t.Context(), "python", "-B", "p7-desktop.py", disks[0], disks[1])
	cmd.Dir = "../../scripts"
	host.HideCommandWindow(cmd)
	input, err := json.Marshal(scripts)
	must(err)
	cmd.Stdin = bytes.NewReader(input)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	must(cmd.Run())
}
