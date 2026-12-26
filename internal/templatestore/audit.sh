#!/bin/bash
# Run only in a disposable inspector. Never chroot into or execute target code.
set -euo pipefail
trap 'echo "offline audit failed at line $LINENO" >&2' ERR
test "$(blockdev --getro /dev/sda)" = 1
test "$(findmnt -no SOURCE /target)" = /dev/sda1
cd /target
test -s etc/passwd
test -s etc/os-release || test -s usr/lib/os-release
test ! -L etc/machine-id
test ! -s etc/machine-id
if [ -L var/lib/dbus/machine-id ]; then
    test "$(readlink var/lib/dbus/machine-id)" = /etc/machine-id
else
    test ! -s var/lib/dbus/machine-id
fi
awk -F: '$3 >= 1000 && $3 < 65534 {exit 1} $3 == 0 && $1 != "root" {exit 1}' etc/passwd
for d in home tmp var/tmp var/lib/cloud var/lib/dhcp var/lib/NetworkManager var/cache/cage-package-build; do
    test ! -L "$d"
    if [ -e "$d" ]; then
        entries=$(find "$d" -mindepth 1 -print -quit)
        test -z "$entries" || { echo "nonempty $d" >&2; exit 1; }
    fi
done
# Debian zsh's completion function is executable source, not shell history.
# Admit only this regular file at the exact path with the reviewed digest.
completion=./usr/share/zsh/functions/Completion/Base/_history
if [ -e "$completion" ] || [ -L "$completion" ]; then
    test -f "$completion" && test ! -L "$completion" || exit 1
    test "$(sha256sum < "$completion")" = "f3fb353602774fbd7243a726bb3b848e8436a867cb2f09e00176d5481a9f8c58  -"
fi
# Fail even on dangling links. Do not print matched filenames or secrets.
hits=$(find . -xdev \( -name 'ssh_host_*' -o -name authorized_keys -o -name authorized_keys2 \
    -o -name .ssh -o -name 'id_ed25519*' -o -name 'id_rsa*' -o -name random-seed \
    -o -name '*.lease' -o -name '*.leases' -o \( -name '*_history' ! -path "$completion" \) -o -name .npmrc \
    -o -name '.claude*' -o -name claude -o -name claude-code -o -name 'anthropic.claude-code*' \
    -o -name .mozilla -o -name profiles.ini -o -name cookies.sqlite -o -name logins.json \
    -o -name browser-password -o -name browser-control.json -o -name 'p7-*' \) -print -quit)
test -z "$hits" || { echo 'forbidden guest state' >&2; exit 1; }
logs=$(find var/log -xdev -type f ! -size 0 -print -quit)
test -z "$logs"
