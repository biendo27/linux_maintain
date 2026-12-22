"""Test selection of system Antigravity releases without invoking any installers."""

import runpy
import tempfile
import unittest
from pathlib import Path
from unittest.mock import Mock, call, patch

ROOT = Path(__file__).resolve().parents[1]
desktop = runpy.run_path(str(ROOT / "update-all.py"))["desktop"]


class AntigravityUpdates(unittest.TestCase):
    def test_system_updates_require_sudo_even_if_local_copies_exist(self):
        with tempfile.TemporaryDirectory() as directory:
            home = Path(directory)
            root = home / "opt"
            (home / ".local/opt/antigravity").mkdir(parents=True)
            (home / ".local/opt/antigravity-ide").mkdir()
            (root / "antigravity").mkdir(parents=True)
            (root / "antigravity-ide").mkdir()
            installer = ROOT / "install-antigravity.sh"
            for sudo in (False, True):
                run = Mock()
                run.due.return_value = False
                version = Mock(side_effect=["2.0.0", "3.0.0", "2.0.0"])
                listing = Mock(return_value="Hub: 3.0.0\nIDE: 2.0.0")
                with (
                    self.subTest(sudo=sudo),
                    patch.object(desktop.__globals__["update_antigravity"], "SYSTEM_ROOT", root),
                    patch.dict(desktop.__globals__, HOME=home, ag_version=version, probe=listing),
                    patch("shutil.which", return_value=None),
                ):
                    desktop(run, sudo)
                    if not sudo:
                        listing.assert_not_called()
                        run.step.assert_not_called()
                        self.assertEqual(run.record.call_args_list, [
                            call("Antigravity Hub", "skipped", "no sudo"),
                            call("Antigravity IDE", "skipped", "no sudo"),
                        ])
                        continue
                    self.assertEqual(version.call_args_list, [call("Hub", root), call("Hub", root), call("IDE", root)])
                    self.assertEqual(
                        listing.call_args_list,
                        [call([installer, "--check", flag], 45)
                         for flag in ("--only-hub", "--only-ide")],
                    )
                    run.step.assert_called_once_with(
                        "Antigravity Hub", [installer, "-y", "--only-hub"], 1600, retry=False
                    )
                    run.record.assert_called_once_with("Antigravity IDE", "ok", "2.0.0 current")

    def test_standalone_update_uses_own_step(self):
        with tempfile.TemporaryDirectory() as directory:
            home = Path(directory)
            (home / ".local/opt/antigravity-bin").mkdir(parents=True)
            run = Mock()
            run.due.return_value = False
            with (
                patch.dict(desktop.__globals__, HOME=home),
                patch.object(desktop.__globals__["update_antigravity"], "SYSTEM_ROOT", home / "opt"),
                patch("shutil.which", return_value=None),
            ):
                desktop(run, False)
            run.step.assert_called_once_with(
                "Antigravity CLI",
                ["/usr/bin/python3", "-IB", ROOT / "update_antigravity.py", "--update-cli"],
                540, retry=False,
            )
            self.assertEqual(run.record.call_count, 2)
            self.assertTrue(all(c.args[1] == "failed" for c in run.record.call_args_list))
