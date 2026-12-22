"""Mole Linux maintenance with a separate, interactive deletion decision."""

import re
import shutil
import sys
from pathlib import Path

from update_runtime import ENV, HOME, probe


def available(run, name):
    if shutil.which("mo"):
        return True
    run.record(name, "skipped", "mo not installed")
    return False


def version():
    output = probe(["mo", "--version"]) or ""
    match = re.search(r"(?m)^Mole version (\d+\.\d+\.\d+[\w.+-]*)$", output)
    return match[1] if match else None


def update_mole(run):
    name = "Mole update"
    if not available(run, name):
        return
    before = version()
    ok = run.step(name, ["mo", "update"], 600, retry=False, verify_later=True)
    after = version()
    if before and after:
        run.summary["mole"] = {"before": before, "after": after}
    if not ok:
        return
    if before and before == after:
        detail = f"{after} unchanged"
    else:
        detail = f"{before or '?'} → {after or '?'}"
    run.record(name, "ok" if before and after else "notice", detail)


def whitelist():
    # Match Mole's XDG fallback, including its rejection of control characters.
    config = ENV.get("XDG_CONFIG_HOME", "")
    if not config.startswith("/") or re.search(r"[|\x00-\x1f\x7f]", config):
        config = HOME / ".config"
    path = Path(config) / "mole/whitelist"
    try:
        path.lstat()
    except FileNotFoundError:
        return None
    if not path.is_file():
        raise OSError("invalid whitelist")
    return path.read_bytes()


def clean_mole(run):
    name, preview = "Mole clean", "Mole preview"
    if not available(run, name):
        return
    try:
        rules = whitelist()
        cmd = ["mo", "clean"]
        if not run.step(preview, [*cmd, "--dry-run"], 600, retry=False, visible=False):
            return run.record(name, "skipped", "preview failed")
        output = run.tails.get(preview, "").strip()
        if not output:
            return run.record(name, "skipped", "preview unavailable")
        if not (sys.stdin.isatty() and sys.stdout.isatty()):
            if run.verbose:
                run.prompt(output)
            return run.record(name, "skipped", "interactive confirmation required")
        with run.pause():
            run.prompt(output)
            run.prompt(
                "Mole can permanently empty Trash, clear caches and remove unused Flatpak runtimes."
            )
            run.prompt("Standard cache maintenance will run even if you skip Mole cleanup.")
            try:
                answer = input("Run mo clean? Type yes to confirm [no]: ")
            except EOFError:
                answer = ""
        if answer.strip().lower() != "yes":
            return run.record(name, "skipped", "not confirmed")
        if whitelist() != rules:
            return run.record(name, "skipped", "whitelist changed since preview")
        run.step(name, cmd, 1200, retry=False)
    except OSError as exc:
        if name in run.steps:
            raise
        run.record(name, "failed", f"Cannot prepare Mole cleanup ({exc.strerror or exc})")


def optimize_mole(run):
    name = "Mole optimize"
    if not available(run, name):
        return
    if not run.step(name, ["mo", "optimize"], 1200, retry=False, verify_later=True):
        return
    output = run.tails.get(name, "")
    warnings = re.findall(r"(?m)^[ \t]*◎[ \t]+(.+)$", output)
    if not warnings:
        warnings = re.findall(r"\b\d+ needs? attention\b", output)
    run.record(name, "notice" if warnings else "ok", " · ".join(warnings))
