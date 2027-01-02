// Package testfs builds real filesystem fixtures for isolation tests.
package testfs

import (
	"errors"
	"os"
	"os/exec"
	"runtime"
	"syscall"
	"testing"
)

const privilegeNotHeld = syscall.Errno(1314) // Windows ERROR_PRIVILEGE_NOT_HELD

// DirLink uses an NTFS junction when Windows denies symbolic link creation.
// A junction cannot stand in for a file symlink.
func DirLink(t *testing.T, target, link string) {
	t.Helper()
	err := os.Symlink(target, link)
	if err == nil {
		return
	}
	if runtime.GOOS != "windows" || !errors.Is(err, privilegeNotHeld) {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
		"New-Item -ItemType Junction -Path $env:CAGE_TEST_LINK -Target $env:CAGE_TEST_TARGET -ErrorAction Stop")
	cmd.Env = append(os.Environ(), "CAGE_TEST_LINK="+link, "CAGE_TEST_TARGET="+target)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("create junction: %v: %s", err, out)
	}
	t.Log("using NTFS junction")
}

// FileLink skips only when Windows explicitly denies symlink privilege.
func FileLink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" && errors.Is(err, privilegeNotHeld) {
			t.Skip(err)
		}
		t.Fatal(err)
	}
}
