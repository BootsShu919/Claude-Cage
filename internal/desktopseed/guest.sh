#!/bin/bash
# NoCloud script on a throwaway OS. The second disk is data, never a boot device.
set -Eeuo pipefail
exec >/dev/ttyS1 2>&1
trap 'echo "FAIL $LINENO"; systemctl poweroff --no-block' ERR
test "$(findmnt -no SOURCE /)" = /dev/vda1
test -z "$(ip route show default)"
mkdir /payload /target
tar -xf /dev/vdb -C /payload
phase=$(cat /payload/phase)
if [[ $phase != resolve ]]; then
    echo ATTACH
    for i in {1..150}; do
        if [[ -b /dev/sda1 ]]; then break; fi
        sleep .2
    done
    test "$(lsblk -dn -o SERIAL /dev/sda)" = p7target
fi
if [[ $phase == audit ]]; then
    test "$(blockdev --getro /dev/sda)" = 1
    mount -o ro,noload,noexec,nosuid,nodev /dev/sda1 /target
    cmp /payload/guestagent /target/usr/local/bin/lima-guestagent
    bash /payload/audit.sh
    for name in mise zshenv zshrc user.json machine.json; do
        test ! -L "/target/usr/local/share/cage-defaults/$name"
        test -s "/target/usr/local/share/cage-defaults/$name"
    done
    for tool in firefox-esr code-server node npm gh zsh Xtigervnc python3; do
        test -e "/target/usr/bin/$tool" || test -L "/target/usr/bin/$tool"
    done
    test ! -e /target/etc/claude-code
    test ! -e /target/usr/sbin/policy-rc.d
    umount /target
else
    root=()
    if [[ $phase == build ]]; then
        test "$(blockdev --getro /dev/sda)" = 0
        growpart /dev/sda 1
        mount /dev/sda1 /target
        resize2fs /dev/sda1
        mkdir /target/payload
        mount --bind /payload /target/payload
        mount -o remount,bind,ro /target/payload
        mount -t proc proc /target/proc
        mount -t sysfs -o ro sys /target/sys
        mount --bind /dev /target/dev
        for d in tmp run; do mount -t tmpfs tmpfs "/target/$d"; done
        test ! -e /target/usr/sbin/policy-rc.d
        printf '#!/bin/sh\nexit 101\n' > /target/usr/sbin/policy-rc.d
        chmod 755 /target/usr/sbin/policy-rc.d
        root=(chroot /target)
    fi
    "${root[@]}" env SYSTEMD_OFFLINE=1 DEBIAN_FRONTEND=noninteractive bash /payload/packages.sh "$phase"
    if [[ $phase == build ]]; then
        install -D -m 0755 /payload/guestagent /target/usr/local/bin/lima-guestagent
        rm /target/usr/sbin/policy-rc.d
        # dbus postinst creates a private ID even in a chroot. Link it to
        # systemd's first-boot ID on this never-booted target only.
        test ! -s /target/etc/machine-id
        ln -sfn /etc/machine-id /target/var/lib/dbus/machine-id
        # Discard only upstream npm build defaults on the pristine target.
        # The independent audit still rejects every .npmrc, anywhere.
        rm -f /target/usr/lib/node_modules/npm/.npmrc \
            /target/usr/lib/code-server/lib/vscode/extensions/{css,json,html}-language-features/server/.npmrc
        umount /target/{tmp,run,dev,sys,proc,payload}
        rmdir /target/payload
        if [[ -d /target/root/.ssh ]]; then rmdir /target/root/.ssh; fi
        find /target/var/log -xdev -type f -exec truncate -s 0 {} +
        sync
        umount /target
    fi
fi
echo
echo COMPLETE
systemctl poweroff --no-block
