package host

import (
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

var getPerformanceInfo = windows.NewLazySystemDLL("kernel32.dll").NewProc("K32GetPerformanceInfo")

// performanceInformation is PERFORMANCE_INFORMATION from psapi.h. The
// commit and physical counters are in pages of PageSize bytes.
type performanceInformation struct {
	cb                uint32
	CommitTotal       uintptr
	CommitLimit       uintptr
	CommitPeak        uintptr
	PhysicalTotal     uintptr
	PhysicalAvailable uintptr
	SystemCache       uintptr
	KernelTotal       uintptr
	KernelPaged       uintptr
	KernelNonpaged    uintptr
	PageSize          uintptr
	HandleCount       uint32
	ProcessCount      uint32
	ThreadCount       uint32
}

// windowsCommitAvailable reads the system commit counters; it changes
// nothing.
func windowsCommitAvailable() (uint64, bool) {
	info, ok := performanceInfo()
	if !ok {
		return 0, false
	}
	return commitHeadroom(uint64(info.CommitLimit), uint64(info.CommitTotal), uint64(info.PageSize))
}

func performanceInfo() (performanceInformation, bool) {
	var info performanceInformation
	if getPerformanceInfo.Find() != nil {
		return info, false
	}
	info.cb = uint32(unsafe.Sizeof(info))
	r, _, _ := getPerformanceInfo.Call(uintptr(unsafe.Pointer(&info)), uintptr(info.cb))
	return info, r != 0
}

// WindowsProjectMemory samples the entire host, without opening other
// projects, reading command lines or requiring process access rights.
func WindowsProjectMemory() (total, available, commit, growth uint64, known bool) {
	growth, ok := qemuGrowth(WindowsQEMUExecutable())
	if !ok {
		return
	}
	info, ok := performanceInfo()
	if !ok || info.PhysicalTotal == 0 || info.PhysicalAvailable > info.PhysicalTotal {
		return
	}
	page := uint64(info.PageSize)
	commit, known = commitHeadroom(uint64(info.CommitLimit), uint64(info.CommitTotal), page)
	return uint64(info.PhysicalTotal) * page, uint64(info.PhysicalAvailable) * page, commit, growth, known
}

// Estimate nonresident private commit per emulator. Include other native
// QEMUs conservatively. Shared pages must not offset another VM's growth.
func qemuGrowth(image string) (uint64, bool) {
	size := uint32(1 << 20)
	for range 6 {
		buf := make([]byte, size)
		var length uint32
		err := windows.NtQuerySystemInformation(windows.SystemProcessInformation, unsafe.Pointer(&buf[0]), size, &length)
		if err == windows.STATUS_INFO_LENGTH_MISMATCH {
			size *= 2
			continue
		}
		if err != nil || length > size {
			return 0, false
		}
		buf = buf[:length]
		var growth uint64
		const header = uint32(unsafe.Sizeof(windows.SYSTEM_PROCESS_INFORMATION{}))
		for len(buf) >= int(header) {
			p := (*windows.SYSTEM_PROCESS_INFORMATION)(unsafe.Pointer(&buf[0]))
			if int(p.ImageName.Length) == 2*len(image) && strings.EqualFold(p.ImageName.String(), image) {
				private := uint64(p.PrivatePageCount)
				resident := uint64(max(0, p.WorkingSetPrivateSize))
				growth += private - min(private, resident)
			}
			next := p.NextEntryOffset
			if next == 0 {
				return growth, true
			}
			if next < header || next > uint32(len(buf)) {
				break
			}
			buf = buf[next:]
		}
		return 0, false
	}
	return 0, false
}
