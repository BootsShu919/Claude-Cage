//go:build !windows

package host

import (
	"errors"
	"os"
	"syscall"
)

func protectPrivate(path string, dir bool) error {
	mode := os.FileMode(0600)
	if dir {
		mode = 0700
	}
	return os.Chmod(path, mode)
}

func checkPrivate(_ string, info os.FileInfo) error {
	if info.Mode().Perm()&0077 != 0 {
		return errors.New("private record is accessible to other users")
	}
	return nil
}

func CheckSingleFile(f *os.File) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	return checkSingleLink(info)
}

func checkSingleLink(info os.FileInfo) error {
	if st, ok := info.Sys().(*syscall.Stat_t); !ok || !info.Mode().IsRegular() || st.Nlink != 1 {
		return ErrLinkedFile
	}
	return nil
}

func makeFileWritable(path string, info os.FileInfo) error {
	if err := checkSingleLink(info); err != nil {
		return err
	}
	return os.Chmod(path, info.Mode().Perm()|0200)
}
