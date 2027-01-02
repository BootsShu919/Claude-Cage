"""Opt-in P8.5 guest. Keep QEMU isolated exactly as in the P7 desktop lab."""
import json
from pathlib import Path
import runpy
import sys

lab = runpy.run_path("p7-template.py")
folder = Path(sys.argv[1])
name, phase, uid, mac = sys.argv[2:]
disk = folder / "disk.qcow2"
if phase == "first":
    lab["disk"](disk)
    lab["seed"](folder, name, mac, account=json.loads(sys.stdin.buffer.readline()))


def wait_for_shutdown(results):
    print(json.dumps(results[name]), flush=True)
    # EOF on a parent failure also requests a normal ACPI shutdown.
    sys.stdin.buffer.readline()


lab["boot"](folder, {name: (uid, mac)}, phase, disks={name: disk},
            memory=2560, on_ready=wait_for_shutdown)
lab["disk"](disk)
