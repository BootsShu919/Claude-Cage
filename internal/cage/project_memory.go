package cage

import (
	"errors"
	"fmt"
	"path/filepath"
	"runtime"

	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/storagepath"
)

func UsesProjectMemory(configPath string) bool {
	return runtime.GOOS == "windows" && configPath != "" && storagepath.Managed(filepath.Dir(configPath))
}

// ProjectMemory is one host-wide sample in bytes. Zero headroom is a
// valid measurement. Never treat a failed sample as unlimited capacity.
type ProjectMemory struct {
	Total, Physical, Commit, Growth uint64
	Known                           bool
}

func SampleProjectMemory() ProjectMemory {
	var m ProjectMemory
	m.Total, m.Physical, m.Commit, m.Growth, m.Known = host.WindowsProjectMemory()
	return m
}

var ErrProjectMemory = errors.New("隔离项目启动内存检查未通过")

// budget returns the limiting capacity in MiB before the new VM's overhead.
// Existing private commit is already charged by Windows. Only reserve its
// possible growth in resident pages against physical headroom.
func (m ProjectMemory) budget() (int, string) {
	if !m.Known || m.Total == 0 || m.Physical > m.Total {
		return 0, ""
	}
	const reserve = 2048
	const mib = 1 << 20
	ceil := func(n, unit uint64) int {
		if n == 0 {
			return 0
		}
		return int((n-1)/unit + 1)
	}
	physical := int(m.Physical/mib) - max(reserve, ceil(m.Total, 8*mib)) - ceil(m.Growth, mib)
	commit := int(m.Commit>>20) - reserve
	if physical < commit {
		return physical, "Windows 可用物理内存不足"
	}
	return commit, "Windows 系统提交余量不足"
}

const projectOverheadMiB = 512

// StartupBudgetMiB reports the pool headroom and the per-VM overhead.
// Keep these separate: each additional guest incurs its own overhead.
func (m ProjectMemory) StartupBudgetMiB() (remaining, overhead int, known bool) {
	available, reason := m.budget()
	return max(0, available), projectOverheadMiB, reason != ""
}

func (m ProjectMemory) GuestMiB() (int, bool) {
	remaining, overhead, known := m.StartupBudgetMiB()
	return max(0, remaining-overhead), known
}

func (m ProjectMemory) Check(memoryMiB int) error {
	available, reason := m.budget()
	if reason == "" || memoryMiB <= 0 {
		return fmt.Errorf("%w，无法确认 Windows 内存预算，请稍后重试", ErrProjectMemory)
	}
	if need := memoryMiB + projectOverheadMiB; available < need {
		return fmt.Errorf("%w，%s。虚拟机 %d MiB，额外预留 %d MiB，尚缺 %d MiB。请关闭闲置应用或停止其他项目后重试", ErrProjectMemory, reason, memoryMiB, projectOverheadMiB, need-available)
	}
	return nil
}

// CheckIncrease can veto an obviously unaffordable resize before stopping
// a working VM. Existing RAM and overhead are already accounted for here.
// The real start must always check the full allocation again after shutdown.
func (m ProjectMemory) CheckIncrease(extraMiB int) error {
	available, reason := m.budget()
	if reason == "" {
		return fmt.Errorf("%w，无法确认 Windows 内存预算，请稍后重试", ErrProjectMemory)
	}
	if extraMiB > available {
		return fmt.Errorf("%w，%s。增加 %d MiB 尚缺 %d MiB，当前虚拟机保持运行", ErrProjectMemory, reason, extraMiB, extraMiB-available)
	}
	return nil
}

// Limits keeps manual allocations exact and automatic sizing in whole GiB.
// Return the intended size even on denial so the settings form remains usable.
func (m ProjectMemory) Limits(a ResourceAllocation) (int, int, error) {
	memory, cpus, err := a.Limits(HostMemory{})
	if err != nil {
		return 0, 0, err
	}
	if a.Automatic {
		limit, _ := m.GuestMiB()
		memory = min(memory, max(MinGuestMemoryGiB, limit/1024)*1024)
	}
	return memory, cpus, m.Check(memory)
}
