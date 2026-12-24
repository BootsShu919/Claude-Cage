package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
	"github.com/Lee-xeo/Claude-Cage/internal/storagepath"
	"github.com/Lee-xeo/Claude-Cage/internal/vmname"
)

// A project is never a standalone CLI profile. Permit only the controller
// itself and its fixed lifecycle subprocesses, never arbitrary start mounts.
func checkManagedInvocation(config string, args []string) error {
	path, err := filepath.Abs(config)
	if err != nil {
		return err
	}
	profile := filepath.Dir(path)
	if !storagepath.Managed(profile) {
		return nil
	}
	refused := errors.New("请从本机工作台管理隔离项目，不支持直接使用此命令")
	if filepath.Base(path) != "config.json" {
		return refused
	}
	stop := len(args) >= 2 && args[0] == "stop" && args[1] == "--keep-proxy"
	if !stop {
		if _, err = storagepath.ManagedPolicy(profile); err != nil {
			return err
		}
	}
	if slices.Equal(args, []string{"serve"}) {
		return nil
	}
	// Lima re-execs the VM worker from the setup/start child, one level
	// below the controller. Pin both its instance and its writable endpoints.
	if len(args) == 0 {
		return refused
	}
	if slices.Equal(args, []string{"log-relay", "controller"}) {
		dir, e := os.Getwd()
		if e == nil && dir == profile && desktopclient.RemoteInstanceID.MatchString(os.Getenv("CAGE_DESKTOP_START_ID")) && desktopclient.ControllerLaunchPending(profile) {
			return nil
		}
		return refused
	}
	if args[0] == "--debug" {
		args = args[1:]
	}
	if len(args) >= 6 && args[0] == "hostagent" && os.Getenv("CAGE_PROJECT_VM_PARENT") == strconv.Itoa(os.Getppid()) {
		name := args[len(args)-1]
		if name != vmname.Building && name != cage.InstanceName(profile, storagepath.Transfers(profile)) {
			return refused
		}
		record, err := storagepath.ReadRecord(profile)
		if err != nil {
			return err
		}
		home, err := cage.ProfileLimaHome(profile, record.Directory != "")
		if err != nil {
			return err
		}
		dir := filepath.Join(home, name)
		if args[1] != "--pidfile" || args[2] != filepath.Join(dir, "ha.pid") || args[3] != "--socket" || args[4] != filepath.Join(dir, "ha.sock") {
			return refused
		}
		for i := 5; i < len(args)-1; i++ {
			switch args[i] {
			case "--guestagent", "--nerdctl-archive":
				i++
				if i >= len(args)-1 {
					return refused
				}
			case "--progress", "--run-gui":
			default:
				return refused
			}
		}
		return nil
	}
	var record desktopclient.ControlFile
	if storagepath.ReadProjectRecord(filepath.Join(profile, "control.json"), &record) != nil || record.PID != os.Getppid() || record.PID <= 0 || desktopclient.ControllerLockFree(profile) {
		return refused
	}
	if stop || len(args) == 2 && args[0] == "log-relay" {
		return nil
	}
	if slices.Equal(args, []string{"setup"}) || slices.Equal(args, []string{"vm-start"}) ||
		slices.Equal(args, []string{"vm-start", "--reset"}) || slices.Equal(args, []string{"update-tools"}) {
		dir, e := os.Getwd()
		if e == nil && dir == storagepath.Transfers(profile) {
			return os.Setenv("CAGE_PROJECT_VM_PARENT", strconv.Itoa(os.Getpid()))
		}
	}
	return refused
}
