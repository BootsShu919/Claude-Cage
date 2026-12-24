package storagepath

import (
	"os"
	"path/filepath"
)

// LegacyGrants includes detached profiles. Loading only the currently active
// folder misses additional folders and grants restored from older versions.
func LegacyGrants(root string) ([]string, error) {
	clones, err := ListClones(root)
	if err != nil {
		return nil, err
	}
	profiles := []string{root}
	for _, c := range clones {
		profiles = append(profiles, filepath.Join(root, "clones", c.ID))
	}
	var reserved []string
	for _, profile := range profiles {
		var projects struct {
			Paths  []string
			Groups []struct {
				Workspace string
				Folders   []string
			}
		}
		var prefs struct{ Workspace string }
		var env struct {
			Directory         string
			IdentityDirectory string `json:"identity_directory"`
		}
		for file, out := range map[string]any{"projects.json": &projects, "workbench.json": &prefs, "environment.json": &env} {
			if e := ReadProjectRecord(filepath.Join(profile, file), out); e != nil && !os.IsNotExist(e) {
				return nil, ErrProjectRecovery
			}
		}
		reserved = append(reserved, projects.Paths...)
		reserved = append(reserved, prefs.Workspace, Transfers(profile), env.Directory, env.IdentityDirectory)
		for _, group := range projects.Groups {
			reserved = append(reserved, group.Workspace)
			reserved = append(reserved, group.Folders...)
		}
		extra, e := StorageCopies(profile)
		if e != nil {
			return nil, e
		}
		reserved = append(reserved, extra...)
	}
	var dirs []string
	for _, dir := range reserved {
		if dir == "" {
			continue
		}
		real, e := Physical(dir)
		if e != nil {
			return nil, e
		}
		dirs = append(dirs, dir)
		if real != dir {
			dirs = append(dirs, real)
		}
	}
	return dirs, nil
}
