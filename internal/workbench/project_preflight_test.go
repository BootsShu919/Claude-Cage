package workbench

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
	"github.com/Lee-xeo/Claude-Cage/internal/storagepath"
)

func setupStatus(s *Server) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	r.Header.Set(desktopclient.JobInitiatorHeader, desktopclient.JobInitiatorSetup)
	w := httptest.NewRecorder()
	s.status(w, r)
	return w
}

func TestProjectSetupDirectoryRecovery(t *testing.T) {
	s, other := identityPair(t)
	pool := newProjectDirectory(storagepath.PoolRoot(s.profile), "")
	home, _ := os.UserHomeDir()
	dir := filepath.Join(home, "US-Cage-03 - VM")
	prior, err := cage.GetStorageLocation(s.profile)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = cage.MoveStorage(t.Context(), s.profile, dir, prior, nil); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ dir, reason string }{{dir, "虚拟机存储目录"}, {filepath.Join(home, "A"), "项目专属文件夹"}} {
		renamed := filepath.Join(home, "US-Cage-03-VM")
		if err = os.Rename(tc.dir, renamed); err != nil {
			t.Fatal(err)
		}
		w := setupStatus(s)
		if w.Code != 400 || !strings.Contains(w.Body.String(), tc.reason) || strings.Contains(w.Body.String(), home) {
			t.Fatalf("unexpected error: %d %s", w.Code, w.Body)
		}
		if _, err := pool.Controller(filepath.Base(s.profile)); !strings.Contains(storagepath.DirectoryIssue(err), tc.reason) {
			t.Fatalf("missing project picker notice: %v", err)
		}
		if _, err = os.Stat(tc.dir); !os.IsNotExist(err) {
			t.Fatal("status recreated the original directory")
		}
		if w = setupStatus(other); w.Code != 200 {
			t.Fatalf("other project: %d %s", w.Code, w.Body)
		}
		if err = os.Rename(renamed, tc.dir); err != nil {
			t.Fatal(err)
		}
		if w = setupStatus(s); w.Code != 200 {
			t.Fatalf("restored: %d %s", w.Code, w.Body)
		}
	}
}

func TestProjectSetupMemoryPreflight(t *testing.T) {
	s, _ := identityPair(t)
	s.ready = false
	s.origin, s.token, s.session = "http://localhost:17777", strings.Repeat("a", 64), strings.Repeat("b", 64)
	s.account.record = &accountRecord{Version: 1, Username: "Test"}
	sample := cage.ProjectMemory{Total: 32 << 30, Physical: 7 << 30, Commit: 2 << 30, Known: true}
	s.projectMemorySample = func() cage.ProjectMemory { return sample }
	check := func(want string) {
		t.Helper()
		w := setupStatus(s)
		var status struct {
			Issue string `json:"install_memory_issue"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &status) != nil || (want == "" && status.Issue != "") || !strings.Contains(status.Issue, want) || strings.Contains(status.Issue, cage.WindowsManualMemoryHint) {
			t.Fatalf("wanted %q, got %d %s", want, w.Code, w.Body)
		}
	}
	check("系统提交余量不足")
	if w := initializationRequest(s, "install", true); w.Code != 400 || !strings.Contains(w.Body.String(), cage.ErrProjectMemory.Error()) {
		t.Fatalf("install: %d %s", w.Code, w.Body)
	}
	if _, err := os.Stat(filepath.Join(s.profile, "initialization.json")); !os.IsNotExist(err) {
		t.Fatal("rejected installation marked as started")
	}
	sample.Physical, sample.Commit = 2<<30, 5<<30
	check("可用物理内存不足")
	s.setJobForTest(Job{Running: true, Kind: "start"})
	check("")
	s.setJobForTest(Job{})
	sample.Physical, sample.Commit = 6656<<20, 4608<<20
	check("")
	if w := initializationRequest(s, "install", true); w.Code != 200 {
		t.Fatalf("recovered: %d %s", w.Code, w.Body)
	}
}

func TestProjectMemorySettings(t *testing.T) {
	s, _ := identityPair(t)
	allocation := cage.ResourceAllocation{MemoryGiB: 2.5, CPUs: 1}
	if err := writePrivate(cage.ResourceAllocationPath(s.configPath), allocation); err != nil {
		t.Fatal(err)
	}
	s.projectMemorySample = func() cage.ProjectMemory {
		return cage.ProjectMemory{Total: 32 << 30, Physical: 8 << 30, Commit: 4608 << 20, Known: true}
	}
	w := httptest.NewRecorder()
	s.resourceStatus(w, httptest.NewRequest(http.MethodGet, "/api/environment/resources", nil))
	var result struct {
		Memory      float64 `json:"memory_gib"`
		Recommended int64   `json:"recommended_memory_bytes"`
		Error       string  `json:"resource_error"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Memory != 2.5 || result.Recommended != 2<<30 || !strings.Contains(result.Error, "尚缺 512 MiB") {
		t.Fatalf("unexpected resource settings: %d %s", w.Code, w.Body)
	}
}

func TestProjectMemoryLeaseAndReconnect(t *testing.T) {
	s, other := identityPair(t)
	allocation := cage.ResourceAllocation{MemoryGiB: 2.5, CPUs: 1}
	if err := writePrivate(cage.ResourceAllocationPath(s.configPath), allocation); err != nil {
		t.Fatal(err)
	}
	sample := cage.ProjectMemory{Total: 32 << 30, Physical: 8 << 30, Commit: 5120 << 20, Known: true}
	calls := 0
	s.projectMemorySample = func() cage.ProjectMemory { calls++; return sample }
	if err := s.projectMemoryCheck(); err != nil {
		t.Fatal(err)
	}
	// The preview cannot authorize a later launch after another allocation.
	sample.Commit--
	for _, args := range [][]string{{"setup"}, {"vm-start"}, {"vm-start", "--reset"}, {"update-tools"}} {
		if err := s.runCage(args...); !errors.Is(err, cage.ErrProjectMemory) || !strings.Contains(err.Error(), "2560 MiB") {
			t.Fatalf("%v: %v", args, err)
		}
	}
	if calls != 5 {
		t.Fatal("expected fresh samples", calls)
	}
	if a, err := cage.LoadResourceAllocation(s.configPath); err != nil || a != allocation {
		t.Fatal("configuration changed on denial", a, err)
	}
	sample.Commit++
	lock, err := s.projectStartup(false)
	if err != nil {
		t.Fatal(err)
	}
	other.projectMemorySample = func() cage.ProjectMemory { t.Fatal("sampled before lock"); return sample }
	if f, err := other.projectStartup(false); err == nil {
		f.Close()
		t.Fatal("concurrent launch allowed")
	}
	lock.Close()
	if err := os.MkdirAll(s.instanceDir(), 0700); err != nil {
		t.Fatal(err)
	}
	if err := writePrivate(filepath.Join(s.instanceDir(), "cage-running.json"), map[string]int{"pid": os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	sample.Known = false
	before := calls
	f, err := s.projectStartup(false)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if calls != before {
		t.Fatal("reconnect counted an existing VM twice")
	}
}
