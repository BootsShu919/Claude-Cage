package storagepath

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/Lee-xeo/Claude-Cage/internal/paths"
)

// Run at registration and when opening a new transport, never on status polls.
// The live SFTP server independently confines requests to its pinned root.
func CheckTree(root string) error {
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			real, e := paths.Resolve(path)
			if e != nil || !Contains(root, real) {
				return ErrProjectBoundary
			}
		}
		if d.Type().IsRegular() {
			// A writable hard link may also be named outside this tree.
			if _, e := fileID(path); e != nil {
				return e
			}
		}
		if !strings.EqualFold(d.Name(), ".git") {
			return nil
		}
		git := path
		if !d.IsDir() {
			var e error
			git, e = gitReference(root, path, "gitdir:")
			if e != nil {
				return e
			}
		}
		common := filepath.Join(git, "commondir")
		if present(common) {
			if _, e := gitReference(root, common, ""); e != nil {
				return e
			}
		}
		return nil
	})
}

func gitReference(root, path, prefix string) (string, error) {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() > 32768 {
		return "", ErrProjectBoundary
	}
	b, err := os.ReadFile(path)
	if err != nil || !strings.HasPrefix(string(b), prefix) {
		return "", ErrProjectBoundary
	}
	dir := strings.TrimSpace(string(b[len(prefix):]))
	if dir == "" {
		return "", ErrProjectBoundary
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(filepath.Dir(path), dir)
	}
	target, err := paths.Resolve(dir)
	if err != nil || !Contains(root, target) {
		return "", ErrProjectBoundary
	}
	return target, nil
}
