"""Read-only browser for maintain runs, including older summary-only records."""

import curses
import json
import os
import re
import sys
import textwrap
from collections import Counter
from datetime import datetime
from pathlib import Path

from update_stream import FLATPAK_PROGRESS


def _clean(value):
    return "".join(c for c in str(value) if c.isprintable())


def _read(path):
    try:
        if not path.is_symlink() and path.is_file():
            return path.read_text(encoding="utf-8", errors="replace")
    except OSError:
        pass  # History may outlive retained output.
    return ""


def _directory(state, run):
    token = run.get("log_id")
    root = state / "logs"
    if isinstance(token, str) and re.fullmatch("[0-9a-f]{32}", token):
        folder = root / token
        if not root.is_symlink() and not folder.is_symlink() and folder.is_dir():
            return folder


def _title(run):
    started = _clean(run.get("started", "Unknown date"))
    try:
        started = datetime.fromisoformat(started).astimezone().strftime("%Y-%m-%d %H:%M:%S %Z")
    except (ValueError, OverflowError, OSError):
        pass
    elapsed = _clean(run.get("elapsed_s", "?"))
    mode = f" · {_clean(run['mode'])}" if run.get("mode") else ""
    return f"{started}{mode} · {len(run['steps'])} steps · {elapsed}s"


def _legacy_group(name):
    for group, prefixes in (
        ("Setup", ("sudo ",)),
        ("Storage", ("Weekly maintenance", "Monthly inventory", "Mole ")),
        ("System", ("APT ", "Snap", "Flatpak")),
        ("Applications", ("App · ", "Antigravity ", "scrcpy", "Claude Code")),
        ("Developer tools", ("mise ", "9Router version", "Global packages", "AgentKit CLI")),
        ("Projects", ("AgentKit ", "Codex agent")),
        ("Shell", ("Zim ", "Zsh ")),
        (
            "Health",
            (
                "CLI health",
                "9Router HTTP",
                "Local Docker",
                "System services",
                "User services",
                "Reboot",
            ),
        ),
    ):
        if name.startswith(prefixes):
            return group
    return "Steps"


def _groups(run):
    groups = {}
    numbered = []
    for pos, (name, step) in enumerate(run["steps"].items(), 1):
        number = step.get("number")
        if type(number) is not int or number < 1:
            number = pos
        numbered.append((number, name, step))
    for number, name, step in sorted(numbered):
        group = _clean(step.get("group") or _legacy_group(name))
        groups.setdefault(group, []).append((number, name, step))
    return groups


def _summary(steps):
    counts = Counter(_clean(s.get("status", "unknown")) for _, _, s in steps)
    return " · ".join(f"{n} {'OK' if k == 'ok' else k}" for k, n in counts.items())


def _details(run, name, step):
    for field in (
        "reason",
        "code",
        "attempts",
        "before",
        "available",
        "new_failures",
        "previous_failures",
    ):
        if field == "attempts" and step.get(field) == 1:
            continue
        if isinstance(step.get(field), (str, int, float)):
            yield f"{field.replace('_', ' ')} {_clean(step[field])}"
    if isinstance(step.get("packages"), dict):
        for action, count in step["packages"].items():
            if isinstance(count, int):
                yield f"{count} packages {_clean(action)}"
    if name == "AgentKit registry" and isinstance(step.get("registered"), int):
        yield f"{step['registered']} registered"
    if isinstance(step.get("components"), list):
        yield ", ".join(_clean(c) for c in step["components"])
    if name == "Reboot" and run.get("reboot_requested") is False:
        yield "No reboot requested"
    mise = run.get("mise")
    if name == "mise tools" and isinstance(mise, dict):
        changes = mise.get("changes")
        if isinstance(changes, list):
            yield f"{len(changes)} version changes recorded"
        if mise.get("complete") is False:
            yield "Inventory incomplete"
    versions = run.get("versions")
    if isinstance(versions, dict):
        tool = {"Claude Code update": "Claude Code", "Mole update": "Mole"}.get(
            name, name.removesuffix(" CLI")
        )
        pair = versions.get(tool)
        if isinstance(pair, list) and len(pair) == 2:
            yield f"{_clean(pair[0])} → {_clean(pair[1])}"
    agents = run.get("codex_agents")
    if name == "Codex agent models" and isinstance(agents, dict):
        for field in ("verified", "upgraded"):
            if isinstance(agents.get(field), int):
                yield f"{field} {agents[field]}"


def _rows(run, groups, folder, opened=None):
    """A None selection expands the entire run for redirected output."""
    for group, entries in groups.items():
        visible = opened is None or group in opened
        marker = "-" if visible else "+"
        yield group, "group", f"{marker} {group} · {_summary(entries)}"
        if not visible:
            continue
        for number, name, step in entries:
            expanded = opened is None or name in opened.get(group, set())
            status = _clean(step.get("status", "unknown"))
            changed = step.get("changed") or step.get("reason") == "upgraded"
            label = "changed" if status == "ok" and changed else status
            seconds = f" · {_clean(step['seconds'])}s" if "seconds" in step else ""
            result = _clean(_read(folder / f"{number}.result")).strip() if folder else ""
            details = " · ".join(_details(run, name, step))
            hint = result or details
            key = (group, name)
            marker = "-" if expanded else "+"
            if opened is None:
                row = f"  {marker} #{number} {label}  {_clean(name)}{seconds}"
            else:
                row = f"  {'▾' if expanded else '▸'} #{number:02d} {label.upper():<7}  {_clean(name)}{seconds}"
            yield key, label, row + (f" · {hint}" if hint else "")
            if expanded:
                if result and details:
                    yield key, "", "      " + details
                if not folder and opened is None:
                    continue
                output = _read(folder / f"{number}.log") if folder else ""
                if not output and (result or details):
                    continue
                for line in (output or "No console output saved.").splitlines():
                    if name == "Flatpak" and FLATPAK_PROGRESS.fullmatch(line.strip()):
                        continue
                    yield key, "", "      " + _clean(line.expandtabs(4))


