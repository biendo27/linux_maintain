"""Exercise terminal mode switches, log capture, and restoration with real pipes and PTYs."""

import contextlib
import io
import json
import os
import re
import select
import subprocess
import sys
import tempfile
import termios
import time
import unittest
from pathlib import Path
from unittest.mock import patch

SCRIPTS = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(SCRIPTS))
import update_runtime as rt
from update_transcript import Transcript

INTERACTIVE = """
import fcntl, sys, termios
fcntl.ioctl(0, termios.TIOCSCTTY, 0)
import update_runtime as rt
run=rt.Run()
try:
    run.start(['Health'],False)
    run.group=run.ui.current='Health'
    run.step('Read local data', [sys.executable,'-Bu','-c',
        'import time;print("probe output");time.sleep(1.8);print("probe finished")'])
    with run.pause():
        answer=input("Test confirmation: ")
    run.record('Confirmation','ok' if answer=='no' else 'failed',answer)
except KeyboardInterrupt:
    run.fail_active('Interrupted','cancelled',reason="interrupted")
finally:
    result=run.finish()
sys.exit(result)
"""


class TerminalTests(unittest.TestCase):
    def setUp(self):
        self.stack = contextlib.ExitStack()
        self.addCleanup(self.stack.close)
        self.root = Path(self.stack.enter_context(tempfile.TemporaryDirectory()))
        self.stack.enter_context(patch.dict(os.environ, {"DBUS_SESSION_BUS_ADDRESS": ""}))
        self.stack.enter_context(patch.object(rt, "STATE", self.root))

    def test_full_log_and_complete_mole_preview_over_64k(self):
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            run = rt.Run()
            run.start(["Storage"], False)
            cmd = [sys.executable, "-Bc", "print('FIRST');print('item 1'*40000);print('LAST')"]
            self.assertTrue(run.step("Mole preview", cmd, visible=False))
            self.assertEqual(run.finish(), 0)
        self.assertNotIn("FIRST", out.getvalue())
        preview = run.tails["Mole preview"]
        self.assertTrue(preview.startswith("FIRST"))
        self.assertTrue(preview.endswith("LAST\n"))
        saved = (self.root / "logs" / run.logs.log_id / "1.log").read_text()
        self.assertEqual(preview, saved)
        self.assertNotIn("FIRST", (self.root / "history.json").read_text())

    def test_maintain_and_compatibility_entrypoint(self):
        env = dict(os.environ, XDG_STATE_HOME=str(self.root), XDG_CONFIG_HOME=str(self.root))
        (self.root / "zsh").symlink_to(SCRIPTS.parent)
        for command in ("maintain", "update-all"):
            action = 'fpath=("$XDG_CONFIG_HOME/zsh/functions/update" $fpath); autoload -Uz "$1"; "$1" --full --dry-run'
            text = subprocess.check_output(
                ["zsh", "-fc", action, "test", command], env=env, text=True
            )
            self.assertIn("dry run", text)
            self.assertIn("APT autoclean", text)
            self.assertFalse((self.root / "update-all").exists())

    @contextlib.contextmanager
    def session(self, script):
        master, slave = os.openpty()
        self.stack.callback(os.close, master)
        self.stack.callback(os.close, slave)
        termios.tcsetwinsize(slave, (22, 78))
        original = termios.tcgetattr(slave)
        env = dict(os.environ, XDG_STATE_HOME=str(self.root), TERM="xterm", NO_COLOR="1")
        with subprocess.Popen(
            [sys.executable, "-Bu", "-c", script],
            cwd=SCRIPTS,
            stdin=slave,
            stdout=slave,
            stderr=slave,
            env=env,
            start_new_session=True,
        ) as proc:
            received = b""

            def wait_for(word):
                nonlocal received
                deadline = time.monotonic() + 6
                while word not in received:
                    self.assertLess(time.monotonic(), deadline, received[-600:])
                    self.assertTrue(select.select([master], [], [], 3)[0], received[-600:])
                    received += os.read(master, 8192)
                before, _, received = received.partition(word)
                return before

            try:
                yield master, proc, wait_for
            finally:
                if proc.poll() is None:
                    proc.kill()
        self.assertEqual(termios.tcgetattr(slave), original)

    def terminal(self, interrupt):
        with self.session(INTERACTIVE) as (master, proc, wait_for):
            wait_for(b"[v] Live log")
            os.write(master, b"v")
            wait_for(b"probe output")
            if interrupt:
                os.write(master, b"\x03")
                wait_for(b"Interrupted")
                self.assertEqual(proc.wait(5), 1)
            else:
                os.write(master, b"v")
                wait_for(b"[v] Live log")
                wait_for(b"Test confirmation:")
                os.write(master, b"no\n")
                wait_for(b"maintain --history")
                self.assertEqual(proc.wait(5), 0)
        state = self.root / "update-all"
        entry = json.loads((state / "history.json").read_text())[-1]
        self.assertIn("probe output", (state / "logs" / entry["log_id"] / "1.log").read_text())

    def test_switch_replaces_each_view_and_rebuilds_the_full_log(self):
        batches = []
        for tag in ("first", "second"):
            rows = [f"probe-{tag}-{i:02}" for i in range(15)]
            rows.append(f"probe-{tag}-" + "x" * 512 + "-end")
            batches.append(rows)

        script = rf"""
import fcntl, sys, termios, time
fcntl.ioctl(0, termios.TIOCSCTTY, 0)
import update_runtime as rt
run = rt.Run()
run.start(["Health"], False)
run.group = run.ui.current = "Health"
for index, rows in enumerate({batches!r}):
    while run.verbose:
        time.sleep(0.01)
    cmd = [sys.executable, "-Bc", "import sys; print(sys.argv[1])", "\n".join(rows)]
    run.step(f"Read batch {{index}}", cmd)
    with run.output_lock:
        run.prompt("Batch ready")
    while not run.verbose:
        time.sleep(0.01)
    run.detail(f"probe-live-{{index}}")
sys.exit(run.finish())
"""
        with self.session(script) as (master, proc, wait_for):
            expected = []
            for index, rows in enumerate(batches):
                dashboard = wait_for(b"Batch ready")
                self.assertIn(b"\x1b[2J", dashboard)
                self.assertIn(b"[v] Live log", dashboard)
                self.assertNotIn(b"probe-", dashboard)
                os.write(master, b"v")
                wait_for(b"\x1b[2J")
                replay = wait_for(f"probe-live-{index}".encode())
                self.assertEqual(replay.count(b"[v] progress"), 1)
                self.assertNotIn(b"[v] Live log", replay)
                expected.extend(rows)
                self.assertEqual(re.findall(r"probe-[a-z0-9-]+", replay.decode()), expected)
                expected.append(f"probe-live-{index}")
                if index == 0:
                    os.write(master, b"v")
            wait_for(b"\x1b[?1049l")
            final = wait_for(b"maintain --history")
            self.assertEqual(re.findall(r"probe-[a-z0-9-]+", final.decode()), expected)
            self.assertNotIn(b"[v] progress", final)
            self.assertEqual(proc.wait(5), 0)

    def test_switch_live_and_prompt(self):
        self.terminal(False)

    def test_replay_survives_spill_and_strips_old_cursor_movements(self):
        with (
            contextlib.redirect_stdout(io.StringIO()) as out,
            tempfile.SpooledTemporaryFile(max_size=64) as backlog,
        ):
            run = rt.Run()
            run.start(["System"], False)
            run.ui.backlog = Transcript(backlog)
            stream = rt.TerminalStream(run.ui)
            stream.write(b"before progress\nold spinner\nold tool 1\nold tool 2\n")
            stream.write(b"\r\x1b[3A\x1b[2K\x1b[32mready\x1b[0m\n")
            stream.finish()
            for i in range(260):
                run.detail(f"spill row {i}")
            run.detail("first" + ("x" * 1_100_000) + "last")
            cmd = rt.CommandStream(run.ui)
            cmd.write(b"Vi" + "ệ".encode()[:1])
            run.ui.toggle()
            cmd.write("ệ".encode()[1:] + b"t\n")
            cmd.finish()
            run.ui.toggle()
            run.ui.toggle()
            run.finish()
        replay = out.getvalue()
        self.assertIn("\x1b[32mready\x1b[0m", replay)
        self.assertNotIn("\x1b[3A", replay)
        self.assertNotIn("\x1b[2K", replay)
        views = replay.split("━━ Live log")[1:]
        self.assertEqual(len(views), 2)
        for view in views:
            self.assertIn("before progress", view)
            self.assertEqual(view.count("old spinner"), 0)
            self.assertEqual(view.count("old tool"), 0)
            self.assertEqual(view.count("first" + ("x" * 1_100_000) + "last"), 1)
            self.assertIn("Việt", view)

    def test_scroll_back_then_finish_in_normal_without_verbose_residue(self):
        script = """
import fcntl, sys, termios, time
fcntl.ioctl(0, termios.TIOCSCTTY, 0)
import update_runtime as rt
run = rt.Run()
run.start(["Health"], True)
for i in range(35):
    run.detail(f"line-{i:02}")
while run.ui.scroll is None:
    time.sleep(0.01)
run.detail("received-while-scrolling")
run.prompt("Scroll ready")
while run.verbose:
    time.sleep(0.01)
run.record("Health", "ok")
sys.exit(run.finish())
"""
        with self.session(script) as (master, proc, wait_for):
            wait_for(b"\x1b[?1049h")
            wait_for(b"line-34")
            os.write(master, b"\x1b[5~")
            wait_for(b"End live")
            wait_for(b"line-00")
            self.assertNotIn(b"received-while-scrolling", wait_for(b"Scroll ready"))
            os.write(master, b"\x1b[F")
            self.assertNotIn(b"received-while-scrolling", wait_for(b"\x1b[2J"))
            wait_for(b"received-while-scrolling")
            os.write(master, b"v")
            wait_for(b"\x1b[2J")
            normal = wait_for(b"\x1b[?1049l")
            self.assertIn(b"[v] Live log", normal)
            primary = wait_for(b"maintain --history")
            self.assertIn(b"Maintain", primary)
            self.assertNotIn(b"line-", normal + primary)
            self.assertNotIn(b"received-while-scrolling", normal + primary)
            self.assertEqual(proc.wait(5), 0)

    def test_replay_storage_failure_does_not_cancel_the_command(self):
        with contextlib.redirect_stdout(io.StringIO()) as out:
            run = rt.Run()
            run.start(["System"], False)
            with patch.object(run.ui, "backlog") as backlog:
                backlog.write.side_effect = OSError("disk full")
                self.assertTrue(run.step("Probe", [sys.executable, "-Bc", "print('success')"]))
                run.ui.toggle()
                self.assertIn("replay unavailable", out.getvalue())
            self.assertEqual(run.finish(), 0)
            self.assertIn("success", (self.root / "logs" / run.logs.log_id / "1.log").read_text())

    def test_flatpak_redraws_one_row_and_keeps_diagnostics(self):
        rows = [
            "Looking for updates…",
            "1. org.example.App  stable  u  demo  < 56.3 MB",
            "Updating…",
            "Updating…                   0%  0 bytes/s",
            "Updating… ▍                 2%",
            "Updating… ███████████████ 100%  18.6 MB/s",
            "Warning: space below 5%",
            "Updates complete.",
        ]
        script = f"""
import fcntl, sys, termios
fcntl.ioctl(0, termios.TIOCSCTTY, 0)
import update_runtime as rt
run = rt.Run()
run.start(["System"], True)
run.step("Flatpak", [sys.executable, "-Bc", "import sys; print(sys.argv[1])", {chr(10).join(rows)!r}])
sys.exit(run.finish())
"""
        with self.session(script) as (_, proc, wait_for):
            stream = wait_for(b"maintain --history").decode()
            self.assertEqual(proc.wait(5), 0)
        clear = "\r\n\r\x1b[1A\x1b[J"
        for row in rows[2:6]:
            self.assertIn(row + clear, stream)
        self.assertEqual(stream.count(clear), 4)
        self.assertIn("org.example.App", stream)
        self.assertIn("Warning: space below 5%", stream)
        self.assertIn("Updates complete.", stream)
        self.assertIn("╰─ [OK]", stream)

    def test_flatpak_resume_and_redirected_output(self):
        with contextlib.redirect_stdout(io.StringIO()) as out:
            run = rt.Run()
            run.start(["System"], False)
            with tempfile.SpooledTemporaryFile() as backlog:
                run.ui.backlog = Transcript(backlog)
                stream = rt.FlatpakStream(run.ui)
                data = "pkg name\nUpdating…\nUpdating… ▌ 3%\nUpdating… █ 34%\n"
                for byte in data.encode():
                    stream.write(bytes([byte]))
                run.ui.toggle()
                self.assertIn("pkg name", out.getvalue())
                self.assertNotIn("Updating…", out.getvalue())
                stream.write("Updating… ███ 100%\nUpdates complete.".encode())
                stream.finish()
                run.finish()
        self.assertEqual(out.getvalue().count("Updating…"), 1)
        self.assertIn("100%\n│  Updates complete.", out.getvalue())
        self.assertNotIn("\x1b", out.getvalue())

    def test_interrupt_restores_terminal(self):
        self.terminal(True)
