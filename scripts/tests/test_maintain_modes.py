"""Exercise maintain's CLI dispatch, scheduling and state using offline commands."""

import contextlib
import io
import json
import os
import runpy
import sys
import tempfile
import time
import unittest
from pathlib import Path
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
import update_mole as mole
import update_runtime as rt

commands = runpy.run_path(str(ROOT / "update-all.py"))["main"].__globals__


class MaintainModes(unittest.TestCase):
    def setUp(self):
        stack = contextlib.ExitStack()
        self.addCleanup(stack.close)
        self.folder = Path(stack.enter_context(tempfile.TemporaryDirectory()))
        self.state = self.folder / "state"
        self.output = stack.enter_context(contextlib.redirect_stdout(io.StringIO()))
        self.errors = stack.enter_context(contextlib.redirect_stderr(io.StringIO()))
        stack.enter_context(patch.dict(os.environ, {"DBUS_SESSION_BUS_ADDRESS": ""}))
        stack.enter_context(patch.object(rt, "STATE", self.state))
        stack.enter_context(patch.object(mole, "HOME", self.folder))
        stack.enter_context(patch.object(mole, "ENV", {}))
        stack.enter_context(patch.object(sys.stdin, "isatty", return_value=False))
        # Block all child processes independently of the command fixtures.
        stack.enter_context(
            patch.object(rt.sp, "Popen", side_effect=AssertionError("real subprocess"))
        )
        stack.enter_context(
            patch.object(
                rt.shutil,
                "which",
                side_effect=lambda tool: "/fixture/" + tool if tool in ("mo", "apt") else None,
            )
        )
        self.calls = []
        self.failed_commands = set()
        self.usage = rt.shutil._ntuple_diskusage(1000, 500, 500)
        stack.enter_context(
            patch.dict(
                commands,
                {
                    "baseline": lambda: self.calls.append("baseline") or {},
                    "disks": lambda: {0: self.usage},
                    # Stub independent stage bodies; keep actual CLI dispatch and Run.
                    **{
                        name: self.stage(name)
                        for name in (
                            "system_packages",
                            "desktop",
                            "runtimes",
                            "update_agentkit",
                            "shell",
                            "health",
                        )
                    },
                },
            )
        )
        stack.enter_context(
            patch.dict(
                commands,
                {
                    "authenticate": lambda: self.calls.append("sudo") or True,
                },
            )
        )
        stack.enter_context(patch.object(mole, "probe", side_effect=self.probe))
        stack.enter_context(patch.object(rt, "execute", side_effect=self.execute))

    def stage(self, name):
        def perform(run, *_):
            self.calls.append(name)
            run.record(name, "ok")

        return perform

    def probe(self, cmd, *_):
        self.assertEqual(cmd, ["mo", "--version"])
        self.calls.append("version")
        return "Mole version 1.2.3"

    def execute(self, cmd, *_args, **_kwargs):
        cmd = list(map(str, cmd))
        if cmd[:1] == ["mo"] and cmd[1:] in (["update"], ["optimize"]):
            event = "mo " + cmd[1]
        elif cmd == ["mo", "clean", "--dry-run"]:
            event = "mo clean --dry-run"
        elif str(ROOT / "update-maintenance.py") in cmd:
            event = cmd[cmd.index(str(ROOT / "update-maintenance.py")) + 1]
            self.assertIn(event, ("weekly", "monthly"))
        else:
            self.fail(f"Unexpected command: {cmd}")
        self.calls.append(event)
        if event in self.failed_commands:
            return 1, "command failed"
        return 0, "fixture preview\n"

    def invoke(self, *args):
        self.calls.clear()
        self.output.seek(0)
        self.output.truncate()
        with patch.object(sys, "argv", ["maintain", *args]):
            return commands["main"]()

    def schedule(self, **ages):
        self.state.mkdir(exist_ok=True)
        dates = {key: int(time.time()) - age * 86400 for key, age in ages.items()}
        (self.state / "schedule.json").write_text(json.dumps(dates))
        return dates

    def last_steps(self):
        return json.loads((self.state / "history.json").read_text())[-1]["steps"]

    def snapshot(self):
        return {
            str(path.relative_to(self.folder)): (path.read_bytes(), path.stat().st_mtime_ns)
            if path.is_file()
            else None
            for path in self.folder.rglob("*")
        }

    def test_default_and_full_order_and_fresh_schedule(self):
        updates = [
            "sudo",
            "system_packages",
            "sudo",
            "desktop",
            "runtimes",
            "update_agentkit",
            "shell",
            "health",
        ]
        maintenance = ["mo clean --dry-run", "weekly", "monthly", "mo optimize"]
        full_run = ["sudo", "baseline", "version", "mo update", "version", *maintenance, *updates]
        self.assertEqual(self.invoke(), 0)
        self.assertEqual(self.calls, full_run)
        steps = self.last_steps()
        self.assertEqual(steps["Mole clean"]["status"], "skipped")
        self.assertEqual(len({step["number"] for step in steps.values()}), len(steps))
        self.assertEqual(
            set(json.loads((self.state / "schedule.json").read_text())),
            {"weekly", "monthly", "optimize"},
        )

        # A second default run skips fresh maintenance, but still updates.
        self.assertEqual(self.invoke(), 0)
        self.assertEqual(
            self.calls, ["sudo", "baseline", "version", "mo update", "version", *updates]
        )
        self.assertEqual(self.invoke("--full"), 0)
        self.assertEqual(self.calls, full_run)
        history = json.loads((self.state / "history.json").read_text())
        self.assertEqual(len(history), 3)

    def test_explicit_update_clean_optimize_check_modes(self):
        updates = [
            "sudo",
            "system_packages",
            "sudo",
            "desktop",
            "runtimes",
            "update_agentkit",
            "shell",
            "health",
        ]
        self.schedule(weekly=0, monthly=0, optimize=0)
        cases = {
            "--update": ["sudo", "baseline", "version", "mo update", "version", *updates],
            "--clean": ["sudo", "mo clean --dry-run", "weekly"],
            "--optimize": ["mo optimize"],
            "--check": ["baseline", "health"],
        }
        for mode, expected in cases.items():
            with self.subTest(mode=mode):
                self.assertEqual(self.invoke(mode), 0)
                self.assertEqual(self.calls, expected)

    def test_due_intervals_low_storage_and_failed_schedule(self):
        previous = self.schedule(weekly=1, monthly=31, optimize=8)
        self.failed_commands.add("mo optimize")
        self.assertEqual(self.invoke(), 1)
        self.assertIn("monthly", self.calls)
        self.assertIn("mo optimize", self.calls)
        self.assertNotIn("weekly", self.calls)
        dates = json.loads((self.state / "schedule.json").read_text())
        self.assertEqual(dates["weekly"], previous["weekly"])
        self.assertEqual(dates["optimize"], previous["optimize"])
        self.assertGreater(dates["monthly"], previous["monthly"])

        self.usage = rt.shutil._ntuple_diskusage(1000, 950, 50)
        self.failed_commands.clear()
        self.assertEqual(self.invoke(), 0)
        self.assertIn("weekly", self.calls)
        self.assertIn("mo clean --dry-run", self.calls)
        self.assertIn("mo optimize", self.calls)
        self.assertNotIn("monthly", self.calls)

    def test_dry_run_and_history_are_read_only_even_without_state(self):
        self.assertFalse(self.state.exists())
        self.assertEqual(self.invoke("--dry-run"), 0)
        self.assertFalse(self.state.exists())
        self.assertEqual(self.calls, [])
        planned = self.output.getvalue()
        for command in ("mo update", "mo clean --dry-run", "mo optimize"):
            self.assertIn(command, planned)
        self.assertEqual(self.invoke("--history"), 0)
        self.assertFalse(self.state.exists())
        self.assertEqual(self.calls, [])

        self.assertEqual(self.invoke("--full"), 0)
        before = self.snapshot()
        for args in (
            ("--dry-run",),
            ("--full", "--dry-run"),
            ("--clean", "--dry-run"),
            ("--optimize", "--dry-run"),
            ("--check", "--dry-run"),
            ("--update", "--dry-run"),
            ("--history",),
            ("--history", "1"),
        ):
            with self.subTest(args=args):
                self.assertEqual(self.invoke(*args), 0)
                self.assertEqual(self.calls, [])
                self.assertEqual(self.snapshot(), before)

    def test_active_lock_rejects_duplicate_run_without_mutating_state(self):
        with rt.lock_run():
            before = self.snapshot()
            self.assertEqual(self.invoke("--full"), 1)
            self.assertIn("already active", self.errors.getvalue())
            self.assertEqual(self.calls, [])
            self.assertEqual(self.snapshot(), before)
        self.assertEqual(self.invoke("--clean"), 0)


if __name__ == "__main__":
    unittest.main()
