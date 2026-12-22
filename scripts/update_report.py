"""Readable terminal output. History only receives fixed categories and numeric metrics."""

import re
import shutil
import textwrap

from update_mise import version_line

# The helper emits a controlled result line after each independent app check.
APP_RESULTS = {
    "No eligible installation": (
        "skipped",
        "not_installed",
        "no eligible installation",
    ),
    "Skipped (package held)": ("skipped", "held", "package held by APT"),
    "Skipped (unrecognized installation)": (
        "skipped",
        "unknown_install",
        "unrecognized installation",
    ),
    "Skipped (unsupported Discord architecture)": (
        "skipped",
        "unsupported_arch",
        "unsupported architecture",
    ),
    "Skipped (app running)": ("notice", "in_use", "close the app before updating"),
    "Skipped (app running or package state changed)": (
        "notice",
        "state_changed",
        "app or package state changed",
    ),
    "Skipped (no matching .deb with upstream SHA-256)": (
        "skipped",
        "no_digest",
        "no matching .deb with a published SHA-256",
    ),
    "Skipped (APT would change other packages or skip upgrade)": (
        "skipped",
        "apt_plan",
        "APT could not upgrade just this package",
    ),
    "Check only (matching .deb and SHA-256 published)": (
        "notice",
        "check_only",
        "checked only, installation needs sudo",
    ),
}
MAINTENANCE = (
    "Flatpak",
    "Snap",
    "Snap retention",
    "Docker",
    "APT autoclean",
    "npm cache verify",
    "pnpm store prune",
    "uv cache prune",
    "mise inventory",
    "Firmware",
    "APT orphan review",
    "APT manual review",
)
ERROR_TYPES = (
    (
        "sudo_required",
        r"sudo: .*password|no new privileges|sudo: .*not allowed",
        "sudo authorization required",
    ),
    ("permission", r"permission denied|access denied", "permission denied"),
    ("disk_full", r"no space left", "disk full"),
    (
        "package_lock",
        r"could not get lock|unable to acquire.*lock",
        "package manager busy",
    ),
    (
        "apt_local_path",
        r"pathname to install is not absolute",
        "APT could not open the local package",
    ),
    ("checksum", r"(?:SHA-256|hash) mismatch", "checksum mismatch"),
    (
        "auth",
        r"unauthorized|authentication failed|login required",
        "authentication failed",
    ),
    (
        "network",
        r"could not resolve|timed out|network is unreachable|EAI_AGAIN|ETIMEDOUT",
        "network unavailable or timed out",
    ),
    (
        "rate_limit",
        r"too many requests|rate limit exceeded|HTTP\S* 429",
        "rate limited",
    ),
    (
        "certificate",
        r"certificate verify failed|SSL certificate problem",
        "certificate verification failed",
    ),
)


def app_result(tail):
    lines = tail.strip().splitlines()
    last = lines[-1] if lines else ""
    available = re.search(r"(?m)^Update available: ([0-9.]+) → ([0-9.]+)$", tail)
    versions = f"{available[1]} → {available[2]}" if available else ""
    info = {"before": available[1], "available": available[2]} if available else {}
    if "Skipped (package held)" in lines:
        last = "Skipped (package held)"
    if last.startswith("Manual update via "):
        status, reason, detail = "notice", "manual_update", last
    elif last in APP_RESULTS:
        status, reason, detail = APP_RESULTS[last]
    elif last.endswith(" is current or newer"):
        return "ok", last, {"reason": "current"}
    elif available and last == f"Verified installation: {available[2]}":
        return "ok", "installed " + versions, {"reason": "upgraded", **info}
    else:
        return (
            "notice",
            "could not determine installation status",
            {"reason": "unknown_result"},
        )
    if versions:
        detail = f"{versions} available · {detail}"
    return status, detail, {"reason": reason, **info}


