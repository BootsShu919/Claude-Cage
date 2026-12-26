package templatestore

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"

	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/paths"
	sp "github.com/Lee-xeo/Claude-Cage/internal/storagepath"
	"github.com/Lee-xeo/Claude-Cage/internal/vmname"
)

// Only the unfinished VM owns this receipt. Lima skips .tmp on later clones.
// The disk is intentionally writable after publication. Never compare a
// booted disk to the template, or restore the template on top of it.
const receipt = ".cage-seed.tmp"

type seed struct {
	Stage, FileID string
	Size          int64
	Digest        [32]byte
}

func projectDir(profile string) (string, string, error) {
	p, err := sp.ManagedPolicy(profile)
	if err != nil || p.ID == "" {
		return "", "", sp.ErrProjectRecovery
	}
	if _, err := os.Lstat(filepath.Join(profile, sp.PendingFile)); !os.IsNotExist(err) {
		return "", "", sp.ErrProjectRecovery
	}
	state, err := sp.Physical(sp.Anchor(profile))
	if err != nil {
		return "", "", err
	}
	dir := filepath.Join(state, "lima", vmname.Building)
	id, err := sp.DirectoryID(dir)
	if err != nil || sp.Overlap(dir, p.Workspace) || sp.Overlap(dir, filepath.Join(sp.PoolRoot(profile), "templates-v1")) {
		return "", "", sp.ErrProjectBoundary
	}
	return dir, "seed/" + p.Owner + "/" + p.ID + "/" + p.ProfileID + "/" + id, nil
}

// Prepare is called under the project setup and storage locks. No destination
// can be supplied by the client. Only a genuinely absent release (or a legacy
// unfinished installation) may take the normal package installation path.
func Prepare(ctx context.Context, profile, instance string, r Recipe, resume bool) (bool, error) {
	return PrepareWithBuilder(ctx, profile, instance, r, resume, nil)
}

