"""Compare installed mise versions without parsing the interactive progress display."""

import json
import re


def inventory(probe, env):
    raw = probe(
        ["mise", "ls", "--global", "--json"],
        env=dict(env, MISE_OFFLINE="1", MISE_AUTO_INSTALL="0", NO_COLOR="1"),
    )
    try:
        data = json.loads(raw or "")
    except ValueError:
        return None
    if not isinstance(data, dict):
        return None
    versions = {}
    for tool, rows in data.items():
        if not isinstance(rows, list) or not rows:
            return None
        for row in rows:
            if not isinstance(row, dict) or not isinstance(row.get("installed"), bool):
                return None
            # Match each configured channel independently, e.g. dotnet 8, 9, 10 and latest.
            request = row.get("requested_version", "")
            version = row.get("version")
            if not isinstance(request, str) or (tool, request) in versions:
                return None
            if row["installed"] and (not isinstance(version, str) or not version):
                return None
            versions[tool, request] = version if row["installed"] else None
    return versions


def version_line(tool, old, new):
    return f"{tool} · {old} → {new}" if old else f"{tool} · installed {new}"


def report_versions(run, before, after, displayed, output, code):
    changes = []
    info = run.summary["mise"] = {"changes": changes}
    # mise can return success even when it could not query a backend.
    if unchecked := re.search(r"Could not check (\d+) tools? for updates", output):
        info["unchecked"] = int(unchecked[1])
    complete = before is not None and after is not None and before.keys() == after.keys()
    if after is not None:
        info["installed"] = sum(bool(v) for v in after.values())
    if before is not None and after is not None:
        for key, new in sorted(after.items()):
            if not new or key not in before:
                complete = False
                continue
            tool, _ = key
            old = before[key]
            if old == new:
                continue
            # Only store package identifiers and version strings, never config paths or URLs.
            if not re.fullmatch(r"(?:[\w.-]+:)?@?[\w.+-]+(?:/[\w.+-]+)*", tool, re.ASCII) or any(
                v and not re.fullmatch(r"[\w.+~-]{1,100}", v, re.ASCII) for v in (old, new)
            ):
                complete = False
                continue
            changes.append([tool, old, new])
            # The native report normally includes this pair. A partial failure or
            # a retry may omit it, so fill in only missing rows.
            if f"{tool} {old} → {new}" not in displayed:
                run.detail(version_line(tool, old, new))
    info["complete"] = complete
    if not complete:
        run.detail("Could not verify all mise versions", "notice")
    elif not code and not changes and "All tools are up to date" not in output:
        count = info["installed"]
        noun = "version" if count == 1 else "versions"
        run.detail(f"{count} installed {noun} unchanged" if after else "No global tools configured")
