"""Windows P8.0 lab only. Run from scripts with the P0 toolchain and image."""
import argparse
import ctypes as c
import runpy
import shutil
import statistics
import subprocess
import tempfile
import time
import uuid
from pathlib import Path

HERE = Path(__file__).resolve().parent
GUEST = 2560  # All budgets are in MiB.


def slots(total, available, commit, guest=GUEST):
    # Prototype for manual projects, not used to authorize any Cage launch.
    if not total or total < 0 or available is None or commit is None or guest < 2048:
        return 0
    physical = available - max(2048, (total + 7) // 8)
    return max(0, min(physical, commit - 2048) // (guest + 512))


class Info(c.Structure):
    _fields_ = ([("size", c.c_uint32)] + [(k, c.c_size_t) for k in
                "commit limit peak total available cache kernel paged nonpaged page".split()]
                + [(k, c.c_uint32) for k in ("handles", "processes", "threads")])


def sample(procs):
    info = Info()
    if not c.windll.psapi.GetPerformanceInfo(c.byref(info), c.sizeof(info)):
        raise c.WinError()
    total, available, commit = [n * info.page >> 20 for n in
                                (info.total, info.available, info.limit - info.commit)]
    if available < max(2048, (total + 7) // 8) or commit < 2048:
        raise RuntimeError("host reserve reached")
    private = resident = 0
    for proc in procs.values():
        if proc.poll() is not None:
            raise RuntimeError("unexpected guest exit")
        # PROCESS_MEMORY_COUNTERS_EX: two DWORDs followed by nine SIZE_Ts on x64.
        data = (c.c_uint64 * 10)()
        if not c.windll.psapi.GetProcessMemoryInfo(c.c_void_p(int(proc._handle)), data, c.sizeof(data)):
            raise c.WinError()
        private += data[9]
        resident += data[2]
    return total, available, commit, private >> 20, resident >> 20


def measure(procs, phase):
    rows = []
    for _ in range(7):
        time.sleep(0.5)
        rows.append(sample(procs))
    print(phase, len(procs), *map(statistics.median, zip(*rows)), flush=True)


def lab(folder):
    if c.sizeof(c.c_void_p) != 8:
        raise RuntimeError("requires 64-bit Python")
    p0 = runpy.run_path(str(HERE / "p0-dual-vm.py"))
    p7 = runpy.run_path(str(HERE / "p7-template.py"))
    image, qemu = p7["SOURCE"], p7["BIN"] / "qemu-system-x86_64.exe"
    p7["require"](p7["digest"](image, "sha512") == p7["DEBIAN"], "unexpected test image")
    p7["require"](shutil.disk_usage(folder).free > 6 << 30, "low disk space")
    procs = {}
    print("phase n total available commit_free private_sum working_set_sum (MiB)")
    measure(procs, "before")
    try:
        for name in ("p8a", "p8b", "p8c"):
            if not slots(*sample(procs)[:3]):
                print("budget blocked", name)
                break
            disk = folder / (name + ".qcow2")
            shutil.copyfile(image, disk)
            mac = "02:" + uuid.uuid4().bytes[:5].hex(":")
            p0["seed"](folder / (name + ".iso"), name, isolated_mac=mac)
            args = [qemu, "-name", name, "-machine", "q35,kernel-irqchip=off", "-accel", "whpx",
                    "-cpu", "qemu64", "-m", str(GUEST), "-smp", "1", "-display", "none",
                    "-no-reboot", "-monitor", "none", "-qmp", "stdio",
                    # Private to this QEMU process. No host, user-mode NAT or external link.
                    "-netdev", "hubport,id=offline,hubid=0",
                    "-device", f"virtio-net-pci,netdev=offline,mac={mac}",
                    "-serial", "null", "-serial", "file:" + name + ".log",
                    "-drive", f"file={name}.qcow2,if=virtio,format=qcow2",
                    "-drive", f"file={name}.iso,media=cdrom,readonly=on,format=raw"]
            if not slots(*sample(procs)[:3]):
                print("budget blocked", name)
                break
            proc = subprocess.Popen(args, cwd=folder, stdin=subprocess.PIPE, stdout=subprocess.DEVNULL,
                                    creationflags=subprocess.CREATE_NO_WINDOW | subprocess.BELOW_NORMAL_PRIORITY_CLASS)
            procs[name] = proc
            p0["command"](proc, "qmp_capabilities")
            log = folder / (name + ".log")

            def ready():
                sample(procs)
                return log.exists() and f"P0_TICK {name} " in log.read_text(errors="replace")

            p0["wait_for"](ready, procs, 90)
            measure(procs, "up")
        while procs:
            name = next(reversed(procs))
            proc = procs[name]
            p0["command"](proc, "system_powerdown")
            if proc.wait(timeout=45) != 0:
                raise RuntimeError("guest shutdown failed")
            del procs[name]
            measure(procs, "down")
    finally:
        for proc in procs.values():
            if proc.poll() is None:
                proc.kill()  # Only disposable child handles created above.
                proc.wait()


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--offline", action="store_true", help="boot up to three disposable WHPX guests")
    args = parser.parse_args()
    for gib in (16, 32, 64):
        total = gib * 1024
        reserve = total // 8
        for guest in (2048, 2560, 4096, 8192):
            cost = guest + 512
            for available, commit, expected in (
                (reserve + cost, 2048 + cost, 1), (reserve + cost - 1, total, 0),
                (total, 2048 + cost - 1, 0), (total, None, 0), (None, total, 0),
                (reserve, 2048, 0), (total, 2048 + cost, 1),
            ):
                if slots(total, available, commit, guest) != expected:
                    raise RuntimeError((gib, guest, available, commit, expected))
        print(gib, "GiB: budget boundaries passed")
    for available, commit, expected in ((24, 26, 6), (10, 11, 2), (12, 3, 0), (6, 8, 0)):
        if slots(32768, available * 1024, commit * 1024) != expected:
            raise RuntimeError("unexpected 32 GiB estimate")
    if args.offline:
        with tempfile.TemporaryDirectory(prefix="p80-") as folder:
            lab(Path(folder))
