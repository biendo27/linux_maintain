"""Offline tests of the terminal and redirected command display."""

import io
import os
import signal
import subprocess
import sys
import tempfile
import termios
import unittest
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import update_runtime as rt
from update_stream import CommandStream


class StreamTests(unittest.TestCase):
    def test_live_utf8_and_end_of_line(self):
        with patch("sys.stdout", new_callable=io.StringIO) as out:
            stream = CommandStream()
            stream.write(b"abc")
            self.assertEqual(out.getvalue(), "│  abc")
            for byte in " ✓\r\n\nViệt Nam\nxyz".encode():
                stream.write(bytes([byte]))
            stream.finish()
            self.assertEqual(out.getvalue(), "│  abc ✓\n│  Việt Nam\n│  xyz\n")

    @patch.dict(os.environ, {"TERM": "xterm-256color"})
    def test_colored_frames_reset_before_content(self):
        os.environ.pop("NO_COLOR", None)
        with patch("sys.stdout", new_callable=io.StringIO) as out:
            out.isatty = lambda: True
            stream = CommandStream()
            stream.write(b"WARNING: apt\nline 2\nE: bad\n")
            stream.finish()
            rail = "\033[1;34m│\033[0m  "
            self.assertEqual(
                out.getvalue(),
                rail
                + "\033[33mWARNING:\033[0m apt\n"
                + rail
                + "line 2\n"
                + rail
                + "\033[31mE:\033[0m bad\n",
            )

    @patch.dict(os.environ, {"TERM": "xterm-256color"})
    def test_no_color_and_redirects(self):
        for tty, term, no_color in [
            (True, "xterm", "1"),
            (True, "dumb", None),
            (False, "xterm", None),
        ]:
            os.environ["TERM"] = term
            os.environ.pop("NO_COLOR", None)
            if no_color:
                os.environ["NO_COLOR"] = no_color
            with patch("sys.stdout", new_callable=io.StringIO) as out:
                out.isatty = lambda tty=tty: tty
                with tempfile.TemporaryDirectory() as temp, patch.object(rt, "STATE", Path(temp)):
                    run = rt.Run()
                    run.begin("Test")
                    run.detail("WARNING: message")
                    run.record("Test", "failed")
                self.assertNotIn("\033", out.getvalue())

    def test_mise_keeps_terminal_and_transient_diagnostics(self):
        popen = subprocess.Popen
        previous = signal.getsignal(signal.SIGWINCH)

        def start(*args, **kwargs):
            self.assertEqual(kwargs["stderr"], subprocess.STDOUT)
            self.assertTrue(kwargs["stdout"].isatty())
            self.assertEqual(termios.tcgetwinsize(kwargs["stdout"]), (24, 97))
            self.assertEqual(kwargs["env"]["MISE_TELEMETRY"], "0")
            return popen(
                [
                    "/bin/sh",
                    "-c",
                    (
                        "test -t 1 && test -t 2 || exit 2; echo 'node 20 → 22'; "
                        "echo 'mise ERROR Temporary failure in name resolution' >&2; exit 1"
                    ),
                ],
                **kwargs,
            )

        with (
            patch("sys.stdout", new_callable=io.StringIO) as out,
            patch.object(sys.stderr, "isatty", return_value=True),
            patch.object(rt.shutil, "get_terminal_size", return_value=(100, 24)),
            patch.object(subprocess, "Popen", side_effect=start) as proc,
        ):
            out.isatty = lambda: True
            code, tail = rt.execute(["mise", "upgrade"], 20)
            self.assertEqual(code, 1)
            rail = rt.TerminalColors(out).rail
            self.assertEqual(
                out.getvalue(),
                rail
                + "node 20 → 22\n"
                + rail
                + "mise ERROR Temporary failure in name resolution\n",
            )
            self.assertEqual(rt.retry_delay(tail, 0), 2)
            self.assertTrue(proc.call_args.kwargs["stdout"].closed)
            self.assertEqual(signal.getsignal(signal.SIGWINCH), previous)

    def test_native_redraw_is_preserved_across_split_escapes(self):
        start = "\033[?2026h\033[?25l"
        clear = "\033[?2026l\033[?2026h\r\033[1A\033[2K\033[?25h\033[?2026l"
        result = "\033[2mmise\033[0m All tools are up to date\n"
        text = start + "◜ node\n" + clear + result + "\033[?2026h\033[?25h\033[?2026l"
        for size in (1, 3, 12, 1024):
            with patch("sys.stdout", new_callable=io.StringIO) as out:
                stream = rt.TerminalStream()
                raw = text.encode()
                for pos in range(0, len(raw), size):
                    stream.write(raw[pos : pos + size])
                stream.finish()
                framed = out.getvalue()
                self.assertEqual(framed.replace("│  ", ""), text)
                self.assertEqual(framed.count("│"), 2)
                self.assertIn(clear + "│  " + result, framed)
                self.assertNotIn("\033", rt.plain_text(framed))

    def test_mise_timeout_still_stops_process_group(self):
        with patch.object(rt, "stop", wraps=rt.stop) as stop, rt.mise_terminal() as terminal:
            self.assertEqual(
                rt.stream_command(["/usr/bin/sleep", "5"], 0.05, rt.HOME, True, terminal),
                (rt.TIMEOUT, ""),
            )
            stop.assert_called_once()
            self.assertIsNotNone(stop.call_args.args[0].poll())

    def test_mise_cache_uses_regular_framing_on_tty(self):
        popen = subprocess.Popen

        def start(cmd, **kwargs):
            self.assertEqual(cmd, ["mise", "cache", "prune"])
            self.assertEqual(kwargs["stderr"], subprocess.STDOUT)
            return popen(["/bin/sh", "-c", "echo 'mise cache pruned 0 files, 0 B' >&2"], **kwargs)

        with (
            patch("sys.stdout", new_callable=io.StringIO) as out,
            patch.object(sys.stderr, "isatty", return_value=True),
            patch.object(subprocess, "Popen", side_effect=start),
        ):
            out.isatty = lambda: True
            code, _ = rt.execute(["mise", "cache", "prune"], 20)
            self.assertEqual(code, 0)
            self.assertEqual(
                out.getvalue(), rt.TerminalColors(out).rail + "mise cache pruned 0 files, 0 B\n"
            )

    def test_redirected_mise_preserves_all_lines(self):
        output = "mise ✓ one\nmise WARN warning\nmise ✓ two\n"
        with patch("sys.stdout", new_callable=io.StringIO) as out:
            stream = CommandStream()
            for byte in output.encode():
                stream.write(bytes([byte]))
            stream.finish()
            self.assertEqual(
                out.getvalue(), "".join("│  " + row + "\n" for row in output.splitlines())
            )

    def test_empty_and_trailing_newline(self):
        for data, expected in [(b"", ""), (b"ok\n", "│  ok\n")]:
            with patch("sys.stdout", new_callable=io.StringIO) as out:
                stream = CommandStream()
                stream.write(data)
                stream.finish()
                self.assertEqual(out.getvalue(), expected)
