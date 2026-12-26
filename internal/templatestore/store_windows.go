// Package templatestore publishes sealed, standalone QCOW2 templates in the
// Windows controller's private pool. No project-facing import or path API.
package templatestore

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/host"
)

var (
	ErrInvalid = errors.New("公共模板未通过封存或完整性检查")
	ErrBusy    = errors.New("公共模板正在构建")
)

//go:embed audit.sh
var auditScript string

// Recipe comes from trusted build inputs, never the disk or its manifest.
// Packages hashes the versioned software selection. Builder includes all
// provisioning scripts. A policy change issues a new immutable version.
type Recipe struct {
	Arch, PatchPolicy        string
	SourceSHA512             [64]byte
	Builder, Packages, Agent [32]byte
	NotAfter                 int64
}

func (r Recipe) valid() bool {
	return r.Arch == runtime.GOARCH && (r.Arch == "amd64" || r.Arch == "arm64") &&
		r.PatchPolicy != "" && len(r.PatchPolicy) <= 128 && r.SourceSHA512 != [64]byte{} &&
		r.Builder != [32]byte{} && r.Packages != [32]byte{} && r.Agent != [32]byte{} &&
		time.Now().Unix() < r.NotAfter
}

func (r Recipe) key() string {
	data, _ := json.Marshal(r)
	return fmt.Sprintf("%x", sha256.Sum256(append(data, auditScript...)))
}

// Trusted host controller only. Build must verify the pinned inputs and
// write in place to the supplied empty file. Audit runs qemu-img check and
// the supplied script against the stopped disk attached read-only to an
// independent inspector. Neither method may boot the target or mount shares.
type Builder interface {
	Build(context.Context, Recipe, string) error
	Audit(context.Context, Recipe, string, string) error
}

type record struct {
	Recipe        Recipe
	Created, Size int64
	FileID        string
	Digest        [32]byte
}

// Verified provides the values the controller must check again on the
// independent destination disk before making a clone bootable.
type Verified struct {
	io.Reader
	Size   int64
	Digest [32]byte
}

const image = "disk.qcow2"
const seal = "seal.dpapi"

// Reject references before any QEMU process gets the disk. Accept only a
// clean v3 image without encryption, snapshots or incompatible features
// (including an external data file). The inspector checks internal structure.
func standaloneSize(f *os.File) (int64, error) {
	info, err := f.Stat()
	if err != nil || info.Size() < 104 || info.Size() > 64<<30 {
		return 0, ErrInvalid
	}
	var b [104]byte
	u := binary.BigEndian
	if _, err = f.ReadAt(b[:], 0); err != nil || string(b[:4]) != "QFI\xfb" || u.Uint32(b[4:]) != 3 ||
		u.Uint64(b[8:]) != 0 || u.Uint32(b[16:]) != 0 || u.Uint64(b[24:]) == 0 ||
		u.Uint32(b[32:]) != 0 || u.Uint32(b[60:]) != 0 || u.Uint64(b[64:]) != 0 || u.Uint64(b[72:]) != 0 ||
		u.Uint32(b[100:]) < 104 || int64(u.Uint32(b[100:])) > info.Size() {
		return 0, ErrInvalid
	}
	return info.Size(), nil
}

func measure(ctx context.Context, f *os.File, id string) (record, error) {
	size, err := standaloneSize(f)
	if err != nil {
		return record{}, err
	}
	m := record{FileID: id, Size: size}
	hash := sha256.New()
	reader := io.NewSectionReader(f, 0, m.Size)
	for left := m.Size; left > 0; {
		if err = ctx.Err(); err != nil {
			return m, err
		}
		n, e := io.CopyN(hash, reader, min(left, 8<<20))
		if e != nil {
			return m, e
		}
		left -= n
	}
	copy(m.Digest[:], hash.Sum(nil))
	return m, nil
}

