package workbench

import (
	"encoding/json"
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
	sample := cage.HostMemory{Physical: 7 << 30, Commit: 2 << 30, CommitKnown: true}
	s.installMemorySample = func() cage.HostMemory { return sample }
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
	check(cage.WindowsCommitLow)
	if w := initializationRequest(s, "install", true); w.Code != 400 || !strings.Contains(w.Body.String(), cage.WindowsCommitLow) {
		t.Fatalf("install: %d %s", w.Code, w.Body)
	}
	if _, err := os.Stat(filepath.Join(s.profile, "initialization.json")); !os.IsNotExist(err) {
		t.Fatal("rejected installation marked as started")
	}
	sample.Physical, sample.Commit = 2<<30, 5<<30
	check(cage.WindowsStartupMemoryLow)
	s.setJobForTest(Job{Running: true, Kind: "start"})
	check("")
	s.setJobForTest(Job{})
	sample.Physical, sample.Commit = 3<<30, 3<<30
	check("")
	if w := initializationRequest(s, "install", true); w.Code != 200 {
		t.Fatalf("recovered: %d %s", w.Code, w.Body)
	}
}
