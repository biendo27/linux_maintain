"""Refresh project Codex models for the successful AgentKit updates in update-all."""

import hashlib
import io
import json
import os
import re
import shutil
import signal
import stat
import subprocess
import sys
import tempfile
import tomllib
from pathlib import Path

from ruamel.yaml import YAML


def model_id(slug):
    match = re.fullmatch(r"gpt-(\d+(?:\.\d+)*)-([a-z]+)", slug or "")
    if match:
        return match[2], tuple(map(int, match[1].split(".")))


def catalog():
    raw = subprocess.check_output(
        ["codex", "debug", "models", "-c", "analytics.enabled=false"], timeout=60
    )
    families = {}
    for model in json.loads(raw)["models"]:
        key = model_id(model["slug"])
        if key and model.get("visibility") == "list":
            family, version = key
            levels = {x["effort"] for x in model.get("supported_reasoning_levels", [])}
            families.setdefault(family, []).append((version, model["slug"], levels))
    if not families:
        raise ValueError("Codex returned no selectable versioned models")
    return families


def ak(root, *args):
    result = subprocess.run(
        ["ak", *args, "--no-telemetry", "--no-interactive", "--json"],
        cwd=root,
        timeout=300,
        stdout=subprocess.PIPE,
        check=True,
        env={**os.environ, "AK_NO_AUTO_UPDATE": "1"},
    )
    return json.loads(result.stdout)["data"]


def agents(root):
    rows = ak(root, "agents", "model", "list", "--runtime", "codex")["agents"]
    return {a["agent"]: a for a in (rows or []) if a["install_scope"] == "project"}


def upgrades(rows, families):
    changes = {}
    for name, row in rows.items():
        if row["status"] not in ("in-sync", "pending"):
            continue
        current, desired = row["materialized"], row["desired"]
        key = model_id(current.get("model"))
        target = model_id(desired.get("model"))
        if not key or not target or key[0] != target[0] or target[1] < key[1]:
            continue
        effort = current.get("reasoning_effort")
        if desired.get("reasoning_effort") != effort:
            continue
        # Finish an existing pending choice before choosing a newer release.
        candidates = [
            (version, slug)
            for version, slug, levels in families.get(key[0], [])
            if version > key[1]
            and version >= target[1]
            and (not effort or effort in levels)
            and (row["status"] == "in-sync" or slug == desired["model"])
        ]
        if candidates:
            changes[name] = max(candidates)[1]
    return changes


def prepare_config(root, changes, before):
    path = root / ".agentkit" / "config.yaml"
    if path.parent.is_symlink() or path.is_symlink():
        raise ValueError("refusing to replace linked AgentKit config")
    original = before
    before = before or b""
    yaml = YAML()
    yaml.preserve_quotes = True
    yaml.width = 4096
    doc = yaml.load(before.decode("utf-8"))
    data = {} if doc is None else doc
    overrides = data.setdefault("agent_models", {}).setdefault("codex", {}).setdefault("agents", {})
    for name, slug in changes.items():
        overrides.setdefault(name, {})["model"] = slug
    output = io.StringIO()
    yaml.dump(data, output)
    # Preserve the commented template in a project with no active keys.
    text = output.getvalue()
    if doc is None and before.strip():
        text = before.decode("utf-8").rstrip() + "\n\n" + text
    # YAML aliases could propagate a change into unrelated settings.
    plain = YAML(typ="safe")
    expected = json.loads(json.dumps(plain.load(before) or {}))
    agents_config = (
        expected.setdefault("agent_models", {}).setdefault("codex", {}).setdefault("agents", {})
    )
    for name, slug in changes.items():
        agents_config.setdefault(name, {})["model"] = slug
    if plain.load(text) != expected:
        raise ValueError("updating models would alter unrelated AgentKit settings")
    with tempfile.NamedTemporaryFile(dir=path.parent, suffix=".yaml", delete=False) as handle:
        temp = Path(handle.name)
        try:
            handle.write(text.encode("utf-8"))
            handle.flush()
            checks = ak(root, "config", "prefs", "validate", "--file", str(temp))["files"]
            if not checks or any(c["findings"] for c in checks):
                raise ValueError("AgentKit rejected the proposed project config")
            if (path.read_bytes() if regular(path) else None) != original:
                raise ValueError("project config changed during update")
            if path.exists():
                temp.chmod(stat.S_IMODE(path.stat().st_mode))
            return temp, text.encode("utf-8")
        except BaseException:
            temp.unlink(missing_ok=True)
            raise


