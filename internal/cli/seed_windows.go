//go:build !cage_cloud

package cli

import (
	"context"
	"crypto/sha256"
	"runtime"
	"time"

	agentvm "github.com/Lee-xeo/Claude-Cage"
	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/limaembed"
	"github.com/Lee-xeo/Claude-Cage/internal/templatestore"
	"github.com/Lee-xeo/Claude-Cage/internal/vm"
)

// DesktopRecipe is shared by the trusted publisher and the setup consumer.
// Never accept a recipe from a project, a disk or an installation request.
func DesktopRecipe() (templatestore.Recipe, error) {
	source, agent, err := limaembed.TemplateInputs()
	packages := cage.CommonGuestPackages(agentvm.SetupScript)
	return templatestore.Recipe{
		Arch: runtime.GOARCH, SourceSHA512: source, Agent: agent,
		PatchPolicy: "debian-13-desktop-v1",
		Builder:     sha256.Sum256([]byte(cage.DebianPrepareScriptFor("") + cage.ToolInstallPrelude() + packages)),
		Packages:    sha256.Sum256([]byte(ProjectPackages)),
		NotAfter:    time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC).Unix(),
	}, err
}

func prepareSeed(ctx context.Context, profile string, inst *vm.Instance, resume bool) (bool, error) {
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
	return templatestore.Prepare(ctx, profile, inst.Dir, r, resume)
}
