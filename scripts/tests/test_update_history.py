"""Offline tests for summary-only records, retained output and terminal navigation."""

import io
import json
import os
import select
import subprocess
import sys
import tempfile
import termios
import unittest
from contextlib import redirect_stderr, redirect_stdout
from pathlib import Path

SCRIPTS = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(SCRIPTS))
from update_history import show_history


class HistoryTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.state = Path(temp.name)
        self.history = self.state / "history.json"
        self.folder = self.state / "logs" / ("a" * 32)
        self.folder.mkdir(parents=True)
        self.runs = [
            {
                "started": "Earlier",
                "steps": {"AgentKit CLI": {"status": "ok"}},
                "versions": {"AgentKit": ["1", "2"]},
            },
            {
                "started": "Latest",
                "log_id": self.folder.name,
                "steps": {
                    "Check": {"status": "ok", "number": 2, "group": "Health"},
                    "Install": {"status": "ok", "number": 1, "changed": True, "group": "Apps"},
                },
            },
        ]
        self.history.write_text(json.dumps(self.runs))
        (self.folder / "1.result").write_text("Upgraded")
        (self.folder / "1.log").write_text("Verified\x1b[2J\n" + "long line\n" * 30 + "Finished")

    def report(self, index=None, code=0):
        out = io.StringIO()
        with redirect_stdout(out), redirect_stderr(out):
            self.assertEqual(show_history(self.state, index), code)
        return out.getvalue()

    def test_flatpak_history_keeps_results_and_original_log(self):
        steps = self.runs[-1]["steps"]
        steps["Flatpak"] = steps.pop("Install")
        self.history.write_text(json.dumps(self.runs))
        raw = "org.example.App\nUpdating…\nUpdating… ▍ 2%\nUpdates complete.\n"
        (self.folder / "1.log").write_text(raw)
        (self.folder / "2.log").write_text("Updating… 50%\n")
        report = self.report()
        self.assertIn("org.example.App", report)
        self.assertIn("Updates complete.", report)
        self.assertNotIn("2%", report)
        self.assertIn("Updating… 50%", report)
        self.assertEqual((self.folder / "1.log").read_text(), raw)

    def test_plain(self):
        before = self.history.read_bytes()
        report = self.report()
        self.assertLess(report.index("Latest"), report.index("Earlier"))
        self.assertLess(report.index("changed  Install"), report.index("Check"))
        self.assertIn("Upgraded", report)
        self.assertIn("Finished", report)
        self.assertNotIn("\x1b", report)
        self.assertNotIn("Earlier", self.report(1))
        self.assertIn("Developer tools", self.report(2))
        self.assertIn("#1 ok  AgentKit CLI", self.report(2))
        self.assertIn("1 → 2", self.report(2))
        self.assertIn("History only", self.report(2))
        self.assertEqual(before, self.history.read_bytes())

    def test_invalid(self):
        for i in (0, 3, -1):
            self.report(i, 2)
        self.history.write_text("{")
        self.report(code=1)
        self.history.unlink()
        self.report()
        self.assertFalse(self.history.exists())

    def test_untrusted_paths(self):
        outside = self.state / "1.log"
        outside.write_text("Private")
        log = self.folder / "1.log"
        log.unlink()
        log.symlink_to(outside)
        self.assertNotIn("Private", self.report())
        self.runs[-1]["log_id"] = ".."
        self.history.write_text(json.dumps(self.runs))
        self.assertNotIn("Private", self.report())

    def test_terminal(self):
        master, slave = os.openpty()
        self.addCleanup(os.close, master)
        self.addCleanup(os.close, slave)
        termios.tcsetwinsize(slave, (12, 72))
        original = termios.tcgetattr(slave)
        command = "from update_history import *; sys.exit(show_history(Path(sys.argv[1])))"
        with subprocess.Popen(
            [sys.executable, "-B", "-c", command, str(self.state)],
            cwd=SCRIPTS,
            stdin=slave,
            stdout=slave,
            stderr=slave,
            env=dict(os.environ, TERM="xterm", NO_COLOR="1"),
        ) as proc:

            def expect(word):
                data = b""
                while word not in data:
                    self.assertTrue(select.select([master], [], [], 3)[0], data[-300:])
                    data += os.read(master, 4096)

            try:
                expect(b"Latest")
                os.write(master, b"aj\r")
                expect(b"Verified")
                os.write(master, b"\x1b[6~" * 4)
                expect(b"Finished")
                os.write(master, b"l")
                expect(b"Earlier")
                os.write(master, b"q")
                self.assertEqual(proc.wait(3), 0)
            finally:
                if proc.poll() is None:
                    proc.kill()
        self.assertEqual(original, termios.tcgetattr(slave))
