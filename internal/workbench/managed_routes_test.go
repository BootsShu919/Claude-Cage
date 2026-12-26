package workbench

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/projectenv"
	"github.com/Lee-xeo/Claude-Cage/internal/storagepath"
)

func TestManagedProjectCopyRoute(t *testing.T) {
	const path = "/api/desktop-instances/0123456789abcdef01234567/"
	if !managedAPI("POST", path+"copy-text") || managedAPI("GET", path+"copy-text") ||
		managedAPI("POST", path+"clipboard") || managedAPI("POST", path+"files") ||
		managedAPI("POST", "/api/desktop-instances/default/copy-text") {
		t.Fatal("unexpected managed browser clipboard access")
	}
}

func TestManagedProjectRejectsSecondGrantBeforeSSH(t *testing.T) {
	parent := "/tmp"
	if runtime.GOOS == "windows" {
		parent, _ = os.UserHomeDir()
	}
	home, err := os.MkdirTemp(parent, "pg-")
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
	root, work, other := filepath.Join(home, "r"), filepath.Join(home, "w"), filepath.Join(home, "other")
	for _, dir := range []string{root, work, other} {
		if err := host.EnsurePrivateDir(dir); err != nil {
			t.Fatal(err)
		}
	}
	pool := projectenv.Pool{Root: root}
	item, err := pool.Create(t.Context(), projectenv.CreateRequest{Name: "A", RequestID: randomToken()[:32], Workspace: work})
	if err != nil {
		t.Fatal(err)
	}
	profile, err := pool.Resolve(item.ID)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{profile: profile, preferences: newPreferences()}
	if err = s.prepareEnvironment(); err != nil {
		t.Fatal(err)
	}
	if s.workspace() != work {
		t.Fatal("wrong default workspace")
	}
	s.clientWorkspace = other
	paths, groups, err := s.projectList()
	if err != nil || len(paths) != 1 || paths[0] != work || len(groups) != 1 || len(groups[0].Folders) != 1 {
		t.Fatal("additional path leaked", err)
	}
	if _, err = s.connectProject(other, true); err == nil {
		t.Fatal("extra grant")
	}
	if _, err = s.cliExtraDir(other, work, &hostCLIUse{}); err == nil {
		t.Fatal("extra CLI folder")
	}
	if err = s.shareCLIProject(t.Context(), other); err == nil {
		t.Fatal("CLI share")
	}
	if err = s.rememberSharedProject(storagepath.Transfers(profile)); err == nil {
		t.Fatal("transfer granted as project")
	}
	if err = s.validateStoragePlacement(filepath.Join(work, "state")); err == nil {
		t.Fatal("sensitive storage location")
	}
	if err = writePrivate(filepath.Join(profile, "projects.json"), sharedProjects{Paths: []string{work, other}}); err != nil {
		t.Fatal(err)
	}
	s.restoreProjectShares()
	if len(s.projectErrors) != 1 || len(s.projectShares) != 0 {
		t.Fatal("stale grants restored")
	}
	if err = s.prepareEnvironment(); err == nil {
		t.Fatal("unexpected repair of changed grants")
	}
}
