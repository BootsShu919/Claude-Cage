// Package storagepath describes private storage locations and their journal.
// File sharing checks these paths even when no local workload runtime is linked.
package storagepath

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/Lee-xeo/Claude-Cage/internal/paths"
)

type Record struct {
	Directory string   `json:"directory"`
	ID        string   `json:"id"`
	Backups   []string `json:"backups,omitempty"`
}

const LocationFile = "environment-storage.json"

const PendingFile = "environment-storage-pending.json"

type Move struct {
	Next Record
	// Previous anchor is retained when the old storage is a directory.
	// If it was a link, only the link is discarded after commit.
	PreviousCustom bool
	Runtime        string     `json:",omitempty"`
	Transition     Transition `json:",omitempty"`
}

func ReadRecord(profile string) (Record, error) {
	var r Record
	b, err := os.ReadFile(filepath.Join(profile, LocationFile))
	if errors.Is(err, os.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return r, err
	}
	if err = json.Unmarshal(b, &r); err != nil || !filepath.IsAbs(r.Directory) || !ValidID(r.ID) {
		return Record{}, errors.New("Cage 环境存储配置损坏，请先恢复配置")
	}
	return r, nil
}

func ValidID(id string) bool {
	return len(id) == 32 && strings.Trim(id, "0123456789abcdef") == ""
}

// Resolve the existing prefix too: both a new data directory and an offline
// project grant can have a final component which does not exist yet.
func Physical(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", errors.New("请选择绝对路径")
	}
	path = filepath.Clean(path)
	real, err := paths.Resolve(path)
	if err == nil {
		return real, nil
	}
	if !os.IsNotExist(err) || filepath.Dir(path) == path {
		return "", err
	}
	if _, err = os.Lstat(path); err == nil || !os.IsNotExist(err) {
		return "", errors.New("目录包含无法解析的链接")
	}
	parent, err := Physical(filepath.Dir(path))
	if err != nil {
		return "", err
	}
	return filepath.Join(parent, filepath.Base(path)), nil
}

func Contains(parent, child string) bool {
	rel, err := filepath.Rel(paths.Fold(filepath.Clean(parent)), paths.Fold(filepath.Clean(child)))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func Overlap(a, b string) bool {
	return Contains(a, b) || Contains(b, a)
}

func transferBase(root string) (string, string) {
	base := filepath.Clean(root)
	relative := ""
	if home, err := os.UserHomeDir(); err == nil {
		standard := filepath.Join(home, ".claude-cage")
		if !paths.Equal(root, standard) && Contains(standard, root) {
			if rel, err := filepath.Rel(standard, root); err == nil {
				base, relative = standard, rel
			}
		}
	}
	return base, relative
}

func ProjectTransfers(root string) string {
	base, relative := transferBase(root)
	return filepath.Join(base+"-project-downloads", relative)
}

// Transfers keeps each profile's downloads outside its private files and
// outside the transfer directories mounted by other members of the family.
func Transfers(profile string) string {
	root := PoolRoot(profile)
	if Managed(profile) {
		return filepath.Join(ProjectTransfers(root), filepath.Base(profile))
	}
	base, relative := transferBase(root)
	path := filepath.Join(base+"-downloads", relative)
	if root != profile {
		path = filepath.Join(base+"-clone-downloads", relative, filepath.Base(profile))
	}
	if real, err := filepath.EvalSymlinks(path); err == nil {
		return real
	}
	return path
}

// Private reports every externally located copy, including old
// disks retained for recovery. The main profile itself is already private.
func Private(profile string) ([]string, error) {
	private, err := profileCopies(profile)
	if err != nil {
		return nil, err
	}
	root := PoolRoot(profile)
	managed, err := projectPrivate(profile, root)
	if err != nil {
		return nil, err
	}
	return otherProfilePaths(root, profile, append(private, managed...))
}

// ProjectStatusPaths collects the protected storage for one read-only status
// refresh. Workspace grants are checked separately by owner. Never use this
// partial set to authorize mounts or file access.
func ProjectStatusPaths(root string, c Catalog) ([]string, error) {
	private, err := otherProfilePaths(root, "", nil)
	if err != nil {
		return nil, err
	}
	for _, item := range c.Projects {
		if !ProjectID(item.ID) {
			return nil, ErrProjectBoundary
		}
		profile := filepath.Join(root, "p", item.ID)
		copies, err := StorageCopies(profile)
		if err != nil {
			return nil, err
		}
		private = append(private, profile, Transfers(profile))
		private = append(private, copies...)
	}
	return private, nil
}

func otherProfilePaths(root, profile string, private []string) ([]string, error) {
	clones, err := ListClones(root)
	if err != nil {
		return nil, err
	}
	// Protect the other profiles even when their disks have moved outside
	// the original profile. No VM may mount another profile's private data.
	others := []string{root}
	for _, item := range clones {
		others = append(others, filepath.Join(root, "clones", item.ID))
	}
	for _, other := range others {
		if paths.Equal(other, profile) {
			continue
		}
		dirs, err := profileCopies(other)
		if err != nil {
			return nil, err
		}
		if other == root {
			private = append(private, root)
		}
		private = append(private, Transfers(other))
		private = append(private, dirs...)
	}
	return private, nil
}

func profileCopies(profile string) ([]string, error) {
	if !Managed(profile) && !present(filepath.Join(PoolRoot(profile), ProjectCatalog)) {
		return storageRecords(profile)
	}
	return StorageCopies(profile)
}

// StorageCopies includes detached disks whose location records were moved
// into a recovery archive. An archive is never itself a profile to activate.
func StorageCopies(profile string) ([]string, error) {
	dirs, err := storageRecords(profile)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(profile)
	if os.IsNotExist(err) {
		return dirs, nil
	}
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "storage-recovery-archive-") {
			continue
		}
		archive := filepath.Join(profile, entry.Name())
		if !realDirectory(archive) {
			return nil, ErrProjectRecovery
		}
		copies, e := storageRecords(archive)
		if e != nil {
			return nil, ErrProjectRecovery
		}
		dirs = append(dirs, copies...)
	}
	return dirs, nil
}

func storageRecords(profile string) ([]string, error) {
	r, err := ReadRecord(profile)
	if err != nil {
		return nil, err
	}
	private := append([]string(nil), r.Backups...)
	if r.Directory != "" {
		private = append(private, r.Directory)
	} else if _, e := os.Readlink(Anchor(profile)); e == nil {
		real, e := paths.Resolve(Anchor(profile))
		if e != nil {
			return nil, e
		}
		private = append(private, real)
	}
	// A partially copied environment must also be protected from new shares.
	b, err := os.ReadFile(filepath.Join(profile, PendingFile))
	if errors.Is(err, os.ErrNotExist) {
		return private, nil
	}
	if err != nil {
		return nil, err
	}
	var p Move
	if err = json.Unmarshal(b, &p); err != nil {
		return nil, err
	}
	if !filepath.IsAbs(p.Next.Directory) {
		return nil, ErrProjectRecovery
	}
	private = append(private, p.Next.Directory)
	return append(private, p.Next.Backups...), nil
}

func Anchor(profile string) string { return filepath.Join(profile, "state") }

// Transition identifies one cold move. Runtime state is captured before
// the journal is published and survives process termination with that journal.
type Transition struct {
	ID          string          `json:"id"`
	Source      string          `json:"source"`
	Destination string          `json:"destination"`
	Backup      string          `json:"backup"`
	State       json.RawMessage `json:"state,omitempty"`
}
