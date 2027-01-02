package workbench

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/host"
)

// Exercise the real Windows project catalog and gateway without a runnable controller.
// Keep this disk-heavy measurement out of the normal unit test suite.
func TestP80OfflineCatalog(t *testing.T) {
	if os.Getenv("CAGE_P80_CATALOG") != "1" {
		t.Skip("opt-in catalog measurement")
	}
	home, err := os.MkdirTemp("", "p8-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(home); err != nil {
			t.Error(err)
		}
	})
	root := filepath.Join(home, "r")
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	t.Setenv(host.ConfigEnv, filepath.Join(root, "config.json"))
	if err := host.EnsurePrivateDir(root); err != nil {
		t.Fatal(err)
	}
	pool := newProjectDirectory(root, "")
	s, _ := gatewayFixture(t)
	gateway := s.remote.Desktop
	gateway.Projects = pool
	var elapsed time.Duration
	for n := 1; n <= 50; n++ {
		name := fmt.Sprintf("Bench%02d", n)
		dir := filepath.Join(home, name)
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		_, err := pool.CreateProject(t.Context(), name, dir, fmt.Sprintf("%032x", n), uint64(n-1))
		if err != nil {
			t.Fatalf("project %d: %v", n, err)
		}
		elapsed += time.Since(start)
		switch n {
		case 3, 10, 30, 50:
			start = time.Now()
			list, err := pool.List()
			if err != nil || len(list.Projects) != n {
				t.Fatalf("catalog %d: %v", n, err)
			}
			catalog := time.Since(start)
			for pass := 1; pass <= 2; pass++ {
				start = time.Now()
				status, err := gateway.ProjectStatus(t.Context())
				if err != nil || len(status.Projects) != n || status.Revision != uint64(n) {
					t.Fatalf("status %d: %v", n, err)
				}
				b := status.Budget
				if b == nil || b.RemainingMiB == nil || b.GuestMemory == nil || b.OverheadMiB != 512 ||
					*b.GuestMemory != max(0, *b.RemainingMiB-b.OverheadMiB)/1024 {
					t.Fatal("missing or inconsistent Windows memory sample")
				}
				for i, row := range status.Projects {
					if row.ID != list.Projects[i].ID || !row.Known || row.ServiceRunning || row.Running || row.ControllerID != "" {
						t.Fatalf("unexpected offline status at row %d", i)
					}
				}
				t.Logf("projects=%d create_total=%v catalog=%v pass=%d status=%v", n, elapsed, catalog, pass, time.Since(start))
			}
		}
	}
}