// PrepareWithBuilder publishes on a genuine cache miss only. A second
// installer waits for the existing publisher without taking its workspace.
func PrepareWithBuilder(ctx context.Context, profile, instance string, r Recipe, resume bool, b Builder) (bool, error) {
	root := sp.PoolRoot(profile)
	dir, scope, err := projectDir(profile)
	actual, e := sp.Physical(instance)
	if err != nil || e != nil || !paths.Equal(dir, actual) {
		return false, sp.ErrProjectBoundary
	}
	scope += "/" + r.key()
	journal := filepath.Join(dir, receipt)
	disk := filepath.Join(dir, filenames.Disk)
	if _, err = os.Lstat(journal); !os.IsNotExist(err) {
		if err != nil || !resume || host.PrivateDirectory(dir, false) != nil {
			return false, ErrInvalid
		}
		err = resumeSeed(ctx, dir, scope)
		return err == nil, err
	}
	for _, name := range []string{filenames.Disk, filenames.Image, filenames.BaseDiskLegacy, filenames.DiffDiskLegacy, filenames.ISO} {
		if fi, e := os.Lstat(filepath.Join(dir, name)); !os.IsNotExist(e) {
			if e != nil || !resume || !fi.Mode().IsRegular() {
				return false, ErrInvalid
			}
			return false, nil
		}
	}
	if _, err = os.Lstat(filepath.Join(root, "templates-v1")); b == nil && os.IsNotExist(err) {
		return false, nil
	}
	store, binding, err := location(root, b != nil)
	if err != nil {
		return false, err
	}
	version := filepath.Join(store, r.key())
	if _, err = os.Lstat(version); os.IsNotExist(err) {
		if b == nil {
			return false, nil
		}
		for {
			err = Publish(ctx, root, r, b)
			if !errors.Is(err, ErrBusy) {
				break
			}
			select {
			case <-ctx.Done():
				return false, ctx.Err()
			case <-time.After(time.Second):
			}
		}
		if err != nil && err != os.ErrExist {
			return false, err
		}
		// Long build. Revalidate both boundaries before touching the destination.
		ok, err := Prepare(ctx, profile, instance, r, resume)
		if !ok && err == nil {
			return false, ErrInvalid
		}
		return ok, err
	}
	if err != nil || !r.valid() {
		return false, ErrInvalid
	}
	if !resume {
		// Only a newly-created instance can have its inherited ACL tightened.
		err = host.EnsurePrivateDir(dir)
	} else {
		err = host.PrivateDirectory(dir, false)
	}
	if err != nil {
		return false, err
	}
	err = use(ctx, version, binding, r, func(src Verified) error {
		s, err := stageCopy(ctx, dir, src)
		if err != nil {
			return err
		}
		journaled := false
		defer func() {
			if !journaled {
				os.Remove(filepath.Join(dir, s.Stage))
			}
		}()
		if current, id, e := projectDir(profile); e != nil || current != dir || id+"/"+r.key() != scope || !r.valid() {
			return ErrInvalid
		}
		data, _ := json.Marshal(s)
		blob, err := protect(data, scope, true)
		if err != nil {
			return err
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		if err = host.CreatePrivateFile(journal, blob); err != nil {
			return err
		}
		// From here a retry owns the verified staging file.
		journaled = true
		return finishSeed(dir, disk, s)
	})
	return err == nil, err
}

func stageCopy(ctx context.Context, dir string, src Verified) (seed, error) {
	var s seed
	f, err := os.CreateTemp(dir, ".seed-*.tmp")
	if err != nil {
		return s, err
	}
	path := f.Name()
	defer func() {
		if s.Stage == "" {
			os.Remove(path)
		}
	}()
	before, err := f.Stat()
	if err == nil {
		err = host.ProtectFile(path)
	}
	for left := src.Size; left > 0 && err == nil; {
		if err = ctx.Err(); err != nil {
			break
		}
		var n int64
		n, err = io.CopyN(f, src.Reader, min(left, 8<<20))
		left -= n
	}
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return s, err
	}
	check, id, err := pin(path, false)
	if err != nil {
		return s, err
	}
	defer check.Close()
	info, err := check.Stat()
	if err != nil || !os.SameFile(before, info) || info.Mode().Perm()&0200 == 0 {
		return s, ErrInvalid
	}
	m, err := measure(ctx, check, id)
	if err != nil {
		return s, err
	}
	if m.Size != src.Size || m.Digest != src.Digest {
		return s, ErrInvalid
	}
	s = seed{filepath.Base(path), id, m.Size, m.Digest}
	return s, nil
}

func finishSeed(dir, disk string, s seed) error {
	if err := publishDirectory(filepath.Join(dir, s.Stage), disk); err != nil {
		return err
	}
	return checkSeed(disk, s)
}

func checkSeed(path string, s seed) error {
	f, id, err := pin(path, false)
	if err != nil {
		return err
	}
	defer f.Close()
	if id != s.FileID {
		return ErrInvalid
	}
	_, err = standaloneSize(f)
	return err
}

func resumeSeed(ctx context.Context, dir, scope string) error {
	j, _, err := pin(filepath.Join(dir, receipt), false)
	if err != nil {
		return err
	}
	defer j.Close()
	blob, err := io.ReadAll(io.LimitReader(j, (64<<10)+1))
	if err != nil {
		return err
	}
	data, err := protect(blob, scope, false)
	var s seed
	if err != nil || json.Unmarshal(data, &s) != nil || filepath.Base(s.Stage) != s.Stage || !strings.HasPrefix(s.Stage, ".seed-") || !strings.HasSuffix(s.Stage, ".tmp") {
		return ErrInvalid
	}
	disk := filepath.Join(dir, filenames.Disk)
	if _, err := os.Lstat(disk); !os.IsNotExist(err) {
		return checkSeed(disk, s)
	}
	// Interrupted between writing the receipt and the non-replacing rename.
	f, id, err := pin(filepath.Join(dir, s.Stage), false)
	if err != nil {
		return err
	}
	m, err := measure(ctx, f, id)
	f.Close()
	if err != nil || id != s.FileID || m.Size != s.Size || m.Digest != s.Digest {
		return ErrInvalid
	}
	return finishSeed(dir, disk, s)
}
