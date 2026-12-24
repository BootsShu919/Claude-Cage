package projectenv

import (
	"net/netip"

	"github.com/Lee-xeo/Claude-Cage/internal/projectexit"
	sp "github.com/Lee-xeo/Claude-Cage/internal/storagepath"
)

const claimFile = projectexit.File

type claims = projectexit.Registry

// ReserveExit never changes an established binding or authorizes traffic.
func (pool Pool) ReserveExit(id string, ip netip.Addr, revision uint64) error {
	if !sp.ProjectID(id) {
		return sp.ErrProjectBoundary
	}
	if _, err := pool.Resolve(id); err != nil {
		return err
	}
	return projectexit.Reserve(pool.profile(id), ip, revision)
}
