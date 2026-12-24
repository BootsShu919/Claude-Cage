package workbench

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	dc "github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
	sp "github.com/Lee-xeo/Claude-Cage/internal/storagepath"
)

type gatewayPool struct {
	sp.Catalog
	locals map[string]*gatewayLocalFixture
}

func (p *gatewayPool) Registered() bool          { return true }
func (p *gatewayPool) List() (sp.Catalog, error) { return p.Catalog, nil }
func (p *gatewayPool) Controller(id string) (dc.DesktopLocalController, error) {
	if f := p.locals[id]; f != nil {
		return f, nil
	}
	return nil, sp.ErrProjectBoundary
}
func (p *gatewayPool) Update(string, string, bool, uint64) error {
	return errors.New("unexpected write")
}

func TestProjectGatewayBackgroundJob(t *testing.T) {
	s, ordinary := gatewayFixture(t)
	d := s.remote.Desktop
	const a = "aaaaaaaaaaaa"
	const b = "bbbbbbbbbbbb"
	pool := &gatewayPool{Catalog: sp.Catalog{Revision: 1, Projects: []sp.Project{{ID: a, Name: "A"}, {ID: b, Name: "B"}}}, locals: map[string]*gatewayLocalFixture{}}
	d.Projects = pool
	controller := testServer(t)
	defer controller.jobs.close()
	var refuse, drop atomic.Bool
	for _, id := range []string{a, b} {
		f := &gatewayLocalFixture{status: DesktopLocalStatus{Known: true, Available: true, ServiceRunning: true, Locked: true, ControllerID: id}}
		pool.locals[id] = f
		f.endpoint = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/account/suspend" {
				if refuse.Load() {
					http.Error(w, "refused", 500)
					return
				}
				f.suspended.Add(1)
				if id == a {
					r.SetPathValue("action", "suspend")
					controller.accountAction(w, r)
				}
				if drop.Load() {
					d.Mu.RLock()
					d.Pending.Cancel()
					d.Mu.RUnlock()
				}
				return
			}
			f.commands.Add(1)
			_, _ = w.Write([]byte(id))
		}))
		t.Cleanup(f.endpoint.Close)
	}
	prepare := func(id string) dc.SwitchRequest {
		t.Helper()
		gen := d.Context().ConnectionID
		c, err := d.Prepare(dc.SwitchRequest{Mode: "local", ConnectionID: gen, ProjectID: id, Revision: pool.Revision})
		if err != nil {
			t.Fatal(err)
		}
		candidateState(t, d, "connected")
		return dc.SwitchRequest{ConnectionID: gen, CandidateID: c.ID}
	}
	commit := func(in dc.SwitchRequest) {
		t.Helper()
		if err := d.Commit(t.Context(), in); err != nil {
			t.Fatal(err)
		}
	}
	route := func(gen string, trusted bool) string {
		t.Helper()
		r := httptest.NewRequest("GET", s.origin+"/api/status", nil)
		r.AddCookie(&http.Cookie{Name: s.cookieName(), Value: s.session})
		if trusted {
			r.AddCookie(&http.Cookie{Name: s.cookieName() + "-desktop", Value: dc.TrustedViewProof(s.token)})
		}
		r.Header.Set(dc.ConnectionHeader, gen)
		w := httptest.NewRecorder()
		s.handler().ServeHTTP(w, r)
		if w.Code == 409 || w.Code == 403 {
			return ""
		}
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	ordinaryID := chooseLocal(t, d, d.Generation)
	commit(prepare(a))
	old := d.Context().ConnectionID
	if ordinary.suspended.Load() != 1 || route(ordinaryID, true) != "" || route(old, false) != "" || route(old, true) != a {
		t.Fatal("ordinary to A routing")
	}
	// Use the real controller job manager, operation lock and account
	// suspension handler. Only the payload is simulated.
	progress := make(chan int)
	finish := make(chan struct{})
	job, err := controller.jobs.submit(&controller.op, "start", 0, nil, nil, func() error {
		task := controller.operationContext()
		for n := 1; ; n++ {
			select {
			case <-task.Done():
				return task.Err()
			case <-finish:
				return nil
			case progress <- n:
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	step := func(n int) {
		t.Helper()
		select {
		case got := <-progress:
			snapshot := controller.jobs.snapshot()
			if snapshot.ID != job.ID || !snapshot.Running || got != n {
				t.Fatal("task restarted")
			}
		case <-time.After(time.Second):
			t.Fatal("task stalled")
		}
	}
	f := pool.locals[a]
	f.status.Busy = true
	f.status.JobRunning = true
	f.release = func(DesktopLocalStatus, bool) error {
		controller.jobs.cancelRunning()
		return errors.New("unexpected stop A")
	}
	step(1)
	for _, failure := range []string{"catalog", "suspend", "lost"} {
		in := prepare(b)
		switch failure {
		case "catalog":
			pool.Revision++
		case "suspend":
			refuse.Store(true)
		case "lost":
			drop.Store(true)
		}
		if d.Commit(t.Context(), in) == nil || route(old, true) != a {
			t.Fatal("failed commit replaced A", failure)
		}
		refuse.Store(false)
		drop.Store(false)
		if err := d.CancelCandidate(in); err != nil {
			t.Fatal(err)
		}
	}
	commit(prepare(b))
	current := d.Context().ConnectionID
	if route(old, true) != "" || route(current, true) != b || f.suspended.Load() != 2 {
		t.Fatal("A to B routing")
	}
	if _, unlocked := controller.account.access(); unlocked {
		t.Fatal("A stayed unlocked")
	}
	step(2)
	if _, err := d.Prepare(dc.SwitchRequest{Mode: "local", ConnectionID: current, ProjectID: b, Revision: pool.Revision}); err == nil {
		t.Fatal("duplicate B")
	}
	commit(prepare(a))
	if route(old, true) != "" || route(current, true) != "" || route(d.Context().ConnectionID, true) != a {
		t.Fatal("A reused old view")
	}
	bg := pool.locals[b]
	bg.status.Running = true
	bg.status.Locked = true
	bg.release = func(st DesktopLocalStatus, stop bool) error {
		if !stop || st.ControllerID != b {
			t.Error("wrong stop")
		}
		bg.status = DesktopLocalStatus{Known: true}
		return nil
	}
	action := func(id string) int {
		gen := d.Context().ConnectionID
		body := `{"connection_id":"` + gen + `","action":"stop","revision":2,"controller_id":"` + id + `"}`
		r := httptest.NewRequest("POST", s.origin+"/api/client/project-envs/"+id+"/actions", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", s.origin)
		r.AddCookie(&http.Cookie{Name: s.cookieName(), Value: s.session})
		r.AddCookie(&http.Cookie{Name: s.cookieName() + "-desktop", Value: dc.TrustedViewProof(s.token)})
		w := httptest.NewRecorder()
		s.handler().ServeHTTP(w, r)
		return w.Code
	}
	if action(a) != 409 || action(b) != 423 {
		t.Fatal("busy or locked project stopped")
	}
	bg.status.Locked = false
	if action(b) != 200 || d.Context().ProjectID != a || bg.status.ServiceRunning {
		t.Fatal("independent stop failed")
	}
	step(3)
	d.Close()
	step(4)
	close(finish)
	wait, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	controller.jobs.wait(wait, job.ID)
	if got := controller.jobs.snapshot(); got.Running || got.Canceled || got.Error != "" {
		t.Fatal("background operation failed")
	}
}

func TestProjectGatewayStartupLease(t *testing.T) {
	root := t.TempDir()
	for _, id := range []string{"aaaaaaaaaaaa", "bbbbbbbbbbbb"} {
		if err := os.MkdirAll(filepath.Join(root, "p", id), 0700); err != nil {
			t.Fatal(err)
		}
	}
	first, err := sp.StartupLease(filepath.Join(root, "p", "aaaaaaaaaaaa"))
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if other, err := sp.StartupLease(filepath.Join(root, "p", "bbbbbbbbbbbb")); err == nil {
		other.Close()
		t.Fatal("competing startup admitted")
	}
}