def installed(root):
    kits = {}
    for kit in ak(root, "versions", "--local-only")["kits"]:
        if kit["scope"] != "project" or kit["runtime"] != "codex":
            continue
        name = kit["kit"]
        if (
            not re.fullmatch(r"[a-z0-9][a-z0-9_-]*", name)
            or kit.get("origin") != "remote"
            or kit.get("channel") != "beta"
            or kit.get("delivery_mode") != "native"
            or not kit.get("registry_version")
            or kit.get("health") != "ok"
            or kit.get("last_emit") not in ("complete", "preserved")
            or Path(kit["destination"]) != root / ".agentkit/adapters/codex" / name
        ):
            raise ValueError(f"expected healthy native project Codex beta kit: {name}")
        kits[name] = kit["registry_version"]
    checks = ak(root, "doctor", "--check", "codex_kit_integrity", "--offline")["checks"]
    if not kits or not any(c["name"] == "codex_kit_integrity" and c["status"] == "ok" for c in checks):
        raise ValueError("Codex kit integrity check failed")
    return kits


def regular(path):
    if path.resolve() != path or (path.exists() and (not path.is_file() or path.stat().st_nlink != 1)):
        raise ValueError(f"refusing linked or special file: {path}")
    return path.exists()


def managed_files(root, kits):
    # Shared kits can record different hashes for a file. One owner must match.
    adapter = root / ".agentkit/adapters/codex"
    hashes = {}
    for name in kits:
        index = adapter / name / ".agentkit/native-skill-hashes.json"
        regular(index)
        for filename, digest in json.loads(index.read_bytes()).items():
            path = Path(filename)
            if ".." in path.parts or not any(
                path.is_relative_to(root / prefix)
                for prefix in (".codex/agents", ".codex/hooks", ".codex/scripts", ".agents/skills")
            ):
                raise ValueError(f"unexpected native path: {path}")
            hashes.setdefault(path, set()).add(digest)
    for path, accepted in hashes.items():
        if not regular(path) or hashlib.sha256(path.read_bytes()).hexdigest() not in accepted:
            raise ValueError(f"missing or locally edited native file: {path}")
    return set(hashes)


def targets(root, native):
    # Only this project's Codex records, never other runtime or login data.
    home = Path(os.environ.get("AGENTKIT_HOME") or Path.home() / ".agentkit").resolve()
    key = hashlib.sha256(os.fsencode(root)).hexdigest()[:16]
    yield home / "state/agent-models/codex" / f"project-{key}.json"
    yield from native
    for name in (
        "AGENTS.md",
        ".codex/AGENTS.md",
        ".codex/config.toml",
        ".codex/hooks.json",
        ".agentkit/ownership.json",
        ".agentkit/created-dirs.json",
        ".agentkit/created-config-files.json",
        ".agentkit/script-audit.json",
    ):
        yield root / name
    adapter = root / ".agentkit/adapters/codex"
    for path in adapter.rglob("*"):
        if path.is_symlink() or not path.is_dir():
            yield path


def restore(backups, root, expected_config):
    # Keep unrecognized concurrent edits outside the temporary snapshot.
    conflicts = None
    errors = []
    for path, source in backups.items():
        try:
            exists = regular(path)
            if (
                exists
                and path.is_relative_to(root)
                and (
                    not path.is_relative_to(root / ".agentkit")
                    or path == root / ".agentkit/config.yaml"
                )
                and (not source.exists() or path.read_bytes() != source.read_bytes())
                and (path != root / ".agentkit/config.yaml" or path.read_bytes() != expected_config)
            ):
                if conflicts is None:
                    directory = (
                        Path(os.environ.get("XDG_STATE_HOME") or Path.home() / ".local/state")
                        / "update-all"
                    )
                    directory.mkdir(mode=0o700, parents=True, exist_ok=True)
                    conflicts = Path(tempfile.mkdtemp(dir=directory, prefix="conflict-"))
                    print(
                        f"Preserving changed runtime files before rollback in {conflicts}",
                        file=sys.stderr,
                    )
                copy = conflicts / path.relative_to(root)
                copy.parent.mkdir(parents=True, exist_ok=True)
                shutil.copy2(path, copy)
            if not source.exists():
                path.unlink(missing_ok=True)
                continue
            if (
                exists
                and path.stat().st_mode == source.stat().st_mode
                and path.read_bytes() == source.read_bytes()
            ):
                continue
            path.parent.mkdir(parents=True, exist_ok=True)
            with tempfile.NamedTemporaryFile(dir=path.parent, delete=False) as handle:
                temp = Path(handle.name)
            try:
                shutil.copy2(source, temp)
                os.replace(temp, path)
            finally:
                temp.unlink(missing_ok=True)
        except (OSError, ValueError) as error:
            errors.append(str(error))
    if errors:
        raise RuntimeError("; ".join(errors))


def verify_settings(root, backups):
    for name, parse in ((".codex/config.toml", tomllib.loads), (".codex/hooks.json", json.loads)):
        path = root / name
        source = backups[path]
        if source.exists() != regular(path) or (
            source.exists() and parse(source.read_text()) != parse(path.read_text())
        ):
            raise ValueError(f"unexpected settings change in {name}")


