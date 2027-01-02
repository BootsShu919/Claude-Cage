package desktopclient

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/remotehost"
	sp "github.com/Lee-xeo/Claude-Cage/internal/storagepath"
)

// Implemented only by the full local desktop entry. Never deserialize a
// controller address, filesystem path or process identity from the browser.
type ProjectDirectory interface {
	Registered() bool
	List() (sp.Catalog, error)
	StatusSnapshot(context.Context) (sp.Catalog, ProjectProbe, error)
	Controller(string) (DesktopLocalController, error)
	Update(string, string, bool, uint64) error
}

var errProjectAccess = errors.New("仅限本机可信窗口管理隔离项目")
var errProjectChanged = errors.New("项目目录或后台身份已变化，请刷新后重试")

func (d *DesktopGateway) checkAccess(in SwitchRequest) error {
	if in.untrusted && (in.ProjectID != "" || d.Active != nil && d.Active.ProjectID != "" || d.Pending != nil && d.Pending.ProjectID != "") {
		return errProjectAccess
	}
	return nil
}

func (d *DesktopGateway) project(id string, rev uint64) (sp.Project, error) {
	if d.Projects != nil && sp.ProjectID(id) {
		c, err := d.Projects.List()
		if err == nil && rev == c.Revision {
			for _, item := range c.Projects {
				if item.ID == id {
					return item, nil
				}
			}
		}
	}
	return sp.Project{}, errProjectChanged
}

func (d *DesktopGateway) resolveProject(id string, rev uint64) (sp.Project, DesktopLocalController, error) {
	item, err := d.project(id, rev)
	if err != nil || item.Archived {
		return item, nil, errProjectChanged
	}
	local, err := d.Projects.Controller(id)
	if err != nil || local == nil {
		return item, nil, errProjectChanged
	}
	return item, local, nil
}

// A session context alone does not detect an idle controller's death. Probe
// the authenticated owner again without comparing mutable job/terminal IDs.
func (t *DesktopTarget) live(ctx context.Context) bool {
	s, err := t.acquire()
	if err != nil {
		return false
	}
	if t.ProjectID == "" {
		return true
	}
	probe, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	if v, ok := t.Local.(interface {
		VerifySession(context.Context, *remotehost.Session) bool
	}); ok {
		return v.VerifySession(probe, s)
	}
	st, err := t.Local.Status(probe)
	return err == nil && st.Known && st.ServiceRunning
}

func (d *DesktopGateway) ready(ctx context.Context, t *DesktopTarget) bool {
	if ctx.Err() != nil {
		return false
	}
	if t.ProjectID != "" {
		if _, _, err := d.resolveProject(t.ProjectID, t.Revision); err != nil {
			return false
		}
	}
	return t.live(ctx)
}

func (t *DesktopTarget) sessionGone() bool {
	if t.ProjectID == "" || t.Session == nil {
		return false
	}
	v, ok := t.Local.(interface {
		SessionGone(*remotehost.Session) bool
	})
	if t.gone.Load() {
		return true
	}
	if ok && v.SessionGone(t.Session) {
		t.gone.Store(true)
		return true
	}
	return false
}

func (t *DesktopTarget) suspend(ctx context.Context) error {
	if t.ProjectID != "" && !t.live(ctx) {
		// An unreachable running controller may still hold an unlocked account.
		// Only skip suspension when the old process is proven gone.
		if t.sessionGone() {
			return nil
		}
		return errors.New("无法确认原项目已锁定，请先恢复后台连接")
	}
	if t.ProjectID == "" && t.state().State != "connected" {
		return nil
	}
	return suspendLocalView(ctx, t)
}

// A probe is scoped to one listing. It cannot connect, stop or release a controller.
type ProjectProbe func(context.Context, string) (DesktopLocalStatus, error)

type ProjectStatus struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Archived bool   `json:"archived,omitempty"`
	DesktopLocalStatus
}
type ProjectBudget struct {
	FreeDisk     *int `json:"free_disk_gib,omitempty"`
	GuestMemory  *int `json:"guest_memory_gib,omitempty"`
	RemainingMiB *int `json:"remaining_memory_mib,omitempty"`
	OverheadMiB  int  `json:"overhead_mib,omitempty"`
	MinDisk      int  `json:"min_disk_gib"`
	MinMemory    int  `json:"min_memory_gib"`
}

type ProjectList struct {
	Budget       *ProjectBudget  `json:"budget,omitempty"`
	Revision     uint64          `json:"revision"`
	ConnectionID string          `json:"connection_id"`
	Active       string          `json:"active_project_id,omitempty"`
	Projects     []ProjectStatus `json:"projects"`
}

