package workbench

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/projectexit"
)

func TestProjectExitViewAndDownloadGuard(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "p", "abcdef123456")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	cfg := cage.DefaultConfig()
	s := &Server{profile: root}
	if s.projectExitView(cfg) != nil {
		t.Fatal("ordinary mode changed")
	}
	s.profile = dir
	s.configPath = filepath.Join(dir, "config.json")
	if tr, err := cage.ImageTransport(t.Context(), dir, cfg); tr != nil || !errors.Is(err, projectexit.ErrStatic) {
		t.Fatal("unapproved project received a download route")
	}
	cfg.ExitPolicy = cage.ExitPolicy{Mode: "static", Scope: "country", IP: "8.8.8.8"}
	cfg.ProxyRevision = "fixture"
	if err := host.WritePrivateJSON(s.configPath, cfg); err != nil {
		t.Fatal(err)
	}
	if tr, err := cage.ImageTransport(t.Context(), dir, cfg); tr != nil || err == nil {
		t.Fatal("missing project proxy allowed host downloads")
	}
	if c, err := s.subscriptionClient(true); c != nil || err == nil {
		t.Fatal("host refresh accepted")
	}
	s.safety.Gate = &cage.GateStatus{Configuration: cfg.Fingerprint(), Mode: cage.GateClosed, ExitVerifiedAt: time.Now().Add(-time.Minute)}
	s.safety.recordExit("1.1.1.1", cfg.Fingerprint())
	v := s.projectExitView(cfg)
	if !v.Conflict || v.Reserved || v.Measured != "1.1.1.1" || v.Approved != "8.8.8.8" || v.Issue == "" {
		t.Fatal("drift or corrupt pool hidden")
	}
	cfg.ProxyRevision = "different"
	if v = s.projectExitView(cfg); v.Measured != "" || !v.CheckedAt.IsZero() {
		t.Fatal("old probe shown for new route")
	}
}
