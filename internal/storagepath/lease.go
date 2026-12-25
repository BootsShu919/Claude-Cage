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
	f, err := MigrationLease(root, exclusive)
	if err == nil && present(filepath.Join(root, MigrationPending)) {
		f.Close()
		return nil, ErrProjectRecovery
	}
	return f, err
}

// Only migration recovery may enter while the two grants are being exchanged.
func MigrationLease(root string, exclusive bool) (*os.File, error) {
	return poolLease(filepath.Join(root, "project-claims.lock"), exclusive)
}

// Startup pressure is independent of directory grants. Never hold the claims
// lease across installation or VM launch.
func StartupLease(profile string) (*os.File, error) {
	return poolLease(filepath.Join(PoolRoot(profile), "project-start.lock"), true)
}

// ExitLease is separate from long-lived workspace grants. A stopped
// project keeps its address even while another project holds a share.
func ExitLease(root string) (*os.File, error) {
	return poolLease(filepath.Join(root, "project-exits.lock"), true)
}

// IdentityLease serializes email reservations independently of VM starts.
func IdentityLease(root string) (*os.File, error) {
	return poolLease(filepath.Join(root, "project-accounts.lock"), true)
}

func poolLease(path string, exclusive bool) (*os.File, error) {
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
