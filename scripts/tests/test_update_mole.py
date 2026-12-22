"""Exercise the Mole command boundary without running any maintenance."""

import contextlib
import io
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import update_mole as mole
import update_runtime as rt


class MoleTests(unittest.TestCase):
    def setUp(self):
        ctx = contextlib.ExitStack()
        self.addCleanup(ctx.close)
        root = Path(ctx.enter_context(tempfile.TemporaryDirectory()))
        ctx.enter_context(patch.dict(rt.ENV, XDG_CONFIG_HOME=str(root)))
        ctx.enter_context(patch.object(rt, "STATE", root))
        ctx.enter_context(contextlib.redirect_stdout(io.StringIO()))
        ctx.enter_context(patch.object(mole.shutil, "which", return_value="/bin/mo"))
        self.rules = root / "mole/whitelist"
        self.rules.parent.mkdir()
        self.rules.write_bytes(b"Trash")
        self.runlog = rt.Run()
        self.prompts = []
        self.runlog.prompt = self.prompts.append
        self.tty = ctx.enter_context(patch.object(sys.stdin, "isatty", return_value=True))
        ctx.enter_context(patch.object(sys.stdout, "isatty", return_value=True))
        self.answer = ctx.enter_context(patch("builtins.input", return_value="yes"))
        self.commands = []
        self.result = (0, "Potential space: 1 GB")

        def execute(cmd, *args, **kwargs):
            self.commands.append(cmd)
            if "clean" in cmd:
                self.assertEqual(cmd[:2], ["mo", "clean"])
                self.assertEqual(Path(rt.ENV["XDG_CONFIG_HOME"]), self.rules.parent.parent)
                self.assertEqual(self.rules.read_bytes(), b"Trash")
            return self.result

        ctx.enter_context(patch.object(rt, "execute", execute))

    def test_versions(self):
        with patch.object(mole, "probe", side_effect=["Mole version 0.9.0", "Mole version 0.10.0"]):
            mole.update_mole(self.runlog)
        self.assertEqual(self.commands, [["mo", "update"]])
        self.assertEqual(self.runlog.summary["mole"], {"before": "0.9.0", "after": "0.10.0"})

    def test_unknown_version(self):
        with patch.object(mole, "probe", side_effect=[None, "Mole version 0.10.0"]):
            mole.update_mole(self.runlog)
        self.assertNotIn("mole", self.runlog.summary)

    def test_preview_and_confirm(self):
        mole.clean_mole(self.runlog)
        self.assertEqual(self.commands[0], [*self.commands[1], "--dry-run"])
        self.assertIn("Potential space", self.prompts[0])
        self.assertIn("Trash", self.prompts[1])
        self.assertEqual(self.rules.read_bytes(), b"Trash")

    def test_noninteractive(self):
        self.tty.return_value = False
        mole.clean_mole(self.runlog)
        self.answer.assert_not_called()
        self.assertEqual([cmd[-1] for cmd in self.commands], ["--dry-run"])

    def test_decline(self):
        self.answer.return_value = ""
        mole.clean_mole(self.runlog)
        self.assertEqual(len(self.commands), 1)

    def test_changed_whitelist(self):
        def change_rules(_):
            self.rules.write_bytes(b"Thumbnails")
            return "yes"

        self.answer.side_effect = change_rules
        mole.clean_mole(self.runlog)
        self.assertEqual(len(self.commands), 1)

    def test_preview_failure(self):
        self.result = (1, "error")
        mole.clean_mole(self.runlog)
        self.answer.assert_not_called()
        self.assertEqual(len(self.commands), 1)

    def test_dangling_whitelist(self):
        self.rules.unlink()
        self.rules.symlink_to("missing")
        mole.clean_mole(self.runlog)
        self.assertFalse(self.commands)

    def test_optimize(self):
        self.result = (0, "  ◎ 2 services failed\n1 needs attention")
        mole.optimize_mole(self.runlog)
        self.assertEqual(self.runlog.steps["Mole optimize"]["status"], "notice")
        self.assertEqual(self.runlog.details["Mole optimize"], "2 services failed")
