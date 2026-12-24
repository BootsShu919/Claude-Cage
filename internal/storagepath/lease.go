package storagepath

import (
	"errors"
	"os"
	"path/filepath"
)

// Registration takes an exclusive lease. Storage moves and live legacy
// transports hold shared leases, including transient CLI and remote grants
// that do not appear in projects.json. OS locks disappear on process exit.
func Lease(profile string, exclusive bool) (*os.File, error) {
	root := PoolRoot(profile)
	path := filepath.Join(root, "project-claims.lock")
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return nil, ErrProjectRecovery
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	a, err := f.Stat()
	b, e := os.Lstat(path)
	if err != nil || e != nil || !b.Mode().IsRegular() || !os.SameFile(a, b) {
		f.Close()
		return nil, ErrProjectRecovery
	}
	ok, err := LockFile(f, exclusive)
	if !ok || err != nil {
		f.Close()
		if err == nil {
			err = errors.New("目录登记、迁移或旧环境共享正在使用项目池，请结束相关操作后重试")
		}
		return nil, err
	}
	return f, nil
}
