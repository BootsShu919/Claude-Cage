//go:build !windows

package storagepath

import (
	"errors"
	"fmt"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

func fileID(path string) (string, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	info, ok := st.Sys().(*syscall.Stat_t)
	if !ok || !st.IsDir() && info.Nlink != 1 {
		return "", ErrProjectRecovery
	}
	return fmt.Sprintf("%x-%x", info.Dev, info.Ino), nil
}

func LockFile(f *os.File, exclusive bool) (bool, error) {
	mode := unix.LOCK_SH
	if exclusive {
		mode = unix.LOCK_EX
	}
	err := unix.Flock(int(f.Fd()), mode|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) {
		return false, nil
	}
	return err == nil, err
}