// Publish commits exactly two files by a single non-replacing directory
// rename. Stale staging names are never discoverable through Use.
func Publish(ctx context.Context, root string, r Recipe, b Builder) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !r.valid() || b == nil {
		return ErrInvalid
	}
	dir, scope, err := location(root, true)
	if err != nil {
		return err
	}
	lock, _, err := pin(filepath.Join(dir, "publish.lock"), true)
	if err != nil {
		return err
	}
	defer lock.Close()
	final := filepath.Join(dir, r.key())
	if _, err = os.Lstat(final); !os.IsNotExist(err) {
		return os.ErrExist
	}
	stage, err := os.MkdirTemp(dir, ".building-")
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			os.Remove(stage)
		}
	}()
	if err = host.EnsurePrivateDir(stage); err != nil {
		return err
	}
	target := filepath.Join(stage, image)
	if err = host.CreatePrivateFile(target, nil); err != nil {
		return err
	}
	before, err := os.Lstat(target)
	if err != nil {
		return err
	}
	defer func() {
		if committed {
			return
		}
		if info, e := os.Lstat(target); e == nil && os.SameFile(before, info) {
			os.Chmod(target, 0600)
			os.Remove(target)
		}
	}()
	if err = b.Build(ctx, r, target); err != nil {
		return err
	}
	after, err := os.Lstat(target)
	if err != nil || !os.SameFile(before, after) || host.PrivateDirectory(stage, false) != nil {
		return ErrInvalid
	}
	// Flush the builder's completed disk before the independent cold audit.
	syncFile, err := os.OpenFile(target, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	if err = errors.Join(syncFile.Sync(), syncFile.Close()); err != nil {
		return err
	}
	m, err := inspect(ctx, target, r, b)
	if err != nil {
		return err
	}
	if err = os.Chmod(target, 0400); err != nil {
		return err
	}
	m.Recipe, m.Created = r, time.Now().Unix()
	data, _ := json.Marshal(m)
	protected, err := protect(data, scope+"/"+r.key(), true)
	if err != nil {
		return err
	}
	path := filepath.Join(stage, seal)
	if err = host.CreatePrivateFile(path, protected); err != nil {
		return err
	}
	defer func() {
		if !committed {
			os.Remove(path)
		}
	}()
	// Check the finished bytes again after closing the inspector, including
	// permissions, hidden extra artifacts and the DPAPI round trip.
	if err = use(ctx, stage, scope, r, nil); err != nil {
		return err
	}
	if _, current, e := location(root, false); e != nil || current != scope || !r.valid() {
		return ErrInvalid
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	err = publishDirectory(stage, final)
	committed = err == nil
	return err
}

func inspect(ctx context.Context, path string, r Recipe, b Builder) (record, error) {
	f, id, err := pin(path, false)
	if err != nil {
		return record{}, err
	}
	defer f.Close()
	m, err := measure(ctx, f, id)
	if err != nil {
		return record{}, err
	}
	return m, b.Audit(ctx, r, path, auditScript)
}

// Use hands the controller only a bounded read stream, never an image path
// to attach to a VM. The pinned file stays open through the entire callback.
func Use(ctx context.Context, root string, r Recipe, consume func(Verified) error) error {
	if !r.valid() || consume == nil {
		return ErrInvalid
	}
	dir, scope, err := location(root, false)
	if err != nil {
		return err
	}
	return use(ctx, filepath.Join(dir, r.key()), scope, r, consume)
}

func use(ctx context.Context, dir, scope string, r Recipe, consume func(Verified) error) error {
	if err := host.PrivateDirectory(dir, false); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 2 || entries[0].Name() != image || entries[1].Name() != seal {
		return ErrInvalid
	}
	file, _, err := pin(filepath.Join(dir, seal), false)
	if err != nil {
		return err
	}
	defer file.Close()
	blob, err := io.ReadAll(io.LimitReader(file, (64<<10)+1))
	if err != nil {
		return err
	}
	data, err := protect(blob, scope+"/"+r.key(), false)
	var m record
	if err != nil || json.Unmarshal(data, &m) != nil || m.Recipe != r || m.Created <= 0 || m.Created > time.Now().Unix() {
		return ErrInvalid
	}
	f, id, err := pin(filepath.Join(dir, image), false)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Mode().Perm()&0200 != 0 || id != m.FileID || info.Size() != m.Size {
		return ErrInvalid
	}
	got, err := measure(ctx, f, id)
	if err != nil {
		return err
	}
	if got.Digest != m.Digest || !r.valid() {
		return ErrInvalid
	}
	if consume == nil {
		return nil
	}
	return consume(Verified{io.LimitReader(f, m.Size), m.Size, m.Digest})
}
