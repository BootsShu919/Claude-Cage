// Package projectexit coordinates persistent IPv4 ownership across project
// controllers and hostagents, without a dependency on the desktop gateway.
package projectexit

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/durable"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
	sp "github.com/Lee-xeo/Claude-Cage/internal/storagepath"
)

const File = "project-claims.json"
const marker = "project-claims.initialized"

var (
	ErrTaken    = errors.New("固定出口已由其他项目占用，请更换独立出口")
	ErrChanged  = errors.New("项目出口登记已变化，请重新检测")
	ErrRecovery = errors.New("无法验证项目出口登记，外网保持关闭，请检查项目池")
	ErrStatic   = errors.New("请先在网络与代理中确认本项目的固定公网 IPv4")
)

// Version 1 stored only address digests. Version 2 adds one generation per
// project so committing B cannot invalidate A. A -> B -> A is a new generation.
type Registry struct {
	Version     int               `json:"version"`
	Owner       string            `json:"owner"`
	Exits       map[string]string `json:"exits"`
	Generations map[string]string `json:"generations,omitempty"`
	Checksum    string            `json:"checksum,omitempty"`
}

type Snapshot struct {
	Project    string
	Revision   uint64
	Generation string
	Matches    bool
}

func digest(ip netip.Addr) string { return fmt.Sprintf("%x", sha256.Sum256(ip.AsSlice())) }
func (r Registry) sum() string {
	r.Checksum = ""
	b, _ := json.Marshal(r)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

// Read the atomically published catalog, not a partially staged directory.
// A registration in progress does not revoke unrelated running projects.
func read(profile string) (Registry, Snapshot, error) {
	root := sp.PoolRoot(profile)
	id := filepath.Base(profile)
	var c sp.Catalog
	var r Registry
	var snap Snapshot
	if !sp.ProjectID(id) || profile != filepath.Join(root, "p", id) || sp.ReadProjectRecord(filepath.Join(root, sp.ProjectCatalog), &c) != nil || c.Check(root) != nil {
		return r, snap, ErrRecovery
	}
	known := make(map[string]bool, len(c.Projects))
	for _, item := range c.Projects {
		known[item.ID] = true
		if item.ID == id && !item.Archived {
			if _, err := sp.ReadPolicy(profile, c, item); err != nil {
				return r, snap, ErrRecovery
			}
			snap.Project, snap.Revision = id, c.Revision
		}
	}
	if snap.Project == "" {
		return r, snap, ErrRecovery
	}
	var initialized struct{ Owner string }
	m := sp.ReadProjectRecord(filepath.Join(root, marker), &initialized)
	if !os.IsNotExist(m) && (m != nil || initialized.Owner != c.Owner) {
		return r, snap, ErrRecovery
	}
	path := filepath.Join(root, File)
	err := sp.ReadProjectRecord(path, &r)
	if os.IsNotExist(err) && os.IsNotExist(m) {
		return Registry{Version: 2, Owner: c.Owner, Exits: map[string]string{}, Generations: map[string]string{}}, snap, nil
	}
	if err != nil || r.Owner != c.Owner || r.Exits == nil || host.CheckPrivateFile(path) != nil {
		return r, snap, ErrRecovery
	}
	switch r.Version {
	case 1:
		if m == nil || r.Generations != nil || r.Checksum != "" {
			return r, snap, ErrRecovery
		}
		r.Generations = map[string]string{}
		for project, key := range r.Exits {
			if len(key) != 64 {
				return r, snap, ErrRecovery
			}
			r.Generations[project] = key[:32]
		}
	case 2:
		if r.Checksum != r.sum() || len(r.Generations) != len(r.Exits) || len(r.Exits) == 0 {
			return r, snap, ErrRecovery
		}
	default:
		return r, snap, ErrRecovery
	}
	seen := map[string]bool{}
	for project, key := range r.Exits {
		b, e := hex.DecodeString(key)
		if e != nil || len(b) != 32 || key != hex.EncodeToString(b) || seen[key] || !known[project] || !sp.ValidID(r.Generations[project]) {
			return r, snap, ErrRecovery
		}
		seen[key] = true
	}
	snap.Generation = r.Generations[id]
	return r, snap, nil
}

func inspect(profile string, ip netip.Addr) (Registry, Snapshot, error) {
	r, s, err := read(profile)
	if err != nil {
		return r, s, err
	}
	key := digest(ip)
	for project, d := range r.Exits {
		if d == key && project != s.Project {
			return r, s, ErrTaken
		}
	}
	s.Matches = r.Exits[s.Project] == key
	return r, s, nil
}

// Reject non-routable IPv4 ranges that IsGlobalUnicast alone includes.
var special = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("240.0.0.0/4"),
}

