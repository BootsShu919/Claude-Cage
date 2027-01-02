// Package desktopseed builds common disks without booting them or exposing
// any guest to a network backend, project mount or host credential.
package desktopseed

import (
	"archive/tar"
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/lima-vm/lima/v2/pkg/iso9660util"
)

//go:embed guest.sh
var guest string

//go:embed packages.sh
var packages string

func (b *Builder) command(ctx context.Context, exe string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, filepath.Join(b.Runtime, exe+".exe"), args...)
	cmd.Dir = b.dir
	host.HideCommandWindow(cmd)
	return cmd
}

func (b *Builder) run(ctx context.Context, phase, target, audit string) ([]byte, error) {
	const memoryMiB = 768
	ctx, cancel := context.WithTimeout(ctx, 12*time.Minute)
	defer cancel()
	fmt.Fprintln(b.Log, "Desktop template:", phase)
	files := filepath.Join(b.dir, "files")
	if phase == "audit" {
		files = filepath.Join(b.dir, "inspection")
		if err := os.Mkdir(files, 0700); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(files, "audit.sh"), []byte(audit), 0600); err != nil {
			return nil, err
		}
	}
	if err := os.WriteFile(filepath.Join(files, "phase"), []byte(phase), 0600); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(files, "guestagent"), b.agent, 0600); err != nil {
		return nil, err
	}
	path := func(s string) string { return filepath.Join(b.dir, s) }
	f, err := os.Create(path("payload.tar"))
	if err != nil {
		return nil, err
	}
	tw := tar.NewWriter(f)
	err = tw.AddFS(os.DirFS(files))
	if err = errors.Join(err, tw.Close(), f.Close()); err != nil {
		return nil, err
	}
	cfg, _ := json.Marshal(map[string]any{"users": []string{}, "write_files": []map[string]string{
		{"path": "/var/lib/cloud/scripts/per-boot/run.sh", "permissions": "0700", "content": strings.ReplaceAll(guest, "\r\n", "\n")},
	}})
	iso := phase + ".iso"
	err = iso9660util.Write(path(iso), "cidata", []iso9660util.Entry{
		{Path: "user-data", Reader: bytes.NewReader(append([]byte("#cloud-config\n"), cfg...))},
		{Path: "meta-data", Reader: strings.NewReader("instance-id: desktop\nlocal-hostname: desktop\n")},
		{Path: "network-config", Reader: strings.NewReader(`{"version":2,"ethernets":{"offline":{"match":{"macaddress":"52:54:00:ab:00:01"},"addresses":["192.0.2.2/24"],"accept-ra":false}}}`)},
	})
	if err != nil {
		return nil, err
	}
	sys := phase + ".qcow2"
	// Disposable overlay on the verified Debian input only. Never on the
	// published disk, and never for a project.
	if err = b.command(ctx, "qemu-img", "create", "-f", "qcow2", "-F", "qcow2", "-b", "source.qcow2", sys, "6G").Run(); err != nil {
		return nil, err
	}
	defer os.Remove(path(sys))
	args := []string{"-name", "cage-template-" + phase, "-machine", "q35,kernel-irqchip=off", "-accel", "whpx", "-cpu", "qemu64",
		"-m", strconv.Itoa(memoryMiB), "-smp", "2", "-display", "none", "-monitor", "none", "-no-reboot", "-serial", "file:" + phase + ".boot", "-serial", "file:" + phase + ".log",
		"-qmp", "stdio", "-netdev", "hubport,id=isolated,hubid=0", "-device", "virtio-net-pci,netdev=isolated,mac=52:54:00:ab:00:01",
		"-drive", "file=" + sys + ",if=virtio,format=qcow2", "-drive", "file=payload.tar,if=virtio,readonly=on,format=raw",
		"-drive", "file=" + iso + ",media=cdrom,readonly=on,format=raw"}
	if phase != "resolve" {
		drive := "file=" + strings.ReplaceAll(target, ",", ",,") + ",if=none,id=target,format=qcow2"
		if phase == "audit" {
			drive += ",readonly=on"
		}
		args = append(args, "-device", "virtio-scsi-pci,id=scsi0", "-drive", drive)
	}
	cmd := b.command(ctx, "qemu-system-x86_64", args...)
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	defer in.Close()
	if err = cage.SampleProjectMemory().Check(memoryMiB); err != nil {
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	fmt.Fprintln(in, `{"execute":"qmp_capabilities"}`)
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	attached := false
	read := func() []byte { data, _ := os.ReadFile(path(phase + ".log")); return data }
	for {
		select {
		case err = <-done:
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			data := read()
			if err != nil || !bytes.HasSuffix(bytes.TrimSpace(data), []byte("\nCOMPLETE")) {
				// Report only numeric script locations. The temporary serial
				// log can include paths or data from an untrusted target.
				for line := range strings.SplitSeq(string(data), "\n") {
					var n int
					if _, e := fmt.Sscanf(line, "offline audit failed at line %d", &n); e == nil {
						return nil, fmt.Errorf("公共模板离线步骤失败 (audit.sh:%d)", n)
					}
					if _, e := fmt.Sscanf(line, "FAIL %d", &n); e == nil {
						return nil, fmt.Errorf("公共模板离线步骤失败 (%s guest.sh:%d)", phase, n)
					}
				}
				return nil, fmt.Errorf("公共模板离线步骤失败 (%s)", phase)
			}
			return data, nil
		case <-tick.C:
			if !attached && phase != "resolve" && bytes.Contains(read(), []byte("ATTACH")) {
				fmt.Fprintln(in, `{"execute":"device_add","arguments":{"driver":"scsi-hd","bus":"scsi0.0","drive":"target","serial":"p7target"}}`)
				attached = true
			}
		}
	}
}
