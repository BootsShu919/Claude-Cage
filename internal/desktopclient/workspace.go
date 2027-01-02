// Package workbench owns the trusted host UI; guest web content never runs in it.
package desktopclient

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/Lee-xeo/Claude-Cage/internal/mounts"
	"github.com/Lee-xeo/Claude-Cage/internal/paths"
	"github.com/Lee-xeo/Claude-Cage/internal/storagepath"
)

func ValidateWorkspace(path, profile string) (string, error) {
	return validateWorkspace(path, profile, false)
}

// The internal VM transfer mount is never a selectable project.
func ValidateTransfer(path, profile string) (string, error) {
	return validateWorkspace(path, profile, true)
}

func validateWorkspace(path, profile string, transfer bool) (string, error) {
	home, _ := os.UserHomeDir()
	if strings.HasPrefix(path, "~/") {
		path = filepath.Join(home, path[2:])
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", errors.New("项目路径无效")
	}
	abs, err = paths.Resolve(abs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", errors.New("项目目录不存在或无法访问")
		}
		reason := err
		if pe := (*os.PathError)(nil); errors.As(err, &pe) {
			reason = pe.Err
		}
		return "", errors.New("项目目录无法访问：" + reason.Error())
	}
	if storagepath.Managed(profile) {
		policy, err := storagepath.ManagedPolicy(profile)
		if err != nil {
			return "", err
		}
		expected := policy.Workspace
		if transfer {
			expected = storagepath.Transfers(profile)
		}
		if !paths.Equal(abs, expected) || !paths.Equal(filepath.Clean(path), expected) {
			return "", storagepath.ErrProjectBoundary
		}
		abs = expected
	}
	return checkWorkspace(abs, profile, home, nil)
}

// StatusWorkspaceCheck resolves private storage aliases once per listing.
// The caller must independently check all workspace identities and grants.
func StatusWorkspaceCheck(root string, c storagepath.Catalog) func(string, string) error {
	private, err := storagepath.ProjectStatusPaths(root, c)
	if err == nil {
		private, err = includePhysicalPaths(private)
	}
	home, _ := os.UserHomeDir()
	return func(workspace, profile string) error {
		if err != nil {
			return storagepath.ErrProjectRecovery
		}
		_, e := checkWorkspace(workspace, profile, home, private)
		return e
	}
}

// Only status probes supply a request-local set of private paths. Actual
// grants always resolve the current private directories independently.
func checkWorkspace(abs, profile, home string, private []string) (string, error) {
	st, err := os.Stat(abs)
	if err != nil || !st.IsDir() {
		return "", errors.New("请选择一个项目文件夹")
	}
	if realHome, err := paths.Resolve(home); err == nil {
		home = realHome
	}
	if executable, e := os.Executable(); e == nil {
		if real, e := paths.Resolve(executable); e == nil && storagepath.Contains(abs, real) {
			return "", errors.New("不能共享正在运行的工作台程序所在目录。请将安装版 Cage 放在项目外，并重启控制服务后选择此项目。")
		}
	}
	if mounts.UnderName(filepath.ToSlash(abs), nil) {
		return "", errors.New("请选择项目根目录，不要共享 Git 等版本控制元数据目录")
	}
	if paths.Equal(abs, home) || filepath.Dir(abs) == abs {
		return "", errors.New("请选择具体项目，不要共享主目录、Cage 配置或包含配置的上级目录")
	}
	if private == nil {
		private, err = PrivateProjectDirectories(profile)
		if err != nil {
			return "", err
		}
	}
	for _, dir := range private {
		if storagepath.Overlap(abs, dir) {
			return "", errors.New("Cage 配置、环境存储、迁移备份及其上级目录不能共享给虚拟机")
		}
	}
	if err := validateHostProjectData(abs, profile); err != nil {
		return "", err
	}
	return abs, nil
}
