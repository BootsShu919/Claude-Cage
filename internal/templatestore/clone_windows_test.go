package templatestore

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/projectenv"
	sp "github.com/Lee-xeo/Claude-Cage/internal/storagepath"
	"github.com/Lee-xeo/Claude-Cage/internal/vmname"
)

type testProject struct{ profile, dir, disk string }

func pair(t *testing.T) (string, [2]testProject) {
	// Keep the project and its Lima sockets under the Windows path limit.
	parent, err := os.UserHomeDir()
	must(t, err)
	home := filepath.Join(parent, rand.Text()[:6])
	must(t, os.Mkdir(home, 0700))
	t.Cleanup(func() { must(t, host.RemoveAllWritable(home)) })
	t.Setenv("USERPROFILE", home)
	root := filepath.Join(home, "r")
	t.Setenv(host.ConfigEnv, filepath.Join(root, "config.json"))
	must(t, host.EnsurePrivateDir(root))
	var projects [2]testProject
	for i := range projects {
		name := fmt.Sprintf("project%d", i)
		work := filepath.Join(home, name)
		must(t, host.EnsurePrivateDir(work))
		item, err := (projectenv.Pool{Root: root}).Create(t.Context(), projectenv.CreateRequest{
			Name: name, Workspace: work, RequestID: fmt.Sprintf("%032x", i+1), Revision: uint64(i),
		})
		must(t, err)
		profile := filepath.Join(root, "p", item.ID)
		dir := filepath.Join(sp.Anchor(profile), "lima", vmname.Building)
		must(t, host.EnsurePrivateDir(dir))
		projects[i] = testProject{profile, dir, filepath.Join(dir, "disk")}
	}
	return root, projects
}

func TestAutoPublish(t *testing.T) {
	root, p := pair(t)
	_, r := fixture(t)
	try := func(ctx context.Context, i int, b Builder) error {
		ok, err := PrepareWithBuilder(ctx, p[i].profile, p[i].dir, r, false, b)
		if err == nil && !ok {
			t.Fatal("unexpected package fallback")
		}
		return err
	}
	failure := errors.New("audit rejected")
	if err := try(t.Context(), 0, fake{audit: func(string) error { return failure }}); !errors.Is(err, failure) {
		t.Fatal(err)
	}
	if _, err := os.Lstat(p[0].disk); !os.IsNotExist(err) {
		t.Fatal("private disk on failed audit")
	}
	built := 0
	b := fake{audit: func(string) error { built++; return nil }}
	must(t, try(t.Context(), 0, b))
	must(t, try(t.Context(), 1, b))
	if built != 1 {
		t.Fatal(built)
	}
	must(t, Use(t.Context(), root, r, func(Verified) error { return nil }))
}

func TestAutoPublishWaitCancellation(t *testing.T) {
	root, p := pair(t)
	_, r := fixture(t)
	dir, _, err := location(root, true)
	must(t, err)
	lock, _, err := pin(filepath.Join(dir, "publish.lock"), true)
	must(t, err)
	defer lock.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	ok, err := PrepareWithBuilder(ctx, p[0].profile, p[0].dir, r, false, fake{})
	if ok || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("wait not cancelled", err)
	}
	if _, err := os.Lstat(p[0].disk); !os.IsNotExist(err) {
		t.Fatal("disk created while waiting")
	}
}

func TestAutoPublishRejectsExistingInvalidVersion(t *testing.T) {
	root, p := pair(t)
	_, r := fixture(t)
	must(t, Publish(t.Context(), root, r, fake{}))
	must(t, os.WriteFile(filepath.Join(root, "templates-v1", r.key(), "extra"), nil, 0600))
	b := fake{audit: func(string) error { t.Fatal("replaced existing release"); return nil }}
	if ok, err := PrepareWithBuilder(t.Context(), p[0].profile, p[0].dir, r, false, b); ok || err == nil {
		t.Fatal("corrupt version did not block setup")
	}
	if _, err := os.Lstat(p[0].disk); !os.IsNotExist(err) {
		t.Fatal("private disk on integrity failure")
	}
}

