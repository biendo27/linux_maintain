"""Offline checks for the Snap retention query."""

import io
import runpy
import subprocess
import unittest
from contextlib import redirect_stdout
from pathlib import Path
from unittest.mock import patch

retention = runpy.run_path(str(Path(__file__).resolve().parents[1] / "update-maintenance.py"))[
    "retention"
]
UNSET = 'error: snap "core" has no "refresh.retain" configuration option\n'


class SnapRetentionTests(unittest.TestCase):
    def query(self, code, stdout="", stderr=""):
        result = subprocess.CompletedProcess([], code, stdout, stderr)
        with (
            patch.object(subprocess, "run", return_value=result),
            redirect_stdout(io.StringIO()) as out,
        ):
            retention()
        return out.getvalue()

    def test_unset_uses_default(self):
        self.assertEqual(self.query(1, stderr=UNSET), "Snap: refresh.retain = default\n")

    def test_explicit_value(self):
        self.assertEqual(self.query(0, stdout="3\n"), "Snap: refresh.retain = 3\n")

    def test_other_failures_propagate(self):
        for code, stderr in (
            (1, "sudo: a password is required\n"),
            (1, UNSET.replace("refresh.retain", "refresh.timer")),
            (1, UNSET + "permission denied\n"),
            (124, UNSET),
        ):
            with self.subTest(code=code, stderr=stderr):
                with self.assertRaises(subprocess.CalledProcessError) as caught:
                    self.query(code, stderr=stderr)
                self.assertEqual(caught.exception.returncode, code)
                self.assertEqual(caught.exception.stderr, stderr)
