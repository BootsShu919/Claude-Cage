package workbench

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/containerenv"
	"github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
	"github.com/Lee-xeo/Claude-Cage/internal/projectenv"
	"github.com/Lee-xeo/Claude-Cage/internal/remotehost"
	"github.com/Lee-xeo/Claude-Cage/internal/storagepath"
)

func (s *Server) projectStartup(setup bool) (*os.File, error) {
	profile := s.profile
	lease, err := storagepath.StartupLease(profile)
	if err != nil {
		return nil, errors.New("无法取得项目启动锁，请等待其他项目完成安装或启动后重试")
	}
	if !s.vmRunning() {
		if err = s.projectMemoryCheck(); err != nil {
			lease.Close()
			return nil, err
		}
	}
	dir := profile
	record, err := storagepath.ReadRecord(profile)
	if err != nil {
		lease.Close()
		return nil, err
	}
	if record.Directory != "" {
		dir = record.Directory
	}
	minimum := 1
	if setup {
		minimum = cage.MinDiskGiB
	}
	if free, ok := host.FreeGiB(dir); ok && free < minimum {
		lease.Close()
		return nil, fmt.Errorf("项目磁盘剩余 %d GiB，启动至少需要 %d GiB", free, minimum)
	}
	return lease, nil
}

type projectDirectory struct {
	projectenv.Pool
	exe         string
	mu          sync.Mutex
	controllers map[string]*desktopLocal
}

func (p *projectDirectory) CreateProject(ctx context.Context, name, dir, request string, rev uint64) (storagepath.Project, error) {
	return p.Create(ctx, projectenv.CreateRequest{Name: name, Workspace: dir, RequestID: request, Revision: rev})
}

// Report the default VM volume only. Capacity is rechecked on the
// selected storage volume under the startup lease before installation.
func (p *projectDirectory) Budget() desktopclient.ProjectBudget {
	b := desktopclient.ProjectBudget{MinDisk: cage.MinDiskGiB, MinMemory: cage.MinGuestMemoryGiB}
	if disk, ok := host.FreeGiB(p.Root); ok {
		b.FreeDisk = &disk
	}
	if remaining, overhead, ok := cage.SampleProjectMemory().StartupBudgetMiB(); ok {
		b.RemainingMiB, b.OverheadMiB = &remaining, overhead
		memory := max(0, remaining-overhead) / 1024
		b.GuestMemory = &memory
	}
	return b
}

func (p *projectDirectory) Registered() bool {
	_, err := os.Lstat(filepath.Join(p.Root, storagepath.ProjectCatalog))
	return !os.IsNotExist(err)
}

func newProjectDirectory(root, exe string) *projectDirectory {
	return &projectDirectory{Pool: projectenv.Pool{Root: root}, exe: exe, controllers: make(map[string]*desktopLocal)}
}

func (p *projectDirectory) StatusSnapshot(ctx context.Context) (storagepath.Catalog, desktopclient.ProjectProbe, error) {
	return p.Pool.StatusSnapshot(ctx, func(ctx context.Context, id, dir string) (desktopclient.DesktopLocalStatus, error) {
		local, err := p.controller(id, dir)
		if err != nil {
			return desktopclient.DesktopLocalStatus{}, err
		}
		return local.Status(ctx)
	})
}

func (p *projectDirectory) Controller(id string) (desktopclient.DesktopLocalController, error) {
	dir, err := p.Resolve(id)
	if err != nil {
		return nil, err
	}
	return p.controller(id, dir)
}

func (p *projectDirectory) controller(id, dir string) (*desktopLocal, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if c := p.controllers[id]; c != nil {
		if dir != c.profile {
			return nil, storagepath.ErrProjectRecovery
		}
		return c, nil
	}
	c := &desktopLocal{profile: dir, config: filepath.Join(dir, "config.json"), executable: p.exe, managed: true}
	p.controllers[id] = c
	return c, nil
}

type sessionOwnerKey struct{}
type sessionOwner struct {
	pid int
	id  string
}

