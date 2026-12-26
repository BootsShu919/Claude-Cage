package storagepath

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Lee-xeo/Claude-Cage/internal/paths"
)

const (
	MigrationPending = "project-migration.json"
	ProjectCatalog   = "project-catalog.json"
	ProjectPending   = "project-pending.json"
	ProjectMarker    = "managed-project.json"
	ProjectPolicy    = "project-policy.json"
	ProjectVersion   = 1
)

var (
	ErrProjectRecovery = errors.New("隔离项目登记不完整、版本不兼容或目录身份已改变，请恢复后再试")
	ErrProjectBoundary = errors.New("目录与隔离项目授权冲突，拒绝共享或迁移")
)

// Keep recovery checks compatible without exposing local paths in diagnostics.
type directoryRecovery string

func (e directoryRecovery) Error() string { return string(e) }
func (directoryRecovery) Unwrap() error   { return ErrProjectRecovery }

// DirectoryIssue returns only fixed, path-free messages suitable for the project picker.
func DirectoryIssue(err error) string {
	issue, _ := err.(directoryRecovery)
	return string(issue)
}

type Project struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Request  string `json:"request"`
	Digest   string `json:"digest"`
	Archived bool   `json:"archived,omitempty"`
	Returned bool   `json:"returned,omitempty"` // permanently sealed after returning a workspace
}

type Catalog struct {
	Version  int       `json:"version"`
	Owner    string    `json:"owner"`
	Revision uint64    `json:"revision"`
	Projects []Project `json:"projects"`
}

type Marker struct {
	Version int    `json:"version"`
	Owner   string `json:"owner"`
	ID      string `json:"id"`
}

type Policy struct {
	Marker
	Workspace   string `json:"workspace"`
	DirectoryID string `json:"directory_id"`
	TransferID  string `json:"transfer_id"`
	ProfileID   string `json:"profile_id"`
}

