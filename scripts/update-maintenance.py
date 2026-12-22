"""Local inventory and conservative package cache maintenance for update-all."""

import argparse
import json
import os
import re
import shutil
import subprocess
import sys
from collections import Counter
from pathlib import Path

HOME = Path.home()
ENV = dict(
    os.environ,
    LC_ALL="C.UTF-8",
    NO_COLOR="1",
    DO_NOT_TRACK="1",
    MISE_OFFLINE="1",
    MISE_AUTO_INSTALL="0",
    MISE_TELEMETRY="0",
    npm_config_offline="true",
    npm_config_update_notifier="false",
    COREPACK_ENABLE_NETWORK="0",
    UV_OFFLINE="1",
    UV_NO_CONFIG="1",
)
for key in ("DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_TLS_VERIFY", "DOCKER_CERT_PATH"):
    ENV.pop(key, None)


def run(*args, seconds=45, allowed=(0,)):
    # Bound the command and its process group. Never forward arbitrary output.
    proc = subprocess.run(
        ["/usr/bin/timeout", "-k", "5", str(seconds), *args],
        env=ENV,
        cwd=HOME,
        stdin=subprocess.DEVNULL,
        capture_output=True,
        text=True,
        errors="replace",
        check=False,
    )
    if proc.returncode not in allowed:
        raise subprocess.CalledProcessError(proc.returncode, args, stderr=proc.stderr)
    return proc


# The Flatpak CLI has no unused-only dry run. Query the library in a bounded
# child so that no uninstall transaction can ever be started.
FLATPAK_QUERY = """
import ctypes as c
import sys
class Array(c.Structure):
    _fields_ = [('pdata', c.c_void_p), ('len', c.c_uint)]
lib = c.CDLL('libflatpak.so.0')
new = getattr(lib, 'flatpak_installation_new_' + sys.argv[1])
new.argtypes = [c.c_void_p] * 2
new.restype = c.c_void_p
unused = lib.flatpak_installation_list_unused_refs
unused.argtypes = [c.c_void_p] * 4
unused.restype = c.POINTER(Array)
installation = new(None, None)
if not installation:
    sys.exit(1)
print(unused(installation, None, None, None).contents.len)
"""


def flatpak():
    base = Path(ENV.get("XDG_DATA_HOME") or HOME / ".local/share")
    for scope, root in (
        ("user", base / "flatpak"),
        ("system", Path("/var/lib/flatpak")),
    ):
        if (root / "repo/config").is_file():
            count = int(run(sys.executable, "-I", "-c", FLATPAK_QUERY, scope).stdout)
            print(f"Flatpak ({scope}): {count} unused refs, review only")


def snaps():
    rows = run("snap", "list", "--all").stdout.splitlines()[1:]
    disabled = Counter()
    for row in rows:
        fields = row.split()
        if fields and "disabled" in fields[-1].split(","):
            disabled[fields[0]] += 1
    print(
        f"Snap: {disabled.total()} disabled revisions, "
        f"{sum(n > 1 for n in disabled.values())} snaps with multiple disabled revisions. "
        "Retention managed by snapd, revision data preserved."
    )


def retention():
    try:
        value = run(
            "/usr/bin/sudo",
            "-n",
            "/usr/bin/snap",
            "get",
            "-t",
            "system",
            "refresh.retain",
        ).stdout.strip()
    except subprocess.CalledProcessError as exc:
        unset = 'error: snap "core" has no "refresh.retain" configuration option'
        if exc.returncode != 1 or (exc.stderr or "").strip() != unset:
            raise
        value = ""
    if value in ("", "null"):
        value = "default"
    else:
        value = int(value)
    print(f"Snap: refresh.retain = {value}")


def docker():
    if (
        not shutil.which("systemctl")
        or run("systemctl", "is-active", "--quiet", "docker.service", allowed=(0, 3, 4)).returncode
    ):
        print("Docker: local service inactive, skipped")
        return
    rows = run(
        "docker",
        "--host",
        "unix:///var/run/docker.sock",
        "system",
        "df",
        "--format",
        "{{.Type}}|{{.Size}}|{{.Reclaimable}}",
    ).stdout
    for row in rows.splitlines():
        if re.fullmatch(
            r"(Images|Containers|Local Volumes|Build Cache)\|[0-9.kMGTPEiB]+"
            r"\|[0-9.kMGTPEiB]+( \([0-9.]+%\))?",
            row,
        ):
            kind, size, reclaimable = row.split("|")
            print(f"Docker {kind}: {size}, reclaimable {reclaimable} (report only)")


