"""Personal maintenance for the maintain and update-all Zsh functions."""

import argparse
import json
import logging
import os
import re
import shutil
import signal
import struct
import subprocess as sp
import sys
from concurrent.futures import ThreadPoolExecutor
from datetime import datetime
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import update_runtime
import update_antigravity
from update_health import ROUTER, baseline, health, version
from update_mole import clean_mole, optimize_mole, update_mole
from update_runtime import HOME, PYTHON, SCRIPTS, Run, lock_run, probe


def update_agentkit(run):
    # Load the project registry and YAML parser only for the project stage.
    try:
        from update_projects import update_agentkit as update
    except ImportError as exc:
        raise RuntimeError(f"AgentKit update unavailable: {exc}") from exc
    return update(run)


def authenticate():
    if not shutil.which("sudo"):
        return False
    try:
        if sp.run(["sudo", "-n", "-v"], stderr=sp.DEVNULL, timeout=10, check=False).returncode == 0:
            return True
        return (
            sys.stdin.isatty() and sp.run(["sudo", "-v"], timeout=100, check=False).returncode == 0
        )
    except sp.TimeoutExpired:
        return False


def extra_app(run, name, allow_install):
    key = "app-" + name
    if not run.due(key, 7):
        return
    command = [*PYTHON, SCRIPTS / "update-extra-apps.py", name]
    label = "App · " + name
    run.labels[label] = "Orca IDE" if name == "orca-ide" else name.capitalize()
    check_only = not allow_install or name in ("ollama", "vicinae", "discord")
    if check_only:
        command.append("--check-only")
    schedule = None if not allow_install and name in ("orca-ide", "openscreen") else key
    run.step(
        label,
        command,
        600,
        schedule=schedule,
        classify=True,
        defer=check_only,
        visible=not check_only,
    )


def system_packages(run, sudo):
    run.heading("System packages")
    if shutil.which("apt"):
        if not sudo:
            run.record("APT", "skipped", "no sudo")
        elif run.step(
            "APT update",
            [
                "sudo",
                "-n",
                "apt-get",
                "-o",
                "APT::Update::Error-Mode=any",
                "-o",
                "Acquire::https::Timeout=30",
                "-o",
                "Acquire::http::Timeout=30",
                "update",
            ],
            600,
        ):
            # APT handles download retries. Do not replay an interrupted dpkg transaction.
            run.step(
                "APT upgrade",
                [
                    "sudo",
                    "-n",
                    "env",
                    "DEBIAN_FRONTEND=noninteractive",
                    "apt",
                    "-o",
                    "Dpkg::Options::=--force-confold",
                    "-o",
                    "Acquire::Retries=3",
                    "-o",
                    "Acquire::https::Timeout=45",
                    "-o",
                    "Acquire::http::Timeout=45",
                    "upgrade",
                    "-y",
                ],
                7200,
                retry=False,
            )
        else:
            run.record("APT upgrade", "skipped", "index refresh failed")
    if shutil.which("flatpak"):
        run.step("Flatpak", ["flatpak", "update", "-y"], 1800, defer=True)
    if shutil.which("snap"):
        if sudo:
            run.step("Snap", ["sudo", "-n", "snap", "refresh"], 90, defer=True)
        else:
            run.record("Snap", "skipped", "no sudo")


def ag_version(kind, root=Path("/opt")):
    try:
        if kind == "IDE":
            return json.loads((root / "antigravity-ide/resources/app/product.json").read_bytes())[
                "ideVersion"
            ]
        with open(root / "antigravity/resources/app.asar", "rb") as f:
            _, size, _, length = struct.unpack("<IIII", f.read(16))
            info = json.loads(f.read(min(length, 16_000_000)))["files"]["package.json"]
            f.seek(8 + size + int(info["offset"]))
            return json.loads(f.read(min(info["size"], 1_000_000)))["version"]
    except (OSError, KeyError, ValueError, TypeError, struct.error):
        return None


