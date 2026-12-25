package projectenv

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	dc "github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
	sp "github.com/Lee-xeo/Claude-Cage/internal/storagepath"
)

func moving(t *testing.T) (Migration, string, string) {
	t.Helper()
	p, a, b := fixture(t)
	must(t, save(p.Root, "projects.json", map[string]any{
		"paths": []string{a, b}, "extra": true, "groups": []any{map[string]any{"workspace": a, "folders": []string{a}, "name": "Edited title"}}}))
	must(t, save(p.Root, "workbench.json", map[string]any{"workspace": a, "secret": "unchanged"}))
	must(t, os.WriteFile(filepath.Join(a, "file"), []byte("before"), 0600))
	return Migration{Pool: p, CheckStopped: func(context.Context, string) error { return nil }}, a, b
}

func TestProjectMigrationRoundTrip(t *testing.T) {
	m, a, b := moving(t)
	ctx := t.Context()
	plan, err := m.Transfer(ctx, a, "Trial", "")
	must(t, err)
	if plan.Confirmation == "" || plan.Phase != "preview" || plan.Files != 1 {
		t.Fatal(plan)
	}
	if _, err = os.Stat(filepath.Join(m.Root, sp.ProjectCatalog)); !os.IsNotExist(err) {
		t.Fatal("preview published")
	}
	must(t, os.WriteFile(filepath.Join(a, "file"), []byte("new"), 0600))
	_, err = m.Transfer(ctx, a, "Trial", plan.Confirmation)
	denied(t, err)
	plan, err = m.Transfer(ctx, a, "Trial", "")
	must(t, err)
	moved, err := m.Transfer(ctx, a, "Trial", plan.Confirmation)
	must(t, err)
	if moved.Project == "" || moved.Phase != "transferred" {
		t.Fatal(moved)
	}
	g, err := readGrant(m.Root)
	must(t, err)
	if !slices.Equal(g.paths, []string{b}) || g.selected != "" || len(g.groups) > 0 {
		t.Fatal("old grant retained")
	}
	_, err = dc.ValidateWorkspace(a, m.Root)
	denied(t, err)
	_, err = m.Resolve(moved.Project)
	must(t, err)
	must(t, os.WriteFile(filepath.Join(a, "new"), []byte("preserved"), 0600))
	diff, err := m.Undo(ctx, moved.ID, "")
	must(t, err)
	if !slices.Equal(diff.Changes, []string{"+ new"}) {
		t.Fatal(diff)
	}
	must(t, os.WriteFile(filepath.Join(a, "file"), []byte("changed"), 0600))
	_, err = m.Undo(ctx, moved.ID, diff.Confirmation)
	denied(t, err)
	diff, err = m.Undo(ctx, moved.ID, "")
	must(t, err)
	if len(diff.Changes) != 2 {
		t.Fatal(diff)
	}
	_, err = m.Undo(ctx, moved.ID, diff.Confirmation)
	must(t, err)
	_, err = m.Resolve(moved.Project)
	denied(t, err)
	denied(t, m.Update(moved.Project, "Trial", false, 2))
	_, err = dc.ValidateWorkspace(a, m.Root)
	must(t, err)
	g, err = readGrant(m.Root)
	must(t, err)
	if !slices.Equal(g.paths, []string{a, b}) || len(g.groups) != 1 || g.selected != a || string(g.prefs["secret"]) != "\"unchanged\"" || string(g.all["extra"]) != "true" {
		t.Fatal("metadata lost")
	}
	file, err := os.ReadFile(filepath.Join(a, "file"))
	must(t, err)
	if string(file) != "changed" {
		t.Fatal("source overwritten")
	}
	if _, err = os.Stat(filepath.Join(a, "new")); err != nil {
		t.Fatal("source deleted")
	}
}

