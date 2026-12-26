package templatestore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/host"
)

// Opt-in P7 lab only. The fixed source and agent below are not release pins.
// Two separate disposable guests, no production controller, NIC uplink or share.
type lab struct {
	t     *testing.T
	dirty bool
}

var forbidden = errors.New("forbidden guest state")

func (l lab) Build(ctx context.Context, r Recipe, path string) error { return l.run(ctx, r, path, "") }
func (l lab) Audit(ctx context.Context, r Recipe, path, script string) error {
	return l.run(ctx, r, path, script)
}

func (l lab) run(ctx context.Context, r Recipe, path, script string) error {
	const driver = `
import runpy,sys
from pathlib import Path
p=runpy.run_path('p7-template.py')
check=p['require']
check(p['DEBIAN']==sys.argv[2] and p['PAYLOAD']==sys.argv[3], 'wrong fixture')
target=Path(sys.argv[1])
audit=sys.stdin.buffer.read()
if audit:
    p['disk'](target)
else:
    check(target.stat().st_size==0, 'nonempty target')
    p['shutil'].copyfile(p['SOURCE'],target)
    check(p['digest'](target,'sha512')==p['DEBIAN'], 'target copy failed')
with p['tempfile'].TemporaryDirectory(dir=target.parent) as tmp:
    run=Path(tmp)
    disposable=run/'p7-build.qcow2'
    p['shutil'].copyfile(p['SOURCE'],disposable)
    check(p['digest'](disposable,'sha512')==p['DEBIAN'], 'builder copy failed')
    if not audit and sys.argv[4]=='dirty':
        # Only in the throwaway negative control, before shutdown.
        source=Path('p7-build.sh').read_text()
        (run/'p7-build.sh').write_text(source.replace('    sync\n','    touch /target/root/.npmrc\n    sync\n'),newline='\n')
        p['seed'].__globals__['HERE']=run
    mac='02:'+p['uuid'].uuid4().bytes[:5].hex(':')
    p['seed'](run,'p7-build',mac,audit)
    try:
        p['boot'](run,{'p7-build':(str(p['uuid'].uuid4()),mac)},'audit' if audit else 'build',target)
    except Exception:
        for log in run.glob('*.log'):
            print(log.read_text(errors='replace')[-400:])
        raise
`
	mode := "clean"
	if l.dirty {
		mode = "dirty"
	}
	cmd := exec.CommandContext(ctx, "python", "-B", "-c", driver, path, hex.EncodeToString(r.SourceSHA512[:]), hex.EncodeToString(r.Agent[:]), mode)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	cmd.Dir = "../../scripts"
	cmd.Stdin = strings.NewReader(script)
	out, err := cmd.CombinedOutput()
	if err != nil && script != "" && strings.Contains(string(out), forbidden.Error()) {
		return forbidden
	}
	l.t.Logf("%s", out)
	return err
}

func TestColdSeal(t *testing.T) {
	if os.Getenv("CAGE_P72_LAB") != "1" {
		t.Skip("offline P7 lab only")
	}
	root := t.TempDir()
	if err := host.EnsurePrivateDir(root); err != nil {
		t.Fatal(err)
	}
	var r Recipe
	r.Arch = "amd64"
	r.PatchPolicy = "P7-lab-debian13-agent-only"
	r.NotAfter = time.Now().Add(time.Hour).Unix()
	src, _ := hex.DecodeString("95353a3ba8480eb3560ccbb6cff82738d9d0fb066cc30fff9ce8d6978468f8cb82d5b935b8f150d3f481f33dba62be6b2236e7a79111e33569762269867a2e42")
	agent, _ := hex.DecodeString("2df90817800584484abf68e14e3de2e7178c7c7ee6ef58a5a99f455e0b2aca2b")
	copy(r.SourceSHA512[:], src)
	copy(r.Agent[:], agent)
	r.Packages = sha256.Sum256([]byte("lima-guestagent only"))
	for _, name := range []string{"p7-build.sh", "p7-template.py"} {
		data, err := os.ReadFile(filepath.Join("../../scripts", name))
		if err != nil {
			t.Fatal(err)
		}
		r.Builder = sha256.Sum256(append(r.Builder[:], data...))
	}
	if err := Publish(t.Context(), root, r, lab{t, true}); !errors.Is(err, forbidden) {
		t.Fatalf("expected rejection of synthetic npm state: %v", err)
	}
	reject(t, root, r)
	t.Log("cold audit rejected synthetic npm state")
	if err := Publish(t.Context(), root, r, lab{t, false}); err != nil {
		t.Fatal(err)
	}
	if err := Use(t.Context(), root, r, func(in Verified) error {
		h := sha256.New()
		n, err := io.Copy(h, in)
		if n != in.Size || [32]byte(h.Sum(nil)) != in.Digest {
			t.Fatal("stream mismatch")
		}
		t.Logf("verified %d bytes after publication", n)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
