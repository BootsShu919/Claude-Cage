package projectenv

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
	sp "github.com/Lee-xeo/Claude-Cage/internal/storagepath"
)

func fixture(t *testing.T) (Pool, string, string) {
	t.Helper()
	parent := "/tmp"
	if runtime.GOOS == "windows" {
		parent, _ = os.UserHomeDir()
	}
	home, err := os.MkdirTemp(parent, "pj-")
	must(t, err)
	t.Cleanup(func() { must(t, os.RemoveAll(home)) })
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	pool := Pool{filepath.Join(home, "r")}
	t.Setenv(host.ConfigEnv, filepath.Join(pool.Root, "config.json"))
	a, b := filepath.Join(home, "a"), filepath.Join(home, "b")
	for _, dir := range []string{pool.Root, a, b} {
		must(t, host.EnsurePrivateDir(dir))
	}
	return pool, a, b
}
func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func denied(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("unexpected authorization")
	}
}
func request(dir string, n int) CreateRequest {
	return CreateRequest{Name: fmt.Sprintf("Project %d", n), Workspace: dir, Revision: uint64(n - 1), RequestID: fmt.Sprintf("%032x", n)}
}
func create(t *testing.T, p Pool, req CreateRequest) sp.Project {
	t.Helper()
	item, err := p.Create(t.Context(), req)
	must(t, err)
	return item
}

func TestCreateClaimsAndLifecycle(t *testing.T) {
	p, a, b := fixture(t)
	list, err := p.List()
	must(t, err)
	if list.Revision != 0 {
		t.Fatal(list)
	}
	first := create(t, p, request(a, 1))
	if first != create(t, p, request(a, 1)) {
		t.Fatal("request was not idempotent")
	}
	_, err = p.Create(t.Context(), request(b, 1))
	denied(t, err)
	child := filepath.Join(a, "child")
	must(t, os.Mkdir(child, 0700))
	for _, bad := range []string{a, child, filepath.Dir(a), p.Root, sp.Transfers(p.Root), sp.Transfers(p.profile(first.ID))} {
		_, err = p.Create(t.Context(), request(bad, 2))
		denied(t, err)
	}
	second := create(t, p, request(b, 2))
	one, err := p.Resolve(first.ID)
	must(t, err)
	two, err := p.Resolve(second.ID)
	must(t, err)
	if sp.Overlap(one, two) || sp.Overlap(sp.Transfers(one), sp.Transfers(two)) {
		t.Fatal("shared profile or transfer")
	}
	for _, test := range []struct {
		profile, path string
		allow         bool
	}{
		{one, a, true}, {two, b, true}, {one, b, false}, {one, child, false}, {one, sp.Transfers(one), false},
		{p.Root, b, false}, {p.Root, child, false}, {two, sp.Transfers(one), false}, {two, one, false},
	} {
		_, err := desktopclient.ValidateWorkspace(test.path, test.profile)
		if (err == nil) != test.allow {
			t.Fatalf("%+v: %v", test, err)
		}
	}
	_, err = desktopclient.ValidateTransfer(sp.Transfers(one), one)
	must(t, err)
	_, err = desktopclient.ValidateTransfer(a, one)
	denied(t, err)
	denied(t, cage.ValidateStorageTarget(p.Root, b))
	denied(t, cage.ValidateStorageTarget(one, a))
	denied(t, cage.ValidateStorageTarget(one, b))
	denied(t, p.Update(first.ID, "New", false, 1))
	must(t, p.Update(first.ID, "New", false, 2))
	renamed, err := p.Resolve(first.ID)
	must(t, err)
	if renamed != one {
		t.Fatal("renamed profile moved")
	}
	must(t, p.Update(first.ID, "New", true, 3))
	_, err = p.Resolve(first.ID)
	denied(t, err)
	_, err = desktopclient.ValidateWorkspace(a, p.Root)
	denied(t, err)
	must(t, p.Update(first.ID, "New", false, 4))
	_, err = p.Resolve(first.ID)
	must(t, err)
	_, err = (Pool{one}).List()
	denied(t, err)
	_, err = p.Resolve("../r")
	denied(t, err)
}