def failure(name, code, tail, limit):
    """Return a terminal explanation and only allowlisted facts for history."""
    if code == 124:
        return f"timed out after {limit}s", {"reason": "timeout"}
    if code in (126, 127):
        return f"command unavailable or not executable (exit {code})", {"reason": "launch"}
    if name in ("Weekly maintenance", "Monthly inventory"):
        failed = {}
        for label in MAINTENANCE:
            hit = re.search(
                rf"(?m)^{re.escape(label)}: (failed \(exit -?\d+\)|unavailable or invalid response)(.*)$",
                tail,
            )
            if hit:
                failed[label] = (hit[1] + hit[2])[:150]
        if failed:
            summary = "\n".join(f"{label} {text}" for label, text in failed.items())
            return summary, {"reason": "maintenance", "components": list(failed)}
    info = {"reason": "command_failed"}
    explanation = ""
    for reason, pattern, message in ERROR_TYPES:
        if re.search(pattern, tail, re.IGNORECASE):
            info["reason"], explanation = reason, message
            break
    tool = re.search(
        r"(?m)^(?:orca-ide|openscreen|ollama|vicinae|discord): (apt-get|curl|dpkg-deb|dpkg-query|sudo) failed \(exit (-?\d{1,3})\)$",
        tail,
    )
    if tool:
        info.update(tool=tool[1], tool_exit=int(tool[2]))
    # Keep the index free of diagnostics. The separate log stores sanitized output.
    clean = re.sub(r"\x1b\[[0-?]*[ -/]*[@-~]", "", tail)
    lines = [" ".join(line.split()) for line in clean.splitlines() if line.strip()]
    if tool and lines:
        lines.pop()
    if not explanation:
        hints = [
            line
            for line in lines
            if re.search(
                r"^(E:|sudo:|curl:|dpkg:)|\berror\b|denied|cannot|failed",
                line,
                re.IGNORECASE,
            )
        ]
        explanation = (hints or lines or [""])[-1][:180]
    outcome = f"{tool[1]} exited {tool[2]}" if tool else f"exit {code}"
    return " · ".join(filter(None, (explanation, outcome))), info


def changes_for(run):
    """Only report observed version changes and successful, verified installs."""
    data = run.summary
    changes = []
    observed = {}
    aliases = {
        "dotnet": ".net",
        "npm:@openai/codex": "codex cli",
        "npm:@anthropic-ai/claude-code": "claude code",
    }
    for tool, old, new in data.get("mise", {}).get("changes", ()):
        changes.append(f"{run.number('mise tools')}  mise · {version_line(tool, old, new)}")
        label = aliases.get(tool, tool.removeprefix("npm:")).casefold()
        observed.setdefault(label, set()).add((old, new))
    for name, (old, new) in data.get("versions", {}).items():
        pairs = observed.get(name.casefold(), set())
        if (old, new) in pairs:
            continue
        if name == ".NET" and pairs:
            previous, current = set(old.split(",")), set(new.split(","))
            if previous - current == {a for a, _ in pairs if a} and current - previous == {
                b for _, b in pairs
            }:
                continue
        changes.append(f"{name} · {old} → {new}")
    mole = data.get("mole")
    if mole and mole["before"] != mole["after"] and "Mole" not in data.get("versions", {}):
        changes.append(f"{run.number('Mole update')}  Mole · {mole['before']} → {mole['after']}")
    debs = data.get("deb_updates", {}).copy()
    for name, step in run.steps.items():
        if step["status"] != "ok":
            continue
        if step.get("reason") == "upgraded":
            package = name.removeprefix("App · ")
            old, new = debs.pop(package, (step["before"], step["available"]))
            changes.append(f"{run.number(name)}  {run.labels.get(name, name)} · {old} → {new}")
        if name == "Global packages · npm" and step.get("packages"):
            totals = [f"{n} {action}" for action, n in step["packages"].items() if n]
            if totals:
                changes.append(f"{run.number(name)}  npm global packages · " + ", ".join(totals))
    for name, (old, new) in sorted(debs.items())[:5]:
        changes.append(f"{name} · {old} → {new}")
    if len(debs) > 5:
        changes.append(f"… and {len(debs) - 5} more Debian packages in history.json")
    return changes