func (d *desktopLocal) VerifySession(ctx context.Context, s *remotehost.Session) bool {
	owner, ok := s.Context.Value(sessionOwnerKey{}).(sessionOwner)
	if !ok {
		return false
	}
	c, err := d.openController()
	if err != nil {
		return false
	}
	defer c.Close()
	if c.Record.PID != owner.pid || c.Origin != s.Origin {
		return false
	}
	st, err := localControl(c, ctx, "status", desktopLocalRequest{})
	return err == nil && st.Known && st.OwnerID == owner.id && st.InstanceID == s.Manifest.InstanceID
}
func (d *desktopLocal) SessionGone(s *remotehost.Session) bool {
	owner, ok := s.Context.Value(sessionOwnerKey{}).(sessionOwner)
	if !ok || owner.pid <= 0 || host.ProcessExists(owner.pid) {
		return false
	}
	d.probe.Lock()
	defer d.probe.Unlock()
	// Access denied can also look like a dead PID. Require a free lock or
	// a replacement private record before treating this view as gone.
	if desktopclient.ControllerLockFree(d.profile) {
		return true
	}
	c, err := desktopclient.OpenController(d.profile)
	if err != nil {
		return false
	}
	defer c.Close()
	return c.Record.PID != owner.pid && localControllerID(c.Record.Token) != owner.id
}

// Updating the installed executable never grants permission to stop other
// projects. Check both before touching the ordinary workload and after the
// gateway has stopped accepting new selections.
func checkProjectUpdate(root string, releaseIdle bool) error {
	if _, err := os.Stat(root); os.IsNotExist(err) {
		return nil
	}
	root = storagepath.PoolRoot(root)
	lease, err := storagepath.Lease(root, false)
	if err != nil {
		return err
	}
	defer lease.Close()
	p := newProjectDirectory(root, "")
	c, err := p.List()
	if err != nil {
		return err
	}
	for _, item := range c.Projects {
		if item.Archived {
			profile := filepath.Join(root, "p", item.ID)
			if !desktopclient.ControllerLockFree(profile) || desktopclient.ControllerLaunchPending(profile) || migrationStopped(context.Background(), profile) != nil {
				return errors.New("归档项目仍在运行或无法确认状态，请先检查后再更新 Cage")
			}
			continue
		}
		local, err := p.Controller(item.ID)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		st, err := local.Status(ctx)
		if err == nil && st.Known && st.ServiceRunning && !st.Busy && !st.Running && st.LiveTerminals == 0 && releaseIdle {
			// A window can reconnect to a stopped project during shutdown.
			// Only after the gateway exits, release the exact idle snapshot.
			// Stop=false also refuses any workload admitted in the meantime.
			entry := filepath.Dir(desktopclient.DesktopConfigPath(filepath.Join(root, "config.json")))
			if desktopclient.ControllerLockFree(entry) && !desktopclient.ControllerLaunchPending(entry) {
				if err = local.Release(ctx, st, false); err == nil {
					st, err = local.Status(ctx)
				}
			}
		}
		cancel()
		if err != nil || !st.Known || releaseIdle && st.ServiceRunning || st.Busy || st.Running || st.LiveTerminals > 0 {
			return errors.New("请先确认并停止隔离项目 " + item.Name + "，再更新 Cage")
		}
	}
	return nil
}

func migrationStopped(ctx context.Context, profile string) error {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	if containerenv.Configured(profile) {
		return storagepath.ErrProjectBoundary
	}
	if _, e := os.Lstat(filepath.Join(profile, storagepath.PendingFile)); !os.IsNotExist(e) {
		return storagepath.ErrProjectRecovery
	}
	running, e := controllerVMState(profile)
	if e != nil || running {
		return storagepath.ErrProjectBoundary
	}
	// A driver or hostagent may outlive its controller, even if the
	// owner's running record went away mid-shutdown.
	state := storagepath.Anchor(profile)
	instances, err := cage.RunningRecordPaths(filepath.Join(state, "lima"))
	if err != nil {
		return err
	}
	for _, file := range instances {
		active, _, err := cage.InstanceOwnerRunning(state, filepath.Base(filepath.Dir(file)))
		if err != nil || active {
			return storagepath.ErrProjectBoundary
		}
	}
	return managedproxy.ConfirmStopped(ctx, profile)
}

func MigrateProject(ctx context.Context, root string, args []string) (projectenv.MigrationView, error) {
	m := projectenv.Migration{Pool: projectenv.Pool{Root: root}, CheckStopped: migrationStopped}
	switch {
	case len(args) == 3 && args[0] == "preview":
		return m.Transfer(ctx, args[1], args[2], "")
	case len(args) == 4 && args[0] == "apply" && len(args[3]) == 64:
		return m.Transfer(ctx, args[1], args[2], args[3])
	case len(args) == 1 && args[0] == "pending":
		return m.Undo(ctx, "", "")
	case len(args) == 2 && args[0] == "changes":
		return m.Undo(ctx, args[1], "")
	case len(args) == 3 && args[0] == "undo" && len(args[2]) == 64:
		return m.Undo(ctx, args[1], args[2])
	}
	return projectenv.MigrationView{}, errors.New("project-migrate preview DIR NAME | apply DIR NAME CONFIRMATION | pending | changes ID | undo ID CONFIRMATION")
}
