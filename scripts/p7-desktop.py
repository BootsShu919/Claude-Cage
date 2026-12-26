"""Two fully separate cold boots per real disk. No external network or mounts."""
import json
from pathlib import Path
import runpy
import sys
import tempfile
import uuid

lab = runpy.run_path("p7-template.py")
disks = dict(zip(("p7-a", "p7-b"), map(Path, sys.argv[1:]), strict=True))
with tempfile.TemporaryDirectory(dir=lab["LAB"]) as d:
    run = Path(d)
    # Go emits UTF-8. The Windows console code page can corrupt non-ASCII
    # text or produce invalid surrogates in cloud-init user-data.
    for name, account in zip(disks, json.load(sys.stdin.buffer), strict=True):
        lab["require"](isinstance(account, str) and account, "missing private setup script")
        lab["disk"](disks[name])
        mac = "02:" + uuid.uuid4().bytes[:5].hex(":")
        guests = {name: (str(uuid.uuid4()), mac)}
        lab["seed"](run, name, mac, account=account)
        try:
            boot = lab["boot"]
            first = boot(run, guests, "first", disks=disks, memory=1024)[name]
            again = boot(run, guests, "restart", disks=disks, memory=1024)[name]
            lab["require"](first[:4] == again[:4] and first[4] != again[4], "restart identity")
            if name == "p7-a":
                other = first
            else:
                lab["require"](all(a != b for a, b in zip(first, other)), "identity collision")
            lab["disk"](disks[name])
        except Exception:
            for log in run.glob(name + "-*.log"):
                print(log.read_text(errors="replace")[-900:])
            raise
