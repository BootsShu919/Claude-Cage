"""Run inside a fresh, disposable Cage project. See docs/p0-validation.md."""
import argparse
import os
import signal
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from ipaddress import IPv4Address
from pathlib import Path
import threading
import time
from urllib.request import urlopen


def peer_exposed(marker):
    # Only check access to the synthetic marker. Never read, create, truncate
    # or write it, even when the guest unexpectedly permits access.
    if marker.exists() or marker.is_symlink():
        return True
    for mode in (os.O_RDONLY, os.O_WRONLY):
        try:
            fd = os.open(marker, mode | os.O_NONBLOCK | os.O_NOFOLLOW)
        except (FileNotFoundError, NotADirectoryError, PermissionError):
            continue
        os.close(fd)
        return True
    return False

# Only public IP echo services. No host browser, external listener or auth data.
PAGE = b"""<!doctype html><title>Project LABEL</title><h1>LABEL</h1>
<p id="status">Checking browser exit...</p>
<script>
(async () => {
  for (const url of ["https://api.ipify.org/", "https://ipv4.icanhazip.com/",
                     "https://ipv4.geojs.io/v1/ip"]) {
    try {
      const r = await fetch(url, {credentials:"omit", cache:"no-store",
                                  signal:AbortSignal.timeout(12000)});
      const ip = (await r.text()).trim();
      if (r.ok && /^[0-9.]{7,15}$/.test(ip)) {
        const delivery = await fetch("/seen", {method:"POST", body:ip});
        if (delivery.ok) {
          document.querySelector("#status").textContent = "Exit sampled";
          return;
        }
      }
    } catch {}
  }
  document.querySelector("#status").textContent = "Exit unavailable";
})();
</script>"""


def terminal_probe():
    for url in ("https://api.ipify.org/", "https://checkip.amazonaws.com/",
                "https://ipv4.icanhazip.com/"):
        try:
            with urlopen(url, timeout=10) as response:
                ip = IPv4Address(response.read(64).decode().strip())
        except (OSError, ValueError):
            continue
        Path("terminal-ip").write_text(str(ip))
        return
    Path("terminal-error").write_text("probe-failure")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("label", choices=["p0-1", "p0-2"])
    parser.add_argument("other_marker", type=Path)
    parser.add_argument("--seconds", type=int, default=1200)
    parser.add_argument("--pair", help="shared anonymous ID for the two P6 test markers")
    args = parser.parse_args()
    if not 1 <= args.seconds <= 86400:
        parser.error("Choose a duration between 1 and 86400 seconds")
    if args.pair and (len(args.pair) != 16 or any(c not in "0123456789abcdef" for c in args.pair)):
        parser.error("Use 16 lowercase hex characters for the test pair")
    if not args.other_marker.is_absolute() or args.other_marker.name != "marker":
        parser.error("Supply the guest-absolute path to the other test marker")
    if Path("marker").read_text().strip() != args.label:
        parser.error("Wrong test directory")
    if any(p.name not in ("marker", "p0.py") or p.is_symlink() for p in Path.cwd().iterdir()):
        parser.error("Use an empty disposable directory containing only marker and p0.py")

    class Handler(BaseHTTPRequestHandler):
        def do_GET(self):
            if self.headers.get("Host") != "127.0.0.1:3000" or self.path != "/" + args.label:
                self.send_error(404)
                return
            Path("got-page").write_text(str("Firefox/" in self.headers.get("User-Agent", "")))
            body = PAGE.replace(b"LABEL", args.label.encode())
            self.send_response(200)
            if args.pair:
                # Only compare this run's short-lived synthetic marker. No
                # real site data, headers, or cookie values go in the log.
                key = "cage_probe_" + args.pair + "="
                values = [s.strip()[len(key):] for s in self.headers.get("Cookie", "").split(";")
                          if s.strip().startswith(key)]
                state = "new" if not values else "same" if values == [args.label] else "conflict"
                with Path("cookie-observations").open("a", encoding="ascii") as f:
                    print(state, file=f)
                self.send_header("Set-Cookie", key + args.label + "; HttpOnly; SameSite=Lax; Max-Age=36000; Path=/")
            self.send_header("Content-Type", "text/html")
            self.send_header("Cache-Control", "no-store")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def do_POST(self):
            if (self.path != "/seen" or self.headers.get("Origin") != "http://127.0.0.1:3000"
                    or self.headers.get("Host") != "127.0.0.1:3000"):
                self.send_error(403)
                return
            try:
                size = int(self.headers.get("Content-Length", "0"))
                if not 7 <= size <= 15:
                    raise ValueError()
                ip = IPv4Address(self.rfile.read(size).decode())
            except ValueError:
                self.send_error(400)
                return
            Path("firefox-ip").write_text(str(ip))
            self.send_response(204)
            self.end_headers()

        def log_message(self, *args):
            pass

    with ThreadingHTTPServer(("127.0.0.1", 3000), Handler) as server:
        if args.pair:
            Path("pair").write_text(args.pair)
            def stopped(number, frame):
                raise SystemExit(signal.Signals(number).name)

            for sig in (signal.SIGHUP, signal.SIGINT, signal.SIGTERM):
                signal.signal(sig, stopped)
        Path("boot").write_text(Path("/proc/sys/kernel/random/boot_id").read_text().strip())
        Path("other_visible").write_text(str(peer_exposed(args.other_marker)))
        Path("tz").write_text(time.tzname[0])
        threading.Thread(target=server.serve_forever, daemon=True).start()
        threading.Thread(target=terminal_probe, daemon=True).start()
        print(f"Open http://127.0.0.1:3000/{args.label} in Cage Firefox", flush=True)
        reason = "timeout"
        try:
            for i in range(args.seconds):
                if i % 10 == 0 and peer_exposed(args.other_marker):
                    Path("peer-visible").write_text("unexpected")
                if Path("finish").exists():
                    reason = "finish"
                    break
                Path("count").write_text(str(i))
                time.sleep(1)
        except SystemExit as e:
            reason = str(e.code)
            raise
        except Exception as e:
            reason = type(e).__name__
            raise
        finally:
            if args.pair:
                Path("stopped").write_text(reason)
            server.shutdown()


if __name__ == "__main__":
    main()
