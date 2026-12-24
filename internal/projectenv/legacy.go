package projectenv

import sp "github.com/Lee-xeo/Claude-Cage/internal/storagepath"

func (pool Pool) checkLegacy(work string) error {
	base := sp.ProjectTransfers(pool.Root)
	if sp.Overlap(base, work) || sp.Overlap(base, pool.Root) {
		return sp.ErrProjectBoundary
	}
	reserved, err := sp.LegacyGrants(pool.Root)
	if err != nil {
		return err
	}
	for _, candidate := range reserved {
		if sp.Overlap(work, candidate) || sp.Overlap(base, candidate) {
			return sp.ErrProjectBoundary
		}
	}
	return nil
}
