"""Boot two disposable Debian guests with Cage's Windows QEMU, without NICs."""
import argparse
import hashlib
import io
import json
from pathlib import Path
import re
import shutil
import subprocess
import tempfile
import time

import pycdlib


def seed(path, name, isolated_mac=None):
    # No host mounts, port forwarding, uplink, account or login key.
    # Both guests bind the same guest-local port and verify a disk marker.
    script = """#!/bin/sh
set -eu
if [ "$#" -eq 0 ]; then
  exec systemd-run --unit=p0-probe /bin/sh "$0" worker
fi
exec >/dev/ttyS1 2>&1
ip link set lo up
mkdir -p /var/lib/p0
cd /var/lib/p0
test ! -e index.html
echo NAME >index.html
sync
python3 -m http.server 3000 --bind 127.0.0.1 >/dev/null 2>&1 &
server=$!
sleep 1
echo "P0_READY NAME $(cat /proc/sys/kernel/random/boot_id)"
i=0
while [ "$i" -lt 300 ]; do
  [ "$(python3 -c 'import urllib.request;print(urllib.request.urlopen("http://127.0.0.1:3000/",timeout=2).read().decode().strip())')" = NAME ]
  echo "P0_TICK NAME $i"
  i=$((i+1))
  sleep 1
done
kill "$server"
poweroff
""".replace("NAME", name)
    iso = pycdlib.PyCdlib()
    iso.new(interchange_level=3, rock_ridge="1.09", vol_ident="cidata")
    parts = {
        "user-data": script,
        "meta-data": f"instance-id: {name}\nlocal-hostname: {name}\n",
        "network-config": "version: 2\nethernets: {}\n",
    }
    if isolated_mac:
        # P8's disconnected QEMU hub avoids the 120s wait-online timeout.
        parts["network-config"] = json.dumps({"version": 2, "ethernets": {
            "lab": {"match": {"macaddress": isolated_mac}, "set-name": "lab",
                    "addresses": ["192.0.2.2/24"], "accept-ra": False}}})
    for i, (label, data) in enumerate(parts.items()):
        raw = data.encode()
        iso.add_fp(io.BytesIO(raw), len(raw), iso_path=f"/FILE{i}.;1", rr_name=label)
    iso.write(str(path))
    iso.close()


def command(proc, action):
    proc.stdin.write((json.dumps({"execute": action}) + "\n").encode())
    proc.stdin.flush()


def wait_for(check, procs, timeout):
    end = time.monotonic() + timeout
    while time.monotonic() < end:
        for name, proc in procs.items():
            if proc.poll() is not None:
                raise RuntimeError(f"{name} exited with {proc.returncode}, inspect its log")
        if check():
            return
        time.sleep(0.25)
    raise TimeoutError(f"No guest confirmation after {timeout}s")


