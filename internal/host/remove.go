package host

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
)

// MakeTreeWritable clears read-only permission bits (including Windows DOS
// ReadOnly) on root and regular files or directories within it, without
// following symlinks, Windows directory junctions, or other reparse points.
func MakeTreeWritable(root string) error {
	if root == "" {
		return nil
	}
	info, err := os.Lstat(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return makeEntryWritable(root, info)
}

func makeEntryWritable(path string, info os.FileInfo) error {
	// Never follow symlinks, junctions, or other reparse points.
	if info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return nil
	}
	if !info.IsDir() {
		if info.Mode().Perm()&0o200 == 0 {
			if err := makeFileWritable(path, info); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		return nil
	}
	var firstErr error
	if info.Mode().Perm()&0o700 != 0o700 {
		if err := os.Chmod(path, info.Mode().Perm()|0o700); err != nil && !errors.Is(err, os.ErrNotExist) {
			firstErr = err
		}
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return firstErr
		}
		if firstErr == nil {
			firstErr = err
		}
		return firstErr
	}
	for _, entry := range entries {
		child := filepath.Join(path, entry.Name())
		childInfo, err := os.Lstat(child)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) && firstErr == nil {
				firstErr = err
			}
			continue
		}
		if err := makeEntryWritable(child, childInfo); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// RemoveAllWritable clears read-only entries before Windows can clear them
// implicitly. Unix only needs a permission pass after a failed removal.
func RemoveAllWritable(path string) error {
	if path == "" {
		return nil
	}
	// Windows os.Remove may clear DOS ReadOnly itself before retrying.
	if runtime.GOOS == "windows" {
		if err := MakeTreeWritable(path); err != nil {
			return err
		}
		return os.RemoveAll(path)
	}
	err := os.RemoveAll(path)
	if err == nil {
		return nil
	}
	_ = MakeTreeWritable(path)
	return os.RemoveAll(path)
}
