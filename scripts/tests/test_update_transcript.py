"""Bound work per redraw independently of machine speed and log length."""

import io
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from update_transcript import BLOCK, SEGMENT, LogPages, Transcript


class TranscriptTest(unittest.TestCase):
    def setUp(self):
        self.file = self.enterContext(tempfile.SpooledTemporaryFile(max_size=512))
        self.log = Transcript(self.file)

    def test_live_switch_and_first_page_do_not_read_old_blocks(self):
        for i in range(100_000):
            self.log.write(f"row-{i:06d}\n")
        self.assertLess(len(self.log.recent), 2 * BLOCK)
        with patch.object(self.log, "block", wraps=self.log.block) as read:
            out = io.StringIO()
            self.log.replay(out, limit=60)
            self.assertEqual(
                out.getvalue(), "".join(f"row-{i:06d}\n" for i in range(99_940, 100_000))
            )
            pages = LogPages(self.log, 100)
            self.assertEqual(pages.move(-56, 28)[0], "row-099944")
            read.assert_not_called()
            self.assertEqual(pages.move(None, 28)[0], "row-000000")
            read.assert_called_once_with(0)

    def test_scroll_boundaries_snapshot_and_append(self):
        lines = [f"row {i} · Việt Nam" for i in range(1509)]
        self.log.write("\n".join(lines) + "\n")
        pages = LogPages(self.log, 80)
        self.log.write("live\n" * 400)
        top = len(lines)
        for delta in [-56, -1, -28, -308, -28, -400, -28, -1, -80, -999, 1, 112, 28, 347, 512, 470]:
            top = max(0, top + delta)
            self.assertEqual(pages.move(delta, 28), lines[top : top + 28])
        self.assertIsNone(pages.move(28, 28))
        self.log.write("partial")
        out = io.StringIO()
        self.log.replay(out)
        self.assertEqual(out.getvalue(), "\n".join(lines) + "\n" + "live\n" * 400 + "partial")

    def test_window_spans_chunks_and_removes_native_frames(self):
        lines = [f"row-{i}" for i in range(768)]
        self.log.write("\n".join(lines) + "\n")
        self.log.write("│ old 1\n│ old 2\n\r\x1b[")
        self.log.write("2A\x1b[2K│ done\n")
        self.log.write("partial")
        out = io.StringIO()
        self.log.replay(out, limit=366)
        self.assertEqual(out.getvalue(), "\n".join(lines[-365:]) + "\n│ done\npartial")
        self.log.write(" line\n")
        self.assertEqual(LogPages(self.log, 80).move(-2, 2), ["│ done", "partial line"])

    def test_long_rows_and_colors_across_page_boundaries(self):
        self.log.write("head\n" * 127 + "\033[35m001122334455\033[0m\n\n" + "tail\n" * 200)
        pages = LogPages(self.log, 4)
        pages.move(None, 6)
        self.assertEqual(pages.move(126, 6), ["head", "0011", "2233", "4455", "", "tail"])
        self.assertEqual(pages.move(6, 4), ["tail"] * 4)
        self.assertEqual(pages.move(-5, 4), ["0011", "2233", "4455", ""])

    def test_fragmented_input_without_newlines_spills_before_completion(self):
        chunk = "a" * 8191 + "ệ"
        self.log.write("first\n")
        for _ in range(256):
            self.log.write(chunk)
            self.assertLessEqual(self.log.partial_size, SEGMENT)
        self.assertGreater(self.file.tell(), 1024 * 1024)
        out = io.StringIO()
        self.log.replay(out, 60, 120)
        self.assertLess(len(out.getvalue()), 10000)
        self.assertTrue(out.getvalue().endswith(chunk))
        self.log.write(" done\nnext\n" + chunk + "\nlast\n")
        out = io.StringIO()
        self.log.replay(out)
        self.assertEqual(
            out.getvalue(), "first\n" + chunk * 256 + " done\nnext\n" + chunk + "\nlast\n"
        )
        pages = LogPages(self.log, 128)
        self.assertEqual(pages.move(None, 3)[0], "first")