def desktop(run, sudo):
    run.heading("Desktop and command-line apps")
    checks = [n for n in ("ollama", "vicinae", "discord") if run.due("app-" + n, 7)]
    if checks:
        run.detail("Checking releases · " + ", ".join(checks))
    installs = [n for n in ("orca-ide", "openscreen") if run.due("app-" + n, 7)]
    if not checks and not installs:
        run.detail("Weekly app checks are not due.")
    # Only independent queries share the network. APT writes are serialized.
    with ThreadPoolExecutor(max_workers=3) as pool:
        list(pool.map(lambda n: extra_app(run, n, sudo), checks))
    for name in installs:
        extra_app(run, name, sudo)
    if (HOME / update_antigravity.LAUNCHERS).is_dir():
        run.step(
            "Antigravity CLI", [*PYTHON, SCRIPTS / "update_antigravity.py", "--update-cli"],
            540, retry=False,
        )
    installer = SCRIPTS / "install-antigravity.sh"
    root = update_antigravity.SYSTEM_ROOT
    for kind, directory in (("Hub", "antigravity"), ("IDE", "antigravity-ide")):
        label = "Antigravity " + kind
        if not (root / directory).is_dir() or not installer.is_file():
            if update_antigravity.managed(HOME):
                run.record(label, "failed", f"missing {root / directory} or {installer.name}")
            continue
        flags = ["--only-" + kind.lower()]
        if not sudo:
            run.record(label, "skipped", "no sudo")
            continue
        # Use the installer's own URL parser to avoid a second source of truth.
        listing = probe([installer, "--check", *flags], 45)
        found = re.search(kind + r":\s+([0-9.]+)", listing or "")
        current = ag_version(kind, root)
        if not found or not current:
            run.record(label, "failed", "unable to compare versions")
        elif (
            sp.run(["dpkg", "--compare-versions", current, "ge", found[1]], check=False).returncode
            == 0
        ):
            run.record(label, "ok", f"{current} current")
        else:
            if run.step(label, [installer, "-y", *flags], 1600, retry=False):
                installed = ag_version(kind, root)
                if not installed or sp.run(
                    ["dpkg", "--compare-versions", installed, "ge", found[1]], check=False
                ).returncode:
                    run.record(label, "failed", "updated version could not be verified")
    if (HOME / ".scrcpy/.git").is_dir() and shutil.which("scrcpy") == "/usr/local/bin/scrcpy":
        if sudo and renew(run):
            run.step("scrcpy", ["zsh", "-f", SCRIPTS / "update-scrcpy.zsh"], 1200)
        else:
            run.record("scrcpy", "skipped", "no sudo")
    if shutil.which("claude"):
        run.step("Claude Code update", ["claude", "update"], 360, defer=True)


def runtimes(run, before):
    run.heading("Runtimes and global tools")
    if shutil.which("mise"):
        # Never edit project lockfiles based on the caller's current directory.
        command = ["mise", "upgrade", "--global", "--yes"]
        if run.mode != "update":
            command.append("--prune")
        if run.step("mise tools", command, 2400) and run.mode != "update":
            run.step("mise cache", ["mise", "cache", "prune"], 180, retry=False)
        if before["router"] == "active":
            old, new = before["versions"].get("9Router"), version("9Router")
            if not old or not new:
                run.record(
                    "9Router version",
                    "failed",
                    "could not compare versions, service left alone",
                )
            elif old != new:
                run.step(
                    "9Router conditional restart",
                    ["systemctl", "--user", "try-restart", ROUTER],
                    90,
                    retry=False,
                )
            else:
                run.record("9Router version", "ok", f"{new} unchanged")
    managers = [m for m in ("npm", "pnpm", "yarn", "pipx", "dart") if shutil.which(m)]
    if managers:
        default = HOME / "Data/Projects/Program/Scripts/OSSetup"
        cli = Path(
            shutil.which("ossetup")
            or Path(os.environ.get("OSSETUP_REPO_ROOT", default)) / "bin/ossetup"
        )
        runner = cli.resolve().parent.parent / "lib/runners/update-globals.sh"
        if not os.access(cli, os.X_OK):
            run.record("Global packages", "failed", "OSSetup not installed")
        elif runner.is_file() and "OSSETUP_UPDATE_MANAGER" in runner.read_text():
            for m in managers:
                run.step(
                    "Global packages · " + m,
                    ["env", "OSSETUP_UPDATE_MANAGER=" + m, cli, "update-globals", "-y"],
                    1200,
                    defer=True,
                )
        else:
            run.step("Global packages", [cli, "update-globals", "-y"], 2400, retry=False)


def shell(run):
    zim = Path(os.environ.get("ZIM_HOME", HOME / ".zim")) / "zimfw.zsh"
    if not zim.is_file():
        return
    run.heading("Zim")
    if run.step("Zim modules", ["zsh", "-f", zim, "update"], 600):
        run.step("Zim framework", ["zsh", "-f", zim, "upgrade"], 300)
    else:
        run.record("Zim framework", "skipped", "module update failed")


