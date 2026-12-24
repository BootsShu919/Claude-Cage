"""Run inside a fresh, disposable Cage project. See docs/p0-validation.md."""
import argparse
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from ipaddress import IPv4Address
from pathlib import Path
import threading
import time
from urllib.request import urlopen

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
    args = parser.parse_args()
    if not args.other_marker.is_absolute() or args.other_marker.name != "marker":
        parser.error("Supply the guest-absolute path to the other test marker")
    if Path("marker").read_text().strip() != args.label:
        parser.error("Wrong test directory")
    if any(p.name not in ("marker", "p0.py") or p.is_symlink() for p in Path.cwd().iterdir()):
        parser.error("Use an empty disposable directory containing only marker and p0.py")

    class Handler(BaseHTTPRequestHandler):
        def do_GET(self):
            if self.path != "/" + args.label:
                self.send_error(404)
                return
            Path("got-page").write_text(str("Firefox/" in self.headers.get("User-Agent", "")))
            body = PAGE.replace(b"LABEL", args.label.encode())
            self.send_response(200)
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
        Path("boot").write_text(Path("/proc/sys/kernel/random/boot_id").read_text().strip())
        Path("other_visible").write_text(str(args.other_marker.exists()))
        Path("tz").write_text(time.tzname[0])
        threading.Thread(target=server.serve_forever, daemon=True).start()
        threading.Thread(target=terminal_probe, daemon=True).start()
        print(f"Open http://127.0.0.1:3000/{args.label} in Cage Firefox", flush=True)
        try:
            for i in range(1200):
                if Path("finish").exists():
                    break
                Path("count").write_text(str(i))
                time.sleep(1)
        finally:
            server.shutdown()


if __name__ == "__main__":
    main()
