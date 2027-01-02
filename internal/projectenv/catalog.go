// Package projectenv owns the trusted local project catalog. Callers supply
// the desktop's fixed profile root, never a path from an HTTP parameter.
package projectenv

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
	"github.com/Lee-xeo/Claude-Cage/internal/durable"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/paths"
	sp "github.com/Lee-xeo/Claude-Cage/internal/storagepath"
)

type Pool struct{ Root string }
type CreateRequest struct {
	Name, Workspace, RequestID string
	Revision                   uint64
}

var ErrConflict = errors.New("项目目录版本、请求或名称冲突，请刷新后重试")

func (pool Pool) validate() error {
	root := pool.Root
	if !filepath.IsAbs(root) || filepath.Clean(root) != root || filepath.Dir(root) == root || sp.PoolRoot(root) != root {
		return sp.ErrProjectBoundary
	}
	if _, err := sp.DirectoryID(root); err != nil {
		return err
	}
	for dir := filepath.Dir(root); ; dir = filepath.Dir(dir) {
		if sp.Managed(dir) {
			return sp.ErrProjectBoundary
		}
		if _, err := os.Lstat(filepath.Join(dir, sp.ProjectCatalog)); !os.IsNotExist(err) {
			return sp.ErrProjectBoundary
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	return nil
}

// List never activates a workload, reads account secrets or writes to disk.
func (pool Pool) List() (sp.Catalog, error) {
	return pool.list(nil)
}

func (pool Pool) list(policies map[string]sp.Policy) (sp.Catalog, error) {
	if err := pool.validate(); err != nil {
		return sp.Catalog{}, err
	}
	c, err := sp.ReadCatalog(pool.Root)
	if err != nil {
		return sp.Catalog{}, err
	}
	for _, item := range c.Projects {
		p, err := sp.ReadPolicy(pool.profile(item.ID), c, item)
		if err != nil {
			return sp.Catalog{}, err
		}
		if policies != nil && !item.Returned {
			policies[item.ID] = p
		}
	}
	return c, nil
}

func (pool Pool) profile(id string) string { return filepath.Join(pool.Root, "p", id) }

// StatusSnapshot shares verified catalog and storage reads only within one
// refresh. Mutation, selection and controller launch still go through Resolve.
func (pool Pool) StatusSnapshot(ctx context.Context, probe func(context.Context, string, string) (desktopclient.DesktopLocalStatus, error)) (sp.Catalog, desktopclient.ProjectProbe, error) {
	policies := make(map[string]sp.Policy)
	c, err := pool.list(policies)
	if err != nil {
		return sp.Catalog{}, nil, err
	}
	active := make(map[string]sp.Project)
	grantsOK := true
	for _, item := range c.Projects {
		if ctx.Err() != nil {
			return sp.Catalog{}, nil, ctx.Err()
		}
		if item.Returned {
			continue
		}
		// Archived projects retain their workspace until explicitly returned.
		p := policies[item.ID]
		if id, e := sp.DirectoryID(p.Workspace); e != nil || id != p.DirectoryID || !paths.Equal(filepath.Clean(p.Workspace), p.Workspace) {
			grantsOK = false
		}
		if !item.Archived {
			active[item.ID] = item
		}
	}
	check := desktopclient.StatusWorkspaceCheck(pool.Root, c)
	return c, func(ctx context.Context, id string) (desktopclient.DesktopLocalStatus, error) {
		var unknown desktopclient.DesktopLocalStatus
		item, ok := active[id]
		if !ok {
			return unknown, sp.ErrProjectBoundary
		}
		dir := pool.profile(id)
		// Recheck the target just before contacting its private controller.
		p, err := sp.ReadPolicy(dir, c, item)
		if err != nil {
			return unknown, err
		}
		if err = p.Check(dir); err != nil {
			return unknown, err
		}
		if !grantsOK {
			return unknown, sp.ErrProjectRecovery
		}
		for other, policy := range policies {
			if other != id && sp.Overlap(p.Workspace, policy.Workspace) {
				return unknown, sp.ErrProjectBoundary
			}
		}
		if err = check(p.Workspace, dir); err != nil {
			return unknown, err
		}
		if err = ctx.Err(); err != nil {
			return unknown, err
		}
		return probe(ctx, id, dir)
	}, nil
}

func (pool Pool) Resolve(id string) (string, error) {
	if !sp.ProjectID(id) {
		return "", sp.ErrProjectBoundary
	}
	if _, err := pool.List(); err != nil {
		return "", err
	}
	dir := pool.profile(id)
	p, err := sp.ManagedPolicy(dir)
	if sp.DirectoryIssue(err) != "" {
		return "", err
	}
	if err != nil || p.ID != id {
		return "", sp.ErrProjectRecovery
	}
	if _, err = desktopclient.ValidateWorkspace(p.Workspace, dir); err != nil {
		return "", err
	}
	return dir, nil
}

func save(dir, name string, v any) error {
	if err := desktopclient.WritePrivate(filepath.Join(dir, name), v); err != nil {
		return err
	}
	return durable.SyncDir(dir)
}

func (pool Pool) Create(ctx context.Context, req CreateRequest) (sp.Project, error) {
	var empty sp.Project
	if err := pool.validate(); err != nil {
		return empty, err
	}
	if !sp.ValidID(req.RequestID) || !filepath.IsAbs(req.Workspace) {
		return empty, sp.ErrProjectBoundary
	}
	name, err := sp.NewClone(req.Name)
	if err != nil {
		return empty, err
	}
	lease, err := sp.Lease(pool.Root, true)
	if err != nil {
		return empty, err
	}
	defer lease.Close()
	return pool.createLocked(ctx, req, name)
}

func (pool Pool) createLocked(ctx context.Context, req CreateRequest, name sp.Clone) (sp.Project, error) {
	var empty sp.Project
	if err := pool.recover(); err != nil {
		return empty, err
	}
	c, err := pool.List()
	if err != nil {
		return empty, err
	}
	work, err := paths.Resolve(req.Workspace)
	if err != nil || !paths.Equal(filepath.Clean(req.Workspace), work) {
		return empty, sp.ErrProjectBoundary
	}
	for _, item := range c.Projects {
		if item.Request == req.RequestID {
			if item.Returned {
				return empty, ErrConflict
			}
			p, err := sp.ReadPolicy(pool.profile(item.ID), c, item)
			if err == nil && paths.Equal(p.Workspace, work) && item.Name == name.Name {
				return item, nil
			}
			return empty, ErrConflict
		}
	}
	if c.Revision != req.Revision {
		return empty, ErrConflict
	}
	// Includes other projects, moved disks, backups, and the installation.
	work, err = (&desktopclient.Endpoint{Profile: pool.Root}).ClientProjectRoot(work)
	if err != nil {
		return empty, err
	}
	if err = pool.checkLegacy(work); err != nil {
		return empty, err
	}
	pin, e := os.OpenRoot(work)
	if e != nil {
		return empty, e
	}
	defer pin.Close()
	if err = sp.CheckTree(work); err != nil {
		return empty, err
	}
	workspaceID, err := sp.DirectoryID(work)
	if err != nil {
		return empty, err
	}
	if c.Revision == 0 {
		owner, e := sp.DirectoryID(pool.Root)
		if e != nil {
			return empty, e
		}
		c = sp.Catalog{Version: sp.ProjectVersion, Owner: owner}
	}
	var random [6]byte
	if _, err = rand.Read(random[:]); err != nil {
		return empty, err
	}
	item := sp.Project{ID: fmt.Sprintf("%x", random), Name: name.Name, Request: req.RequestID}
	c.Revision++
	c.Projects = append(c.Projects, item)
	if c.Check(pool.Root) != nil {
		return empty, ErrConflict
	}
	dest := pool.profile(item.ID)
	if _, e := os.Lstat(dest); !os.IsNotExist(e) {
		return empty, ErrConflict
	}
	if err = cage.ValidateProfileLimaSocketPaths(dest); err != nil {
		return empty, err
	}
	if err = ctx.Err(); err != nil {
		return empty, err
	}

	parent := filepath.Dir(dest)
	if err = ensureContainer(parent); err != nil {
		return empty, err
	}
	entries, err := os.ReadDir(parent)
	if err != nil || len(entries) != len(c.Projects)-1 {
		return empty, sp.ErrProjectRecovery
	}
	base := sp.ProjectTransfers(pool.Root)
	if err = ensureContainer(base); err != nil {
		return empty, err
	}
	stage := filepath.Join(pool.Root, ".project-"+item.ID)
	if err = os.Mkdir(stage, 0700); err != nil {
		return empty, err
	}
	journaled := false
	defer func() {
		if !journaled {
			os.RemoveAll(stage)
		}
	}()
	if err = host.EnsurePrivateDir(stage); err != nil {
		return empty, err
	}
	transfer := sp.Transfers(dest)
	if err = os.Mkdir(transfer, 0700); err != nil {
		return empty, err
	}
	defer func() {
		if !journaled {
			os.Remove(transfer)
		}
	}()
	if err = host.EnsurePrivateDir(transfer); err != nil {
		return empty, err
	}
	policy := sp.Policy{Marker: sp.Marker{Version: c.Version, Owner: c.Owner, ID: item.ID}, Workspace: work, DirectoryID: workspaceID}
	if policy.ProfileID, err = sp.DirectoryID(stage); err != nil {
		return empty, err
	}
	if policy.TransferID, err = sp.DirectoryID(transfer); err != nil {
		return empty, err
	}
	item.Digest = policy.Digest()
	c.Projects[len(c.Projects)-1] = item
	folders := []string{work}
	grants := map[string]any{"paths": folders, "groups": []any{map[string]any{"workspace": work, "folders": folders}}}
	for file, value := range map[string]any{sp.ProjectMarker: policy.Marker, sp.ProjectPolicy: policy, "projects.json": grants, "environment.json": cage.EnvironmentRecord{Directory: transfer}} {
		if err = save(stage, file, value); err != nil {
			return empty, err
		}
	}
	if err = ctx.Err(); err != nil {
		return empty, err
	}
	if err = save(pool.Root, sp.ProjectPending, c); err != nil {
		_, e := os.Lstat(filepath.Join(pool.Root, sp.ProjectPending))
		journaled = !os.IsNotExist(e)
		return empty, err
	}
	journaled = true
	if err = pool.recover(); err != nil {
		return empty, err
	}
	return item, nil
}

func ensureContainer(base string) error {
	real, err := sp.Physical(base)
	if err != nil || !paths.Equal(real, base) {
		return sp.ErrProjectBoundary
	}
	if _, err = os.Lstat(base); os.IsNotExist(err) {
		return host.EnsurePrivateDir(base)
	}
	if _, err = sp.DirectoryID(base); err != nil {
		return err
	}
	return nil
}

func (pool Pool) Recover() error {
	if err := pool.validate(); err != nil {
		return err
	}
	f, err := sp.Lease(pool.Root, true)
	if err != nil {
		return err
	}
	defer f.Close()
	if err = pool.recover(); err != nil {
		return err
	}
	_, err = pool.List()
	return err
}

// The pending catalog is the roll-forward record. The previous entries must
// be an exact prefix. Never infer ownership from an arbitrary directory.
func (pool Pool) recover() error {
	file := filepath.Join(pool.Root, sp.ProjectPending)
	var next, prev sp.Catalog
	err := sp.ReadProjectRecord(file, &next)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil || next.Check(pool.Root) != nil {
		return sp.ErrProjectRecovery
	}
	err = sp.ReadProjectRecord(filepath.Join(pool.Root, sp.ProjectCatalog), &prev)
	if !os.IsNotExist(err) && (err != nil || prev.Check(pool.Root) != nil) {
		return sp.ErrProjectRecovery
	}
	n := len(next.Projects)
	committed := prev.Revision == next.Revision && slices.Equal(prev.Projects, next.Projects)
	if !committed && (prev.Revision+1 != next.Revision || !slices.Equal(prev.Projects, next.Projects[:n-1])) {
		return sp.ErrProjectRecovery
	}
	item := next.Projects[n-1]
	dest, stage := pool.profile(item.ID), filepath.Join(pool.Root, ".project-"+item.ID)
	if _, err = sp.DirectoryID(filepath.Dir(dest)); err != nil {
		return err
	}
	_, s := os.Lstat(stage)
	_, d := os.Lstat(dest)
	if s == nil && os.IsNotExist(d) && !committed {
		if _, err = sp.ReadPolicy(stage, next, item); err != nil {
			return err
		}
		if err = os.Rename(stage, dest); err != nil {
			return err
		}
	} else if !os.IsNotExist(s) || d != nil {
		return sp.ErrProjectRecovery
	}
	entries, err := os.ReadDir(filepath.Dir(dest))
	if err != nil || len(entries) != n {
		return sp.ErrProjectRecovery
	}
	for _, record := range next.Projects {
		dir := pool.profile(record.ID)
		p, e := sp.ReadPolicy(dir, next, record)
		if e != nil {
			return e
		}
		if record.ID == item.ID {
			if err = sp.CheckTree(p.Workspace); err != nil {
				return err
			}
			if err = p.Check(dir); err != nil {
				return err
			}
			if err = pool.checkLegacy(p.Workspace); err != nil {
				return err
			}
		}
	}
	if err = durable.SyncDir(filepath.Dir(dest)); err != nil {
		return err
	}
	if !committed {
		if err = save(pool.Root, sp.ProjectCatalog, next); err != nil {
			return err
		}
	}
	if err = os.Remove(file); err != nil {
		return err
	}
	return durable.SyncDir(pool.Root)
}

// Metadata changes replace only the index. An archive keeps all its claims.
// The gateway must stop the workload before archiving.
func (pool Pool) Update(id, name string, archived bool, revision uint64) error {
	if err := pool.validate(); err != nil {
		return err
	}
	lease, err := sp.Lease(pool.Root, true)
	if err != nil {
		return err
	}
	defer lease.Close()
	c, err := pool.List()
	if err != nil {
		return err
	}
	if c.Revision != revision {
		return ErrConflict
	}
	for i, item := range c.Projects {
		if item.ID != id {
			continue
		}
		if item.Returned {
			return ErrConflict
		}
		if item.Archived != archived {
			lock, e := desktopclient.OpenControllerLock(pool.profile(id), os.O_RDWR|os.O_CREATE)
			if e != nil {
				return e
			}
			defer lock.Close()
			if desktopclient.LockController(lock) != nil {
				return ErrConflict
			}
		}
		c.Projects[i].Name = name
		c.Projects[i].Archived = archived
		c.Revision++
		if c.Check(pool.Root) != nil {
			return ErrConflict
		}
		return save(pool.Root, sp.ProjectCatalog, c)
	}
	return ErrConflict
}