func TestProjectClone(t *testing.T) {
	root, projects := pair(t)
	_, r := fixture(t)
	a, b := projects[0], projects[1]
	try := func(p testProject, resume bool, want bool) {
		t.Helper()
		got, err := Prepare(t.Context(), p.profile, p.dir, r, resume)
		if err != nil || got != want {
			t.Fatalf("seeded %v want %v: %v", got, want, err)
		}
	}
	try(a, false, false)
	must(t, Publish(t.Context(), root, r, fake{}))
	if _, err := Prepare(t.Context(), a.profile, b.dir, r, false); err == nil {
		t.Fatal("other instance accepted")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Prepare(ctx, a.profile, a.dir, r, false); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	try(a, false, true)
	try(b, false, true)
	source := filepath.Join(root, "templates-v1", r.key(), image)
	for _, path := range []string{a.disk, b.disk, source} {
		f, _, err := pin(path, false)
		must(t, err)
		f.Close()
	}
	if _, err := Prepare(t.Context(), a.profile, a.dir, r, false); err == nil {
		t.Fatal("replaced existing disk")
	}
	must(t, os.Rename(filepath.Dir(source), filepath.Join(root, "offline")))
	f, err := os.OpenFile(a.disk, os.O_WRONLY, 0)
	must(t, err)
	_, err = f.WriteAt([]byte("private change"), 410)
	must(t, err)
	must(t, f.Close())
	try(a, true, true)
	f, err = os.OpenFile(a.disk, os.O_WRONLY, 0)
	must(t, err)
	_, err = f.WriteAt([]byte{1}, 15)
	must(t, err)
	must(t, f.Close())
	if _, err = Prepare(t.Context(), a.profile, a.dir, r, true); err == nil {
		t.Fatal("backing file accepted on resume")
	}
	got, err := os.ReadFile(b.disk)
	must(t, err)
	if len(got) != 512 || bytes.Contains(got, []byte("private change")) {
		t.Fatal("not independent")
	}
	must(t, os.Rename(b.disk, b.disk+".old"))
	must(t, host.CreatePrivateFile(b.disk, got))
	if _, err = Prepare(t.Context(), b.profile, b.dir, r, true); err == nil {
		t.Fatal("changed identity accepted")
	}
}

func TestCloneMovedStorage(t *testing.T) {
	root, projects := pair(t)
	a := projects[0]
	must(t, os.Remove(a.dir))
	loc, err := cage.GetStorageLocation(a.profile)
	must(t, err)
	dest := filepath.Join(filepath.Dir(root), "VM")
	_, err = cage.MoveStorage(t.Context(), a.profile, dest, loc, nil)
	must(t, err)
	physical := filepath.Join(dest, "state", "lima", vmname.Building)
	must(t, os.MkdirAll(physical, 0700))
	_, r := fixture(t)
	must(t, Publish(t.Context(), root, r, fake{}))
	ok, err := Prepare(t.Context(), a.profile, a.dir, r, false)
	must(t, err)
	if !ok {
		t.Fatal("approved relocated state did not receive a clone")
	}
	must(t, host.CheckPrivateFile(filepath.Join(physical, "disk")))
	must(t, os.Link(a.disk, filepath.Join(physical, "linked")))
	if _, err := Prepare(t.Context(), a.profile, a.dir, r, true); err == nil {
		t.Fatal("accepted linked project disk")
	}
}

func TestInterruptedClone(t *testing.T) {
	root, projects := pair(t)
	_, r := fixture(t)
	must(t, Publish(t.Context(), root, r, fake{}))
	for i, p := range projects {
		_, err := Prepare(t.Context(), p.profile, p.dir, r, false)
		must(t, err)
		_, id, err := projectDir(p.profile)
		must(t, err)
		blob, err := os.ReadFile(filepath.Join(p.dir, receipt))
		must(t, err)
		data, err := protect(blob, id+"/"+r.key(), false)
		must(t, err)
		var s seed
		must(t, json.Unmarshal(data, &s))
		stage := filepath.Join(p.dir, s.Stage)
		must(t, os.Rename(p.disk, stage))
		if i == 1 {
			must(t, os.WriteFile(stage, []byte("changed"), 0600))
		}
		ok, err := Prepare(t.Context(), p.profile, p.dir, r, true)
		if i == 0 && (!ok || err != nil) || i == 1 && err == nil {
			t.Fatalf("recovery %d: %t %v", i, ok, err)
		}
		_, err = os.Stat(p.disk)
		if (i == 1) != os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
}

func TestCloneRejectsBadBytes(t *testing.T) {
	root, projects := pair(t)
	_, r := fixture(t)
	must(t, Publish(t.Context(), root, r, fake{}))
	a := projects[0]
	must(t, os.Remove(filepath.Join(root, "templates-v1", r.key(), seal)))
	if _, err := Prepare(t.Context(), a.profile, a.dir, r, false); err == nil {
		t.Fatal("missing seal accepted")
	}
	buf, err := os.ReadFile(filepath.Join(root, "templates-v1", r.key(), image))
	must(t, err)
	for _, source := range []Verified{
		{strings.NewReader("short"), 512, sha256.Sum256(buf)},
		{bytes.NewReader(buf), 512, [32]byte{}},
		{bytes.NewReader(make([]byte, 512)), 512, sha256.Sum256(make([]byte, 512))},
	} {
		if _, err := stageCopy(t.Context(), a.dir, source); err == nil {
			t.Fatal("bad copy accepted")
		}
	}
	files, err := os.ReadDir(a.dir)
	if err != nil || len(files) != 0 {
		t.Fatalf("partial files: %v %v", files, err)
	}
}
