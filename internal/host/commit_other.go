//go:build !windows

package host

// Only Windows charges a new QEMU process's guest RAM against a system-wide
// commit limit that Cage samples.
func windowsCommitAvailable() (uint64, bool) { return 0, false }

func WindowsProjectMemory() (uint64, uint64, uint64, uint64, bool) {
	return 0, 0, 0, 0, false
}