def _wrap(rows, width):
    wrapper = textwrap.TextWrapper(
        width=max(1, width - 1), subsequent_indent="    " if width > 8 else ""
    )
    lines = []
    for key, role, line in rows:
        for part in wrapper.wrap(line) or [""]:
            lines.append((key, role, part))
    return lines or [(None, "", "No recorded steps.")]


def _browse(screen, state, runs, current):
    colors = {}
    if curses.has_colors() and "NO_COLOR" not in os.environ:
        try:
            curses.use_default_colors()
            for key, color in (
                ("failed", curses.COLOR_RED),
                ("notice", curses.COLOR_YELLOW),
                ("ok", curses.COLOR_GREEN),
                ("changed", curses.COLOR_CYAN),
                ("group", curses.COLOR_MAGENTA),
            ):
                curses.init_pair(color, color, -1)
                colors[key] = curses.color_pair(color)
        except curses.error:
            pass
    while True:
        run = runs[current]
        folder = _directory(state, run)
        groups = _groups(run)
        opened = {
            g: set()
            for g, steps in groups.items()
            if len(groups) == 1
            or any(s.get("changed") or s.get("status") in ("failed", "notice") for _, _, s in steps)
        }
        cursor = width = 0
        while True:
            height, columns = screen.getmaxyx()
            page = max(1, height - 3)
            if width != columns:
                width = columns
                lines = _wrap(_rows(run, groups, folder, opened), width)
            cursor = max(0, min(cursor, len(lines) - 1))
            top = max(0, min(cursor - page // 2, len(lines) - page))
            screen.erase()

            def put(row, value, attr=0, columns=columns):
                try:
                    screen.addnstr(row, 0, value, max(1, columns - 1), attr)
                except curses.error:
                    pass  # Resizing or a wide character at the right edge.

            put(0, f"Run {current + 1}/{len(runs)} · {_title(run)}", curses.A_BOLD)
            source = "Step output" if folder else "History only"
            put(1, f"{source} · {_summary(item for items in groups.values() for item in items)}")
            for i in range(top, min(top + page, len(lines))):
                _, role, value = lines[i]
                put(
                    i - top + 2,
                    value,
                    colors.get(role, 0) | (curses.A_REVERSE if i == cursor else 0),
                )
            action = "collapse" if len(opened) == len(groups) else "show all"
            help_line = f"q quit  ←→ run  ↑↓ scroll  Enter toggle  a {action}  PgUp/PgDn"
            if columns <= len(help_line):
                help_line = "q quit  ←→ run  ↵ toggle  a all  ↑↓"
            put(height - 1, help_line, curses.A_BOLD)
            ch = screen.getch()
            if ch in (ord("q"), 27, 4):
                return
            if ch in (curses.KEY_LEFT, curses.KEY_RIGHT, ord("h"), ord("l")):
                direction = 1 if ch in (curses.KEY_RIGHT, ord("l")) else -1
                current = (current + direction) % len(runs)
                break
            if ch == ord("a"):
                opened = {} if len(opened) == len(groups) else {g: set() for g in groups}
                cursor = width = 0
            elif ch in (10, 13, curses.KEY_ENTER, 32):
                key = lines[cursor][0]
                if isinstance(key, tuple):
                    group, name = key
                    opened[group] = opened[group] ^ {name}
                elif key in opened:
                    del opened[key]
                elif key is not None:
                    opened[key] = set()
                cursor = next(i for i, row in enumerate(lines) if row[0] == key)
                width = 0
            else:
                cursor += {
                    curses.KEY_UP: -1,
                    ord("k"): -1,
                    curses.KEY_DOWN: 1,
                    ord("j"): 1,
                    curses.KEY_PPAGE: -page,
                    curses.KEY_NPAGE: page,
                    curses.KEY_HOME: -len(lines),
                    curses.KEY_END: len(lines),
                }.get(ch, 0)


def show_history(state: Path, index: int | None = None) -> int:
    try:
        records = json.loads(_read(state / "history.json") or "[]")
        if not isinstance(records, list):
            raise TypeError
        runs = [
            r
            for r in records[::-1]
            if isinstance(r, dict)
            and isinstance(r.get("steps"), dict)
            and all(isinstance(s, dict) for s in r["steps"].values())
        ][:10]
    except (TypeError, ValueError, RecursionError):
        print("Could not read maintenance history.", file=sys.stderr)
        return 1
    if index is not None and not 1 <= index <= len(runs):
        print(f"Run unavailable. {len(runs)} saved runs.", file=sys.stderr)
        return 2
    if not runs:
        print("No maintenance history yet.")
        return 0
    current = (index or 1) - 1
    if sys.stdin.isatty() and sys.stdout.isatty() and os.getenv("TERM", "dumb") != "dumb":
        try:
            curses.wrapper(_browse, state, runs, current)
            return 0
        except KeyboardInterrupt:
            return 130
        except curses.error:
            pass
    if index is None:
        for i, run in enumerate(runs, 1):
            print(f"{i:2}  {_title(run)}")
        print()
    run = runs[current]
    folder = _directory(state, run)
    print(f"Run {current + 1} · {_title(run)}")
    print("Step output" if folder else "History only · no console output saved")
    for _, _, line in _rows(run, _groups(run), folder):
        print(line)
    return 0
