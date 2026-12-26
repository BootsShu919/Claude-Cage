//go:build !cage_cloud

package cli

import (
	"context"
	"crypto/sha256"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	agentvm "github.com/Lee-xeo/Claude-Cage"
	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/desktopseed"
	"github.com/Lee-xeo/Claude-Cage/internal/limaembed"
	"github.com/Lee-xeo/Claude-Cage/internal/templatestore"
	"github.com/Lee-xeo/Claude-Cage/internal/vm"
)

func desktopCommon() string {
	in := install{}
	in.set(strings.Split(ProjectPackages, ",")...)
	return cage.OfflineGuestPackages(in.exports() + agentvm.SetupScript)
}

// DesktopRecipe is shared by the trusted publisher and the setup consumer.
// Never accept a recipe from a project, a disk or an installation request.
func DesktopRecipe() (templatestore.Recipe, error) {
	source, agent, err := limaembed.TemplateInputs()
	return templatestore.Recipe{
		Arch: runtime.GOARCH, SourceSHA512: source, Agent: agent,
		PatchPolicy: "debian-13-desktop-v2",
		Builder:     desktopseed.Revision(desktopCommon()),
		Packages:    sha256.Sum256([]byte(ProjectPackages)),
		NotAfter:    time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC).Unix(),
	}, err
}

func prepareSeed(ctx context.Context, profile string, inst *vm.Instance, resume bool, log io.Writer) (bool, error) {
	if inst == nil || inst.Name != building {
		return false, templatestore.ErrInvalid
	}
	if inst.Dir == "" || inst.VMType != "qemu" || runtime.GOARCH != "amd64" {
		return false, nil
	}
	if inst.Arch != "x86_64" || len(inst.Mounts) != 0 || inst.Status == vm.Broken || !resume && inst.Status != vm.Stopped {
		return false, templatestore.ErrInvalid
	}
	r, err := DesktopRecipe()
	if err != nil {
		return false, err
	}
	exe, err := os.Executable()
	if err != nil {
		return false, err
	}
	// Check the approved egress at the cold download boundary. Never use a
	// process default or let a project supply download URLs.
	b := &desktopseed.Builder{Runtime: filepath.Join(filepath.Dir(exe), "runtime", "qemu"), Common: desktopCommon(), Log: log,
		OpenTransport: func(ctx context.Context) (http.RoundTripper, error) {
			cfg, err := cage.Load(filepath.Join(profile, "config.json"))
			if err != nil {
				return nil, err
			}
			return cage.ImageTransport(ctx, profile, cfg)
		},
	}
	defer b.Close()
	return templatestore.PrepareWithBuilder(ctx, profile, inst.Dir, r, resume, b)
}
