package templatestore

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
	sp "github.com/Lee-xeo/Claude-Cage/internal/storagepath"
	"golang.org/x/sys/windows"
)

func fixture(t *testing.T) (string, Recipe) {
	root := t.TempDir()
	if err := host.EnsurePrivateDir(root); err != nil {
		t.Fatal(err)
	}
	return root, Recipe{Arch: runtime.GOARCH, PatchPolicy: "test", NotAfter: time.Now().Unix() + 3600, SourceSHA512: [64]byte{1}, Agent: [32]byte{2}, Builder: [32]byte{3}, Packages: [32]byte{4}}
}

type fake struct {
	offset int
	audit  func(string) error
}

func (b fake) Build(_ context.Context, _ Recipe, path string) error {
	data := make([]byte, 512)
	copy(data, "QFI\xfb")
	binary.BigEndian.PutUint32(data[4:], 3)
	binary.BigEndian.PutUint64(data[24:], 1<<30)
	binary.BigEndian.PutUint32(data[100:], 104)
	if b.offset != 0 {
		data[b.offset] ^= 4
	}
	return os.WriteFile(path, data, 0600)
}
func (b fake) Audit(_ context.Context, _ Recipe, path, script string) error {
	if script == "" || script != auditScript {
		return errors.New("missing audit")
	}
	if b.audit != nil {
		return b.audit(path)
	}
	return nil
}
func reject(t *testing.T, root string, r Recipe) {
	t.Helper()
	if Use(t.Context(), root, r, func(Verified) error { t.Fatal("invalid image exposed"); return nil }) == nil {
		t.Fatal("accepted invalid image")
	}
}
func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestSealBinding(t *testing.T) {
	root, r := fixture(t)
	must(t, Publish(t.Context(), root, r, fake{}))
	if !errors.Is(Publish(t.Context(), root, r, fake{}), os.ErrExist) {
		t.Fatal("overwrote a version")
	}
	dir := filepath.Join(root, "templates-v1", r.key())
	disk := filepath.Join(dir, image)
	must(t, Use(t.Context(), root, r, func(in Verified) error {
		if os.Rename(disk, disk+".swap") == nil {
			t.Fatal("disk not pinned")
		}
		b, e := io.ReadAll(in)
		if len(b) != 512 || string(b[:3]) != "QFI" {
			t.Fatal("not the verified stream")
		}
		return e
	}))
	for _, change := range []func(*Recipe){
		func(c *Recipe) { c.SourceSHA512[0]++ }, func(c *Recipe) { c.Builder[0]++ }, func(c *Recipe) { c.Agent[0]++ }, func(c *Recipe) { c.Packages[0]++ },
		func(c *Recipe) { c.Arch = "unknown" }, func(c *Recipe) { c.PatchPolicy = "different" }, func(c *Recipe) { c.NotAfter = 1 },
	} {
		mutated := r
		change(&mutated)
		reject(t, root, mutated)
	}
	// A valid record from another version must not authorize this one.
	next := r
	next.PatchPolicy = "patched"
	must(t, Publish(t.Context(), root, next, fake{}))
	other, err := os.ReadFile(filepath.Join(root, "templates-v1", next.key(), seal))
	must(t, err)
	path := filepath.Join(dir, seal)
	original, err := os.ReadFile(path)
	must(t, err)
	must(t, os.WriteFile(path, append(original, 1), 0600))
	reject(t, root, r)
	must(t, os.WriteFile(path, other, 0600))
	reject(t, root, r)
	must(t, os.WriteFile(path, []byte("{}"), 0600))
	reject(t, root, r)
}