func TestLegacyCloneGrantsBackupsAndPending(t *testing.T) {
	p, a, b := fixture(t)
	item, err := sp.NewClone("legacy")
	must(t, err)
	clone := filepath.Join(p.Root, "clones", item.ID)
	must(t, save(clone, sp.CloneRecord, item))
	for _, profile := range []string{p.Root, clone} {
		for key, data := range map[string]any{
			"projects.json":    map[string]any{"groups": []any{map[string]any{"folders": []string{a}}}},
			"workbench.json":   map[string]any{"workspace": a},
			"environment.json": cage.EnvironmentRecord{Directory: a},
			sp.LocationFile:    sp.Record{Directory: b, ID: strings.Repeat("a", 32), Backups: []string{a}},
			sp.PendingFile:     sp.Move{Next: sp.Record{Directory: a}},
		} {
			must(t, save(profile, key, data))
			_, err = p.Create(t.Context(), request(a, 1))
			denied(t, err)
			must(t, os.Remove(filepath.Join(profile, key)))
		}
	}
	archive := filepath.Join(clone, "storage-recovery-archive-0123456789abcdef")
	must(t, save(archive, sp.LocationFile, sp.Record{Directory: b, ID: strings.Repeat("a", 32)}))
	_, err = p.Create(t.Context(), request(b, 1))
	denied(t, err)
	must(t, os.Remove(filepath.Join(archive, sp.LocationFile)))
	project := create(t, p, request(a, 1))
	_, err = desktopclient.ValidateWorkspace(a, clone)
	denied(t, err)
	for _, dir := range []string{p.Root, clone, filepath.Join(p.Root, "desktop-entry")} {
		ft := desktopclient.NativeFiles{ConfigPath: filepath.Join(dir, "config.json")}
		denied(t, ft.CheckProjectFiles(filepath.Join(a, "download")))
		denied(t, ft.CheckProjectFiles(filepath.Dir(a)))
		must(t, ft.CheckProjectFiles(filepath.Join(b, "ordinary")))
	}
	_, err = desktopclient.ValidateWorkspace(b, clone)
	must(t, err)
	must(t, save(p.profile(project.ID), sp.LocationFile, sp.Record{Directory: filepath.Join(b, "state"), ID: strings.Repeat("b", 32), Backups: []string{b}}))
	_, err = desktopclient.ValidateWorkspace(b, clone)
	denied(t, err)
	_, err = desktopclient.ValidateWorkspace(b, p.Root)
	denied(t, err)
}

func TestRefuseChangedIdentityOrProjection(t *testing.T) {
	for _, key := range []string{"projects.json", "workbench.json", "environment.json", sp.ProjectPolicy, sp.ProjectMarker, sp.ProjectCatalog, "replace", "transfer"} {
		t.Run(key, func(t *testing.T) {
			p, a, b := fixture(t)
			id := create(t, p, request(a, 1)).ID
			profile := p.profile(id)
			switch key {
			case "replace", "transfer":
				dir := a
				if key == "transfer" {
					dir = sp.Transfers(profile)
				}
				must(t, os.Rename(dir, dir+".old"))
				must(t, os.Mkdir(dir, 0700))
			case sp.ProjectCatalog:
				must(t, os.Remove(filepath.Join(p.Root, key)))
			case sp.ProjectMarker:
				must(t, os.Remove(filepath.Join(profile, key)))
			default:
				must(t, save(profile, key, map[string]any{"version": 99, "workspace": b, "directory": b, "paths": []string{a, b}}))
			}
			_, probe, err := p.StatusSnapshot(t.Context(), func(context.Context, string, string) (desktopclient.DesktopLocalStatus, error) {
				t.Fatal("contacted controller despite changed grant")
				return desktopclient.DesktopLocalStatus{}, nil
			})
			if err == nil {
				_, err = probe(t.Context(), id)
			}
			denied(t, err)
			_, err = p.Resolve(id)
			denied(t, err)
			_, err = desktopclient.ValidateWorkspace(a, profile)
			denied(t, err)
			_, err = desktopclient.ValidateWorkspace(b, profile)
			denied(t, err)
		})
	}
}

