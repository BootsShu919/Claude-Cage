package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/projectenv"
)

func TestManagedInvocationRequiresController(t *testing.T) {
	parent := "/tmp"
	if runtime.GOOS == "windows" {
		parent, _ = os.UserHomeDir()
	}
	home, err := os.MkdirTemp(parent, "pc-")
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
	root, work := filepath.Join(home, "r"), filepath.Join(home, "w")
	for _, path := range []string{root, work} {
		if err := host.EnsurePrivateDir(path); err != nil {
			t.Fatal(err)
		}
	}
	pool := projectenv.Pool{Root: root}
	item, err := pool.Create(t.Context(), projectenv.CreateRequest{Name: "A", RequestID: strings.Repeat("a", 32), Workspace: work})
	if err != nil {
		t.Fatal(err)
	}
	profile, err := pool.Resolve(item.ID)
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(profile, "config.json")
	if err = checkManagedInvocation(config, []string{"serve"}); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"desktop", "serve-desktop", "share-project", "project-folder", "project-migrate", "claude", "vm-start", "start", "run", "setup", "agent", "hostagent", "upload-files", "browser-file", "info"} {
		if err = checkManagedInvocation(config, []string{cmd}); err == nil {
			t.Fatal("accepted direct command", cmd)
		}
		if err = checkManagedInvocation(filepath.Join(root, "config.json"), []string{cmd}); err != nil {
			t.Fatal(err)
		}
	}
}