func TestProjectMigrationFaults(t *testing.T) {
	for _, phase := range []string{"detaching", "detached", "registered", "returning", "sealed"} {
		t.Run(phase, func(t *testing.T) {
			m, a, _ := moving(t)
			ctx := t.Context()
			plan, err := m.Transfer(ctx, a, "Trial", "")
			must(t, err)
			fault := errors.New("simulated disk full")
			m.checkpoint = func(stage string) error {
				if phase == stage {
					return fault
				}
				return nil
			}
			_, err = m.Transfer(ctx, a, "Trial", plan.Confirmation)
			if err == nil {
				v, e := m.Undo(ctx, plan.ID, "")
				must(t, e)
				_, err = m.Undo(ctx, plan.ID, v.Confirmation)
			}
			if !errors.Is(err, fault) {
				t.Fatal(err)
			}
			if l, e := sp.Lease(m.Root, false); e == nil {
				l.Close()
				t.Fatal("unresolved grant opened")
			}
			m.checkpoint = nil
			v, err := m.Undo(ctx, "", "")
			must(t, err)
			if v.ID != plan.ID {
				t.Fatal("receipt lost")
			}
			_, err = m.Undo(ctx, plan.ID, v.Confirmation)
			must(t, err)
			g, err := readGrant(m.Root)
			must(t, err)
			if g.selected != a || len(g.paths) != 2 || len(g.groups) != 1 {
				t.Fatal("grant not restored")
			}
			_, err = dc.ValidateWorkspace(a, m.Root)
			must(t, err)
		})
	}
}
func TestProjectMigrationBlockers(t *testing.T) {
	m, a, b := moving(t)
	ctx := t.Context()
	check := func() { t.Helper(); _, err := m.Transfer(ctx, a, "Trial", ""); denied(t, err) }
	lock, err := dc.OpenControllerLock(m.Root, os.O_RDWR|os.O_CREATE)
	must(t, err)
	must(t, dc.LockController(lock))
	check()
	lock.Close()
	lease, err := sp.Lease(m.Root, false)
	must(t, err)
	check()
	lease.Close()
	m.CheckStopped = func(context.Context, string) error { return errOffline }
	check()
	m.CheckStopped = func(context.Context, string) error { return nil }
	must(t, save(m.Root, "projects.json", map[string]any{"paths": []string{a, b}, "groups": []any{map[string]any{"workspace": a, "folders": []string{a, b}}}}))
	check()
	must(t, os.WriteFile(filepath.Join(m.Root, "projects.json"), []byte("{broken"), 0600))
	check()
	must(t, save(m.Root, sp.MigrationPending, map[string]any{"Version": 42}))
	_, err = m.Undo(ctx, "", "")
	denied(t, err)
}

func TestProjectMigrationCloneAndChangedOwner(t *testing.T) {
	m, a, b := moving(t)
	ctx := t.Context()
	clone, err := sp.NewClone("Fixture")
	must(t, err)
	source := filepath.Join(m.Root, "clones", clone.ID)
	must(t, os.MkdirAll(source, 0700))
	must(t, save(source, sp.CloneRecord, clone))
	must(t, save(source, "projects.json", map[string]any{"paths": []string{a}}))
	_, err = m.Transfer(ctx, a, "Trial", "")
	denied(t, err)
	must(t, save(m.Root, "projects.json", map[string]any{"paths": []string{b}}))
	must(t, save(m.Root, "workbench.json", map[string]any{"workspace": b}))
	v, err := m.Transfer(ctx, a, "Trial", "")
	must(t, err)
	if v.Source != source {
		t.Fatal("missed clone grant")
	}
	r, err := m.Transfer(ctx, a, "Trial", v.Confirmation)
	must(t, err)
	lock, err := dc.OpenControllerLock(m.profile(r.Project), os.O_RDWR|os.O_CREATE)
	must(t, err)
	must(t, dc.LockController(lock))
	_, err = m.Undo(ctx, v.ID, "")
	denied(t, err)
	lock.Close()
	must(t, os.Rename(a, a+"-saved"))
	must(t, os.Mkdir(a, 0700))
	_, err = m.Undo(ctx, v.ID, "")
	denied(t, err)
	must(t, os.Remove(a))
	must(t, os.Rename(a+"-saved", a))
	v, err = m.Undo(ctx, v.ID, "")
	must(t, err)
	_, err = m.Undo(ctx, v.ID, v.Confirmation)
	must(t, err)
	g, err := readGrant(source)
	must(t, err)
	if !slices.Equal(g.paths, []string{a}) {
		t.Fatal("clone grant was not restored")
	}
}

func TestProjectMigrationRetryWithoutLosingReceipt(t *testing.T) {
	m, a, _ := moving(t)
	ctx := t.Context()
	v, err := m.Transfer(ctx, a, "Trial", "")
	must(t, err)
	m.checkpoint = func(phase string) error { return errOffline }
	_, err = m.Transfer(ctx, a, "Trial", v.Confirmation)
	denied(t, err)
	m.checkpoint = nil
	r, err := m.Undo(ctx, "", "")
	must(t, err)
	_, err = m.Undo(ctx, r.ID, r.Confirmation)
	must(t, err)
	next, err := m.Transfer(ctx, a, "Trial", "")
	must(t, err)
	if next.ID == v.ID {
		t.Fatal("receipt reuse")
	}
	_, err = m.Transfer(ctx, a, "Trial", v.Confirmation)
	denied(t, err)
	_, err = m.Transfer(ctx, a, "Trial", next.Confirmation)
	must(t, err)
}