func (d *DesktopGateway) ProjectStatus(ctx context.Context) (ProjectList, error) {
	if err := ctx.Err(); err != nil {
		return ProjectList{}, err
	}
	d.Mu.RLock()
	out := ProjectList{ConnectionID: d.Generation}
	if d.Active != nil {
		out.Active = d.Active.ProjectID
	}
	d.Mu.RUnlock()
	c, status, err := d.Projects.StatusSnapshot(ctx)
	if ctx.Err() != nil {
		return ProjectList{}, ctx.Err()
	}
	if err != nil || status == nil {
		return ProjectList{}, errProjectChanged
	}
	out.Revision = c.Revision
	out.Projects = make([]ProjectStatus, 0, len(c.Projects))
	var workers sync.WaitGroup
	queue := make(chan int, len(c.Projects))
	for _, item := range c.Projects {
		if item.Returned {
			continue
		}
		out.Projects = append(out.Projects, ProjectStatus{ID: item.ID, Name: item.Name, Archived: item.Archived})
		if !item.Archived {
			queue <- len(out.Projects) - 1
		}
	}
	close(queue)
	for range min(4, len(queue)) {
		workers.Go(func() {
			for i := range queue {
				if ctx.Err() != nil {
					return
				}
				row := &out.Projects[i]
				probe, cancel := context.WithTimeout(ctx, 3*time.Second)
				st, e := status(probe, row.ID)
				expired := probe.Err() != nil
				cancel()
				if e != nil {
					row.Message = sp.DirectoryIssue(e)
				} else if !expired {
					st.Message = "" // controller diagnostics can contain private paths
					row.DesktopLocalStatus = st
				}
			}
		})
	}
	workers.Wait()
	if err := ctx.Err(); err != nil {
		return ProjectList{}, err
	}
	// Slow controller probes should not age the host memory sample.
	if provider, ok := d.Projects.(interface{ Budget() ProjectBudget }); ok {
		budget := provider.Budget()
		out.Budget = &budget
	}
	// No claims lease across controller I/O. Discard mixed generations,
	// including a restored catalog with the same revision but other grants.
	current, err := d.Projects.List()
	if err != nil || c.Owner != current.Owner || c.Revision != current.Revision ||
		!slices.Equal(c.Projects, current.Projects) || d.checkGeneration(out.ConnectionID) != nil {
		return ProjectList{}, errProjectChanged
	}
	return out, ctx.Err()
}

type projectAction struct {
	ConnectionID string `json:"connection_id"`
	Revision     uint64 `json:"revision"`
	Action       string `json:"action"`
	Name         string `json:"name,omitempty"`
	ControllerID string `json:"controller_id,omitempty"`
}

func (d *DesktopGateway) actProject(ctx context.Context, id string, in projectAction) error {
	d.change.Lock()
	defer d.change.Unlock()
	if err := d.checkGeneration(in.ConnectionID); err != nil {
		return err
	}
	item, err := d.project(id, in.Revision)
	if err != nil {
		return err
	}
	selected := d.Active != nil && d.Active.ProjectID == id
	if d.Pending != nil && (d.Pending.ProjectID == id || selected && in.Action == "stop") {
		return errCandidateChanged
	}
	switch in.Action {
	case "rename":
		item.Name = in.Name
	case "restore":
		if !item.Archived {
			return errProjectChanged
		}
		item.Archived = false
	case "archive", "stop":
		_, local, err := d.resolveProject(id, in.Revision)
		if err != nil {
			return err
		}
		if selected {
			resume := d.freezeView()
			defer resume()
		}
		st, err := local.Status(ctx)
		if err != nil || !st.Known || st.Busy || st.JobRunning {
			return errProjectChanged
		}
		if in.Action == "stop" {
			if !st.ServiceRunning || in.ControllerID == "" || st.ControllerID != in.ControllerID {
				return errProjectChanged
			}
			if st.Locked && (st.Running || st.LiveTerminals > 0) {
				return ErrDesktopLocalLocked
			}
			if err = local.Release(ctx, st, true); err != nil {
				return err
			}
			if selected {
				d.clearSelection()
			}
			return nil
		}
		if selected || st.ServiceRunning || st.Running || st.LiveTerminals != 0 {
			return errProjectChanged
		}
		item.Archived = true
	default:
		return errors.New("未知的项目操作")
	}
	if err = d.Projects.Update(id, item.Name, item.Archived, in.Revision); err != nil {
		return errProjectChanged
	}
	if selected {
		d.Mu.Lock()
		d.Active.ProjectName = item.Name
		d.Active.Revision = in.Revision + 1
		d.Mu.Unlock()
	}
	return nil
}

func (d *DesktopGateway) projectRequest(path string, w http.ResponseWriter, r *http.Request) {
	if path == "project-envs" && r.Method == http.MethodPost {
		d.createProject(w, r)
		return
	}
	if path == "project-envs" && r.Method == http.MethodGet {
		out, err := d.ProjectStatus(r.Context())
		if err != nil {
			http.Error(w, err.Error(), 409)
			return
		}
		JSONReply(w, out)
		return
	}
	parts := strings.Split(path, "/")
	if len(parts) != 3 || parts[2] != "actions" || r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	var in projectAction
	if !ReadJSON(w, r, &in) {
		return
	}
	if err := d.actProject(r.Context(), parts[1], in); err != nil {
		code := 409
		if errors.Is(err, ErrDesktopLocalLocked) {
			code = 423
		}
		http.Error(w, err.Error(), code)
		return
	}
	JSONReply(w, d.Context())
}
