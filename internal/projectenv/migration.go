package projectenv

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	dc "github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
	"github.com/Lee-xeo/Claude-Cage/internal/durable"
	sp "github.com/Lee-xeo/Claude-Cage/internal/storagepath"
)

// Offline only. The caller verifies VM and proxy ownership under the
// controller locks. No HTTP route accepts a migration path or approval.
type Migration struct {
	Pool
	CheckStopped func(context.Context, string) error
	checkpoint   func(string) error
}

type MigrationView struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Workspace    string   `json:"workspace"`
	Source       string   `json:"source"`
	Phase        string   `json:"phase"`
	Project      string   `json:"project,omitempty"`
	Files        int      `json:"files"`
	Changes      []string `json:"changes,omitempty"`
	Confirmation string   `json:"confirmation,omitempty"`
}

// No workbench settings, proxy data or file contents are journalled.
type transferRecord struct {
	Version                                                                   int
	Owner, SourceID, WorkspaceID, Source, Workspace, Name, ID, Project, Phase string
	Revision                                                                  uint64
	PathIndex, GroupIndex                                                     int
	Group                                                                     json.RawMessage
	Selected                                                                  bool
	Files                                                                     map[string]string
}

var errOffline = errors.New("旧环境、分身或目标后台仍在使用，或无法确认已释放。请保存工作并停止后重试")
var errChanged = errors.New("目录、文件或授权已变化，请重新预览并确认")
var errGrant = errors.New("请选择一个已登记的独立旧项目。请先解除多目录组合、重复授权及重叠挂载")

func digest(v any) string { b, _ := json.Marshal(v); return fmt.Sprintf("%x", sha256.Sum256(b)) }

func manifest(ctx context.Context, dir string) (map[string]string, error) {
	if err := sp.CheckTree(dir); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	out := map[string]string{}
	size := 0
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return sp.ErrProjectBoundary
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		size += len(rel) + 72
		if size > 3<<20 {
			return errors.New("项目清单过大，请拆分后再迁移")
		}
		f, err := root.Open(rel)
		if err != nil {
			return err
		}
		defer f.Close()
		h := sha256.New()
		if _, err = io.Copy(h, f); err != nil {
			return err
		}
		out[rel] = fmt.Sprintf("%x", h.Sum(nil))
		return nil
	})
	return out, err
}

type grantFile struct {
	all      map[string]json.RawMessage
	paths    []string
	groups   []json.RawMessage
	prefs    map[string]json.RawMessage
	selected string
}

func readGrant(profile string) (grantFile, error) {
	var g grantFile
	if err := sp.ReadProjectRecord(filepath.Join(profile, "projects.json"), &g.all); err != nil && !os.IsNotExist(err) {
		return g, err
	}
	if err := sp.ReadProjectRecord(filepath.Join(profile, "workbench.json"), &g.prefs); err != nil && !os.IsNotExist(err) {
		return g, err
	}
	for k, raw := range g.all {
		switch strings.ToLower(k) {
		case "paths":
			if k != "paths" || json.Unmarshal(raw, &g.paths) != nil {
				return g, sp.ErrProjectRecovery
			}
		case "groups":
			if k != "groups" || json.Unmarshal(raw, &g.groups) != nil {
				return g, sp.ErrProjectRecovery
			}
		}
	}
	for k, raw := range g.prefs {
		if strings.EqualFold(k, "workspace") && (k != "workspace" || json.Unmarshal(raw, &g.selected) != nil) {
			return g, sp.ErrProjectRecovery
		}
	}
	return g, nil
}
func (g grantFile) find(work string) (int, int, error) {
	pi, gi := -1, -1
	for i, path := range g.paths {
		if path == work {
			if pi >= 0 {
				return -1, -1, errGrant
			}
			pi = i
		}
	}
	for i, b := range g.groups {
		var group struct {
			Workspace string
			Folders   []string
		}
		if json.Unmarshal(b, &group) != nil || group.Workspace == "" {
			return -1, -1, sp.ErrProjectRecovery
		}
		if group.Workspace == work {
			if gi >= 0 || pi < 0 || len(group.Folders) > 1 || len(group.Folders) == 1 && group.Folders[0] != work {
				return -1, -1, errGrant
			}
			gi = i
		} else if slices.Contains(group.Folders, work) {
			return -1, -1, errGrant
		}
	}
	return pi, gi, nil
}
func (g grantFile) store(profile string) error {
	if g.all == nil {
		g.all = map[string]json.RawMessage{}
	}
	g.all["paths"], _ = json.Marshal(g.paths)
	if g.groups != nil {
		g.all["groups"], _ = json.Marshal(g.groups)
	}
	return save(profile, "projects.json", g.all)
}
func (g grantFile) selectPath(profile, path string) error {
	if g.prefs == nil {
		g.prefs = map[string]json.RawMessage{}
	}
	g.prefs["workspace"], _ = json.Marshal(path)
	return save(profile, "workbench.json", g.prefs)
}

