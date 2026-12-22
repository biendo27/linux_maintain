"""Test selection of local Antigravity releases without invoking any installers."""

import runpy
import tempfile
import unittest
from pathlib import Path
from unittest.mock import Mock, call, patch

ROOT = Path(__file__).resolve().parents[1]
desktop = runpy.run_path(str(ROOT / "update-all.py"))["desktop"]


class AntigravityUpdates(unittest.TestCase):
    def test_prefer_local_install_even_with_sudo(self):
        with tempfile.TemporaryDirectory() as directory:
            home = Path(directory)
            root = home / ".local/opt"
            (root / "antigravity").mkdir(parents=True)
            (root / "antigravity-ide").mkdir()
            installer = ROOT / "install-antigravity.sh"
            for sudo in (False, True):
                run = Mock()
                run.due.return_value = False
                version = Mock(return_value="2.0.0")
                listing = Mock(return_value="Hub: 3.0.0\nIDE: 2.0.0")
                with (
                    self.subTest(sudo=sudo),
                    patch.dict(desktop.__globals__, HOME=home, ag_version=version, probe=listing),
                    patch("shutil.which", return_value=None),
                ):
                    desktop(run, sudo)
                    self.assertEqual(version.call_args_list, [call("Hub", root), call("IDE", root)])
                    self.assertEqual(
                        listing.call_args_list,
                        [call([installer, "--check", flag, "--user"], 45)
                         for flag in ("--only-hub", "--only-ide")],
                    )
                    run.step.assert_called_once_with(
                        "Antigravity Hub", [installer, "-y", "--only-hub", "--user"], 1600, retry=False
                    )
                    run.record.assert_called_once_with("Antigravity IDE", "ok", "2.0.0 current")
