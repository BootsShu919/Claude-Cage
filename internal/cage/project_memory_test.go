package cage

import (
	"errors"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/host"
)

func TestProjectMemoryBoundaries(t *testing.T) {
	for _, total := range []int{8, 16, 32, 64} {
		for _, guest := range []int{768, 2048, 2560, 4096, 8192} {
			// The largest combination cannot fit on a small physical host.
			need := guest + 512
			physical := max(2048, total*128) + need
			if physical > total*1024 {
				continue
			}
			m := ProjectMemory{Known: true, Total: uint64(total) << 30, Physical: uint64(physical) << 20, Commit: uint64(2048+need) << 20}
			if n, ok := m.GuestMiB(); !ok || n != guest || m.Check(guest) != nil {
				t.Fatalf("total=%d guest=%d limit=%d ok=%v", total, guest, n, ok)
			}
			for _, reason := range []string{"物理", "提交", "增长", "未知"} {
				x := m
				switch reason {
				case "物理":
					x.Physical--
				case "提交":
					x.Commit--
				case "增长":
					x.Growth++
				case "未知":
					x.Known = false
				}
				if err := x.Check(guest); !errors.Is(err, ErrProjectMemory) {
					t.Fatalf("%d/%d %s allowed", total, guest, reason)
				}
			}
		}
	}
}

func TestProjectStartupBudgetMiB(t *testing.T) {
	// A 32 GiB host reserves 4 GiB of physical memory. The two new
	// 2.5 GiB guests also need 512 MiB each, even at an exact boundary.
	m := ProjectMemory{Known: true, Total: 32 << 30, Physical: 11 << 30, Growth: 1 << 30, Commit: 8 << 30}
	check := func(want int, known bool) {
		t.Helper()
		remaining, overhead, ok := m.StartupBudgetMiB()
		if remaining != want || overhead != 512 || ok != known {
			t.Fatalf("remaining=%d overhead=%d known=%v", remaining, overhead, ok)
		}
		if (ok && remaining >= 2560+overhead) != (m.Check(2560) == nil) {
			t.Fatal("display and startup admission disagree")
		}
	}
	check(6144, true)
	m.Growth++
	check(6143, true)
	m.Commit = 5 << 30
	check(3072, true)
	m.Commit--
	check(3071, true)
	m.Commit = 1 << 30
	check(0, true)
	m.Known = false
	check(0, false)
}

func TestProjectMemoryColdGrowthAndRecovery(t *testing.T) {
	m := ProjectMemory{Known: true, Total: 31899 << 20, Physical: 10784 << 20, Commit: 7208 << 20, Growth: 4324 << 20}
	if n, ok := m.GuestMiB(); !ok || n != 1960 {
		t.Fatalf("P8.0 cold pair: %d %v", n, ok)
	}
	if err := m.Check(2560); err == nil || !strings.Contains(err.Error(), "尚缺 600 MiB") {
		t.Fatal(err)
	}
	m.Physical += 600 << 20
	m.Commit = 5120 << 20
	if err := m.Check(2560); err != nil {
		t.Fatal("growth deducted twice", err)
	}
	m.Physical -= m.Growth
	m.Growth = 0
	if err := m.Check(2560); err != nil {
		t.Fatal("resident pages counted twice", err)
	}
	m.Commit = 0
	if n, ok := m.GuestMiB(); !ok || n != 0 || m.Check(2560) == nil {
		t.Fatal("exhausted commit")
	}
	m.Known = false
	if _, ok := m.GuestMiB(); ok {
		t.Fatal("failed sample became a valid budget")
	}
}

func TestProjectMemoryResize(t *testing.T) {
	m := ProjectMemory{Known: true, Total: 32 << 30, Physical: 4608 << 20, Commit: 2560 << 20}
	if err := m.CheckIncrease(512); err != nil {
		t.Fatal(err)
	}
	m.Commit--
	if !errors.Is(m.CheckIncrease(512), ErrProjectMemory) {
		t.Fatal("allowed unaffordable increase")
	}
	m.Known = false
	if !errors.Is(m.CheckIncrease(512), ErrProjectMemory) {
		t.Fatal("unknown resize budget")
	}
}

func TestProjectMemoryManualAndAutomatic(t *testing.T) {
	old := host.MemGiB
	t.Cleanup(func() { host.MemGiB = old })
	host.MemGiB = func() int { return 32 }
	t.Setenv("AGENT_VM_HOST_SHARE", "2")
	m := ProjectMemory{Known: true, Total: 32 << 30, Physical: 16 << 30, Commit: 5120 << 20}
	manual := ResourceAllocation{MemoryGiB: 2.5, CPUs: 1}
	auto := ResourceAllocation{Automatic: true}
	if n, c, err := m.Limits(manual); n != 2560 || c != 1 || err != nil {
		t.Fatal(n, c, err)
	}
	m.Commit--
	if n, _, err := m.Limits(manual); n != 2560 || !errors.Is(err, ErrProjectMemory) {
		t.Fatal(n, err)
	}
	if n, _, err := m.Limits(auto); n != 2048 || err != nil {
		t.Fatal(n, err)
	}
	m.Commit = 16 << 30
	if n, _, err := m.Limits(auto); n != 8192 || err != nil {
		t.Fatal(n, err)
	}
	m.Known = false
	if _, _, err := m.Limits(auto); !errors.Is(err, ErrProjectMemory) {
		t.Fatal(err)
	}
}
