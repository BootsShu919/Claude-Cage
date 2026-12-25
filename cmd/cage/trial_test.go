package main

import (
	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"os"
	"path/filepath"
	"testing"
)

func TestTrialNeverUsesDefaultProfile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("CAGE_P6_TRIAL", "trial")
	t.Setenv(cage.ConfigEnv, "")
	saved := os.Args
	t.Cleanup(func() { os.Args = saved })
	os.Args = []string{"cage", "desktop"}
	if !trialProfile() || hostConfigPath() != filepath.Join(home, ".cg6-try", "config.json") {
		t.Fatal("trial did not choose private profile")
	}
	for _, name := range []string{".claude-cage", ".cg6-smoke", ".cg6-try2"} {
		t.Setenv(cage.ConfigEnv, filepath.Join(home, name, "config.json"))
		if trialProfile() {
			t.Fatal("trial accepted other profile")
		}
	}
	t.Setenv(cage.ConfigEnv, filepath.Join(home, ".cg6-try", "p", "123456abcdef", "config.json"))
	if !trialProfile() {
		t.Fatal("rejected trial project")
	}
	os.Args[1] = "app-update"
	if trialProfile() {
		t.Fatal("trial allowed updating the installed app")
	}
}
