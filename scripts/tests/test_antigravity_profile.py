"""Run standalone CLI lifecycle tests with a disposable home and fake releases."""
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
import update_antigravity as ag


class Profile(unittest.TestCase):
    def setUp(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.home = Path(folder.name)
        self.system = self.home / "opt"
        self.system.mkdir()
        self.enterContext(patch.object(ag, "SYSTEM_ROOT", self.system))
        self.active = self.home / ag.ACTIVE
        self.active.parent.mkdir(parents=True)
        self.launcher = self.home / ag.LAUNCHERS / "agy"
        self.launcher.parent.mkdir(parents=True)
        shutil.copy(Path.home() / ag.LAUNCHERS / "agy", self.launcher)
        self.release(self.active, "1.0.0")
        self.url = "https://example.invalid/agy.tar.gz"
        self.checksum = "a" * 128
        self.enterContext(patch.object(
            ag, "release_info", return_value=((1, 1, 0), self.url, self.checksum)
        ))
        self.fetch = self.enterContext(patch.object(
            ag, "fetch_binary", side_effect=lambda url, digest, path: self.release(path, "1.1.0")
        ))

    @staticmethod
    def release(path, version, *, split=False):
        path.unlink(missing_ok=True)
        script = """#!/bin/sh
if [ "$1" = --app_data_dir=antigravity ]; then shift; else
    case "$1" in --version|--help) ;; *) exit 9 ;; esac
fi
case "$1" in
  --version) echo VERSION ;;
  --help) echo '--hub   start hub' ;;
  --hub) echo 'hub VERSION' ;;
  conversations) for file in "$HOME"/.gemini/PROFILE/conversations/*.pb; do basename "$file" .pb; done ;;
  mcp) cat "$HOME/.gemini/config/mcp_config.json" ;;
  *) exit 1 ;;
esac
"""
        scope = "antigravity-cli" if split else "antigravity"
        path.write_text(script.replace("VERSION", version).replace("PROFILE", scope))
        path.chmod(0o755)

    def test_update_and_hub_follow_one_binary(self):
        self.assertTrue(ag.activate(self.home))
        self.assertFalse(self.active.is_symlink())
        self.assertEqual(ag._version(self.launcher, self.home), (1, 1, 0))
        self.assertEqual(ag._run(self.launcher, self.home, "hub"), "hub 1.1.0")
        self.assertFalse(ag.activate(self.home))
        self.fetch.assert_called_once()
        url, digest, stage = self.fetch.call_args.args
        self.assertEqual((url, digest), (self.url, self.checksum))
        self.assertNotEqual(stage, self.active)

    def test_incompatible_cli_rejected_without_replacing_active(self):
        self.fetch.side_effect = lambda u, d, p: self.release(p, "1.1.0", split=True)
        with self.assertRaises(ValueError):
            ag.activate(self.home)
        self.assertEqual(ag._version(self.launcher, self.home), (1, 0, 0))
        self.assertFalse((self.home / ".gemini/antigravity").exists())

    def test_newer_ide_release_preserved(self):
        self.release(self.active, "1.9.0")
        self.assertFalse(ag.activate(self.home))
        self.fetch.assert_not_called()
        self.assertEqual(ag._run(self.launcher, self.home, "hub"), "hub 1.9.0")

    def test_simultaneous_ide_update_not_overwritten(self):
        def newer(home, staged):
            self.release(self.active, "1.2.0")
            return 1, 1, 0

        with patch.object(ag, "verify_cli", side_effect=newer):
            with self.assertRaises(ValueError):
                ag.activate(self.home)
        self.assertEqual(ag._version(self.active, self.home), (1, 2, 0))

    def test_missing_binary_fails_clearly_until_reinstalled(self):
        self.active.unlink()
        result = subprocess.run(
            [self.launcher, "--version"], cwd=self.home, env={"HOME": str(self.home)},
            text=True, capture_output=True, timeout=5
        )
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("maintain --update", result.stderr)
        self.assertTrue(ag.activate(self.home))
        self.assertEqual(ag._version(self.launcher, self.home), (1, 1, 0))

    def test_avoid_replacing_unknown_link(self):
        self.active.unlink()
        self.active.symlink_to("unrelated")
        with self.assertRaises(ValueError):
            ag.activate(self.home)
        self.assertEqual(os.readlink(self.active), "unrelated")

    def test_wrong_release_version_rejected(self):
        self.fetch.side_effect = lambda u, d, p: self.release(p, "2.0.0")
        with self.assertRaises(ValueError):
            ag.activate(self.home)
        self.assertEqual(ag._version(self.launcher, self.home), (1, 0, 0))

    def test_failed_download_preserves_active(self):
        def failed(url, digest, path):
            path.write_bytes(b"incomplete")
            raise ValueError("checksum mismatch")

        self.fetch.side_effect = failed
        with self.assertRaises(ValueError):
            ag.activate(self.home)
        self.assertEqual(ag._version(self.launcher, self.home), (1, 0, 0))

    def test_path_shadowing_detected(self):
        with patch.object(ag, "validate"), patch.object(ag.shutil, "which", return_value=str(self.active)):
            with self.assertRaisesRegex(ValueError, "PATH"):
                ag.check(self.home)

    def test_config_check_ignores_projects_and_allows_new_install(self):
        config = self.home / ".gemini/config"
        project = config / "projects/untouched.json"
        project.parent.mkdir(parents=True)
        project.write_bytes(b"unrelated")
        ag.check_config(self.home)
        (config / "config.json").write_text('{"userSettings":{}}')
        (config / "mcp_config.json").write_text('{"mcpServers":{}}')
        ag.check_config(self.home)
        self.assertEqual(project.read_bytes(), b"unrelated")

    def test_config_check_rejects_invalid_json_and_non_objects_without_edits(self):
        config = self.home / ".gemini/config"
        config.mkdir()
        for name in ("config.json", "mcp_config.json"):
            for invalid in ("{", "null", "[]"):
                with self.subTest(name=name, invalid=invalid):
                    file = config / name
                    file.write_text(invalid)
                    with self.assertRaises(ValueError):
                        ag.check_config(self.home)
                    self.assertEqual(file.read_text(), invalid)
                    file.unlink()

    def test_idle_legacy_index_allowed_and_secondary_history_reported(self):
        (self.home / ".gemini/antigravity/conversations").mkdir(parents=True)
        other = self.home / ".gemini/antigravity-cli/conversations"
        other.mkdir(parents=True)
        (other.parent / "conversation_summaries.db").touch()
        ag.check_history(self.home)
        session = other / "sample.db"
        session.write_bytes(b"intact")
        with self.assertRaisesRegex(ValueError, "separate conversations"):
            ag.check_history(self.home)
        self.assertEqual(session.read_bytes(), b"intact")

    def test_mcp_breakage_blocks_activation(self):
        def no_mcp(url, digest, staged):
            self.release(staged, "1.1.0")
            staged.write_text(staged.read_text().replace("mcp)", "disabled-mcp)"))

        self.fetch.side_effect = no_mcp
        with self.assertRaises(ValueError):
            ag.activate(self.home)
        self.assertEqual(ag._version(self.launcher, self.home), (1, 0, 0))

    def test_lost_launcher_does_not_disable_checks(self):
        (self.system / "antigravity").mkdir()
        (self.system / "antigravity-ide").mkdir()
        self.launcher.unlink()
        self.launcher.parent.rmdir()
        self.assertTrue(ag.managed(self.home))

    def test_missing_links_recreated_without_overwriting_user_files(self):
        binary = self.system / "antigravity/antigravity"
        binary.parent.mkdir()
        binary.touch(mode=0o755)
        public = self.home / ".local/bin"
        public.mkdir()
        existing = public / "antigravity"
        existing.write_text("custom")
        for _ in range(2):
            ag.restore_links(self.home)
            self.assertTrue((public / "agy").samefile(self.launcher))
            self.assertTrue((public / "agy-hub").samefile(binary))
            self.assertEqual(existing.read_text(), "custom")

    def test_separate_desktop_path_detected(self):
        for path in ("antigravity/antigravity", "antigravity-ide/bin/antigravity-ide"):
            real = self.system / path
            real.parent.mkdir(parents=True)
            real.touch(mode=0o755)
        (self.home / ".local/bin").mkdir()
        ag.restore_links(self.home)
        ag.check_commands(self.home, str(self.launcher.parent))
        with self.assertRaisesRegex(ValueError, "desktop service PATH"):
            ag.check_commands(self.home, str(self.active.parent), "desktop service")

    def test_system_desktop_entry_and_stale_override(self):
        data = self.home / ".local/share"
        with patch.dict(os.environ, XDG_DATA_HOME=str(data), XDG_DATA_DIRS=str(self.system)):
            entry = self.system / "applications/antigravity.desktop"
            entry.parent.mkdir()
            entry.touch()
            self.assertEqual(ag.desktop_entry(self.home, "antigravity"), entry)
            override = data / "applications/antigravity.desktop"
            override.parent.mkdir(parents=True)
            override.symlink_to("gone")
            self.assertEqual(ag.desktop_entry(self.home, "antigravity"), override)
