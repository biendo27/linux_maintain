"""Offline regression tests. Installer and package-manager invocations are never executed."""

import contextlib
import hashlib
import io
import json
import os
import runpy
import sys
import tempfile
import unittest
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
import update_health as health
import update_projects as projects
import update_runtime as rt

commands = runpy.run_path(str(ROOT / "update-all.py"))["main"].__globals__
models = runpy.run_path(str(ROOT / "update-agentkit-codex-models.py"))


class Tests(unittest.TestCase):
    def setUp(self):
        self.ctx = contextlib.ExitStack()
        self.addCleanup(self.ctx.close)
        self.folder = Path(self.ctx.enter_context(tempfile.TemporaryDirectory()))
        self.ctx.enter_context(patch.object(rt, "STATE", self.folder))
        self.ctx.enter_context(contextlib.redirect_stdout(io.StringIO()))
        self.ctx.enter_context(patch.dict(os.environ, {"DBUS_SESSION_BUS_ADDRESS": ""}))
        self.runlog = rt.Run()

    def test_consistent_colors_and_plain_history(self):
        with patch.dict(
            os.environ, {"TERM": "xterm-256color", "DBUS_SESSION_BUS_ADDRESS": "local"}
        ):
            os.environ.pop("NO_COLOR", None)
            with (
                patch.object(sys.stdout, "isatty", return_value=True),
                patch.object(rt, "probe") as notify,
                patch.object(rt.shutil, "which", return_value="/bin/gdbus"),
            ):
                run = rt.Run()
                run.heading("System packages")
                run.begin("APT update")
                run.detail("Reading package lists...")
                run.record("APT update", "ok")
                run.record("Service", "notice", "inactive")
                run.record("Package", "failed", "permission denied")
                run.finish()
            out = sys.stdout.getvalue()
            self.assertIn("\033[1;35m━━ System packages", out)
            self.assertIn("\033[1;34m╭─ #01  APT update\033[0m", out)
            self.assertIn("\033[1;34m│\033[0m  Reading package lists...", out)
            self.assertIn("\033[1;34m╰─\033[0m \033[32m[OK]\033[0m", out)
            self.assertIn(
                "\033[1;34m#02\033[0m  \033[33m[NOTE]\033[0m  \033[1;34mService\033[0m", out
            )
            summary = out.partition("Maintain · Summary")[2]
            for text in (
                "\033[33mAttention 1\033[0m",
                "\033[31mFailed 1\033[0m",
                "\033[1;34m#03\033[0m",
            ):
                self.assertIn(text, summary)
            self.assertNotIn(r"\u001b", (self.folder / "history.json").read_text())
            self.assertFalse(any("\033" in arg for arg in notify.call_args.args[0]))

    def test_detailed_stream_and_one_summary(self):
        cmd = ["/usr/bin/printf", "%s", "syncing…\nfinished"]
        self.assertTrue(self.runlog.step("Example", cmd))
        self.runlog.record("Health", "ok", "ready")
        for _ in range(2):
            self.assertEqual(self.runlog.finish(), 0)
        output = sys.stdout.getvalue()
        self.assertIn("╭─ #01  Example\n│  syncing…\n│  finished\n╰─ [OK]", output)
        self.assertIn("#02  [OK]  Health · ready", output)
        self.assertEqual(output.count("Maintain · Summary"), 1)
        self.assertLess(output.index("Health · ready"), output.index("Maintain · Summary"))
        self.assertIn("Done · 2 steps", output)
        history = (self.folder / "history.json").read_text()
        self.assertEqual(len(json.loads(history)), 1)
        self.assertNotIn("syncing", history)

    def test_mise_versions_by_channel_with_one_summary_row_per_change(self):
        def snapshot(node, sdk, codex, go):
            def row(version, request="latest"):
                return {
                    "installed": True,
                    "version": version,
                    "requested_version": request,
                    "install_path": "/PRIVATE/path",
                }

            return json.dumps(
                {
                    "node": [row(node)],
                    "npm:@openai/codex": [row(codex)],
                    "go": [row(go)],
                    "dotnet": [row("9.0.321", "9"), row(sdk, "8")],
                }
            )

        before = snapshot("26.15.0", "8.0.427", "0.178.0", "1.27.4")
        after = snapshot("26.15.1", "8.0.428", "0.179.0", "1.27.5")
        with (
            patch.object(rt, "probe", side_effect=[before, after]) as probe,
            patch.object(rt, "execute", return_value=(0, "")),
        ):
            self.assertTrue(self.runlog.step("mise tools", ["mise", "upgrade"]))
        self.assertEqual(probe.call_count, 2)
        for call in probe.call_args_list:
            self.assertEqual(call.args[0], ["mise", "ls", "--global", "--json"])
            self.assertEqual(call.kwargs["env"]["MISE_OFFLINE"], "1")
            self.assertEqual(call.kwargs["env"]["MISE_AUTO_INSTALL"], "0")
            self.assertEqual(call.kwargs["env"]["MISE_TELEMETRY"], "0")
        self.runlog.summary["versions"] = {
            "Node": ["26.15.0", "26.15.1"],
            "Codex CLI": ["0.178.0", "0.179.0"],
            ".NET": ["8.0.427,9.0.321", "8.0.428,9.0.321"],
            "Other": ["1.27.4", "1.27.5"],
        }
        self.runlog.finish()
        task, _, summary = sys.stdout.getvalue().partition("Maintain · Summary")
        for change in (
            "node · 26.15.0 → 26.15.1",
            "dotnet · 8.0.427 → 8.0.428",
            "npm:@openai/codex · 0.178.0 → 0.179.0",
            "go · 1.27.4 → 1.27.5",
        ):
            self.assertIn("│  " + change, task)
            self.assertIn("#01  mise · " + change, summary)
        self.assertNotIn("9.0.321", summary)
        self.assertEqual(summary.count("0.178.0 → 0.179.0"), 1)
        self.assertEqual(summary.count("26.15.0 → 26.15.1"), 1)
        self.assertIn("Other · 1.27.4 → 1.27.5", summary)
        raw = (self.folder / "history.json").read_text()
        self.assertNotIn("PRIVATE", raw)
        self.assertEqual(len(json.loads(raw)[0]["mise"]["changes"]), 4)

    def test_mise_retry_preserves_partial_upgrades_and_no_duplicate_pairs(self):
        before = '{"go":[{"version":"1.26","installed":true}],"uv":[{"version":"0.13","installed":true}]}'
        after = before.replace("1.26", "1.27").replace("0.13", "0.14")

        def execute(*args, **kwargs):
            if not retries.called:
                self.runlog.detail("  go   1.26 → 1.27")
                return 1, "  go   1.26 → 1.27\nTemporary failure in name resolution"
            return 1, "Permission denied"

        with (
            patch.object(rt, "probe", side_effect=[before, after]) as probe,
            patch.object(rt, "execute", side_effect=execute),
            patch.object(rt.time, "sleep") as retries,
        ):
            self.assertFalse(self.runlog.step("mise tools", ["mise", "upgrade"]))
        self.assertEqual(probe.call_count, 2)
        self.assertEqual(self.runlog.finish(), 1)
        task, _, summary = sys.stdout.getvalue().partition("Maintain · Summary")
        self.assertEqual(task.count("1.26 → 1.27"), 1)
        self.assertIn("│  uv · 0.13 → 0.14", task)
        self.assertIn("mise · go · 1.26 → 1.27", summary)
        self.assertIn("mise · uv · 0.13 → 0.14", summary)
        self.assertIn("Failed 1", summary)

    def test_mise_incomplete_inventory_never_reports_unchanged(self):
        with (
            patch.object(rt, "probe", side_effect=["not json", "{}"]),
            patch.object(rt, "execute", return_value=(0, "")),
        ):
            self.assertTrue(self.runlog.step("mise tools", ["mise", "upgrade"]))
        self.runlog.finish()
        out = sys.stdout.getvalue()
        self.assertNotIn("unchanged", out)
        self.assertIn("│  Could not verify all mise versions", out)
        self.assertIn("mise · could not verify all versions", out)

    def test_mise_unchanged_is_not_a_claim_that_every_lookup_succeeded(self):
        raw = '{"go":[{"version":"1.27","installed":true}]}'
        with (
            patch.object(rt, "probe", return_value=raw),
            patch.object(
                rt, "execute", return_value=(0, "mise WARN Could not check 1 tool for updates")
            ),
        ):
            self.runlog.step("mise tools", ["mise", "upgrade"])
        self.runlog.finish()
        out = sys.stdout.getvalue()
        self.assertIn("│  1 installed version unchanged", out)
        self.assertIn("mise · could not check 1 tool for updates", out)
        self.assertNotIn("Changes\n", out)

    def test_summary_changes_are_verified_and_not_duplicated(self):
        self.runlog.labels["App · orca-ide"] = "Orca IDE"
        self.runlog.record(
            "App · orca-ide", "ok", reason="upgraded", before="1.4.315", available="1.4.316"
        )
        self.runlog.summary["deb_updates"] = {"orca-ide": ["1.4.315", "1.4.316"]}
        self.runlog.step(
            "Global packages · npm", ["/usr/bin/printf", "changed 10 packages in 906ms"]
        )
        self.runlog.record("AgentKit registry", "ok", registered=2)
        self.runlog.record("AgentKit project 1", "ok")
        self.runlog.record("AgentKit project 2", "failed", "integrity failed")
        self.runlog.record("AgentKit telemetry", "ok", "disabled")
        self.assertEqual(self.runlog.finish(), 1)
        summary = sys.stdout.getvalue().partition("Maintain · Summary")[2]
        self.assertEqual(summary.count("1.4.315 → 1.4.316"), 1)
        self.assertIn("#01  Orca IDE", summary)
        self.assertIn("#02  npm global packages · 10 changed", summary)
        self.assertIn("#05  AgentKit project 2 · integrity failed", summary)
        self.assertIn("1/2 projects verified · telemetry disabled", summary)

    def test_retry_has_one_number_and_final_outcome(self):
        with (
            patch.object(rt.time, "sleep"),
            patch.object(rt, "execute", side_effect=[(1, "HTTP 503")] * 3 + [(0, "ok")]),
        ):
            self.runlog.step("Fetch", ["fetch"], defer=True)
            self.runlog.record("Other", "ok")
            self.runlog.retry_later()
        self.assertEqual(self.runlog.finish(), 0)
        output = sys.stdout.getvalue()
        self.assertEqual(output.count("╭─ #01  Fetch"), 2)
        self.assertIn("OK 2 · Failed 0", output)
        self.assertEqual(self.runlog.steps["Fetch"]["attempts"], 4)
        self.assertEqual(len(self.runlog.numbers), 2)

    def test_interrupted_main_and_history_failure_still_summarize(self):
        def interrupt(run, *_):
            run.begin("Checking")
            raise KeyboardInterrupt

        with (
            patch.dict(
                commands, {"baseline": dict, "authenticate": lambda: True, "maintain": interrupt}
            ),
            patch.object(sys, "argv", ["update-all"]),
            patch.object(rt, "atomic_json", side_effect=OSError("read only")),
        ):
            self.assertEqual(commands["main"](), 130)
        output = sys.stdout.getvalue()
        self.assertEqual(output.count("Maintain · Summary"), 1)
        self.assertIn("Interrupted ·", output)
        self.assertIn("Checking · run cancelled before completion", output)
        self.assertIn("Local history · could not write history", output)
        self.assertNotIn(str(self.folder / "history.json"), output)

    def test_parallel_checks_assign_unique_numbers(self):
        def check(i):
            return self.runlog.record(f"Check {i}", "ok")

        with ThreadPoolExecutor(max_workers=3) as pool:
            self.assertTrue(all(pool.map(check, range(15))))
        self.assertEqual(sorted(self.runlog.numbers.values()), list(range(1, 16)))
        self.assertEqual(self.runlog.finish(), 0)
        self.assertIn("Done · 15 steps", sys.stdout.getvalue())

    def test_lock(self):
        with rt.lock_run():
            self.assertIsNone(rt.lock_run())
        with rt.lock_run() as lock:
            self.assertFalse(lock.closed)

    def test_transient_final_retry_and_auth(self):
        self.assertIsNone(rt.retry_delay("authentication failed: timed out", 0))
        self.assertEqual(rt.retry_delay("HTTP 429\nRetry-After: 9", 0), 9)
        self.assertIsNone(rt.retry_delay("HTTP 429\nRetry-After: 300", 0))
        with (
            patch.object(rt.time, "sleep"),
            patch.object(
                rt,
                "execute",
                side_effect=[
                    (1, "HTTP 503"),
                    (1, "EAI_AGAIN"),
                    (1, "ETIMEDOUT"),
                    (0, "ok"),
                ],
            ) as execute,
        ):
            self.runlog.step("npm", ["npm"], defer=True)
            self.assertEqual(execute.call_count, 3)
            self.runlog.retry_later()
            self.assertEqual(self.runlog.steps["npm"]["status"], "ok")
            self.assertEqual(execute.call_count, 4)
        with patch.object(rt, "execute", return_value=(1, "permission denied")) as execute:
            self.assertFalse(self.runlog.step("apt", ["apt"]))
            self.assertEqual(execute.call_count, 1)

    def test_timeout(self):
        self.assertEqual(rt.execute(["/usr/bin/sleep", "2"], 0.05, visible=False)[0], rt.TIMEOUT)

    def test_history_schedule(self):
        with ThreadPoolExecutor(max_workers=3) as pool:
            list(pool.map(self.runlog.done, ["one", "two", "three"]))
        self.assertEqual(len(json.loads((self.folder / "schedule.json").read_bytes())), 3)
        self.assertFalse(rt.Run().due("two", 7))
        self.assertTrue(rt.Run().due("unknown", 7))
        for i in range(12):
            run = rt.Run()
            run.record("example", "ok", detail="SECRET EXAMPLE", counter=i)
            self.assertEqual(run.finish(), 0)
        data = (self.folder / "history.json").read_text()
        self.assertNotIn("SECRET EXAMPLE", data)
        self.assertEqual(len(json.loads(data)), 10)
        self.assertEqual(json.loads(data)[0]["steps"]["example"]["counter"], 2)
        self.assertEqual((self.folder / "history.json").stat().st_mode & 0o777, 0o600)

    def test_apt_local_upgrade_has_no_network_sources(self):
        helper = runpy.run_path(str(ROOT / "update-extra-apps.py"))["upgrade"]
        name = "orca-ide"
        content = b"offline test"
        url = "https://github.com/stablyai/orca/releases/download/v2.0.0/orca-ide_2.0.0_amd64.deb"
        asset = {
            "browser_download_url": url,
            "digest": "sha256:" + hashlib.sha256(content).hexdigest(),
        }
        details = ("1.0.0", "amd64")

        def fetch(source, destination, *_):
            self.assertEqual(source, url)
            destination.write_bytes(content)

        def output(tool, *args):
            if tool == "dpkg-deb":
                return "orca-ide|2.0.0|amd64"
            self.assertEqual(tool, "apt-get")
            self.assertEqual(args[-1], "--simulate")
            self.assertEqual(args[:-1], call_args)
            return "Inst orca-ide [1.0.0] (2.0.0 local [amd64])"

        call_args = (
            "-o",
            f"Dir::Etc::sourcelist={self.folder}/empty.list",
            "-o",
            f"Dir::Etc::sourceparts={self.folder}/empty.d",
            "--only-upgrade",
            "--no-remove",
            "-y",
            "install",
            self.folder / "orca-ide_2.0.0_amd64.deb",
        )
        versions = iter([details, ("2.0.0", "amd64")])
        with (
            patch.dict(
                helper.__globals__,
                {
                    "fetch": fetch,
                    "output": output,
                    "running": lambda _: False,
                    "installed": lambda _: next(versions),
                },
            ),
            patch.object(rt.sp, "run") as install,
        ):
            helper(self.folder, name, details, "2.0.0", [asset])
        install.assert_called_once_with(
            ["sudo", "-n", "env", "DEBIAN_FRONTEND=noninteractive", "apt-get", *call_args],
            check=True,
        )
        self.assertEqual((self.folder / "empty.list").read_bytes(), b"")
        self.assertFalse(list((self.folder / "empty.d").iterdir()))
        self.assertIn("Verified installation: 2.0.0", sys.stdout.getvalue())

    def test_manual_and_check_only_are_not_success(self):
        cases = [
            (
                "discord",
                "Manual update via https://discord.com/download",
                "manual_update",
            ),
            (
                "orca-ide",
                "Check only (matching .deb and SHA-256 published)",
                "check_only",
            ),
            ("openscreen", "Skipped (app running)", "in_use"),
        ]
        for name, result, reason in cases:
            output = f"Update available: 1.0.0 → 1.0.1\n{result}\n"
            with patch.object(rt, "execute", return_value=(0, output)) as execute:
                commands["extra_app"](self.runlog, name, False)
            self.assertFalse(execute.call_args.kwargs["visible"])
            entry = self.runlog.steps["App · " + name]
            self.assertEqual((entry["status"], entry["reason"]), ("notice", reason))
        self.assertNotIn("app-orca-ide", self.runlog.dates)
        self.assertIn("app-discord", self.runlog.dates)
        self.assertEqual(self.runlog.finish(), 0)
        output = sys.stdout.getvalue()
        self.assertEqual(output.count("https://discord.com/download"), 1)
        self.assertIn("Manual updates (1)", output)
        self.assertIn("Needs attention (2)", output)
        self.assertIn("installation needs sudo", output)
        self.assertIn("Orca IDE · 1.0.0 → 1.0.1 available", output)
        self.assertNotIn("https://", (self.folder / "history.json").read_text())

    def test_app_requires_verified_installation(self):
        log = "Update available: 1.0.0 → 1.0.1\n"
        for end, reason in [
            ("", "unknown_result"),
            ("Verified installation: 1.0.0", "unknown_result"),
            ("Verified installation: 1.0.1", "upgraded"),
            ("Skipped (package held)\nNo eligible installation", "held"),
        ]:
            with patch.object(rt, "execute", return_value=(0, log + end)):
                self.runlog.step("app", ["app"], classify=True)
            self.assertEqual(self.runlog.steps["app"]["reason"], reason)

    def test_summary_and_private_history(self):
        weekly = "Snap retention: failed (exit 1) · invalid flag\nuv cache prune: failed (exit 2)"
        apt = "E: Internal Error, Pathname to install is not absolute 'PRIVATE.deb'\n"
        apt += "orca-ide: apt-get failed (exit 100)"
        with patch.object(rt, "execute", side_effect=[(1, weekly), (1, apt)]):
            self.runlog.step("Weekly maintenance", ["maintenance"])
            self.runlog.step("App · orca-ide", ["app"])
        self.runlog.labels["AgentKit project 1"] = "AgentKit project 1 · /PRIVATE/repo"
        self.runlog.record("AgentKit project 1", "skipped", "missing directory")
        self.runlog.record("Reboot", "notice", "requested by system")
        self.runlog.summary.update(
            versions={"AgentKit": ["3.5.0-beta.9", "3.5.0-beta.17"]},
            codex_agents={"verified": 51, "upgraded": 8},
            reboot_requested=True,
        )
        self.assertEqual(self.runlog.finish(), 1)
        summary = sys.stdout.getvalue().split("Maintain · Summary")[-1]
        self.assertNotIn("\x1b", summary)
        for label in (
            "Snap retention",
            "uv cache prune",
            "apt-get exited 100",
            "missing directory",
            "requested by system",
            "3.5.0-beta.9 → 3.5.0-beta.17",
            "51 verified",
            "8 upgraded",
        ):
            self.assertIn(label, summary)
        raw = (self.folder / "history.json").read_text()
        self.assertNotIn("PRIVATE", raw)
        self.assertNotIn("invalid flag", raw)
        entries = json.loads(raw)[0]["steps"]
        self.assertEqual(
            entries["Weekly maintenance"]["components"],
            ["Snap retention", "uv cache prune"],
        )
        self.assertEqual(entries["App · orca-ide"]["tool_exit"], 100)
        self.assertEqual(entries["App · orca-ide"]["reason"], "apt_local_path")
        self.assertIn("seconds", entries["App · orca-ide"])

    def test_interrupted_retry_counted_once(self):
        self.runlog.record("queued", "retry", "final retry queued")
        self.runlog.record("Interrupted", "failed")
        self.assertEqual(self.runlog.finish(), 1)
        self.assertEqual(sum(self.runlog.summary["counts"].values()), 2)
        self.assertEqual(self.runlog.steps["queued"]["status"], "skipped")
        self.assertIn("interrupted before the final retry", sys.stdout.getvalue())

    def test_no_premature_project_success(self):
        (self.folder / ".agentkit").mkdir()
        with (
            patch.object(
                projects,
                "read_ak",
                return_value={"kits": [{"scope": "project", "health": "bad"}]},
            ),
            patch.object(projects, "verify_project", side_effect=ValueError("integrity failed")),
            patch.object(rt, "execute", return_value=(0, "")),
            self.assertRaisesRegex(ValueError, "integrity failed"),
        ):
            projects.update_project(self.runlog, "demo", self.folder)
        self.assertNotIn("[OK]", sys.stdout.getvalue())
        self.assertNotIn("demo", self.runlog.steps)

    def test_service_history_distinguishes_old_and_new_failures(self):
        before = {
            "versions": {},
            "packages": {},
            "router": None,
            "docker": None,
            "services": {False: {"old.service"}, True: set()},
        }
        with (
            patch.object(health, "packages", return_value={}),
            patch.object(health, "probe", return_value=""),
            patch.object(health, "failed_units", side_effect=[{"old.service"}, {"new.service"}]),
        ):
            health.health(self.runlog, before)
        self.assertEqual(self.runlog.steps["System services"]["status"], "notice")
        self.assertEqual(self.runlog.steps["User services"]["status"], "failed")
        self.assertIn("already failing before update · old.service", sys.stdout.getvalue())

    def test_snap_retention_uses_supported_system_query(self):
        helper = runpy.run_path(str(ROOT / "update-maintenance.py"))["retention"]
        with patch.dict(helper.__globals__, {"run": lambda *args: self.snap_read(args)}):
            helper()
        self.assertIn("refresh.retain = default", sys.stdout.getvalue())

    def snap_read(self, args):
        self.assertEqual(
            args,
            (
                "/usr/bin/sudo",
                "-n",
                "/usr/bin/snap",
                "get",
                "-t",
                "system",
                "refresh.retain",
            ),
        )
        return rt.sp.CompletedProcess(args, 0, stdout="null\n")

    def test_kit_failure_preserves_snapshots(self):
        with (
            patch.object(projects.shutil, "which", return_value="/bin/ak"),
            patch.object(projects, "check_telemetry"),
            patch.object(projects, "registry", return_value=[self.folder]),
            patch.object(projects, "update_project", return_value=(True, True)),
            patch.object(rt, "execute", side_effect=[(0, ""), (1, "model failure")]) as execute,
        ):
            projects.update_agentkit(self.runlog)
            self.assertEqual(execute.call_count, 2)
            self.assertIn("--no-telemetry", execute.call_args_list[0].args[0])
            self.assertEqual(self.runlog.steps["AgentKit snapshot retention"]["status"], "skipped")

    def test_settings_recovery(self):
        target = self.folder / "config.yaml"
        target.write_text("coding_level: 2\n")
        before = b"coding_level: 5\n"
        with self.assertRaisesRegex(ValueError, "restored"):
            projects.restore_if_changed(target, before, projects.prefs(before))
        self.assertEqual(target.read_bytes(), before)
        self.assertEqual(len(list(self.folder.glob("config-conflict-*"))), 1)

    def test_version_rules(self):
        def row(model, effort="max"):
            data = {"model": model, "reasoning_effort": effort}
            return {"status": "in-sync", "materialized": data, "desired": data}

        rows = {
            "good": row("gpt-6-luna"),
            "other": row("gpt-6-sol"),
            "skip": row(None),
            "current": row("gpt-6.10-luna"),
            "newer": row("gpt-9-luna"),
            "manual": {**row("gpt-6-luna"), "status": "drift"},
        }
        catalog = {
            "luna": [
                ((6, 9), "gpt-6.9-luna", {"max"}),
                ((6, 10), "gpt-6.10-luna", {"max"}),
                ((7,), "gpt-7-luna", {"low"}),
            ]
        }
        self.assertEqual(models["upgrades"](rows, catalog), {"good": "gpt-6.10-luna"})

    def test_order_and_failure_isolation(self):
        ordered = []

        def task(name):
            def invoke(run, *_):
                ordered.append(name)
                if name == "system_packages":
                    raise OSError("simulated failure")

            return invoke

        names = [
            "maintain",
            "system_packages",
            "desktop",
            "runtimes",
            "update_agentkit",
            "shell",
            "health",
        ]
        with (
            patch.dict(
                commands,
                {
                    **{name: task(name) for name in names},
                    "authenticate": lambda: True,
                    "baseline": dict,
                },
            ),
            patch.object(sys, "argv", ["update-all", "-y"]),
        ):
            self.assertEqual(commands["main"](), 1)
        self.assertEqual(names, ordered)

    def test_registry_projects_only(self):
        a = self.folder / "dir with spaces"
        a.mkdir()
        mock = {"projects": [{"dir": str(p)} for p in [a, a, self.folder / "gone"]]}
        with patch.object(projects, "read_ak", return_value=mock):
            self.assertEqual(list(projects.registry()), [a, None])

    def test_current_kits_still_check_models(self):
        (self.folder / ".agentkit").mkdir()
        row = {
            "kit": "engineer",
            "runtime": "codex",
            "channel": "beta",
            "health": "ok",
            "scope": "project",
            "version_state": "current",
        }
        with (
            patch.object(projects, "read_ak", return_value={"kits": [row]}),
            patch.object(projects, "verify_project", return_value=[row]),
            patch.object(rt, "execute", side_effect=AssertionError("unexpected upgrade")),
        ):
            self.assertEqual(
                projects.update_project(self.runlog, "test", self.folder), (True, True)
            )


if __name__ == "__main__":
    unittest.main()