func TestTemplateTampering(t *testing.T) {
	for _, mode := range []string{"corrupt", "truncate", "same bytes new ID", "hardlink", "seal link", "extra", "relocated", "ACL"} {
		t.Run(mode, func(t *testing.T) {
			root, r := fixture(t)
			must(t, Publish(t.Context(), root, r, fake{}))
			dir := filepath.Join(root, "templates-v1", r.key())
			disk := filepath.Join(dir, image)
			switch mode {
			case "hardlink":
				must(t, os.Link(disk, filepath.Join(root, "link")))
			case "seal link":
				must(t, os.Link(filepath.Join(dir, seal), filepath.Join(root, "link")))
			case "extra":
				must(t, os.WriteFile(filepath.Join(dir, "extra"), nil, 0600))
			case "relocated":
				dest, _ := fixture(t)
				must(t, os.Rename(filepath.Dir(dir), filepath.Join(dest, "templates-v1")))
				root = dest
			case "ACL":
				d, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;OW)(A;;FR;;;WD)")
				must(t, err)
				acl, _, err := d.DACL()
				must(t, err)
				must(t, windows.SetNamedSecurityInfo(disk, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil))
			default:
				data, err := os.ReadFile(disk)
				must(t, err)
				must(t, os.Chmod(disk, 0600))
				switch mode {
				case "same bytes new ID":
					must(t, os.Rename(disk, filepath.Join(root, "old")))
				case "truncate":
					data = data[:256]
				case "corrupt":
					data[400]++
				}
				must(t, os.WriteFile(disk, data, 0600))
				must(t, host.ProtectFile(disk))
				must(t, os.Chmod(disk, 0400))
			}
			reject(t, root, r)
		})
	}
}

func TestSealFailure(t *testing.T) {
	root, r := fixture(t)
	for _, i := range []int{1, 7, 15, 19, 35, 63, 79} {
		err := Publish(t.Context(), root, r, fake{i, func(string) error { t.Fatal("unsafe disk reached QEMU"); return nil }})
		if !errors.Is(err, ErrInvalid) {
			t.Fatalf("header byte %d: %v", i, err)
		}
	}
	dirty := errors.New("synthetic browser marker")
	err := Publish(t.Context(), root, r, fake{audit: func(path string) error {
		reject(t, root, r)
		if f, e := os.OpenFile(path, os.O_WRONLY, 0); e == nil {
			f.Close()
			t.Fatal("audit target writable")
		}
		return dirty
	}})
	if !errors.Is(err, dirty) {
		t.Fatal(err)
	}
	reject(t, root, r)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if Publish(ctx, root, r, fake{audit: func(string) error { cancel(); return nil }}) == nil {
		t.Fatal("interrupted publish")
	}
	reject(t, root, r)
	must(t, Publish(t.Context(), root, r, fake{}))
}

func TestTemplateBoundaries(t *testing.T) {
	root, r := fixture(t)
	dir := filepath.Join(root, "templates-v1")
	must(t, host.WritePrivateJSON(filepath.Join(root, sp.LocationFile), sp.Record{Directory: t.TempDir(), ID: strings.Repeat("a", 32), Backups: []string{filepath.Join(dir, "backup")}}))
	if !errors.Is(Publish(t.Context(), root, r, fake{}), sp.ErrProjectBoundary) {
		t.Fatal("overlapping backup accepted")
	}
	must(t, os.Remove(filepath.Join(root, sp.LocationFile)))
	must(t, Publish(t.Context(), root, r, fake{}))
	endpoint := desktopclient.Endpoint{Profile: root}
	if _, err := endpoint.ClientProjectRoot(filepath.Join(dir, r.key())); err == nil {
		t.Fatal("template could be shared as a workspace")
	}
	// A junction to the exact original directory must still be rejected.
	saved := filepath.Join(root, "original")
	must(t, os.Rename(dir, saved))
	must(t, exec.Command("cmd.exe", "/d", "/v:off", "/c", "mklink", "/J", dir, saved).Run())
	reject(t, root, r)
	must(t, os.Remove(dir))
	must(t, os.Rename(saved, dir))
	project := filepath.Join(root, "p", "abcdef123456")
	must(t, host.EnsurePrivateDir(project))
	if Publish(t.Context(), project, r, fake{}) == nil {
		t.Fatal("project used as pool")
	}
}

func TestPublisherLock(t *testing.T) {
	if dir := os.Getenv("P72_LOCK_HELPER"); dir != "" {
		f, _, err := pin(filepath.Join(dir, "publish.lock"), true)
		if err == nil {
			f.Close()
		}
		if !errors.Is(err, ErrBusy) {
			t.Fatal("process lock not held", err)
		}
		return
	}
	root, r := fixture(t)
	must(t, Publish(t.Context(), root, r, fake{audit: func(path string) error {
		cmd := exec.Command(os.Args[0], "-test.run=^TestPublisherLock$")
		cmd.Env = append(os.Environ(), "P72_LOCK_HELPER="+filepath.Dir(filepath.Dir(path)))
		if out, err := cmd.CombinedOutput(); err != nil || !bytes.Contains(out, []byte("PASS")) {
			t.Fatalf("%v %s", err, out)
		}
		return nil
	}}))
}
