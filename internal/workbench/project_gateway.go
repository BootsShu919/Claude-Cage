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
	"github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/projectenv"
	"github.com/Lee-xeo/Claude-Cage/internal/remotehost"
	"github.com/Lee-xeo/Claude-Cage/internal/storagepath"
)

func projectStartup(profile string, setup bool) (*os.File, error) {
	lease, err := storagepath.StartupLease(profile)
	if err != nil {
		return nil, errors.New("无法取得项目启动锁，请等待其他项目完成安装或启动后重试")
	}
	if err = cage.SampleHostMemory().StartupShortfall(); err != nil {
		lease.Close()
		return nil, err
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
	if memory, ok := cage.SampleHostMemory().GuestGiB(); ok {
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

func (p *projectDirectory) Controller(id string) (desktopclient.DesktopLocalController, error) {
	dir, err := p.Resolve(id)
	if err != nil {
		return nil, err
	}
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
	c, err := desktopclient.OpenController(d.profile)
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
func checkProjectUpdate(root string) error {
	if _, err := os.Stat(root); os.IsNotExist(err) {
		return nil
	}
	if storagepath.PoolRoot(root) != root {
		return nil
	}
	p := newProjectDirectory(root, "")
	c, err := p.List()
	if err != nil {
		return err
	}
	for _, item := range c.Projects {
		if item.Archived {
			continue
		}
		local, err := p.Controller(item.ID)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		st, err := local.Status(ctx)
		cancel()
		if err != nil || !st.Known || st.ServiceRunning || st.Busy || st.Running || st.LiveTerminals > 0 {
			return errors.New("请先确认并停止隔离项目 " + item.Name + "，再更新 Cage")
		}
	}
	return nil
}
