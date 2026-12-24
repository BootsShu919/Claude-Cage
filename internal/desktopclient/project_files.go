package desktopclient

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/Lee-xeo/Claude-Cage/internal/storagepath"
)

// A native picker can run in an ordinary or SSH window under the same pool.
// Its explicit file transfers must respect the claims used by directory mounts.
// Managed profiles have no native cross-host file bridge in the first release.
func (ft NativeFiles) CheckProjectFiles(selected ...string) error {
	profile := filepath.Dir(ft.ConfigPath)
	if strings.EqualFold(filepath.Base(profile), "desktop-entry") {
		profile = filepath.Dir(profile)
	}
	if storagepath.Managed(profile) {
		return storagepath.ErrProjectBoundary
	}
	root := storagepath.PoolRoot(profile)
	catalog, err := storagepath.ReadCatalog(root)
	if err != nil {
		return err
	}
	if len(catalog.Projects) == 0 {
		return nil
	}
	protected, err := PrivateProjectDirectories(profile)
	if err != nil {
		return err
	}
	for _, path := range selected {
		real, e := storagepath.Physical(path)
		if e != nil {
			return e
		}
		for _, dir := range protected {
			if storagepath.Overlap(dir, real) || storagepath.Overlap(dir, path) {
				return storagepath.ErrProjectBoundary
			}
		}
		if _, e = os.Lstat(real); e == nil {
			if e = storagepath.CheckTree(real); e != nil {
				return e
			}
		} else if !os.IsNotExist(e) {
			return e
		}
	}
	return nil
}