func TestStatusSnapshotRetainsArchivedClaims(t *testing.T) {
	p, a, b := fixture(t)
	one := create(t, p, request(a, 1))
	two := create(t, p, request(b, 2))
	must(t, p.Update(two.ID, two.Name, true, 2))
	var called bool
	status := func(ctx context.Context, id, profile string) (desktopclient.DesktopLocalStatus, error) {
		if id != one.ID || profile != p.profile(one.ID) {
			t.Fatal("wrong controller", id)
		}
		called = true
		return desktopclient.DesktopLocalStatus{Known: true}, nil
	}
	_, probe, err := p.StatusSnapshot(t.Context(), status)
	must(t, err)
	for _, id := range []string{two.ID, "../", "ffffffffffff"} {
		_, err = probe(t.Context(), id)
		denied(t, err)
	}
	_, err = probe(t.Context(), one.ID)
	must(t, err)
	if !called {
		t.Fatal("active project was skipped")
	}
	called = false
	// Changing only a backup record does not advance the catalog revision.
	archive := filepath.Join(p.profile(two.ID), "storage-recovery-archive-0123456789abcdef")
	must(t, save(archive, sp.LocationFile, sp.Record{Directory: filepath.Join(a, "private"), ID: strings.Repeat("a", 32)}))
	_, probe, err = p.StatusSnapshot(t.Context(), status)
	must(t, err)
	_, err = probe(t.Context(), one.ID)
	denied(t, err)
	if called {
		t.Fatal("ignored archived storage overlap")
	}
	_, err = p.Resolve(one.ID)
	denied(t, err)
}

func TestRecoverPublication(t *testing.T) {
	for _, step := range []string{"staged", "published", "indexed", "future"} {
		t.Run(step, func(t *testing.T) {
			p, a, b := fixture(t)
			create(t, p, request(a, 1))
			prev, err := p.List()
			must(t, err)
			id := create(t, p, request(b, 2)).ID
			next, err := p.List()
			must(t, err)
			if step == "future" {
				next.Version++
			}
			must(t, save(p.Root, sp.ProjectPending, next))
			if step != "indexed" {
				must(t, save(p.Root, sp.ProjectCatalog, prev))
			}
			if step == "staged" {
				must(t, os.Rename(p.profile(id), filepath.Join(p.Root, ".project-"+id)))
			}
			_, err = p.Resolve(id)
			denied(t, err)
			if step == "future" {
				denied(t, p.Recover())
				return
			}
			must(t, p.Recover())
			must(t, p.Recover())
			_, err = p.Resolve(id)
			must(t, err)
		})
	}
}

func TestPersistentExitReservation(t *testing.T) {
	p, a, b := fixture(t)
	one := create(t, p, request(a, 1))
	two := create(t, p, request(b, 2))
	ip := netip.MustParseAddr("192.0.2.1")
	must(t, p.ReserveExit(one.ID, ip, 2))
	must(t, p.ReserveExit(one.ID, ip, 2))
	denied(t, p.ReserveExit(two.ID, ip, 2))
	denied(t, p.ReserveExit(one.ID, ip.Next(), 2))
	must(t, p.ReserveExit(two.ID, ip.Next(), 2))
	must(t, save(p.Root, claimFile, claims{Version: 99}))
	denied(t, p.ReserveExit(one.ID, ip, 2))
}

func TestHardLink(t *testing.T) {
	p, a, b := fixture(t)
	src := filepath.Join(b, "marker")
	must(t, os.WriteFile(src, []byte("test"), 0600))
	must(t, os.Link(src, filepath.Join(a, "marker")))
	_, err := p.Create(t.Context(), request(a, 1))
	denied(t, err)
}

