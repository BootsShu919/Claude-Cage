package cli

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	agentvm "github.com/Lee-xeo/Claude-Cage"
	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/guestprofile"
	"github.com/Lee-xeo/Claude-Cage/internal/vm"
	"github.com/Lee-xeo/Claude-Cage/internal/vm/vmtest"
)

func TestProjectSetupStages(t *testing.T) {
	var common string
	for _, name := range []string{"privatealice", "privatebob"} {
		te := newTestEnv(t, vmtest.New())
		te.cageProfile = filepath.Join(t.TempDir(), "p", "123456abcdef")
		t.Setenv(cage.ConfigEnv, filepath.Join(te.cageProfile, "config.json"))
		if err := os.WriteFile(te.state.Path("setup.sh"), []byte("UNTRUSTED_HOOK"), 0600); err != nil {
			t.Fatal(err)
		}
		args := []string{"setup", "--preinstall=all"}
		if te.setupBase(args) == 0 || te.fake.CallLog() != "" {
			t.Fatal("missing guest profile must stop setup")
		}
		p, err := guestprofile.Create(te.cageProfile, guestprofile.Options{Username: name})
		if err != nil {
			t.Fatal(err)
		}
		var scripts []string
		failAt := 1
		te.fake.ShellFunc = func(_ string, o vm.ShellOpts) int {
			b, _ := io.ReadAll(o.Stdin)
			scripts = append(scripts, string(b))
			if len(scripts) == failAt {
				return 17
			}
			return 0
		}
		for _, failAt = range []int{1, 2, 0} {
			scripts = nil
			result := te.setupBase(args)
			if failAt > 0 {
				if result == 0 || len(scripts) != failAt || strings.Contains(te.fake.CallLog(), "clone") {
					t.Fatalf("stage %d failure published a disk or continued: %s", failAt, te.out())
				}
			} else if result != 0 || len(scripts) != 2 {
				t.Fatal(te.out())
			}
		}
		first, second := scripts[0], scripts[1]
		if common != "" && first != common {
			t.Fatal("package script varies with project")
		}
		common = first
		prefix, _, ok := strings.Cut(first, agentvm.SetupScript)
		if !ok || on(exportsOf(t, []string{prefix + agentvm.SetupScript})) != "python,node,firefox,gh,code-server" {
			t.Fatal("managed package allowlist changed")
		}
		if strings.Contains(first, name) || strings.Contains(first, "useradd --create-home") || strings.Contains(first+second, "UNTRUSTED_HOOK") ||
			!strings.Contains(second, p.BrowserHomePath()) || !strings.Contains(second, p.WorkHomePath()) || strings.Contains(second, agentvm.SetupScript) {
			t.Fatal("crossed setup stage boundary")
		}
		cfg := cage.Config{GuestProfile: p}
		start := cfg.ProjectStartScript()
		_, rest, found := strings.Cut(start, "<<'CAGE_PROJECT_CODE'\n")
		helper, _, closed := strings.Cut(rest, "\nCAGE_PROJECT_CODE\n")
		if !found || !closed || !strings.Contains(helper, p.WorkHomePath()) || !strings.Contains(helper, "cage_install_tool claude") ||
			strings.Contains(cfg.StartScript()+second, "/usr/local/libexec/project-code") {
			t.Fatal("Code installer must be scoped to private service startup")
		}
		if _, err := exec.LookPath("bash"); err == nil {
			for _, script := range []string{first, second, start, helper} {
				cmd := exec.Command("bash", "-n")
				cmd.Stdin = strings.NewReader(script)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("%v %s", err, out)
				}
			}
		}
	}
}
