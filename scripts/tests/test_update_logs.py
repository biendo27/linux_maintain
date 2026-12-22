"""Offline maintenance logging and npm inventory tests."""

import json
import sys
import tempfile
import unittest
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from update_logs import RunLogs, prune_logs, sanitize
from update_npm import changes, inventory


class SanitizeTests(unittest.TestCase):
    def test_secret_prefixes(self):
        for prefix in (
            "NPM_TOKEN=",
            "password: ",
            "passwd\t= ",
            "client.secret': ",
            'api_key": ',
            "api-key=",
            "accessKey:",
            "ACCESS_KEY=",
            "Authorization: ",
            "cookie=",
            "_auth=",
            "credential=",
            "signature:",
            "proxy-auth=",
            "--token ",
            "--password ",
            "--api-key\t",
            "--secret ",
            "bEaReR ",
            "BASIC ",
            "Baſıc\t",
        ):
            with self.subTest(prefix=prefix):
                self.assertEqual(sanitize(prefix + "hidden text\nOK"), prefix + "[redacted]\nOK")

    def test_normalization_and_standalone_tokens(self):
        self.assertEqual(
            sanitize("Get:1 pkg\r\nBe\033[32marer hidden\rpas\x00swd=hidden"),
            "Get:1 pkg\nBearer [redacted]\npasswd=[redacted]",
        )
        self.assertEqual(sanitize("npm_1234567890 eyJabc.abc.abc"), "[redacted] [redacted]")
        self.assertEqual(
            sanitize("https://user:pass@example.org/path?a=b /Users/person/log"),
            "https://[redacted]@example.org/path?[redacted] ~/log",
        )


class LogTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.state = Path(temp.name)
        self.logs = RunLogs(self.state)
        self.folder = self.state / "logs" / self.logs.log_id

    def test_private_split_output(self):
        for char in (
            "\033[32mViệt Nam\033[0m\r\nAuthorization: Bearer hidden\n"
            "https://user:hidden@host/path?q=hidden\rNPM_TOKEN=hidden\n"
            "\033]8;;https://hidden\aLink\033]8;;\a\n"
            "password: hidden value\n/home/hidden/file"
        ):
            self.logs.write(1, char)
        self.logs.result(1, "fail api_key=hidden")
        log = self.folder / "1.log"
        self.assertEqual(self.folder.stat().st_mode & 0o777, 0o700)
        self.assertEqual(log.stat().st_mode & 0o777, 0o600)
        text = log.read_text()
        self.assertTrue(text.startswith("Việt Nam\nAuthorization"))
        self.assertTrue(text.endswith("~/file"))
        self.assertNotIn("hidden", text + (self.folder / "1.result").read_text())
        self.assertNotIn("\033", text)

    def test_parallel_finish(self):
        with ThreadPoolExecutor(3) as pool:
            list(pool.map(lambda n: self.logs.write(n, f"{n}\ntail"), range(8)))
        self.logs.finish()
        for n in range(8):
            self.assertEqual((self.folder / f"{n}.log").read_text(), f"{n}\ntail")

    def test_only_expired(self):
        self.logs.result(1, "done")
        other = RunLogs(self.state)
        prune_logs(self.state, [{"log_id": self.logs.log_id}, {}, {"log_id": ".."}])
        self.assertFalse(self.folder.exists())
        self.assertTrue((self.folder.parent / other.log_id).exists())

    def test_symlinks(self):
        target = self.state / "safe"
        target.write_text("safe")
        (self.folder / "1.log").symlink_to(target)
        with self.assertRaises(OSError):
            self.logs.write(1, "unsafe\n")
        prune_logs(self.state, [{"log_id": self.logs.log_id}])
        self.assertTrue(self.folder.exists())
        self.assertEqual(target.read_text(), "safe")


class NpmTests(unittest.TestCase):
    def read(self, data):
        def probe(cmd, env):
            self.assertEqual(cmd[:2], ["npm", "ls"])
            self.assertIn("--global", cmd)
            self.assertIn("--offline", cmd)
            return json.dumps(data)

        return inventory(probe, {})

    def test_verified_versions(self):
        before = self.read(
            {
                "dependencies": {
                    "@org/tool": {"version": "1.2.0-beta.1", "resolved": "file:///home/test"},
                    "old": {"version": "2.0.0"},
                }
            }
        )
        after = {"@org/tool": "1.2.0", "new": "3.0.0"}
        self.assertEqual(
            changes(before, after),
            [
                ["@org/tool", "1.2.0-beta.1", "1.2.0"],
                ["new", "", "3.0.0"],
                ["old", "2.0.0", ""],
            ],
        )
        self.assertEqual(self.read({"name": "lib"}), {})

    def test_unverified(self):
        for data in (
            {},
            None,
            {"dependencies": {"bad": {}}},
            {"dependencies": {"foo": {"version": "/home/test"}}},
            {"dependencies": {"../bad": {"version": "1.0.0"}}},
        ):
            self.assertIsNone(self.read(data))
        self.assertEqual(changes({"foo": "1.0.0"}, None), [])


if __name__ == "__main__":
    unittest.main()
