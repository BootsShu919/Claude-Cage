package main

import (
	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/paths"
	sp "github.com/Lee-xeo/Claude-Cage/internal/storagepath"
	"os"
	"path/filepath"
)

// Only the standalone trial is linked with trialBuild=yes. Running its
// nested CLI directly must never fall back to an installed Cage profile.
var trialBuild string

func trialProfile() bool {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return false
	}
	name := ".cg6-try"
	if os.Getenv("CAGE_P6_TRIAL") == "smoke" {
		name = ".cg6-smoke"
	}
	root := filepath.Join(home, name)
	config := os.Getenv(cage.ConfigEnv)
	if config == "" {
		config = filepath.Join(root, "config.json")
		if os.Setenv(cage.ConfigEnv, config) != nil {
			return false
		}
	}
	profile := filepath.Dir(config)
	if !filepath.IsAbs(config) || filepath.Base(config) != "config.json" || !sp.Contains(root, profile) {
		return false
	}
	real, err := sp.Physical(profile)
	if err != nil || !paths.Equal(profile, real) {
		return false
	}
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "update", "app-update":
			return false
		}
	}
	return true
}
