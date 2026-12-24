package projectenv

import (
	"crypto/sha256"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"

	sp "github.com/Lee-xeo/Claude-Cage/internal/storagepath"
)

const claimFile = "project-claims.json"

type claims struct {
	Version int               `json:"version"`
	Owner   string            `json:"owner"`
	Exits   map[string]string `json:"exits"`
}

// ReserveExit persists the uniqueness constraint only. The network gate
// must independently verify the actual address before allowing traffic.
// Archived or stopped projects keep their reservation. No silent rebinding.
func (pool Pool) ReserveExit(id string, ip netip.Addr, revision uint64) error {
	if !ip.Is4() || !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return sp.ErrProjectBoundary
	}
	if err := pool.validate(); err != nil {
		return err
	}
	lock, err := sp.Lease(pool.Root, true)
	if err != nil {
		return err
	}
	defer lock.Close()
	c, err := pool.List()
	if err != nil {
		return err
	}
	if c.Revision != revision || !slices.ContainsFunc(c.Projects, func(p sp.Project) bool { return p.ID == id && !p.Archived }) {
		return ErrConflict
	}
	var current claims
	err = sp.ReadProjectRecord(filepath.Join(pool.Root, claimFile), &current)
	if os.IsNotExist(err) {
		current = claims{Version: sp.ProjectVersion, Owner: c.Owner, Exits: map[string]string{}}
	} else if err != nil || current.Version != sp.ProjectVersion || current.Owner != c.Owner || current.Exits == nil {
		return sp.ErrProjectRecovery
	}
	// This key is for equality comparisons, not a substitute for private ACLs.
	key := fmt.Sprintf("%x", sha256.Sum256(ip.AsSlice()))
	seen := map[string]bool{}
	for project, digest := range current.Exits {
		if !slices.ContainsFunc(c.Projects, func(p sp.Project) bool { return p.ID == project }) || len(digest) != 64 || seen[digest] {
			return sp.ErrProjectRecovery
		}
		seen[digest] = true
		if (project == id) != (digest == key) {
			return ErrConflict
		}
	}
	if current.Exits[id] == key {
		return nil
	}
	current.Exits[id] = key
	return save(pool.Root, claimFile, current)
}
