package limaembed

import (
	"errors"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/lima-vm/lima/v2/pkg/limatype"
)

func TestProjectMemoryFinalSize(t *testing.T) {
	m := cage.ProjectMemory{Known: true, Total: 32 << 30, Physical: 8 << 30, Commit: 5120 << 20}
	size := "2560MiB"
	cfg := &limatype.LimaYAML{Memory: &size}
	if err := checkProjectMemory(cfg, m); err != nil {
		t.Fatal(err)
	}
	m.Commit--
	if !errors.Is(checkProjectMemory(cfg, m), cage.ErrProjectMemory) {
		t.Fatal("accepted stale budget")
	}
	m.Commit++
	for _, size = range []string{"4GiB", "0", "invalid"} {
		if !errors.Is(checkProjectMemory(cfg, m), cage.ErrProjectMemory) {
			t.Fatal("accepted", size)
		}
	}
}