def mise():
    # --prunable can consult tracked project configs. Only inspect HOME.
    tools = json.loads(run("mise", "ls", "--installed", "--json").stdout)
    versions = [v for group in tools.values() for v in group]
    inactive = sum(v["active"] is False for v in versions)
    print(
        f"mise: {inactive}/{len(versions)} installed versions inactive at HOME. "
        "Projects may still need them. Review with mise ls --installed."
    )


def firmware():
    result = run(
        "fwupdmgr",
        "get-updates",
        "--json",
        "--no-authenticate",
        "--no-unreported-check",
        "--no-metadata-check",
        allowed=(0, 2),
    )
    devices = [] if result.returncode == 2 else json.loads(result.stdout)["Devices"]
    print(f"Firmware: {len(devices)} devices with updates in local metadata (report only)")


def orphans():
    lines = run("apt-get", "--simulate", "autoremove").stdout.splitlines()
    print(
        f"APT: {sum(s.startswith('Remv ') for s in lines)} autoremove candidates. "
        "Review with apt-get --simulate autoremove."
    )


def manual():
    count = len(run("apt-mark", "showmanual").stdout.splitlines())
    print(f"APT: {count} manually marked packages. Review with apt-mark showmanual.")
    if shutil.which("apt"):
        local = run("apt", "list", "?obsolete").stdout.splitlines()
        names = [line.split("/")[0] for line in local if "/now " in line]
        print(f"APT: {len(names)} installed packages without a current source")
        if names:
            print("  " + ", ".join(names[:20]) + (" …" if len(names) > 20 else ""))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("period", choices=("weekly", "monthly"))
    parser.add_argument("--check-only", action="store_true", help="local reports only, no sudo")
    parser.add_argument("--no-sudo", action="store_true")
    parser.add_argument(
        "--mole-cleaned", action="store_true", help="Mole already handled APT and uv caches"
    )
    opts = parser.parse_args()
    failed = False

    def step(tool, label, action):
        nonlocal failed
        if not shutil.which(tool):
            print(f"{label}: unavailable, skipped")
            return
        try:
            action()
        except subprocess.CalledProcessError as exc:
            # Only show the first diagnostic line. No tool output enters history.
            errors = (exc.stderr or "").strip().splitlines()
            hint = " · " + errors[0][:140] if errors else ""
            print(f"{label}: failed (exit {exc.returncode}){hint}", file=sys.stderr)
            failed = True
        except (OSError, ValueError, TypeError, KeyError, AttributeError):
            print(f"{label}: unavailable or invalid response", file=sys.stderr)
            failed = True

    def clean(label, *args):
        run(*args, seconds=300)
        print(f"{label}: complete")

    if opts.period == "monthly":
        step("fwupdmgr", "Firmware", firmware)
        step("apt-get", "APT orphan review", orphans)
        step("apt-mark", "APT manual review", manual)
    else:
        step("flatpak", "Flatpak", flatpak)
        step("snap", "Snap", snaps)
        step("docker", "Docker", docker)
        if shutil.which("ak"):
            print("AgentKit: cache preserved, no verified rollback-safe prune")
        if not opts.check_only and not opts.no_sudo:
            if shutil.which("/usr/bin/snap"):
                step("/usr/bin/sudo", "Snap retention", retention)
            if opts.mole_cleaned:
                print("APT autoclean delegated to Mole")
            else:
                step(
                    "/usr/bin/apt-get",
                    "APT autoclean",
                    lambda: clean(
                        "APT autoclean",
                        "/usr/bin/sudo",
                        "-n",
                        "/usr/bin/apt-get",
                        "autoclean",
                    ),
                )
        else:
            print("APT autoclean and privileged Snap query skipped")
        for args in (
            ("npm", "cache", "verify"),
            ("pnpm", "store", "prune"),
            ("uv", "cache", "prune"),
        ):
            label = " ".join(args)
            if opts.check_only:
                print(f"{label}: skipped (check only)")
            elif args[0] == "uv" and opts.mole_cleaned:
                print(f"{label}: delegated to Mole")
            else:
                step(args[0], label, lambda label=label, args=args: clean(label, *args))
    step("mise", "mise inventory", mise)
    return int(failed)


if __name__ == "__main__":
    sys.exit(main())
