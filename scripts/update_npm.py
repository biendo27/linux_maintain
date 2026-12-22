"""Compare verified top-level npm global package versions."""

import json
import re

NAME = re.compile(r"(?:@[\w~-][\w.~-]*/)?[\w~-][\w.~-]*", re.ASCII)
VERSION = re.compile(r"v?\d+\.\d+\.\d+(?:-[\w.-]+)?(?:\+[\w.-]+)?", re.ASCII)
TOKEN = re.compile(r"(?:npm_|gh[pousr]_|github_pat_|sk-)[\w-]{16,}", re.IGNORECASE)


def inventory(probe, env):
    raw = probe(
        ["npm", "ls", "--global", "--depth=0", "--json", "--offline"],
        env=dict(env, npm_config_update_notifier="false", npm_config_logs_max="0"),
    )
    try:
        data = json.loads(raw or "")
    except ValueError:
        return None
    if not isinstance(data, dict) or data.get("error") or data.get("problems"):
        return None
    if data == {"name": "lib"}:  # Empty global prefix on Linux
        return {}
    packages = data.get("dependencies")
    if not isinstance(packages, dict):
        return None
    versions = {}
    for name, row in packages.items():
        if not isinstance(row, dict) or row.get("missing") or row.get("problems"):
            return None
        version = row.get("version")
        if not isinstance(version, str) or not VERSION.fullmatch(version) or TOKEN.search(version):
            return None
        if len(name) > 214 or not NAME.fullmatch(name) or TOKEN.search(name):
            return None
        versions[name] = version
    return versions


def changes(before, after):
    if before is None or after is None:
        return []
    return [
        [name, before.get(name, ""), after.get(name, "")]
        for name in sorted(before.keys() | after.keys())
        if before.get(name) != after.get(name)
    ]
