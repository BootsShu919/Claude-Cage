package projectenv

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"

	sp "github.com/Lee-xeo/Claude-Cage/internal/storagepath"
)

// Journal paths are private but still re-resolved. A request ID can never
// select another root, clone, directory identity or managed profile.
func (m Migration) receipt(id string) (transferRecord, error) {
	var r transferRecord
	if id != "" && !sp.ValidID(id) {
		return r, ErrConflict
	}
	err := sp.ReadProjectRecord(filepath.Join(m.Root, sp.MigrationPending), &r)
	if os.IsNotExist(err) && id != "" {
		err = sp.ReadProjectRecord(filepath.Join(m.Root, history(id)), &r)
	}
	if err != nil {
		return r, err
	}
	switch r.Phase {
	case "detaching", "detached", "registered", "transferred", "returning", "sealed", "returned":
	default:
		return r, sp.ErrProjectRecovery
	}
	if r.Version != 1 || !sp.ValidID(r.ID) || id != "" && r.ID != id || r.Files == nil || r.PathIndex < 0 || r.GroupIndex < -1 || r.Project != "" && !sp.ProjectID(r.Project) {
		return r, sp.ErrProjectRecovery
	}
	if r.Source != m.Root {
		if _, ok := sp.ReadClone(r.Source); !ok || sp.CloneRoot(r.Source) != m.Root {
			return r, sp.ErrProjectRecovery
		}
	}
	for _, pair := range [][2]string{{m.Root, r.Owner}, {r.Source, r.SourceID}, {r.Workspace, r.WorkspaceID}} {
		key, e := sp.DirectoryID(pair[0])
		if e != nil || key != pair[1] {
			return r, sp.ErrProjectRecovery
		}
	}
	if r.GroupIndex >= 0 {
		g := grantFile{paths: []string{r.Workspace}, groups: []json.RawMessage{r.Group}}
		if _, i, e := g.find(r.Workspace); e != nil || i != 0 {
			return r, sp.ErrProjectRecovery
		}
	}
	return r, nil
}

func changes(before, after map[string]string) []string {
	var diff []string
	for path, hash := range before {
		if v, ok := after[path]; !ok {
			diff = append(diff, "- "+path)
		} else if v != hash {
			diff = append(diff, "M "+path)
		}
	}
	for path := range after {
		if _, ok := before[path]; !ok {
			diff = append(diff, "+ "+path)
		}
	}
	slices.Sort(diff)
	return diff
}

// Undo never replaces business files. First permanently seal the managed
// grant, retaining its VM, credentials, exit and transfers. Then restore only
// the original project, preserving other grants and current preferences.
func (m Migration) Undo(ctx context.Context, id, approval string) (MigrationView, error) {
	var empty MigrationView
	r, err := m.receipt(id)
	if err != nil {
		return empty, err
	}
	if r.Phase == "returned" {
		return r.view(), nil
	}
	// An interrupted P1 publication may already have chosen the project ID.
	// Reconcile it under the directory lease before acquiring controller locks.
	if _, e := os.Lstat(filepath.Join(m.Root, sp.ProjectPending)); !os.IsNotExist(e) {
		lease, e := sp.MigrationLease(m.Root, true)
		if e != nil {
			return empty, e
		}
		var pending sp.Catalog
		e = sp.ReadProjectRecord(filepath.Join(m.Root, sp.ProjectPending), &pending)
		if e == nil && len(pending.Projects) > 0 && pending.Projects[len(pending.Projects)-1].Request == r.ID {
			e = m.recover()
		} else {
			e = sp.ErrProjectRecovery
		}
		lease.Close()
		if e != nil {
			return empty, e
		}
	}
	c, err := m.List()
	if err != nil {
		return empty, err
	}
	wanted := r.Project
	for _, item := range c.Projects {
		if item.Request == r.ID {
			wanted = item.ID
		}
	}
	done, err := m.guard(ctx, wanted)
	if err != nil {
		return empty, err
	}
	defer done()
	r, err = m.receipt(r.ID)
	if err != nil {
		return empty, err
	}
	c, err = m.List()
	if err != nil {
		return empty, err
	}
	index := -1
	for i, item := range c.Projects {
		if item.Request != r.ID {
			continue
		}
		if item.ID != wanted || r.Project != "" && item.ID != r.Project {
			return empty, ErrConflict
		}
		policy, e := sp.ReadPolicy(m.profile(item.ID), c, item)
		if e != nil || policy.Workspace != r.Workspace || policy.DirectoryID != r.WorkspaceID {
			return empty, sp.ErrProjectRecovery
		}
		index = i
		r.Project = item.ID
	}
	if index < 0 && (wanted != "" || r.Project != "") {
		return empty, ErrConflict
	}
	if err = m.checkOther(r.Workspace, r.Source); err != nil {
		return empty, err
	}
	g, err := readGrant(r.Source)
	if err != nil {
		return empty, err
	}
	pi, gi, err := g.find(r.Workspace)
	if err != nil {
		return empty, err
	}
	if pi >= 0 && (gi < 0) != (r.GroupIndex < 0) || gi >= 0 && digest(g.groups[gi]) != digest(r.Group) {
		return empty, errChanged
	}
	files, err := manifest(ctx, r.Workspace)
	if err != nil {
		return empty, err
	}
	v := r.view()
	v.Changes = changes(r.Files, files)
	v.Confirmation = digest([]any{r, files, c.Revision, g.paths, g.groups, g.selected})
	if approval == "" {
		return v, nil
	}
	if approval != v.Confirmation {
		return empty, errChanged
	}
	if index < 0 && r.Phase != "detaching" && r.Phase != "detached" && r.Phase != "returning" && r.Phase != "sealed" {
		return empty, sp.ErrProjectRecovery
	}
	if err = m.checkpointSave(r, "returning"); err != nil {
		return empty, err
	}
	if index >= 0 && !c.Projects[index].Returned {
		c.Projects[index].Archived = true
		c.Projects[index].Returned = true
		c.Revision++
		if err = c.Check(m.Root); err != nil {
			return empty, err
		}
		if err = save(m.Root, sp.ProjectCatalog, c); err != nil {
			return empty, err
		}
	}
	if err = m.checkpointSave(r, "sealed"); err != nil {
		return empty, err
	}
	if pi < 0 {
		g.paths = slices.Insert(g.paths, min(len(g.paths), r.PathIndex), r.Workspace)
		if r.GroupIndex >= 0 {
			g.groups = slices.Insert(g.groups, min(len(g.groups), r.GroupIndex), r.Group)
		}
		if err = g.store(r.Source); err != nil {
			return empty, err
		}
	}
	if r.Selected && g.selected == "" {
		if err = g.selectPath(r.Source, r.Workspace); err != nil {
			return empty, err
		}
	}
	return m.finish(r, "returned")
}
