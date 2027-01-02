"""P7.0 offline Windows lab. No installed Cage profile, shared folders or uplinks."""
import ctypes
import hashlib
import io
import json
from pathlib import Path
import re
import shutil
import struct
import subprocess
import tempfile
import time
import uuid

import pycdlib


HERE = Path(__file__).resolve().parent
LAB = HERE.parents[1] / ".p0"
BIN = LAB / "bin/runtime/qemu"
SOURCE = LAB / "debian.qcow2"
AGENT = LAB / "lima-guestagent"
# The local P0 test fixture and the P6 Linux/amd64 build, not a release manifest.
DEBIAN = ("95353a3ba8480eb3560ccbb6cff82738d9d0fb066cc30fff9ce8d6978468f8cb"
          "82d5b935b8f150d3f481f33dba62be6b2236e7a79111e33569762269867a2e42")
PAYLOAD = "2df90817800584484abf68e14e3de2e7178c7c7ee6ef58a5a99f455e0b2aca2b"
HIDDEN = subprocess.CREATE_NO_WINDOW


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def digest(path, algo="sha256"):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, algo).hexdigest()


def space():
    # MEMORYSTATUSEX: two DWORDs then seven 64-bit counters.
    data = (ctypes.c_uint64 * 8)(64)
    require(ctypes.windll.kernel32.GlobalMemoryStatusEx(data), "memory check failed")
    return min(data[2], data[4]) >> 20


def disk(path):
    # Refuse external references before qemu-img can follow them.
    require(path.is_file() and not path.is_symlink() and path.stat().st_nlink == 1,
            "expected private disk file")
    with path.open("rb") as f:
        magic, version, offset, length, features = struct.unpack(">4sIQI52xQ", f.read(80))
    require(magic == b"QFI\xfb" and version == 3 and not (offset or length or features & 4),
            "expected standalone qcow2 v3")

    def img(*args):
        return subprocess.check_output([BIN / "qemu-img.exe", *args, "-f", "qcow2", path],
                                       timeout=60, creationflags=HIDDEN)
    img("check")


def clone(template, expected, dst):
    stage = dst.with_suffix(".partial")
    with template.open("rb") as src, stage.open("xb") as out:
        shutil.copyfileobj(src, out)
    if digest(stage) != expected:
        raise ValueError("clone mismatch")
    disk(stage)
    stage.rename(dst)


def seed(run, name, mac, audit=None, account=None):
    builder = name == "p7-build"
    script = (HERE / ("p7-build.sh" if builder else "p7-probe.sh")).read_text()
    users = [] if builder else [name, name + "-browser"]
    config = {"users": [{"name": u, "lock_passwd": True} for u in users],
              "ssh_genkeytypes": ["ed25519"], "ssh_deletekeys": True,
              "write_files": [{"path": "/var/lib/cloud/scripts/per-boot/p7.sh",
                               "permissions": "0700", "content": script}]}
    if account:
        # P7.3 supplies the rendered account script for this one private disk.
        worker = name.replace("-", "")
        config["users"] = [{"name": worker, "lock_passwd": True,
                            "sudo": "ALL=(ALL) NOPASSWD:ALL"}]
        config["write_files"].append({"path": "/usr/local/lib/p7-account",
                                      "permissions": "0755", "content": account})
    network = {"version": 2, "ethernets": {"p7nic": {"match": {"macaddress": mac},
               "set-name": "p7nic", "addresses": ["192.0.2.2/24"], "accept-ra": False}}}
    files = {"user-data": b"#cloud-config\n" + json.dumps(config).encode(),
             "meta-data": f"instance-id: {name}\nlocal-hostname: {name}\n".encode(),
             "network-config": json.dumps(network).encode()}
    if builder:
        if audit:
            files["audit.sh"] = audit
        files["guestagent"] = AGENT.read_bytes()
        require(hashlib.sha256(files["guestagent"]).hexdigest() == PAYLOAD, "unexpected agent")
    iso = pycdlib.PyCdlib()
    iso.new(interchange_level=3, rock_ridge="1.09", vol_ident="cidata")
    for i, (key, value) in enumerate(files.items()):
        iso.add_fp(io.BytesIO(value), len(value), iso_path=f"/FILE{i}.;1", rr_name=key)
    iso.write(str(run / (name + ".iso")))
    iso.close()


def send(proc, action, **args):
    proc.stdin.write((json.dumps({"execute": action, "arguments": args}) + "\n").encode())
    proc.stdin.flush()


