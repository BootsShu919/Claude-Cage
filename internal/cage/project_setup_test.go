package cage

import (
	"os/exec"
	"strings"
	"testing"
)

// Execute the actual guest file operations in a temporary tree. No network,
// host account, package manager or privileged command is used.
func TestProjectDefaultsAndCode(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("requires bash")
	}
	_, update, ok := strings.Cut(ProjectToolsUpdateScript(false), "cage_install_tool code-server\n")
	if !ok {
		t.Fatal("missing update step")
	}
	script := `
set -euo pipefail
root="$PWD"
setup_revision=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
id() { echo 1000; }
sudo() {
 case "$1" in
  install) shift; case "$1" in -Dm*) install "$@" ;; -d) mkdir -p "$root/build" ;; *) exit 41 ;; esac ;;
  chsh) : ;;
  *) exit 42 ;;
 esac
}
cage_apt_get() { :; }
` + CommonGuestPackages(`
mkdir -p .local/bin .local/share/code-server/{Machine,User}
echo secret > .npmrc
echo binary > .local/bin/mise
echo shell > .zshrc
echo env > .zshenv
echo '{}' > .local/share/code-server/Machine/settings.json
echo '{}' > .local/share/code-server/User/settings.json
`) + `
test "$(ls -A "$root/defaults" | wc -l)" -eq 5
for project in a b; do
 HOME="$root/$project"
 mkdir -p "$HOME"
` + projectDefaults + `
 test -s "$HOME/.local/bin/mise"
 test ! -e "$HOME/.npmrc"
 test ! -e "$HOME/.local/bin/claude"
done
echo private > "$HOME/.zshrc"
` + projectDefaults + `
test "$(cat "$HOME/.zshrc")" = private
test "$(cat "$root/a/.zshrc")" = shell
test "$(cat "$root/defaults/zshrc")" = shell
cage_install_tool() {
 test "$1" = claude
 echo install >> "$HOME/calls"
 echo '#!/bin/sh' > "$HOME/.local/bin/claude"
 chmod +x "$HOME/.local/bin/claude"
}
` + update + `
test ! -e "$HOME/calls"
` + ensureProjectCode + ensureProjectCode + `
test "$(wc -l < "$HOME/calls")" -eq 1
` + update + `
test "$(wc -l < "$HOME/calls")" -eq 2
test ! -e "$root/a/.local/bin/claude"
mkdir -p "$HOME/.cache/workbench/claude-install/pending"
cage_install_tool() { return 29; }
` + ensureProjectCode + `
exit 43
`
	script = strings.NewReplacer("/var/cache/cage-package-build", "$root/build", "/usr/local/share/cage-defaults", "$root/defaults").Replace(script)
	cmd := exec.Command("bash", "--noprofile", "--norc", "-s")
	cmd.Dir = t.TempDir()
	cmd.Stdin = strings.NewReader(script)
	if out, err := cmd.CombinedOutput(); err == nil || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 29 {
		t.Fatalf("failed installation must stop the login: %v %s", err, out)
	}
}
