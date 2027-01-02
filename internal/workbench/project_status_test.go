package workbench

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	dc "github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
	sp "github.com/Lee-xeo/Claude-Cage/internal/storagepath"
)

func TestProjectStatusFilteringAndFreshness(t *testing.T) {
	s, _ := gatewayFixture(t)
	d := s.remote.Desktop
	pool := &gatewayPool{Catalog: sp.Catalog{Revision: 7, Projects: []sp.Project{
		{ID: "one"}, {ID: "sealed", Archived: true, Returned: true}, {ID: "archived", Archived: true}, {ID: "two"},
	}}}
	d.Projects = pool
	var probes atomic.Int32
	pool.probe = func(ctx context.Context, id string) (dc.DesktopLocalStatus, error) {
		probes.Add(1)
		switch id {
		case "one":
			return dc.DesktopLocalStatus{Known: true, Running: true, ServiceRunning: true, Locked: true, ControllerID: "owner-1", Message: "private file"}, nil
		case "two":
			return dc.DesktopLocalStatus{Known: true, ControllerID: "wrong"}, errors.New("private diagnostic")
		default:
			t.Errorf("probed %q", id)
			return dc.DesktopLocalStatus{}, nil
		}
	}
	list, err := d.ProjectStatus(t.Context())
	if err != nil || len(list.Projects) != 3 || probes.Load() != 2 {
		t.Fatal(list, err)
	}
	a, b, c := list.Projects[0], list.Projects[1], list.Projects[2]
	if a.ID != "one" || !a.Locked || !a.Known || !a.Running || a.ControllerID != "owner-1" || a.Message != "" ||
		b.ID != "archived" || !b.Archived || b.Known || c.ID != "two" || c.Known || c.Message != "" || c.ControllerID != "" {
		t.Fatal(list)
	}
	pool.probe = func(context.Context, string) (dc.DesktopLocalStatus, error) {
		return dc.DesktopLocalStatus{Known: true}, nil
	}
	list, err = d.ProjectStatus(t.Context())
	if err != nil || list.Projects[0].Running || list.Projects[0].ControllerID != "" || !list.Projects[2].Known {
		t.Fatal("stale result", list, err)
	}
}

func TestProjectStatusDiscardsInFlightChanges(t *testing.T) {
	for _, change := range []string{"revision", "restore", "switch", "cancel"} {
		t.Run(change, func(t *testing.T) {
			s, _ := gatewayFixture(t)
			d := s.remote.Desktop
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			pool := &gatewayPool{Catalog: sp.Catalog{Revision: 1, Projects: []sp.Project{{ID: "one"}}}}
			d.Projects = pool
			pool.probe = func(context.Context, string) (dc.DesktopLocalStatus, error) {
				switch change {
				case "revision":
					pool.Revision++
				case "restore":
					pool.Projects = []sp.Project{{ID: "two"}}
				case "switch":
					d.Mu.Lock()
					d.Generation = "next"
					d.Mu.Unlock()
				case "cancel":
					cancel()
				}
				return dc.DesktopLocalStatus{Known: true, Running: true}, nil
			}
			if list, err := d.ProjectStatus(ctx); err == nil || len(list.Projects) != 0 {
				t.Fatal("published obsolete rows", list, err)
			}
		})
	}
}

func TestProjectStatusRealDirectories(t *testing.T) {
	a, b := identityPair(t)
	s, _ := gatewayFixture(t)
	d := s.remote.Desktop
	pool := newProjectDirectory(sp.PoolRoot(a.profile), "")
	d.Projects = pool
	read := func() []dc.ProjectStatus {
		t.Helper()
		list, err := d.ProjectStatus(t.Context())
		if err != nil || len(list.Projects) != 2 || list.Projects[0].ID != filepath.Base(a.profile) || list.Projects[1].ID != filepath.Base(b.profile) {
			t.Fatal(list, err)
		}
		return list.Projects
	}
	if rows := read(); !rows[0].Known || !rows[1].Known {
		t.Fatal(rows)
	}
	transfer := sp.Transfers(a.profile)
	if err := os.Rename(transfer, transfer+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(transfer, 0700); err != nil {
		t.Fatal(err)
	}
	rows := read()
	if rows[0].Known || !strings.Contains(rows[0].Message, "下载目录") || strings.Contains(rows[0].Message, transfer) || !rows[1].Known {
		t.Fatal(rows)
	}
	if _, err := pool.Controller(rows[0].ID); err == nil {
		t.Fatal("previous status authorized a changed directory")
	}
	if err := os.Remove(transfer); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(transfer+"-old", transfer); err != nil {
		t.Fatal(err)
	}
	if rows = read(); !rows[0].Known || !rows[1].Known {
		t.Fatal(rows)
	}
}