func (p Policy) Digest() string {
	b, _ := json.Marshal(p)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

func ProjectID(id string) bool { return len(id) == 12 && strings.Trim(id, "0123456789abcdef") == "" }

func present(path string) bool {
	_, e := os.Lstat(path)
	return !os.IsNotExist(e)
}

// A lost or broken marker must never turn a project into an ordinary profile.
func Managed(profile string) bool {
	parent := filepath.Dir(profile)
	return strings.EqualFold(filepath.Base(parent), "p") && (ProjectID(strings.ToLower(filepath.Base(profile))) || present(filepath.Join(filepath.Dir(parent), ProjectCatalog))) ||
		present(filepath.Join(profile, ProjectMarker)) || present(filepath.Join(profile, ProjectPolicy))
}

func PoolRoot(profile string) string {
	if Managed(profile) {
		return filepath.Dir(filepath.Dir(profile))
	}
	return CloneRoot(profile)
}

func ReadProjectRecord(path string, out any) error {
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || st.Size() > 4<<20 {
		return ErrProjectRecovery
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if !strings.HasPrefix(strings.TrimSpace(string(b)), "{") || json.Unmarshal(b, out) != nil {
		return ErrProjectRecovery
	}
	return nil
}

func DirectoryID(dir string) (string, error) {
	if !filepath.IsAbs(dir) || !realDirectory(dir) {
		return "", ErrProjectRecovery
	}
	resolved, err := paths.Resolve(dir)
	if err != nil || !paths.Equal(filepath.Clean(dir), resolved) {
		return "", ErrProjectRecovery
	}
	return fileID(resolved)
}

func (c Catalog) Check(root string) error {
	owner, err := DirectoryID(root)
	if err != nil || c.Version != ProjectVersion || c.Revision == 0 || c.Owner != owner || len(c.Projects) == 0 {
		return ErrProjectRecovery
	}
	ids, names, requests := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, item := range c.Projects {
		key, err := NewClone(item.Name)
		if item.Returned && !item.Archived || err != nil || key.Name != item.Name || names[key.ID] || !ProjectID(item.ID) || ids[item.ID] || !ValidID(item.Request) || requests[item.Request] {
			return ErrProjectRecovery
		}
		names[key.ID], ids[item.ID], requests[item.Request] = true, true, true
	}
	return nil
}

// ReadCatalog also checks the inverse mapping. A directory that has fallen
// out of the index still owns its grants until recovery proves otherwise.
func ReadCatalog(root string) (Catalog, error) {
	var c Catalog
	if present(filepath.Join(root, ProjectPending)) {
		return c, ErrProjectRecovery
	}
	err := ReadProjectRecord(filepath.Join(root, ProjectCatalog), &c)
	dir := filepath.Join(root, "p")
	if os.IsNotExist(err) {
		if !present(dir) {
			return c, nil
		}
		entries, e := os.ReadDir(dir)
		if e != nil {
			return c, ErrProjectRecovery
		}
		for _, d := range entries {
			if ProjectID(strings.ToLower(d.Name())) || present(filepath.Join(dir, d.Name(), ProjectMarker)) {
				return c, ErrProjectRecovery
			}
		}
		return c, nil
	}
	if err != nil || c.Check(root) != nil || !realDirectory(dir) {
		return c, ErrProjectRecovery
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != len(c.Projects) {
		return c, ErrProjectRecovery
	}
	for _, item := range c.Projects {
		if !realDirectory(filepath.Join(dir, item.ID)) {
			return c, ErrProjectRecovery
		}
	}
	return c, nil
}

func ReadPolicy(profile string, c Catalog, item Project) (Policy, error) {
	var m Marker
	var p Policy
	if ReadProjectRecord(filepath.Join(profile, ProjectMarker), &m) != nil ||
		m != (Marker{ProjectVersion, c.Owner, item.ID}) ||
		ReadProjectRecord(filepath.Join(profile, ProjectPolicy), &p) != nil || p.Marker != m ||
		!filepath.IsAbs(p.Workspace) || p.DirectoryID == "" || p.TransferID == "" || p.Digest() != item.Digest {
		return p, ErrProjectRecovery
	}
	id, err := DirectoryID(profile)
	if err != nil || id != p.ProfileID {
		return p, ErrProjectRecovery
	}
	return p, nil
}

// Check the mutable projections too, before a workload can restore even its
// first share. The policy is authoritative, never the last selected folder.
func (p Policy) Check(profile string) error {
	id, e := DirectoryID(p.Workspace)
	if e != nil || id != p.DirectoryID {
		return directoryRecovery("项目专属文件夹无法访问或身份已变。请把原文件夹恢复到登记位置，勿新建同名文件夹。")
	}
	if !present(filepath.Join(profile, PendingFile)) {
		record, e := ReadRecord(profile)
		if e != nil {
			return e
		}
		// A state junction is valid only for the location committed by a cold move.
		expected := Anchor(profile)
		if record.Directory != "" {
			expected = filepath.Join(record.Directory, "state")
		}
		if present(Anchor(profile)) {
			physical, e := Physical(Anchor(profile))
			if e != nil || !paths.Equal(physical, expected) {
				return directoryRecovery("虚拟机存储目录或链接异常。请接回原磁盘，若已改名或移动，请将原文件夹恢复到登记位置，勿新建同名文件夹。")
			}
			if lima, e := Physical(filepath.Join(physical, "lima")); e != nil || !paths.Equal(lima, filepath.Join(physical, "lima")) {
				return directoryRecovery("虚拟机磁盘目录或链接异常，请恢复原存储目录结构后重试。")
			}
		}
	}
	transfer := Transfers(profile)
	id, e = DirectoryID(transfer)
	if e != nil || id != p.TransferID {
		return directoryRecovery("项目下载目录无法访问或身份已变。请把原文件夹恢复到登记位置，勿新建同名文件夹。")
	}
	var env struct {
		Directory string
		Identity  string `json:"identity_directory"`
	}
	if ReadProjectRecord(filepath.Join(profile, "environment.json"), &env) != nil || env.Directory != transfer || env.Identity != "" {
		return ErrProjectRecovery
	}
	var prefs struct{ Workspace string }
	if e := ReadProjectRecord(filepath.Join(profile, "workbench.json"), &prefs); !os.IsNotExist(e) && (e != nil || prefs.Workspace != p.Workspace) {
		return ErrProjectRecovery
	}
	var grants struct {
		Paths  []string
		Groups []struct {
			Workspace string
			Folders   []string
		}
	}
	if ReadProjectRecord(filepath.Join(profile, "projects.json"), &grants) != nil || len(grants.Paths) != 1 || grants.Paths[0] != p.Workspace || len(grants.Groups) != 1 || grants.Groups[0].Workspace != p.Workspace || len(grants.Groups[0].Folders) != 1 || grants.Groups[0].Folders[0] != p.Workspace {
		return ErrProjectRecovery
	}
	return nil
}

func ManagedPolicy(profile string) (Policy, error) {
	if !Managed(profile) {
		return Policy{}, nil
	}
	root := PoolRoot(profile)
	c, err := ReadCatalog(root)
	if err != nil {
		return Policy{}, err
	}
	for _, item := range c.Projects {
		if profile == filepath.Join(root, "p", item.ID) && !item.Archived {
			p, err := ReadPolicy(profile, c, item)
			if err != nil {
				return p, err
			}
			return p, p.Check(profile)
		}
	}
	return Policy{}, ErrProjectRecovery
}

// Include managed workspaces, transfers, moved disks and retained backups in
// the existing CLI and desktop private path set. Only the owner gets its grant.
func projectPrivate(profile, root string) ([]string, error) {
	c, err := ReadCatalog(root)
	if err != nil {
		return nil, err
	}
	var dirs []string
	own := false
	for _, item := range c.Projects {
		other := filepath.Join(root, "p", item.ID)
		p, err := ReadPolicy(other, c, item)
		if err != nil {
			return nil, err
		}
		if profile == other {
			if item.Archived || p.Check(profile) != nil {
				return nil, ErrProjectRecovery
			}
			own = true
			continue
		}
		if !item.Returned {
			if id, e := DirectoryID(p.Workspace); e != nil || id != p.DirectoryID {
				return nil, ErrProjectRecovery
			}
			dirs = append(dirs, p.Workspace)
		}
		extra, err := StorageCopies(other)
		if err != nil {
			return nil, err
		}
		dirs = append(dirs, Transfers(other))
		dirs = append(dirs, extra...)
	}
	if Managed(profile) && !own {
		return nil, ErrProjectRecovery
	}
	if len(c.Projects) > 0 && !own {
		dirs = append(dirs, ProjectTransfers(root))
	}
	return dirs, nil
}
