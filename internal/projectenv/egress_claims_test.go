package projectenv

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/projectexit"
)

func TestProjectExitCrossProcess(t *testing.T) {
	const ip = "8.8.8.8"
	if profile := os.Getenv("CAGE_P3_TEST_CHILD"); profile != "" {
		_, err := projectexit.Commit(profile, ip, projectexit.Snapshot{Project: filepath.Base(profile), Revision: 2}, func() error { return nil })
		if errors.Is(err, projectexit.ErrTaken) {
			t.Log("duplicate rejected")
			return
		}
		must(t, err)
		t.Log("winner published")
		return
	}
	p, da, db := fixture(t)
	a, b := create(t, p, request(da, 1)), create(t, p, request(db, 2))
	var logs [2]bytes.Buffer
	var children []*exec.Cmd
	for i, id := range []string{a.ID, b.ID} {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.v", "-test.run=^TestProjectExitCrossProcess$")
		cmd.Env = append(os.Environ(), "CAGE_P3_TEST_CHILD="+p.profile(id))
		cmd.Stdout, cmd.Stderr = &logs[i], &logs[i]
		must(t, cmd.Start())
		children = append(children, cmd)
	}
	for i, c := range children {
		if err := c.Wait(); err != nil {
			t.Errorf("%v: %s", err, logs[i].String())
		}
	}
	out := logs[0].String() + logs[1].String()
	if strings.Count(out, "winner published") != 1 || strings.Count(out, "duplicate rejected") != 1 {
		t.Fatal(out)
	}
}

func TestProjectExitLegacyAndStaleCommit(t *testing.T) {
	p, da, db := fixture(t)
	a, b := create(t, p, request(da, 1)), create(t, p, request(db, 2))
	const ip = "8.8.8.8"
	must(t, p.ReserveExit(a.ID, netip.MustParseAddr(ip), 2))
	// Downgrade the fixture to a genuine v1 record with no marker.
	path := filepath.Join(p.Root, claimFile)
	var old claims
	data, err := os.ReadFile(path)
	must(t, err)
	if bytes.Contains(data, []byte(ip)) {
		t.Fatal("registry leaked an address")
	}
	must(t, json.Unmarshal(data, &old))
	old.Version, old.Generations, old.Checksum = 1, nil, ""
	must(t, save(p.Root, claimFile, old))
	must(t, os.Remove(filepath.Join(p.Root, "project-claims.initialized")))
	profile := p.profile(a.ID)
	snap, err := projectexit.Inspect(profile, ip)
	must(t, err)
	_, err = projectexit.Inspect(p.profile(b.ID), ip)
	if !errors.Is(err, projectexit.ErrTaken) {
		t.Fatal("legacy owner not enforced")
	}
	valid := func() error { return nil }
	v, err := projectexit.Commit(profile, ip, snap, valid)
	must(t, err)
	_, err = projectexit.Commit(profile, "1.1.1.1", snap, func() error { return projectexit.ErrChanged })
	denied(t, err)
	must(t, projectexit.Verify(profile, ip, v))
	changed, err := projectexit.Commit(profile, "1.1.1.1", snap, valid)
	must(t, err)
	_, err = projectexit.Commit(profile, ip, snap, valid)
	denied(t, err)
	must(t, projectexit.Verify(profile, "1.1.1.1", changed))
	data, err = os.ReadFile(path)
	must(t, err)
	must(t, os.WriteFile(path, bytes.Replace(data, []byte(changed), []byte(v), 1), 0600))
	_, err = projectexit.Inspect(profile, ip)
	if !errors.Is(err, projectexit.ErrRecovery) {
		t.Fatal("corrupt generation accepted")
	}
}
