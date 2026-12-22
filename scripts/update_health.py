"""Local health and before/after version checks. Never store command output."""

import json
import os
import re
import shutil
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

import update_antigravity
from update_runtime import ENV, HOME, SCRIPTS, probe

ROUTER = "9router.service"
ENV_LOCAL = dict(
    ENV,
    MISE_OFFLINE="1",
    MISE_AUTO_INSTALL="0",
    CI="true",
    COREPACK_ENABLE_NETWORK="0",
    UV_OFFLINE="1",
    NO_COLOR="1",
)
PROBES = {
    "Node": ["node", "--version"],
    "npm": ["npm", "--version"],
    "uv": ["uv", "--version"],
    "Python": ["python3", "--version"],
    ".NET": ["dotnet", "--list-sdks"],
    "Claude Code": ["claude", "--version"],
    "Codex CLI": ["codex", "--version"],
    "AgentKit": ["ak", "--no-telemetry", "--version"],
    "Flutter": ["flutter", "--no-version-check", "--version", "--machine"],
    "scrcpy": ["scrcpy", "--version"],
    "mise": ["mise", "--version"],
    "9Router": ["9router", "--version"],
    "Mole": ["mo", "--version"],
}


def version(name):
    if name == "Flutter" and shutil.which("mise"):
        # Running flutter itself can bootstrap the SDK or wait for its build lock.
        sdk = probe(["mise", "where", "flutter"], env=ENV_LOCAL)
        if sdk and Path(sdk).is_absolute():
            dart = Path(sdk) / "bin/cache/dart-sdk/bin/dart"
            if not os.access(Path(sdk) / "bin/flutter", os.X_OK) or not probe(
                [dart, "--version"], env=ENV_LOCAL
            ):
                return None
            return Path(sdk).name if re.fullmatch(r"[0-9.]+", Path(sdk).name) else None
    output = probe(PROBES[name], 15, env=ENV_LOCAL)
    if not output:
        return None
    if name == "Flutter":
        try:
            output = json.loads(output)["frameworkVersion"]
        except (ValueError, KeyError, TypeError):
            return None
    if name == ".NET":
        sdk = re.findall(r"(?m)^(\d+\.\d+\.\d+)\s+\[", output)
        if shutil.which("mise"):
            tools = probe(["mise", "ls", "--current", "--json"], env=ENV_LOCAL)
            try:
                active = json.loads(tools or "{}").get("dotnet", [])
            except (ValueError, AttributeError):
                return None
            for channel in active:
                path = Path(channel["install_path"]) / "dotnet"
                text = probe([path, "--list-sdks"], env=ENV_LOCAL)
                if not text or channel["version"] not in text:
                    return None
                sdk.append(channel["version"])
        return ",".join(sorted(set(sdk), key=lambda v: tuple(map(int, v.split("."))))) or None
    hit = re.search(r"(?<![\w.])v?(\d+\.\d+(?:\.\d+)*(?:[-+][0-9a-zA-Z.-]+)?)\b", output)
    return hit[1][:64] if hit else None


def versions(names):
    with ThreadPoolExecutor(max_workers=3) as pool:
        return dict(zip(names, pool.map(version, names)))


def service_status(user, unit):
    return probe(
        [
            "systemctl",
            *(["--user"] if user else []),
            "show",
            "-p",
            "ActiveState",
            "--value",
            unit,
        ],
        10,
    )


def failed_units(user):
    output = probe(
        [
            "systemctl",
            *(["--user"] if user else []),
            "--failed",
            "--plain",
            "--no-legend",
            "--no-pager",
        ],
        10,
    )
    return None if output is None else {s.split()[0] for s in output.splitlines() if s.strip()}


def packages():
    if not shutil.which("dpkg-query"):
        return {}
    raw = probe(["dpkg-query", "-W", "-f", r"${binary:Package}\t${Version}\n"], 30)
    return dict(line.split("\t", 1) for line in (raw or "").splitlines() if "\t" in line)