func (m Migration) guard(ctx context.Context, project string) (func(), error) {
	var held []*os.File
	release := func() {
		for _, f := range held {
			dc.UnlockController(f)
			f.Close()
		}
	}
	if m.CheckStopped == nil {
		return nil, errOffline
	}
	if err := m.validate(); err != nil {
		return nil, err
	}
	lease, err := sp.MigrationLease(m.Root, true)
	if err != nil {
		return nil, err
	}
	done := func() { release(); lease.Close() }
	ready := false
	defer func() {
		if !ready {
			done()
		}
	}()
	profiles := []string{m.Root}
	clones, err := sp.ListClones(m.Root)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(filepath.Join(m.Root, "clones"))
	if err != nil && !os.IsNotExist(err) || len(entries) != len(clones) {
		return nil, sp.ErrProjectRecovery
	}
	for _, clone := range clones {
		profiles = append(profiles, filepath.Join(m.Root, "clones", clone.ID))
	}
	if project != "" {
		if !sp.ProjectID(project) {
			return nil, sp.ErrProjectRecovery
		}
		profiles = append(profiles, m.profile(project))
	}
	for _, profile := range profiles {
		if _, err := sp.DirectoryID(profile); err != nil {
			return nil, err
		}
		if dc.ControllerLaunchPending(profile) {
			return nil, errOffline
		}
		lock, err := dc.OpenControllerLock(profile, os.O_RDWR|os.O_CREATE)
		if err != nil {
			return nil, errOffline
		}
		if dc.LockController(lock) != nil {
			lock.Close()
			return nil, errOffline
		}
		held = append(held, lock)
		if err = m.CheckStopped(ctx, profile); err != nil {
			return nil, errOffline
		}
	}
	ready = true
	return done, nil
}

func (r transferRecord) view() MigrationView {
	return MigrationView{ID: r.ID, Name: r.Name, Workspace: r.Workspace, Source: r.Source, Phase: r.Phase, Project: r.Project, Files: len(r.Files)}
}

func (m Migration) prepare(ctx context.Context, work, name string) (transferRecord, error) {
	var r transferRecord
	if _, e := os.Lstat(filepath.Join(m.Root, sp.MigrationPending)); !os.IsNotExist(e) {
		return r, sp.ErrProjectRecovery
	}
	c, err := m.List()
	if err != nil {
		return r, err
	}
	key, err := sp.NewClone(name)
	if err != nil {
		return r, err
	}
	for _, item := range c.Projects {
		existing, _ := sp.NewClone(item.Name)
		if existing.ID == key.ID {
			return r, ErrConflict
		}
	}
	wid, err := sp.DirectoryID(work)
	if err != nil {
		return r, err
	}
	if _, err = (&dc.Endpoint{Profile: m.Root}).ClientProjectRoot(work); err != nil {
		return r, err
	}
	if err = cage.ValidateProfileLimaSocketPaths(m.profile("000000000000")); err != nil {
		return r, err
	}
	owner, err := sp.DirectoryID(m.Root)
	if err != nil {
		return r, err
	}
	r = transferRecord{Version: 1, Owner: owner, Workspace: work, WorkspaceID: wid, Name: key.Name, Phase: "preview", Revision: c.Revision}
	profiles := []string{m.Root}
	clones, err := sp.ListClones(m.Root)
	if err != nil {
		return r, err
	}
	for _, clone := range clones {
		profiles = append(profiles, filepath.Join(m.Root, "clones", clone.ID))
	}
	for _, profile := range profiles {
		g, e := readGrant(profile)
		if e != nil {
			return r, e
		}
		pi, gi, e := g.find(work)
		if e != nil {
			return r, e
		}
		if pi < 0 {
			continue
		}
		if r.Source != "" {
			return r, errGrant
		}
		r.Source, r.PathIndex, r.GroupIndex, r.Selected = profile, pi, gi, g.selected == work
		if gi >= 0 {
			r.Group = g.groups[gi]
		}
		r.SourceID, err = sp.DirectoryID(profile)
		if err != nil {
			return r, err
		}
	}
	if r.Source == "" {
		return r, errGrant
	}
	if err = m.checkOther(work, r.Source); err != nil {
		return r, err
	}
	r.Files, err = manifest(ctx, work)
	if err != nil {
		return r, err
	}
	// A recovered pre-publication failure leaves an audit receipt. Give
	// an identical later attempt a new identifier without removing it.
	r.ID = digest(r)[:32]
	for attempt := 0; ; attempt++ {
		var previous transferRecord
		e := sp.ReadProjectRecord(filepath.Join(m.Root, history(r.ID)), &previous)
		if os.IsNotExist(e) {
			break
		}
		if e != nil || previous.Version != 1 || previous.ID != r.ID || previous.Phase != "returned" || attempt >= 64 {
			return r, sp.ErrProjectRecovery
		}
		r.ID = digest(r)[:32]
	}
	if b, e := json.MarshalIndent(r, "", "  "); e != nil || len(b) > 3500000 {
		return r, sp.ErrProjectRecovery
	}
	return r, nil
}

