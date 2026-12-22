"""AgentKit project registry, update checks and recovery for update-all."""

import json
import os
import shutil
import subprocess as sp
import tempfile
import time
from pathlib import Path

from ruamel.yaml import YAML
from ruamel.yaml.error import YAMLError

from update_runtime import ENV, HOME, PYTHON, SCRIPTS, retry_delay

AK = ["ak", "--no-telemetry"]
AK_HOME = Path(ENV.get("AGENTKIT_HOME") or HOME / ".agentkit").resolve()
CONFIG = AK_HOME / "config.yaml"


def read_ak(root, *args):
    for attempt in range(4):
        proc = sp.run(
            [*AK, *args, "--no-interactive", "--json"],
            cwd=root,
            env=ENV,
            capture_output=True,
            timeout=90,
            text=True,
            check=False,
        )
        if proc.returncode == 0:
            return json.loads(proc.stdout)["data"]
        delay = retry_delay(proc.stderr + proc.stdout, attempt)
        if delay is None or attempt == 3:
            raise ValueError(f"ak {args[0]} failed (exit {proc.returncode})")
        time.sleep(delay)


def registry():
    seen = set()
    for entry in read_ak(HOME, "projects", "list")["projects"] or []:
        path = Path(entry["dir"])
        if not path.is_absolute() or not path.is_dir():
            print("  Missing AgentKit project, registration retained:", repr(str(path)))
            yield None
            continue
        root = path.resolve()
        if root not in seen:
            seen.add(root)
            yield root


def config(path):
    if path.is_symlink() or (path.exists() and not path.is_file()):
        raise ValueError("unexpected AgentKit config path")
    return path.read_bytes() if path.exists() else None


def prefs(raw):
    data = YAML(typ="safe").load(raw or b"") or {}
    if not isinstance(data, dict):
        raise TypeError("invalid AgentKit settings")
    return data


def check_telemetry():
    cfg = prefs(config(CONFIG))
    if (cfg.get("telemetry") or {}).get("enabled") is not False:
        raise ValueError("telemetry.enabled is not explicitly false in the user config")


def verify_project(root):
    checks = read_ak(root, "config", "prefs", "validate")["files"]
    if not checks or any(f["findings"] for f in checks):
        raise ValueError("project or user config validation failed")
    kits = [k for k in read_ak(root, "versions", "--local-only")["kits"] if k["scope"] == "project"]
    if any(k["health"] != "ok" for k in kits):
        raise ValueError("unhealthy project kit")
    report = read_ak(root, "doctor", "--offline", "--check", "kit_integrity,codex_kit_integrity")
    if not report["healthy"] or report["summary"]["fail"]:
        raise ValueError("AgentKit doctor failed")
    return kits


def update_project(run, name, root):
    if root in (HOME, Path("/"), AK_HOME) or any(
        (root / name).is_symlink() for name in (".agentkit", ".agentkit/adapters", "kits")
    ):
        raise ValueError("refusing non-project or linked AgentKit root")
    run.begin(name)
    run.detail("Checking project settings and installed kits…")
    if not (root / ".agentkit").is_dir() and not (root / "kits").is_dir():
        return run.record(name, "skipped", "project no longer initialized"), False
    path = root / ".agentkit/config.yaml"
    original = config(path)
    settings = prefs(original)
    if (settings.get("telemetry") or {}).get("enabled", False) is not False:
        raise ValueError("project telemetry must be disabled")
    kits = [
        k for k in read_ak(root, "versions", "--cache-ttl", "0s")["kits"] if k["scope"] == "project"
    ]
    tracked = (root / "kits").is_dir()
    if not kits and not tracked:
        run.record(name, "skipped", "no installed kits")
        return True, False
    fresh = all(
        k["health"] == "ok"
        and k["channel"] == "beta"
        and k["version_state"] in ("current", "ahead")
        for k in kits
    )
    if tracked or not fresh:
        # Normal project upgrades keep ak's native snapshot, including partial failures.
        try:
            ok = run.step(
                name,
                [
                    *AK,
                    "update",
                    str(root),
                    "--channel",
                    "beta",
                    "--yes",
                    "--no-interactive",
                ],
                1200,
                cwd=root,
                retry=False,
                verify_later=True,
            )
        finally:
            if original is not None:
                restore_if_changed(path, original, settings)
        if not ok:
            return False, False
    run.detail("Validating configuration and kit integrity…")
    verified = verify_project(root)
    if any(k.get("channel") != "beta" for k in verified):
        raise ValueError("a project kit did not resolve to beta")
    if not {(k["kit"], k["runtime"]) for k in kits}.issubset(
        {(k["kit"], k["runtime"]) for k in verified}
    ):
        raise ValueError("a project kit disappeared during update")
    result = "kits current" if fresh and not tracked else "kit update verified"
    for kit in sorted(verified, key=lambda k: (k["kit"], k["runtime"])):
        health = run.colors.paint(kit["health"], "ok" if kit["health"] == "ok" else "failed")
        run.detail(f"{kit['kit']} · {kit['runtime']} · {kit['channel']} · {health}")
    run.record(name, "ok", f"{result}, config and integrity checked")
    return True, any(k["runtime"] == "codex" for k in verified)


