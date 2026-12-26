package cage

import "al.essio.dev/pkg/shellescape"

// A revision-specific scratch home on the unfinished guest lets the installer
// resume without reading the work user's dotfiles. Only publish known defaults.
const commonHome = `
set -euo pipefail
[[ "$setup_revision" =~ ^[0-9a-f]{64}$ ]]
test "$(id -u)" != 0
sudo install -d -m 0700 -o "$(id -u)" -g "$(id -g)" /var/cache/cage-package-build
export HOME="/var/cache/cage-package-build/$setup_revision"
test ! -L "$HOME"
(umask 077; mkdir -p "$HOME")
cd "$HOME"
unset XDG_CONFIG_HOME XDG_DATA_HOME XDG_CACHE_HOME
export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
cage_common_build=1
`

const publishDefaults = `
cage_apt_get install -y --no-install-recommends pulseaudio pulseaudio-utils x11-utils xdotool libgtk-3-0 ibus ibus-gtk3 gir1.2-ibus-1.0 gir1.2-gtk-3.0 python3-gi gnome-keyring libglib2.0-bin libgl1-mesa-dri libegl1 mesa-vulkan-drivers
defaults=/usr/local/share/cage-defaults
sudo install -Dm755 .local/bin/mise "$defaults/mise"
sudo install -Dm644 .zshenv "$defaults/zshenv"
sudo install -Dm644 .zshrc "$defaults/zshrc"
sudo install -Dm644 .local/share/code-server/User/settings.json "$defaults/user.json"
sudo install -Dm644 .local/share/code-server/Machine/settings.json "$defaults/machine.json"
`

// CommonGuestPackages runs only the fixed managed package selection. No
// Config or GuestProfile is rendered here.
func CommonGuestPackages(packages string) string {
	return commonHome + packages + "\n" + guestPackages + publishDefaults
}

const projectDefaults = `
# The service scripts can repair missing dependencies on a legacy guest.
# A new project must fail closed if the common stage is incomplete.
cage_apt_get() { echo 'Missing common desktop dependencies.' >&2; return 1; }
defaults=/usr/local/share/cage-defaults
seed_default() {
  test -s "$defaults/$1"
  if [[ ! -e "$HOME/$2" && ! -L "$HOME/$2" ]]; then
    install -D -m "$3" "$defaults/$1" "$HOME/$2"
  fi
}
seed_default mise .local/bin/mise 0755
seed_default zshenv .zshenv 0600
seed_default zshrc .zshrc 0600
seed_default user.json .local/share/code-server/User/settings.json 0600
seed_default machine.json .local/share/code-server/Machine/settings.json 0600
sudo chsh -s /usr/bin/zsh "$(whoami)"
`

// This helper runs in the login PTY as the work user, never as root or
// during template build, browser startup or an identity probe.
const ensureProjectCode = `
test "$(id -u)" != 0
cd "$HOME"
export PATH="$HOME/.local/bin:/usr/local/bin:/usr/bin:/bin"
if [[ ! -x "$HOME/.local/bin/claude" || -d "$HOME/.cache/workbench/claude-install/pending" ]]; then
  cage_install_tool claude
fi
test -x "$HOME/.local/bin/claude"
`

func (c Config) checkProjectUser() string {
	return "set -euo pipefail\ntest \"$(id -un)\" = " + shellescape.Quote(c.GuestProfile.WorkUser()) +
		"\ntest \"$HOME\" = " + shellescape.Quote(c.GuestProfile.WorkHomePath()) + "\n"
}

func (c Config) ProjectSetupScript() string {
	return c.checkProjectUser() + c.renderSetup(projectDefaults+guestAccount+"\n"+browserServices())
}

// CloneChecks runs before private provisioning. A partial or minimal image
// must not be promoted, even if the installer can repair missing software.
func (c Config) CloneChecks() string {
	return c.checkProjectUser() + "test \"$(hostname)\" = " + shellescape.Quote(c.GuestProfile.Hostname) + "\n" + `
test "$(id -u)" = 1000
grep -Eq '^[0-9a-f]{32}$' /etc/machine-id
test -s /etc/ssh/ssh_host_ed25519_key.pub
test ! -e "$HOME/.local/bin/claude"
test ! -e "$HOME/.claude"
test ! -e /etc/claude-code
if command -v claude >/dev/null; then exit 1; fi
for tool in python3 node npm gh code-server firefox-esr Xtigervnc zsh; do
  command -v "$tool" >/dev/null
done
`
}

// Refresh the installer with the host's other service scripts, including
// after restoring an older private disk. Writing it never runs it.
func (c Config) ProjectStartScript() string {
	return c.startScript(`
sudo install -d -m 0755 /usr/local/libexec
sudo tee /usr/local/libexec/project-code >/dev/null <<'CAGE_PROJECT_CODE'
#!/bin/bash
` + c.checkProjectUser() + toolInstallFunctions() + ensureProjectCode + `CAGE_PROJECT_CODE
sudo chmod 0755 /usr/local/libexec/project-code
`)
}