def disks():
    return {p.stat().st_dev: shutil.disk_usage(p) for p in (Path("/"), HOME)}


def schedule(run):
    low = any(d.free < d.total / 10 for d in disks().values())
    auto = run.mode in ("auto", "full")
    return {
        "update": auto or run.mode == "update",
        "weekly": run.mode == "clean" or (auto and (low or run.due("weekly", 7))),
        "monthly": auto and run.due("monthly", 30),
        "optimize": run.mode == "optimize" or (auto and run.due("optimize", 7)),
        "health": auto or run.mode in ("check", "update"),
        "low": low,
    }


def maintain(run, sudo):
    due = run.plan
    if due["update"]:
        run.heading("Command-line updates")
        update_mole(run)
    if due["weekly"]:
        run.heading("Storage and maintenance")
        before = disks()
        if due["low"]:
            run.detail("Below 10% free space. Running cache maintenance now.", "notice")
        clean_mole(run)
        args = [] if sudo else ["--no-sudo"]
        if run.steps.get("Mole clean", {}).get("status") == "ok":
            args.append("--mole-cleaned")
        run.step(
            "Weekly maintenance",
            [*PYTHON, SCRIPTS / "update-maintenance.py", "weekly", *args],
            1400,
            retry=False,
            schedule="weekly",
        )
        after = disks()
        run.summary["free_space_change_bytes"] = sum(
            after[k].free - v.free for k, v in before.items() if k in after
        )
    if due["monthly"]:
        run.step(
            "Monthly inventory",
            [*PYTHON, SCRIPTS / "update-maintenance.py", "monthly"],
            300,
            retry=False,
            schedule="monthly",
        )
    if due["optimize"]:
        run.heading("Maintenance")
        optimize_mole(run)
        if run.steps.get("Mole optimize", {}).get("status") in ("ok", "notice"):
            run.done("optimize")


def renew(run):
    with run.pause():
        return authenticate()


def parse_args():
    parser = argparse.ArgumentParser(
        prog="maintain",
        allow_abbrev=False,
        description="Update software, maintain caches when due, and check system health.",
        epilog=(
            "Press v to switch views, PgUp/PgDn to browse the live log and End to follow it. "
            "Mole cleanup always needs explicit confirmation."
        ),
    )
    modes = parser.add_mutually_exclusive_group()
    for mode, help_text in (
        ("full", "run all maintenance and updates regardless of schedule"),
        ("update", "update software including Mole, then verify the results"),
        ("clean", "run cache maintenance and preview optional Mole cleanup now"),
        ("optimize", "run Mole optimization now"),
        ("check", "check local tools, services, shell and reboot status only"),
    ):
        modes.add_argument(
            "--" + mode, dest="mode", action="store_const", const=mode, help=help_text
        )
    modes.add_argument(
        "--history",
        type=int,
        nargs="?",
        metavar="N",
        const=None,
        default=False,
        help="browse the last 10 runs, starting from run N (1 = latest)",
    )
    parser.set_defaults(mode="auto")
    parser.add_argument(
        "--dry-run", action="store_true", help="show what would run without making changes"
    )
    parser.add_argument(
        "-v", "--verbose", action="store_true", help="show live output from the start"
    )
    parser.add_argument(
        "-y", "--yes", action="store_true", help="accepted for update-all compatibility"
    )
    opts = parser.parse_args()
    if opts.history is not False and (opts.dry_run or opts.verbose or opts.yes):
        parser.error("--history is read-only and cannot be combined with run options")
    return opts