func TestLinksAndWorktrees(t *testing.T) {
	p, a, b := fixture(t)
	alias := filepath.Join(a, "escape")
	if runtime.GOOS == "windows" {
		must(t, exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", alias, b).Run())
	} else {
		must(t, os.Symlink(b, alias))
	}
	_, err := p.Create(t.Context(), request(alias, 1))
	denied(t, err)
	_, err = p.Create(t.Context(), request(a, 1))
	denied(t, err)
	must(t, os.Remove(alias))
	must(t, os.WriteFile(filepath.Join(a, ".git"), []byte("gitdir: "+b), 0600))
	_, err = p.Create(t.Context(), request(a, 1))
	denied(t, err)
}

func TestCancelAndSocketBudget(t *testing.T) {
	p, a, _ := fixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := p.Create(ctx, request(a, 1))
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	p.Root = filepath.Join(filepath.Dir(p.Root), strings.Repeat("x", 84))
	must(t, host.EnsurePrivateDir(p.Root))
	_, err = p.Create(t.Context(), request(a, 1))
	if !errors.Is(err, cage.ErrLimaSocketPathTooLong) {
		t.Fatal(err)
	}
}

func TestCrossProcessLease(t *testing.T) {
	if root := os.Getenv("CAGE_PROJECT_TEST_CHILD"); root != "" {
		if f, err := sp.Lease(root, true); err == nil {
			f.Close()
			t.Fatal("acquired occupied pool")
		}
		return
	}
	p, a, _ := fixture(t)
	f, err := sp.Lease(p.Root, false)
	must(t, err)
	defer f.Close()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestCrossProcessLease$")
	cmd.Env = append(os.Environ(), "CAGE_PROJECT_TEST_CHILD="+p.Root)
	if b, e := cmd.CombinedOutput(); e != nil {
		t.Fatalf("%s %v", b, e)
	}
	_, err = p.Create(t.Context(), request(a, 1))
	denied(t, err)
	must(t, f.Close())
	create(t, p, request(a, 1))
}

func TestConcurrentRegistration(t *testing.T) {
	if root := os.Getenv("CAGE_P1_RACE_ROOT"); root != "" {
		p := Pool{Root: root}
		req := request(filepath.Join(filepath.Dir(root), "a"), 1)
		req.Name = os.Getenv("CAGE_P1_RACE_SIDE")
		req.RequestID = strings.Repeat(req.Name, 32)
		if _, err := p.Create(t.Context(), req); err == nil {
			must(t, os.WriteFile(filepath.Join(root, req.Name+".won"), nil, 0600))
		}
		return
	}
	p, _, _ := fixture(t)
	results := make(chan error, 2)
	for _, side := range []string{"a", "b"} {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestConcurrentRegistration$")
		cmd.Env = append(os.Environ(), "CAGE_P1_RACE_ROOT="+p.Root, "CAGE_P1_RACE_SIDE="+side)
		must(t, cmd.Start())
		go func() { results <- cmd.Wait() }()
	}
	must(t, <-results)
	must(t, <-results)
	c, err := p.List()
	must(t, err)
	winners, err := filepath.Glob(filepath.Join(p.Root, "*.won"))
	must(t, err)
	if len(winners) != 1 || len(c.Projects) != 1 || c.Revision != 1 {
		t.Fatalf("winners %d, revision %d", len(winners), c.Revision)
	}
}

func TestColdStoragePlacement(t *testing.T) {
	p, a, b := fixture(t)
	item := create(t, p, request(a, 1))
	dir, err := p.Resolve(item.ID)
	must(t, err)
	previous, err := cage.GetStorageLocation(dir)
	must(t, err)
	denied(t, cage.ValidateStorageTarget(dir, a))
	// Existing ordinary grants also exclude a managed disk migration.
	must(t, save(p.Root, "projects.json", map[string]any{"paths": []string{b}}))
	denied(t, cage.ValidateStorageTarget(dir, b))
	dest := filepath.Join(filepath.Dir(p.Root), "disk")
	_, err = cage.MoveStorage(t.Context(), dir, dest, previous, nil)
	must(t, err)
	_, err = p.Resolve(item.ID)
	must(t, err)
	_, err = desktopclient.ValidateWorkspace(dest, p.Root)
	denied(t, err)
	_, err = p.Create(t.Context(), request(dest, 2))
	denied(t, err)
}