def restore_if_changed(path, original, settings):
    # Keep extra keys created by the CLI. Protect existing user choices.
    current = config(path)
    if current == original:
        return

    def preserved(before, new):
        if isinstance(before, dict):
            return isinstance(new, dict) and all(
                k in new and preserved(v, new[k]) for k, v in before.items()
            )
        return type(new) is type(before) and new == before

    try:
        if current is not None and preserved(settings, prefs(current)):
            return
    except (ValueError, TypeError, YAMLError):
        pass
    if current is not None:
        with tempfile.NamedTemporaryFile(
            dir=path.parent, prefix="config-conflict-", delete=False
        ) as f:
            f.write(current)
            print("  Unexpected updated configuration saved to", f.name)
    with tempfile.NamedTemporaryFile(dir=path.parent, delete=False) as tmp:
        tmp.write(original)
    try:
        if config(path) != current:
            raise ValueError("config changed again, manual review needed")
        os.replace(tmp.name, path)
    finally:
        Path(tmp.name).unlink(missing_ok=True)
    raise ValueError("unexpected change to project settings, original restored")


def update_agentkit(run):
    if not shutil.which("ak"):
        return
    run.heading("AgentKit · beta and project models")
    success = run.step(
        "AgentKit CLI",
        [*AK, "self-update", "--channel", "beta", "--yes", "--no-interactive"],
        360,
    )
    codex = []
    try:
        roots = list(registry())
        run.record("AgentKit registry", "ok", f"{len(roots)} registered", registered=len(roots))
    except (
        ValueError,
        OSError,
        KeyError,
        TypeError,
        sp.SubprocessError,
        YAMLError,
    ) as error:
        run.record("AgentKit registry", "failed", str(error))
        roots, success = [], False
    for n, root in enumerate(roots, 1):
        name = f"AgentKit project {n}"
        if root is None:
            run.record(name, "skipped", "missing directory")
            success = False
            continue
        run.labels[name] = f"{name} · {root}"
        try:
            ok, needs_models = update_project(run, name, root)
            success &= ok
            if ok and needs_models:
                codex.append(root)
        except (
            OSError,
            KeyError,
            TypeError,
            ValueError,
            sp.SubprocessError,
            YAMLError,
        ) as error:
            run.record(name, "failed", str(error))
            success = False
    if codex:
        success &= run.step(
            "Codex agent models",
            [*PYTHON, SCRIPTS / "update-agentkit-codex-models.py", *codex],
            120 + 1200 * len(codex),
            retry=False,
        )
    try:
        check_telemetry()
        run.record("AgentKit telemetry", "ok", "disabled")
    except (ValueError, TypeError, OSError, YAMLError) as error:
        run.record("AgentKit telemetry", "failed", str(error))
        success = False
    if success:
        run.step(
            "AgentKit snapshot retention",
            [*AK, "backups", "prune", "--keep-last", "1", "--yes", "--no-interactive"],
            180,
            retry=False,
        )
    else:
        run.record(
            "AgentKit snapshot retention",
            "skipped",
            "preserving recovery points after failure",
        )
