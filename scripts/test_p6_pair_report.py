import json
import runpy
import tempfile
import unittest
from pathlib import Path
from uuid import uuid4


compare = runpy.run_path(str(Path(__file__).with_name("p6-pair-report.py")))["compare"]


class PairReportTest(unittest.TestCase):
    def setUp(self):
        root = tempfile.TemporaryDirectory()
        self.addCleanup(root.cleanup)
        self.a, self.b = Path(root.name) / "a", Path(root.name) / "b"
        for index, directory in enumerate([self.a, self.b], start=1):
            directory.mkdir()
            ip = "1.1.1.1" if index == 1 else "8.8.8.8"
            for name, value in {
                "marker": f"p0-{index}", "pair": "0123456789abcdef", "boot": str(uuid4()), "terminal-ip": ip,
                "firefox-ip": ip, "count": "3", "got-page": "True", "other_visible": "False",
                "cookie-observations": "new\nsame\n",
            }.items():
                (directory / name).write_text(value, encoding="ascii")

    def advance(self, _):
        for directory in (self.a, self.b):
            counter = directory / "count"
            counter.write_text(str(int(counter.read_text()) + 3))

    def test_pair(self):
        result = compare(self.a, self.b, self.advance)
        self.assertTrue(result["passed"])
        self.assertNotIn("1.1.1.1", json.dumps(result))
        self.assertNotIn((self.a / "boot").read_text(), json.dumps(result))

    def test_stale_or_crossed(self):
        self.assertFalse(compare(self.a, self.b, lambda _: None)["passed"])
        for name, bad in {
            "cookie-observations": "new\nconflict\nsame", "other_visible": "True",
            "firefox-ip": "1.1.1.1", "got-page": "False",
        }.items():
            with self.subTest(name=name):
                path = self.b / name
                previous = path.read_text()
                path.write_text(bad)
                self.assertFalse(compare(self.a, self.b, self.advance)["passed"])
                path.write_text(previous)
        (self.a / "peer-visible").touch()
        self.assertFalse(compare(self.a, self.b, self.advance)["passed"])

    def test_single_stall_and_early_exit(self):
        def advance_a(_):
            (self.a / "count").write_text("5")

        stalled = compare(self.a, self.b, advance_a)
        self.assertEqual(stalled["stalled"], ["B"])
        self.assertFalse(stalled["passed"])
        for reason in ("stopped", "finish"):
            flag = self.b / reason
            flag.write_text("test")
            report = compare(self.a, self.b, self.advance)
            self.assertFalse(report["passed"])
            self.assertFalse(report["B"]["probe_running"])
            self.assertTrue(report["A"]["probe_running"])
            flag.unlink()

    def test_unrelated_runs(self):
        for name, value in (("pair", "ffffffffffffffff"), ("boot", (self.a / "boot").read_text())):
            with self.subTest(name=name):
                path = self.b / name
                previous = path.read_text()
                path.write_text(value)
                (self.b / "got-page").touch()
                self.assertFalse(compare(self.a, self.b, self.advance)["passed"])
                path.write_text(previous)

    def test_equal_egress(self):
        for name in ("terminal-ip", "firefox-ip"):
            (self.b / name).write_text("1.1.1.1")
        self.assertFalse(compare(self.a, self.b, self.advance)["passed"])

    def test_missing_cookie_does_not_imply_foreign_cookie(self):
        path = self.b / "cookie-observations"
        path.write_text("new\nsame\nnew\n")
        evidence = compare(self.a, self.b, self.advance)
        self.assertFalse(evidence["passed"])
        self.assertFalse(evidence["B"]["browser_marker_persisted"])
        self.assertTrue(evidence["B"]["no_foreign_marker"])
        path.write_text("new\nsame\nconflict\n")
        self.assertFalse(compare(self.a, self.b, self.advance)["B"]["no_foreign_marker"])

    def test_sampling_gaps(self):
        def run(times):
            return compare(self.a, self.b, self.advance, minutes=1, clock=iter(times).__next__)

        uninterrupted = run([0, 30, 60])
        self.assertTrue(uninterrupted["passed"])
        self.assertEqual(uninterrupted["intervals"], 2)
        self.assertFalse(run([0, 30, 90])["passed"])

    def test_probe_replaced(self):
        def replace(delay):
            self.advance(delay)
            (self.b / "boot").write_text(str(uuid4()))
            (self.b / "got-page").touch()

        self.assertFalse(compare(self.a, self.b, replace)["passed"])


if __name__ == "__main__":
    unittest.main()