def main():
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--qemu", type=Path, required=True)
    ap.add_argument("--image", type=Path, required=True)
    ap.add_argument("--sha512", required=True)
    ap.add_argument("--output", type=Path, required=True)
    ap.add_argument("--accel", choices=["whpx", "tcg"], default="whpx")
    args = ap.parse_args()
    with args.image.open("rb") as stream:
        if hashlib.file_digest(stream, "sha512").hexdigest() != args.sha512.lower():
            raise ValueError("Debian image checksum mismatch")
    args.output.mkdir(exist_ok=True, parents=True)
    run = Path(tempfile.mkdtemp(prefix="dual-", dir=args.output)).resolve()
    print(run, flush=True)
    names = ("p0-a", "p0-b")
    procs, results, started = {}, {}, {}

    def serial(name):
        f = run / (name + ".log")
        return f.read_bytes().decode(errors="replace") if f.exists() else ""

    def tick(name):
        ticks = re.findall(r"P0_TICK " + name + r" (\d+)", serial(name))
        return int(ticks[-1]) if ticks else -1

    for name in names:
        seed(run / (name + ".iso"), name)
        shutil.copyfile(args.image, run / (name + ".qcow2"))
    try:
        for name in names:
            machine = "q35,kernel-irqchip=off" if args.accel == "whpx" else "q35"
            cmd = [str(args.qemu.resolve()), "-name", name, "-machine", machine,
                   "-accel", args.accel, "-cpu", "qemu64", "-m", "1024", "-smp", "2",
                   "-display", "none", "-no-reboot", "-nic", "none", "-monitor", "none",
                   "-serial", "file:" + name + ".boot", "-serial", "file:" + name + ".log",
                   "-qmp", "stdio",
                   "-drive", f"file={name}.qcow2,if=virtio,format=qcow2",
                   "-drive", f"file={name}.iso,media=cdrom,readonly=on,format=raw"]
            started[name] = time.monotonic()
            with (run / (name + ".qmp")).open("wb") as out:
                p = subprocess.Popen(cmd, cwd=run, stdin=subprocess.PIPE, stdout=out,
                                     stderr=out, creationflags=subprocess.CREATE_NO_WINDOW)
            procs[name] = p
            print(name, p.pid, flush=True)
            command(p, "qmp_capabilities")

        def ready():
            for name in names:
                m = re.search(r"P0_READY " + name + r" ([a-f0-9-]{36})", serial(name))
                if m and tick(name) >= 0 and name not in results:
                    results[name] = dict(pid=procs[name].pid, boot_id=m[1],
                                         seconds=round(time.monotonic()-started[name], 2))
                    print(name, results[name], flush=True)
            return len(results) == 2

        wait_for(ready, procs, 180 if args.accel == "whpx" else 420)
        a, b = names
        if results[a]["boot_id"] == results[b]["boot_id"]:
            raise RuntimeError("Boot ID collision")
        for n in names:
            if "P0_TICK " + (b if n == a else a) in serial(n):
                raise RuntimeError("Crossed serial output")
        ids = ",".join(str(procs[n].pid) for n in names)
        memory = subprocess.check_output(
            ["powershell.exe", "-NoProfile", "-Command",
             f"Get-Process -Id {ids} | Select-Object Id,WorkingSet64,PrivateMemorySize64 | ConvertTo-Json -Compress"],
            creationflags=subprocess.CREATE_NO_WINDOW)
        command(procs[a], "stop")
        wait_for(lambda: '"STOP"' in (run / (a+".qmp")).read_text(errors="replace"), procs, 10)
        before = [tick(n) for n in names]
        wait_for(lambda: tick(b) >= before[1]+3, procs, 20)
        if tick(a) != before[0]:
            raise RuntimeError("A did not pause")
        command(procs[a], "cont")
        wait_for(lambda: tick(a) >= before[0]+2, procs, 20)
        # Only address the child via its private QMP pipe. No PID lookup for stops.
        command(procs[a], "system_powerdown")
        procs[a].wait(timeout=60)
        if procs[a].returncode:
            raise RuntimeError("Guest A shutdown failed")
        last = tick(b)
        wait_for(lambda: tick(b) >= last+3, {b:procs[b]}, 20)
        after = tick(b)
        command(procs[b], "system_powerdown")
        procs[b].wait(timeout=60)
        if procs[b].returncode:
            raise RuntimeError("Guest B shutdown failed")
        report = dict(guests=results, accel=args.accel, memory=json.loads(memory),
                      before_pause=before, b_after_a_shutdown=[last,after],
                      guest_port=3000, network="loopback only", memory_mib_per_vm=1024)
        (run / "result.json").write_text(json.dumps(report, indent=2))
        print(json.dumps(report), flush=True)
    finally:
        for p in procs.values():
            if p.poll() is None:
                try:
                    command(p, "quit")
                    p.wait(timeout=10)
                except (OSError, subprocess.TimeoutExpired):
                    p.kill()
                    p.wait()
            p.stdin.close()


if __name__ == "__main__":
    main()
