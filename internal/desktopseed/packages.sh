#!/bin/bash
set -euo pipefail
cat >/tmp/public.list <<'EOF'
deb [signed-by=/usr/share/keyrings/debian-archive-keyring.gpg] file:/payload/debian trixie main
deb [signed-by=/usr/share/keyrings/debian-archive-keyring.gpg] file:/payload/debian-security trixie-security main
deb [signed-by=/payload/nodesource.asc] file:/payload/node_24.x nodistro main
EOF
mkdir /tmp/lists
apt=(apt-get -o Dpkg::Use-Pty=0 -o Dir::Etc::sourcelist=/tmp/public.list -o Dir::Etc::sourceparts=- -o Dir::State::lists=/tmp/lists
    -o Acquire::Languages=none -o Acquire::By-Hash=no -o Acquire::Check-Valid-Until=true -o Acquire::ForceHash=sha256)
"${apt[@]}" update --error-on=any
# Satisfy Lima and Cage's APT bootstrap before the first project boot.
packages=(rsync apt libapt-pkg7.0 apt-utils
    git curl jq zsh wget build-essential pkgconf patch ripgrep fd-find htop unzip zip ca-certificates sshfs
    libssl-dev libreadline-dev zlib1g-dev libyaml-dev libffi-dev python3 python3-pip python3-venv python3-dev
    nodejs firefox-esr fonts-liberation fonts-dejavu-core xvfb xauth
    locales tzdata iproute2 iptables tigervnc-standalone-server openbox xdg-utils x11-xserver-utils tigervnc-tools
    novnc websockify fonts-noto-cjk fonts-noto-color-emoji python3-xlib xsettingsd pulseaudio pulseaudio-utils
    x11-utils xdotool libgtk-3-0 ibus ibus-gtk3 gir1.2-ibus-1.0 gir1.2-gtk-3.0 python3-gi gnome-keyring
    libglib2.0-bin libgl1-mesa-dri libegl1 mesa-vulkan-drivers /payload/gh.deb /payload/editor.deb)
apt+=(install -y --no-install-recommends "${packages[@]}")
if [[ $1 == resolve ]]; then
    "${apt[@]}" --print-uris | sed -n "s|^'file:/payload/\(.*\.deb\)' [^ ]* [0-9]* SHA256:\([0-9a-f]*\)$|NEED \1 \2|p"
    exit
fi
"${apt[@]}" -qq >/tmp/install.log || { tail /tmp/install.log; exit 1; }
dpkg --compare-versions "$(dpkg-query -W -f='${Version}' apt)" ge 3.0.4
bash /payload/common.sh