def checks_for(run):
    data = run.summary
    steps = run.steps
    checks = []
    if "mise" in data and not data["mise"]["complete"]:
        checks.append("mise · could not verify all versions")
    if unchecked := data.get("mise", {}).get("unchecked"):
        noun = "tool" if unchecked == 1 else "tools"
        checks.append(f"mise · could not check {unchecked} {noun} for updates")
    if steps.get("AgentKit registry", {}).get("status") == "ok":
        projects = [entry for name, entry in steps.items() if name.startswith("AgentKit project ")]
        verified = sum(entry["status"] == "ok" for entry in projects)
        registered = steps["AgentKit registry"].get("registered", len(projects))
        status = (
            f"AgentKit · {verified}/{registered} projects verified"
            if registered
            else "AgentKit · no registered projects"
        )
        if steps.get("AgentKit telemetry", {}).get("status") == "ok":
            status += " · telemetry disabled"
        checks.append(status)
    if "codex_agents" in data:
        agents = data["codex_agents"]
        checks.append(
            f"Codex agents · {agents['verified']} verified · {agents['upgraded']} upgraded"
        )
    if steps.get("CLI health", {}).get("status") == "ok":
        checks.append("CLI health · " + run.details["CLI health"])
    if data.get("reboot_requested") is False:
        checks.append("No reboot requested")
    if "free_space_change_bytes" in data:
        checks.append(
            f"Free space change during cleanup · {data['free_space_change_bytes'] / 2**20:+.1f} MiB"
        )
    return checks


def show_summary(run, groups):
    data = run.summary
    elapsed = data["elapsed_s"]
    counts = data["counts"]
    manual = [n for n in groups["notice"] if run.steps[n].get("reason") == "manual_update"]
    notices = [n for n in groups["notice"] if n not in manual]
    interrupted = any(s.get("reason") == "interrupted" for s in run.steps.values())
    outcome = "Interrupted" if interrupted else "Done with errors" if groups["failed"] else "Done"
    timing = f"{sum(counts.values())} steps in {elapsed // 60}m {elapsed % 60:02d}s"
    fields = [
        ("ok", "OK", counts["ok"]),
        ("failed", "Failed", counts["failed"]),
        ("notice", "Attention", len(notices)),
        ("notice", "Manual", len(manual)),
        ("skipped", "Skipped", counts["skipped"]),
    ]
    totals = " · ".join(f"{name} {count}" for _, name, count in fields)
    paint = run.colors.paint
    run.heading("Maintain · Summary")
    if run.ui and run.ui.tty:
        outcome = "× " + outcome if groups["failed"] else "✓ Completed"
        fields = [field for field in fields if field[1] != "Manual" or field[2]]
    print(paint(outcome, "failed" if groups["failed"] else "ok") + " · " + timing)
    print(
        " · ".join(
            paint(f"{name} {count}", role) if count else f"{name} 0" for role, name, count in fields
        )
    )
    width = max(40, min(110, shutil.get_terminal_size().columns))

    def line(text, prefix="  "):
        # Keep short fields like version pairs and exit codes together.
        indent = " " * len(prefix)
        wrapper = textwrap.TextWrapper(
            width=width,
            initial_indent=prefix,
            subsequent_indent=indent,
            break_long_words=False,
            break_on_hyphens=False,
        )
        part = ""
        for field in text.split(" · "):
            if part and len(prefix + part + " · " + field) > width:
                print(run.colors.reference(wrapper.fill(part)))
                wrapper.initial_indent = indent
                part = ""
            part += (" · " if part else "") + field
        print(run.colors.reference(wrapper.fill(part)))

    for title, names, role in (
        ("Failed", groups["failed"], "failed"),
        ("Needs attention", notices, "notice"),
        ("Manual updates", manual, "notice"),
        ("Skipped", groups["skipped"], "skipped"),
    ):
        if not names:
            continue
        print("\n" + paint(f"{title} ({len(names)})", role))
        for name in sorted(names, key=run.numbers.get):
            detail = run.description(name)
            if name == "Mole optimize" and len(detail) > width:
                detail = f"{name} · see findings in maintain --history"
            link = ""
            if name in manual:
                detail, _, link = detail.partition(" · Manual update via ")
                detail = detail.removesuffix(" available")
            for i, row in enumerate(detail.splitlines()):
                line(row, "       " if i else f"  {run.number(name)}  ")
            if link:
                line(link, "       ")
    for title, rows, role in (
        ("Changes", changes_for(run), "ok"),
        ("Checks and maintenance", checks_for(run), "task"),
    ):
        if rows:
            print("\n" + paint(title, role))
            if run.ui and not run.verbose and len(rows) > 6:
                rows = rows[:5] + [f"… {len(rows) - 5} more in maintain --history"]
            for row in rows:
                line(row)
    msg = timing + " · " + totals
    if data.get("reboot_requested"):
        msg += " · reboot requested"
    return msg
