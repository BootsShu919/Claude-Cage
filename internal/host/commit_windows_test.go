package host

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestWindowsProjectMemory(t *testing.T) {
	total, available, commit, growth, ok := WindowsProjectMemory()
	if !ok || total == 0 || available > total {
		t.Fatal("invalid Windows memory snapshot")
	}
	t.Logf("MiB total=%d available=%d commit remaining=%d estimated growth=%d", total>>20, available>>20, commit>>20, growth>>20)
	// Verify units using untouched private pages in this test process.
	const size = 16 << 20
	addr, err := windows.VirtualAlloc(0, size, windows.MEM_RESERVE|windows.MEM_COMMIT, windows.PAGE_READWRITE)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.VirtualFree(addr, 0, windows.MEM_RELEASE)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if n, known := qemuGrowth(filepath.Base(exe)); !known || n < size {
		t.Fatalf("missing nonresident commit: %d known=%v", n, known)
	}
}
