package cli

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/guestprofile"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/projectenv"
	"github.com/Lee-xeo/Claude-Cage/internal/state"
	"github.com/Lee-xeo/Claude-Cage/internal/templatestore"
	"github.com/Lee-xeo/Claude-Cage/internal/vm"
	"github.com/Lee-xeo/Claude-Cage/internal/vm/vmtest"
)

// Real Lima configuration and project pool. No guest ever boots this header.
type seedFixture struct{}

func (seedFixture) Build(_ context.Context, _ templatestore.Recipe, path string) error {
	data := make([]byte, 512)
	copy(data, "QFI\xfb")
	binary.BigEndian.PutUint32(data[4:], 3)
	binary.BigEndian.PutUint64(data[24:], 1<<30)
	binary.BigEndian.PutUint32(data[100:], 104)
	return os.WriteFile(path, data, 0600)
}
func (seedFixture) Audit(context.Context, templatestore.Recipe, string, string) error { return nil }

type configBackend struct {
	*vmtest.Fake
	lima *vm.Lima
}

func (b configBackend) Create(ctx context.Context, name, template string, s vm.Settings, w io.Writer) error {
	if err := b.lima.Create(ctx, name, template, s, w); err != nil {
		return err
	}
	inst, err := b.lima.Get(ctx, name)
	if err != nil {
		return err
	}
	b.VMs[name] = inst
	return nil
}

func TestDesktopSeedSetup(t *testing.T) {
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	parent, err := os.UserHomeDir()
	must(err)
	home := filepath.Join(parent, rand.Text()[:6])
	must(os.Mkdir(home, 0700))
	t.Cleanup(func() { must(host.RemoveAllWritable(home)) })
	t.Setenv("USERPROFILE", home)
	root, work := filepath.Join(home, "r"), filepath.Join(home, "w")
	t.Setenv(cage.ConfigEnv, filepath.Join(root, "config.json"))
	must(host.EnsurePrivateDir(root))
	must(host.EnsurePrivateDir(work))
	item, err := (projectenv.Pool{Root: root}).Create(t.Context(), projectenv.CreateRequest{Name: "Private", Workspace: work, RequestID: strings.Repeat("1", 32)})
	must(err)
	te := newTestEnv(t, vmtest.New())
	te.cageProfile = filepath.Join(root, "p", item.ID)
	te.state = state.Dir(filepath.Join(te.cageProfile, "state"))
	config := filepath.Join(te.cageProfile, "config.json")
	t.Setenv(cage.ConfigEnv, config)
	must(host.WritePrivateJSON(config, cage.DefaultConfig()))
	p, err := guestprofile.Create(te.cageProfile, guestprofile.Options{Username: "alice", BrowserUsername: "webalice"})
	must(err)
	t.Setenv("AGENT_VM_LIMA_HOME", "")
	t.Setenv("LIMA_HOME", "")
	t.Setenv("LIMA_TEMPLATES_PATH", "")
	t.Setenv("CAGE_LOGICAL_LIMA_HOME", "")
	l, err := vm.NewLima(LimaHome(te.state), string(te.state))
	must(err)
	te.newBack = func() (vm.Backend, error) { return configBackend{te.fake, l}, nil }
	r, err := DesktopRecipe()
	must(err)
	must(templatestore.Publish(t.Context(), root, r, seedFixture{}))
	var scripts []string
	te.fake.ShellFunc = func(_ string, o vm.ShellOpts) int {
		body, err := io.ReadAll(o.Stdin)
		must(err)
		scripts = append(scripts, string(body))
		if len(scripts) == 1 {
			return 10
		}
		return 0
	}
	args := []string{"setup", "--preinstall=all"}
	if te.setupBase(args) == 0 || len(scripts) != 1 || strings.Contains(te.fake.CallLog(), "clone ") {
		t.Fatalf("private setup failure not contained: %s %s", te.out(), te.fake.CallLog())
	}
	must(os.Rename(filepath.Join(root, "templates-v1"), filepath.Join(root, "offline")))
	if te.setupBase(args) != 0 || len(scripts) != 2 || scripts[0] != scripts[1] || !strings.Contains(te.fake.CallLog(), "clone base-building base") {
		t.Fatalf("private retry: %s %s", te.out(), te.fake.CallLog())
	}
	got := scripts[1]
	if !strings.Contains(got, p.BrowserHomePath()) || !strings.Contains(got, p.WorkHomePath()) || !strings.Contains(got, p.Hostname) ||
		!strings.Contains(got, "ssh_host_ed25519_key.pub") || strings.Contains(got, "cage_install_tool claude") || strings.Contains(got, "AGENT_VM_INSTALL_") {
		t.Fatal("wrong guest stage")
	}
}