def boot(run, guests, phase, target=None, disks=None, memory=320, on_ready=None):
    procs, results = {}, {}
    start = time.monotonic()
    try:
        for name, (uid, mac) in guests.items():
            require(space() >= 1080 + memory, "host commit reserve too low for another test VM")
            prefix = name + "-" + phase
            system = str(disks[name] if disks else name + ".qcow2").replace(",", ",,")
            # Each QEMU has a separate single-port internal hub. No host network backend.
            cmd = [BIN / "qemu-system-x86_64.exe", "-name", name, "-uuid", uid,
                   "-machine", "q35,kernel-irqchip=off", "-accel", "whpx", "-cpu", "qemu64",
                   "-m", str(memory), "-smp", "1", "-display", "none", "-monitor", "none",
                   "-no-reboot", "-serial", "file:" + prefix + ".boot", "-serial", "file:" + prefix + ".log",
                   "-qmp", "stdio", "-netdev", "hubport,id=isolated,hubid=0",
                   "-device", "virtio-net-pci,netdev=isolated,mac=" + mac,
                   "-drive", f"file={system},if=virtio,format=qcow2",
                   "-drive", f"file={name}.iso,media=cdrom,readonly=on,format=raw"]
            if phase in ("build", "audit"):
                drive = str(target or "stage.qcow2").replace(",", ",,")
                mode = ",readonly=on" if phase == "audit" else ""
                cmd += ["-device", "virtio-scsi-pci,id=scsi0",
                        "-drive", f"file={drive},if=none,id=target,format=qcow2{mode}"]
            with (run / (prefix + ".qmp")).open("wb") as out:
                proc = subprocess.Popen(cmd, cwd=run, stdin=subprocess.PIPE, stdout=out, stderr=out,
                                        creationflags=HIDDEN | subprocess.BELOW_NORMAL_PRIORITY_CLASS)
            procs[name] = proc
            send(proc, "qmp_capabilities")
        attached = False
        while len(results) < len(guests):
            require(space() >= 768, "host needs memory, stopping lab guests")
            require(time.monotonic() - start < 200, "guest timeout")
            for name, proc in procs.items():
                log = run / f"{name}-{phase}.log"
                data = log.read_text(errors="replace") if log.exists() else ""
                failure = re.search(r"FAIL (build|probe) line [0-9]+", data)
                if failure:
                    raise RuntimeError(f"{name} {phase}: {failure[0]}")
                if phase in ("build", "audit"):
                    if "ATTACH" in data and not attached:
                        send(proc, "device_add", driver="scsi-hd", bus="scsi0.0",
                             drive="target", serial="p7target")
                        attached = True
                    if attached and ("AUDITED" if phase == "audit" else "SEALED") in data:
                        results[name] = True
                        break
                require(proc.poll() is None, f"{name} exited before readiness ({phase})")
                match = re.search(r"^READY (.+)\n", data, re.M)
                if match:
                    who, step, machine, key, uid, mac, boot_id = match[1].split()
                    require((who, step) == (name, phase) and (uid.lower(), mac) == guests[name]
                            and re.fullmatch("[0-9a-f]{32}", machine)
                            and re.fullmatch("[0-9a-f]{64}", key)
                            and str(uuid.UUID(boot_id)) == boot_id, "invalid identity")
                    results[name] = (machine, key, uid, mac, boot_id)
            time.sleep(.25)
        if on_ready:
            on_ready(results)
        for name, proc in procs.items():
            if phase not in ("build", "audit"):
                send(proc, "system_powerdown")
            require(proc.wait(timeout=45) == 0, "guest shutdown failed")
        print(phase, round(time.monotonic() - start, 2), "seconds", flush=True)
        return results
    finally:
        for proc in procs.values():
            if proc.poll() is None:
                proc.kill()  # Only handles created above. Never stop by process name.
                proc.wait()
            proc.stdin.close()


def exercise(run):
    stage = run / "stage.qcow2"
    for dst in (stage, run / "p7-build.qcow2"):
        shutil.copyfile(SOURCE, dst)
        require(digest(dst, "sha512") == DEBIAN, "source copy changed")
    guests = {}
    for name in ("p7-build", "p7-a", "p7-b"):
        mac = "02:" + uuid.uuid4().bytes[:5].hex(":")
        guests[name] = (str(uuid.uuid4()), mac)
        seed(run, name, mac)
    boot(run, {"p7-build": guests.pop("p7-build")}, "build")
    disk(stage)
    template = stage.rename(run / "template.qcow2")
    expected = digest(template)
    start = time.monotonic()
    for name in guests:
        clone(template, expected, run / (name + ".qcow2"))
    print("template bytes", template.stat().st_size, "two copies and checks",
          round(time.monotonic() - start, 2), "seconds", flush=True)
    first = boot(run, guests, "first")
    require(all(a != b for a, b in zip(first["p7-a"], first["p7-b"])), "identity collision")
    require(digest(template) == expected, "template changed")
    offline = template.rename(run / "offline.qcow2")
    again = boot(run, guests, "restart")
    for name in guests:
        require(first[name][:4] == again[name][:4] and first[name][4] != again[name][4],
                "identity changed or did not cold boot")
        disk(run / (name + ".qcow2"))
    require(digest(offline) == expected, "offline template changed")
    # Negative control: a changed template must never publish a third disk.
    with offline.open("ab") as f:
        f.write(b"tampered")
    rejected = run / "rejected.qcow2"
    try:
        clone(offline, expected, rejected)
    except ValueError as err:
        require(str(err) == "clone mismatch" and not rejected.exists(), "bad rejection")
    else:
        raise RuntimeError("published corrupt disk")
    print("PASS: separate identities, persistent disk changes, independent cold boots, tamper rejection")


if __name__ == "__main__":
    require(digest(SOURCE, "sha512") == DEBIAN, "unexpected Debian fixture")
    require(shutil.disk_usage(LAB).free > 6 << 30, "low disk space")
    with tempfile.TemporaryDirectory(prefix="p7-", dir=LAB) as folder:
        exercise(Path(folder))