def sync(root, families):
    root = root.resolve(strict=True)
    if root == Path.home().resolve() or not (root / ".agentkit/adapters/codex").is_dir():
        raise ValueError("expected a project Codex installation")
    kits = installed(root)
    rows = agents(root)
    changes = upgrades(rows, families)
    if not rows:
        raise ValueError("no project Codex agents reported by AgentKit")
    for name, row in rows.items():
        if row["status"] != "in-sync" and not (row["status"] == "pending" and name in changes):
            raise ValueError(f"resolve {row['status']} Codex agent before refresh: {name}")
        slug = row["materialized"].get("model")
        key = model_id(slug)
        effort = row["materialized"].get("reasoning_effort")
        if (
            key
            and name not in changes
            and not any(
                model == slug and (not effort or effort in levels)
                for _, model, levels in families.get(key[0], [])
            )
        ):
            raise ValueError(f"{name}: {slug} unavailable, no compatible newer model")
    if not changes:
        print(f"{root} · No eligible Codex model upgrades")
        return len(rows), 0

    native = managed_files(root, kits)
    if any(Path(row["path"]) not in native for row in rows.values()):
        raise ValueError("untracked Codex agent")
    config = root / ".agentkit/config.yaml"
    edits = {
        name: slug for name, slug in changes.items() if rows[name]["desired"].get("model") != slug
    }
    folder = Path(tempfile.mkdtemp(prefix="update-all-codex-"))
    keep = False
    temp = None
    try:
        backups = {}
        for path in set(targets(root, native)) | {config}:
            source = folder / path.relative_to("/")
            if regular(path):
                source.parent.mkdir(parents=True, exist_ok=True)
                shutil.copy2(path, source)
            backups[path] = source
        before = backups[config].read_bytes() if backups[config].exists() else None
        expected_config = before
        if edits:
            temp, expected_config = prepare_config(root, edits, before)
        try:
            if temp is not None:
                os.replace(temp, config)
            for name, version in kits.items():
                ak(
                    root,
                    "kit",
                    "refresh",
                    name,
                    "--target",
                    "codex",
                    "--channel",
                    "beta",
                    "--version",
                    version,
                    "--remote",
                    "--yes",
                    "--no-backup",
                )
            if installed(root) != kits or managed_files(root, kits) != native:
                raise ValueError("installed kits or managed paths changed during refresh")
            if (config.read_bytes() if regular(config) else None) != expected_config:
                raise ValueError("project config changed during refresh")
            verify_settings(root, backups)
            after = agents(root)
            if rows.keys() != after.keys():
                raise ValueError("Codex agent roster changed during refresh")
            for name, row in rows.items():
                expected = dict(row["materialized"])
                path = Path(row["path"])
                settings = tomllib.loads(backups[path].read_text())
                if name in changes:
                    expected["model"] = settings["model"] = changes[name]
                if (
                    after[name]["status"] != "in-sync"
                    or after[name]["materialized"] != expected
                    or after[name]["path"] != str(path)
                    or tomllib.loads(path.read_text()) != settings
                ):
                    raise ValueError(f"could not verify Codex settings for {name}")
        except BaseException as failure:
            try:
                restore(backups, root, expected_config)
            except BaseException as error:
                keep = True
                raise RuntimeError(
                    f"{failure}; incomplete rollback, files in {folder}: {error}"
                ) from error
            print(f"{root} · Rolled back Codex model refresh", file=sys.stderr)
            raise
    finally:
        if temp is not None:
            temp.unlink(missing_ok=True)
        if not keep:
            shutil.rmtree(folder)
    print(f"{root} · Updated {len(changes)} Codex agents → {', '.join(sorted(set(changes.values())))}")
    return len(rows), len(changes)


def main():
    def interrupted(number, frame):
        raise SystemExit(128 + number)

    signal.signal(signal.SIGTERM, interrupted)
    signal.signal(signal.SIGHUP, interrupted)
    try:
        models = catalog()
    except (OSError, ValueError, subprocess.SubprocessError, KeyError) as error:
        print(f"Cannot read Codex model catalog: {error}", file=sys.stderr)
        return 1
    failed = False
    verified = upgraded = 0
    for directory in sys.argv[1:]:
        try:
            total, changed = sync(Path(directory), models)
            verified += total
            upgraded += changed
        except Exception as error:  # noqa: BLE001 - isolate each project after rollback
            print(f"{directory} · {error}", file=sys.stderr)
            failed = True
    print(f"Codex agents verified: {verified}, upgraded: {upgraded}")
    return int(failed)


if __name__ == "__main__":
    sys.exit(main())