func Public(ip string) bool {
	a, err := netip.ParseAddr(ip)
	if err != nil || !a.Is4() || !a.IsGlobalUnicast() || a.IsPrivate() {
		return false
	}
	for _, p := range special {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

func Inspect(profile, ip string) (Snapshot, error) {
	if !Public(ip) {
		return Snapshot{}, ErrStatic
	}
	_, s, err := inspect(profile, netip.MustParseAddr(ip))
	return s, err
}

func Verify(profile, ip, generation string) error {
	s, err := Inspect(profile, ip)
	if err != nil {
		return err
	}
	if generation == "" || s.Generation != generation || !s.Matches {
		return ErrChanged
	}
	return nil
}

// Reserve preserves P1's no-rebind API. It cannot authorize a network gate.
func Reserve(profile string, ip netip.Addr, rev uint64) error {
	if !ip.Is4() || !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return sp.ErrProjectBoundary
	}
	_, err := commit(profile, ip, Snapshot{Project: filepath.Base(profile), Revision: rev}, nil)
	return err
}

// Commit is called only from the gate in checking mode after all three
// sources passed. validate re-reads the current config under the pool lock.
func Commit(profile, ip string, expected Snapshot, validate func() error) (string, error) {
	if !Public(ip) || validate == nil {
		return "", ErrStatic
	}
	return commit(profile, netip.MustParseAddr(ip), expected, validate)
}

func commit(profile string, ip netip.Addr, expected Snapshot, validate func() error) (string, error) {
	root := sp.PoolRoot(profile)
	if !sp.ProjectID(expected.Project) || profile != filepath.Join(root, "p", expected.Project) {
		return "", ErrRecovery
	}
	deadline := time.Now().Add(2 * time.Second)
	lock, err := sp.ExitLease(root)
	for err != nil && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
		lock, err = sp.ExitLease(root)
	}
	if err != nil {
		return "", ErrRecovery
	}
	defer lock.Close()
	// Serialize against project creation/archive as well. The shared lease
	// coexists with live workspaces and lasts only through publication.
	catalog, err := sp.Lease(profile, false)
	if err != nil {
		return "", ErrChanged
	}
	defer catalog.Close()
	r, s, err := inspect(profile, ip)
	if err != nil {
		return "", err
	}
	if s.Project != expected.Project || s.Revision != expected.Revision {
		return "", ErrChanged
	}
	if validate == nil {
		if !s.Matches && s.Generation != "" {
			return "", ErrChanged
		}
	} else {
		if s.Generation != expected.Generation {
			return "", ErrChanged
		}
		if err = validate(); err != nil {
			return "", err
		}
	}
	if !s.Matches {
		var nonce [16]byte
		if _, err = rand.Read(nonce[:]); err != nil {
			return "", err
		}
		r.Generations[s.Project] = hex.EncodeToString(nonce[:])
		r.Exits[s.Project] = digest(ip)
	}
	if !s.Matches || r.Version == 1 {
		r.Version = 2
		r.Checksum = r.sum()
		if err = host.WritePrivateJSON(filepath.Join(root, File), r); err != nil {
			return "", ErrRecovery
		}
		if err = durable.SyncDir(root); err != nil {
			return "", ErrRecovery
		}
	}
	// A missing registry after an initial grant must never become an empty pool.
	if _, err = os.Lstat(filepath.Join(root, marker)); os.IsNotExist(err) {
		if host.WritePrivateJSON(filepath.Join(root, marker), struct{ Owner string }{r.Owner}) != nil || durable.SyncDir(root) != nil {
			return "", ErrRecovery
		}
	} else if err != nil {
		return "", ErrRecovery
	}
	return r.Generations[s.Project], nil
}