def baseline():
    names = [k for k, cmd in PROBES.items() if shutil.which(cmd[0])]
    return {
        "versions": versions(names),
        "antigravity": update_antigravity.managed(HOME),
        "packages": packages(),
        "services": {x: failed_units(x) for x in (False, True)},
        "router": service_status(True, ROUTER),
        "docker": service_status(False, "docker.service"),
    }


def healthy_catalog():
    raw = probe(["codex", "debug", "models", "--bundled", "-c", "analytics.enabled=false"], 25)
    try:
        return bool(json.loads(raw or "{}").get("models"))
    except (ValueError, AttributeError):
        return False


def health(run, before):
    catalog_checked = run.steps.get("Codex agent models", {}).get("status") == "ok"
    run.heading("Health checks")
    run.begin("CLI health")
    current = versions(before["versions"])
    changes, broken = {}, []
    for name, old in before["versions"].items():
        value = current[name]
        if not value:
            broken.append(name)
            run.detail(f"{name} · version check failed", "failed")
        elif old and old != value:
            changes[name] = [old, value]
            run.detail(f"{name} · {old} → {value}")
        else:
            run.detail(f"{name} · {value}")
    if "Codex CLI" in current and not catalog_checked and not healthy_catalog():
        broken.append("Codex catalog")
    run.summary["versions"] = changes
    now = packages()
    if before["packages"] and now:
        previous = before["packages"]
        updated = {
            k: [previous[k], v] for k, v in now.items() if k in previous and previous[k] != v
        }
        run.summary["deb_updates"] = updated
        run.detail(f"Debian packages with changed versions: {len(updated)}")
        for pkg, (old, new) in sorted(updated.items()):
            run.detail(f"{pkg} · {old} → {new}")
    run.record(
        "CLI health",
        "failed" if broken else "ok",
        ", ".join(broken) if broken else f"{len(current)} tools, {len(changes)} version changes",
    )
    if before.get("antigravity"):
        update_antigravity.report(run, HOME)
    zshrc = Path(os.environ.get("ZDOTDIR", HOME)) / ".zshrc"
    shell = SCRIPTS.parent / "functions/update/update-all"
    files = [shell, shell.with_name("maintain"), SCRIPTS / "update-scrcpy.zsh"]
    if zshrc.is_file():
        files.append(zshrc)
    valid = all(probe(["zsh", "-fn", f]) is not None for f in files)
    if valid:
        valid = (
            probe(
                [
                    "zsh",
                    "-fc",
                    'fpath=("$1" $fpath); autoload -Uz +X update-all maintain',
                    "update-health",
                    shell.parent,
                ]
            )
            is not None
        )
    run.record("Zsh syntax and autoload", "ok" if valid else "failed")
    if before["router"] == "active":
        state = service_status(True, ROUTER)
        if state == "active":
            run.step(
                "9Router HTTP health",
                [HOME / ".local/libexec/9router-service", "ready"],
                40,
                retry=False,
                visible=False,
            )
        else:
            run.record(
                "9Router health",
                "failed" if state == "failed" else "notice",
                str(state),
            )
    if before["docker"] == "active" and shutil.which("docker"):
        run.step(
            "Local Docker health",
            [
                "docker",
                "--host",
                "unix:///var/run/docker.sock",
                "info",
                "--format",
                "{{.ServerVersion}}",
            ],
            25,
            retry=False,
            visible=False,
        )
    for user in (False, True):
        label = ("User" if user else "System") + " services"
        earlier = before["services"][user]
        after = failed_units(user)
        if earlier is None or after is None:
            run.record(label, "notice", "could not compare service states")
            continue
        new, old = sorted(after - earlier), sorted(after & earlier)
        run.record(
            label,
            "failed" if new else "notice" if old else "ok",
            " · ".join(
                part
                for part in (
                    "new failures · " + ", ".join(new) if new else "" if old else "no failures",
                    "already failing before update · " + ", ".join(old) if old else "",
                )
                if part
            ),
            new_failures=len(new),
            previous_failures=len(old),
        )
    reboot = Path("/run/reboot-required").exists()
    run.summary["reboot_requested"] = reboot
    run.record(
        "Reboot",
        "notice" if reboot else "ok",
        "requested by system" if reboot else "no reboot flag",
    )
