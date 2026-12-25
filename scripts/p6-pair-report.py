"""Compare two live p0-guest-probe runs. Print no IP, VM ID, or profile data."""
import argparse
import json
import re
import time
from ipaddress import IPv4Address
from pathlib import Path
from uuid import UUID


def observation(directory, file):
    path = directory / file
    if path.is_symlink() or not path.is_file() or path.stat().st_size > 65536:
        raise ValueError(file)
    return path.read_text(encoding="ascii").strip()


def sample(directory, label):
    def load(file):
        return observation(directory, file)

    if load("marker") != label:
        raise ValueError("marker")
    pair = load("pair")
    if not re.fullmatch("[a-f0-9]{16}", pair):
        raise ValueError("pair")
    ip = IPv4Address(load("terminal-ip"))
    browser = IPv4Address(load("firefox-ip"))
    cookies = load("cookie-observations").splitlines()
    stamp = (directory / "got-page").stat().st_mtime
    if stamp < max((directory / f).stat().st_mtime for f in ("marker", "boot", "pair")):
        raise ValueError("stale marker")
    report = {
        "probe_running": not (directory / "stopped").exists() and not (directory / "finish").exists(),
        "firefox_received": load("got-page") == "True",
        "no_foreign_marker": bool(cookies) and all(s in ("new", "same") for s in cookies),
        "browser_marker_persisted": len(cookies) >= 2 and cookies[0] == "new" and all(
            other == "same" for other in cookies[1:]
        ),
        "peer_hidden": load("other_visible") == "False" and not (directory / "peer-visible").exists(),
        "guest_browser_exit_equal": ip.is_global and browser == ip,
        "http_at_utc": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(stamp)),
    }
    return report, UUID(load("boot")), ip, pair


def ticks(directory):
    # A guest can be between truncating the shared file and writing a tick.
    for _ in range(5):
        value = observation(directory, "count")
        if value:
            return int(value)
        time.sleep(.05)
    raise ValueError("count")


def compare(a, b, wait=time.sleep, minutes=0, clock=time.monotonic):
    before = [ticks(d) for d in (a, b)]
    identity = [(observation(d, "boot"), observation(d, "pair")) for d in (a, b)]
    start = previous = clock()
    intervals = 0
    while True:
        wait(30 if minutes else 3)
        after = [ticks(d) for d in (a, b)]
        now = clock()
        intervals += 1
        advanced = all(y > x >= 0 for x, y in zip(before, after))
        same = identity == [(observation(d, "boot"), observation(d, "pair")) for d in (a, b)]
        timely = now - previous <= 45
        if not (advanced and same and timely) or now - start >= minutes * 60:
            break
        before, previous = after, now
    av, aid, aip, apair = sample(a, "p0-1")
    bv, bid, bip, bpair = sample(b, "p0-2")
    result = {
        "same_test_pair": apair == bpair,
        "different_vms": aid != bid,
        "different_exits": aip != bip,
        "both_tasks_advanced": advanced,
        "same_guests_throughout": same,
        "no_sampling_gap": timely,
    }
    result["passed"] = all(result.values()) and all(
        v for row in (av, bv) for v in row.values() if isinstance(v, bool)
    )
    stalled = [name for name, x, y in zip(("A", "B"), before, after) if not y > x >= 0]
    return {**result, "intervals": intervals, "elapsed_seconds": round(now - start, 2),
            "stalled": stalled,
            "A": av, "B": bv}


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("a", type=Path)
    parser.add_argument("b", type=Path)
    parser.add_argument("--minutes", type=int, default=0,
                        help="Check both counters every 30 seconds for this long (default: one 3s check)")
    args = parser.parse_args()
    if not 0 <= args.minutes <= 1440:
        parser.error("duration must be between 0 and 1440 minutes")
    try:
        evidence = compare(args.a, args.b, minutes=args.minutes)
    except (OSError, ValueError):
        parser.error("missing or invalid paired evidence; ensure both probes are live and revisit both pages")
    print(json.dumps(evidence, indent=2))
    raise SystemExit(0 if evidence["passed"] else 1)
