"""Exercise only disposable Antigravity installations."""
import json
import runpy
import shutil
import struct
import subprocess
import tarfile
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
publish = runpy.run_path(str(ROOT / "antigravity_install.py"))["publish"]


class LocalInstall(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.home = Path(tmp.name)
        self.dest = self.home / ".local/opt/antigravity"
        self.dest.mkdir(parents=True)
        self.old = self.dest / "old"
        self.old.write_text("keep")
        self.stage = self.dest.with_name("antigravity.new.fixture")
        (self.stage / "resources/bin").mkdir(parents=True)
        for name in ("antigravity-app", "resources/bin/language_server"):
            shutil.copy("/usr/bin/true", self.stage / name)
        (self.stage / "antigravity").symlink_to("antigravity-app")
        body = b'{"version":"1.0"}'
        header = json.dumps({"files": {"package.json": {"size": len(body), "offset": 0}}}).encode()
        asar = struct.pack("<IIII", 0, len(header) + 8, 0, len(header)) + header + body
        (self.stage / "resources/app.asar").write_bytes(asar)

    def test_publish_by_exchange(self):
        publish(self.stage, self.dest)
        self.assertTrue((self.stage / "old").exists())
        self.assertTrue((self.dest / "antigravity").is_file())

    def test_incomplete_hub_keeps_install(self):
        (self.stage / "resources/bin/language_server").unlink()
        with self.assertRaises(OSError):
            publish(self.stage, self.dest)
        self.assertEqual(self.old.read_text(), "keep")

    def test_external_launcher_refused(self):
        (self.stage / "antigravity").unlink()
        (self.stage / "antigravity").symlink_to("/usr/bin/true")
        with self.assertRaises(ValueError):
            publish(self.stage, self.dest)
        self.assertEqual(self.old.read_text(), "keep")

    def test_running_application_keeps_install(self):
        shutil.copy("/usr/bin/sleep", self.dest / "sleep")
        with subprocess.Popen([self.dest / "sleep", "20"]) as process:
            try:
                with self.assertRaisesRegex(ValueError, "close Antigravity"):
                    publish(self.stage, self.dest)
                self.assertEqual(self.old.read_text(), "keep")
            finally:
                process.terminate()

    def test_ide_shared_flag_required(self):
        dest = self.dest.with_name("antigravity-ide")
        stage = dest.with_name("antigravity-ide.new.fixture")
        for name in ("antigravity-ide", "bin/antigravity-ide", "resources/app/out/cli.js"):
            path = stage / name
            path.parent.mkdir(parents=True, exist_ok=True)
            shutil.copy("/usr/bin/true", path)
        (stage / "resources/app/product.json").write_text('{"ideVersion":"2.1"}')
        extension = stage / "resources/app/extensions/agy/vscode/extension.js"
        extension.parent.mkdir(parents=True)
        extension.write_text('["--app_data_dir=antigravity-cli"]')
        with self.assertRaisesRegex(ValueError, "shared data directory"):
            publish(stage, dest)
        self.assertFalse(dest.exists())
        extension.write_text('["--app_data_dir=antigravity"]')
        publish(stage, dest)
        self.assertTrue((dest / "antigravity-ide").is_file())

    def test_shell_install_local_tarball(self):
        (self.stage / "antigravity").unlink()
        archive = self.home / "hub.tgz"
        with tarfile.open(archive, "w:gz") as output:
            output.add(self.stage, arcname="Antigravity-x64")
        result = subprocess.run(
            [ROOT / "install-antigravity.sh", "--user", "-y", "--only-hub", "--hub-tarball", archive],
            env={"HOME": str(self.home), "PATH": "/usr/bin:/bin"},
            text=True, capture_output=True, timeout=30,
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse(self.old.exists())
        self.assertEqual((self.dest / "antigravity").readlink(), Path("antigravity-app"))