func (m Migration) checkpointSave(r transferRecord, phase string) error {
	r.Phase = phase
	if err := save(m.Root, sp.MigrationPending, r); err != nil {
		return err
	}
	if m.checkpoint != nil {
		return m.checkpoint(phase)
	}
	return nil
}
func history(id string) string { return "migration-" + id + ".json" }
func (m Migration) finish(r transferRecord, phase string) (MigrationView, error) {
	r.Phase = phase
	if err := save(m.Root, history(r.ID), r); err != nil {
		return r.view(), err
	}
	if err := os.Remove(filepath.Join(m.Root, sp.MigrationPending)); err != nil {
		return r.view(), err
	}
	return r.view(), durable.SyncDir(m.Root)
}

// Move grants only. A lost acknowledgement or interrupted write leaves a
// durable receipt. Inspect/Undo accept both a receipt and an interrupted move.
func (m Migration) Transfer(ctx context.Context, work, name, approval string) (MigrationView, error) {
	var empty MigrationView
	done, err := m.guard(ctx, "")
	if err != nil {
		return empty, err
	}
	defer done()
	r, err := m.prepare(ctx, work, name)
	if err != nil {
		return empty, err
	}
	if approval == "" {
		v := r.view()
		v.Confirmation = digest(r)
		return v, nil
	}
	if approval != digest(r) {
		return empty, errChanged
	}
	if _, err = os.Lstat(filepath.Join(m.Root, history(r.ID))); !os.IsNotExist(err) {
		return empty, ErrConflict
	}
	g, err := readGrant(r.Source)
	if err != nil {
		return empty, err
	}
	pi, gi, e := g.find(work)
	if e != nil || pi != r.PathIndex || gi != r.GroupIndex || r.Selected != (g.selected == work) || gi >= 0 && digest(g.groups[gi]) != digest(r.Group) {
		return empty, errChanged
	}
	if err = m.checkpointSave(r, "detaching"); err != nil {
		return r.view(), err
	}
	if r.Selected {
		if err = g.selectPath(r.Source, ""); err != nil {
			return r.view(), err
		}
	}
	g.paths = slices.Delete(g.paths, r.PathIndex, r.PathIndex+1)
	if r.GroupIndex >= 0 {
		g.groups = slices.Delete(g.groups, r.GroupIndex, r.GroupIndex+1)
	}
	if err = g.store(r.Source); err != nil {
		return r.view(), err
	}
	if err = m.checkpointSave(r, "detached"); err != nil {
		return r.view(), err
	}
	if id, e := sp.DirectoryID(work); e != nil || id != r.WorkspaceID {
		return r.view(), errChanged
	}
	key, _ := sp.NewClone(r.Name)
	item, err := m.createLocked(ctx, CreateRequest{Name: r.Name, Workspace: work, RequestID: r.ID, Revision: r.Revision}, key)
	if err != nil {
		return r.view(), err
	}
	r.Project = item.ID
	if err = m.checkpointSave(r, "registered"); err != nil {
		return r.view(), err
	}
	return m.finish(r, "transferred")
}
