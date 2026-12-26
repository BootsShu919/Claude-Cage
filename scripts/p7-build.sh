#!/bin/bash
# Run in a disposable builder. The target has never booted, even during setup.
set -eu
exec >/dev/ttyS1 2>&1
trap 'echo "FAIL build line $LINENO"' ERR
echo ATTACH
for i in {1..100}; do
    if [ -b /dev/sda1 ] && [ "$(lsblk -dn -o SERIAL /dev/sda)" = p7target ]; then break; fi
    sleep .2
done
test "$(findmnt -no SOURCE /)" = /dev/vda1
test "$(lsblk -dn -o SERIAL /dev/sda)" = p7target
mkdir /payload /target
mount -o ro /dev/sr0 /payload
mount /dev/sda1 /target
install -D -m 0755 /payload/guestagent /target/usr/local/bin/lima-guestagent
sync
umount /target
mount -o ro,noload /dev/sda1 /target
cd /target
cmp /payload/guestagent usr/local/bin/lima-guestagent
test ! -s etc/machine-id
if [ -L var/lib/dbus/machine-id ]; then
    test "$(readlink var/lib/dbus/machine-id)" = /etc/machine-id
else
    test ! -s var/lib/dbus/machine-id
fi
test ! -e var/lib/systemd/random-seed
test ! -e var/lib/cloud/instance
test -z "$(ls -A home)"
test -z "$(awk -F: '$3 >= 1000 && $3 < 65534 {print $1}' etc/passwd)"
hits=$(find . \( -name 'ssh_host_*' -o -name authorized_keys -o -name authorized_keys2 -o -name '.claude*' \
    -o -name claude -o -name claude-code -o -name .mozilla -o -name 'p7-*' \) -print)
if [ -n "$hits" ]; then printf '%s\n' "$hits"; false; fi
cd /
umount /target /payload
echo SEALED
systemctl poweroff --no-block
