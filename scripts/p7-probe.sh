#!/bin/bash
# Installed only on a clone, by its own NoCloud seed. Runs again after poweroff.
set -euo pipefail
exec >/dev/ttyS1 2>&1
trap 'echo "FAIL probe line $LINENO"' ERR
name=$(hostname)
case "$name" in
    p7-a|p7-b) ;;
    *) exit 1 ;;
esac
test "$(ls /sys/class/net | xargs)" = "lo p7nic"
routes=$(ip route show default && ip -6 route show default)
test -z "$routes"
# The project's memory-reserve service adds RAM-only zram devices on reboot.
# Keep checking the exact set of persistent disks, including unexpected buses.
disks=$(lsblk -dn -o NAME,TYPE | awk '$2=="disk" && $1 !~ /^zram[0-9]+$/ {print $1}')
test "$disks" = vda
mounts=$(findmnt -rn -o FSTYPE)
if grep -Eq '^(9p|virtiofs|fuse.sshfs)$' <<<"$mounts"; then false; fi
test ! -e /dev/sda
test ! -e /dev/vdb
test -z "$(command -v claude || true)"
test ! -e /etc/claude-code
worker=$name
browser="$name-browser"
if [ -f /usr/local/lib/p7-account ]; then
    worker=${name/-/}
    browser=${worker}browser
    runuser -u "$worker" -- bash -eu /usr/local/lib/p7-account
fi
test "$(ls -A /home | LC_ALL=C sort | xargs)" = "$worker $browser"
test "$(id -u "$worker")" != "$(id -u "$browser")"
test -s /etc/ssh/ssh_host_ed25519_key.pub
test -s /etc/ssh/ssh_host_ed25519_key
test -s /etc/machine-id
for u in "$worker" "$browser"; do
    test ! -s "/home/$u/.ssh/authorized_keys"
done
test "$(cat /var/lib/cloud/data/instance-id)" = "$name"
agent=/usr/local/bin/lima-guestagent
marker=/var/lib/p7-owner
profile=/home/$browser/.mozilla/p7-test
if [ ! -e "$marker" ]; then
    test ! -e "$profile"
    runuser -u "$browser" -- mkdir -pm 700 "$profile"
    runuser -u "$browser" -- sh -c 'umask 077; id -un >"$1/marker"' sh "$profile"
    "$agent" --version | grep -q 'lima-guestagent version'
    printf '%s\n' "$name" >"$marker"
    if [ "$name" = p7-a ]; then
        mv "$agent" "$agent.disabled"
    fi
    phase=first
else
    phase=restart
fi
test "$(cat "$marker")" = "$name"
test "$(runuser -u "$browser" -- cat "$profile/marker")" = "$browser"
if runuser -u "$worker" -- test -r "$profile/marker"; then false; fi
if [ "$name" = p7-a ]; then
    test ! -e "$agent"
    test -x "$agent.disabled"
else
    "$agent" --version | grep -q 'lima-guestagent version'
    test ! -e "$agent.disabled"
fi
sync
# The host discards the temporary serial logs. Never copy private keys.
key=$(awk '{print $2}' /etc/ssh/ssh_host_ed25519_key.pub | sha256sum | cut -d' ' -f1)
echo "READY $name $phase $(cat /etc/machine-id) $key $(cat /sys/class/dmi/id/product_uuid) $(cat /sys/class/net/p7nic/address) $(cat /proc/sys/kernel/random/boot_id)"