def preview(run):
    due = run.plan
    print(f"Maintain · dry run · {run.mode} · no changes")

    def row(name, detail):
        print(f"  {name:<17} {detail}")

    mole = bool(shutil.which("mo"))
    if due["update"]:
        row("CLI", "mo update" if mole else "Mole not installed · skip")
    if due["weekly"]:
        if mole:
            row("Cleanup", "mo clean --dry-run · mo clean only after typing yes")
        row("Storage", "APT autoclean · npm verify · pnpm and uv prune · local inventory")
    elif run.mode == "auto":
        row("Storage", "Weekly maintenance not due")
    if due["monthly"]:
        row("Inventory", "Firmware · APT orphan and manual package review")
    if due["optimize"]:
        row("Maintenance", "mo optimize" if mole else "Mole not installed · skip")
    if due["update"]:
        tools = [t for t in ("apt", "flatpak", "snap") if shutil.which(t)]
        row("System", " · ".join(tools) or "No supported package managers")
        apps = [
            n
            for n in ("ollama", "vicinae", "discord", "orca-ide", "openscreen")
            if run.due("app-" + n, 7)
        ]
        row(
            "Applications",
            "Antigravity · scrcpy · Claude Code" + (" · " + " · ".join(apps) if apps else ""),
        )
        row(
            "Developer tools",
            " · ".join(
                m for m in ("mise", "npm", "pnpm", "yarn", "pipx", "dart") if shutil.which(m)
            )
            or "No tools found",
        )
        if shutil.which("ak"):
            row("Projects", "AgentKit beta · registered kits · Codex models · keep newest snapshot")
        row("Shell", "Zim modules and framework if installed")
    if due["health"]:
        row("Health", "CLI versions · Zsh · services · reboot status")
        if update_antigravity.managed(HOME):
            row("Antigravity", "Shared CLI · IDE · Hub · chat and MCP paths")
    print("  Only installed tools run. No sudo, updates, cleanup or history writes in dry run.")
    return 0


def stages(run):
    due = run.plan
    tasks = []
    if run.mode != "check":
        labels = {"update": "CLI", "optimize": "Maintenance", "clean": "Storage"}
        tasks.append((labels.get(run.mode, "CLI & maintenance"), maintain))
    if due["update"]:
        tasks.extend(
            [
                ("System", system_packages),
                ("Applications", desktop),
                ("Developer tools", runtimes),
                ("Projects", update_agentkit),
                ("Shell", shell),
            ]
        )
    if due["health"]:
        tasks.append(("Health", health))
    return tasks


def perform(run, verbose):
    tasks = stages(run)
    run.start([title for title, _ in tasks], verbose)
    run.heading(f"Maintain · {datetime.now():%Y-%m-%d %H:%M}")
    sudo = False
    if (
        run.plan["update"]
        and (
            any(shutil.which(t) for t in ("apt", "snap", "scrcpy"))
            or any((update_antigravity.SYSTEM_ROOT / app).is_dir()
                   for app in ("antigravity", "antigravity-ide"))
        )
    ) or (run.plan["weekly"] and (shutil.which("apt") or shutil.which("snap"))):
        sudo = renew(run)
        if sudo:
            run.record("sudo authentication", "ok")
        else:
            run.record(
                "sudo authentication",
                "failed",
                "privileged steps will be skipped",
                reason="sudo_required",
            )

    before = baseline() if run.plan["health"] else None
    for name, task in tasks:
        run.group = run.ui.current = name
        try:
            if task == health and run.deferred:
                run.retry_later()
            if sudo and task in (system_packages, desktop) and not renew(run):
                sudo = False
                run.record("sudo renewal", "failed", "further privileged steps skipped")
            if task in (maintain, system_packages, desktop):
                task(run, sudo)
            elif task in (runtimes, health):
                task(run, before)
            else:
                task(run)
        except (OSError, ValueError, TypeError, KeyError, RuntimeError, sp.SubprocessError) as exc:
            run.fail_active(name, str(exc))
        run.ui.complete(name)


def main():
    opts = parse_args()
    if opts.history is not False:
        from update_history import show_history

        return show_history(update_runtime.STATE, opts.history)
    if opts.dry_run:
        run = Run(opts.mode, preview=True)
        run.plan = schedule(run)
        return preview(run)
    lock = lock_run()
    if not lock:
        print("Another maintain or update-all run is already active", file=sys.stderr)
        return 1
    with lock:
        run = Run(opts.mode)
        try:
            run.plan = schedule(run)
            perform(run, opts.verbose)
        except KeyboardInterrupt:
            run.fail_active("Interrupted", "run cancelled before completion", reason="interrupted")
            return 130
        except (OSError, ValueError, TypeError, KeyError, RuntimeError, sp.SubprocessError) as exc:
            run.fail_active("Setup", str(exc))
        except Exception as exc:
            logging.getLogger(__name__).exception("Maintain stopped unexpectedly")
            run.fail_active("Maintain", f"{type(exc).__name__} · {exc}")
        finally:
            result = run.finish()
        return result


if __name__ == "__main__":
    for sig in (signal.SIGTERM, signal.SIGHUP):
        signal.signal(sig, signal.default_int_handler)
    sys.exit(main())
