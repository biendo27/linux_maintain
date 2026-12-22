"""Update existing Debian desktop packages or report upstream releases."""

import argparse
import hashlib
import json
import os
import re
import subprocess as sp
import sys
import tempfile
from pathlib import Path

REPOS = {
    "orca-ide": "stablyai/orca",
    "openscreen": "getopenscreen/openscreen",
    "ollama": "ollama/ollama",
    "vicinae": "vicinaehq/vicinae",
}
ROOTS = {"orca-ide": "/opt/Orca", "openscreen": "/opt/Openscreen"}
VERSION = r"[0-9]+\.[0-9]+\.[0-9]+"
CURL = ["curl", "-q", "-fsSL", "--proto", "=https", "--connect-timeout", "10"]


def output(*args, **kwargs):
    return sp.check_output(args, text=True, **kwargs).strip()


def fetch(url, path, limit=4_000_000, seconds=30):
    sp.run(
        [
            *CURL,
            "--max-time",
            str(seconds),
            "--max-filesize",
            str(limit),
            "-o",
            path,
            url,
        ],
        check=True,
    )


def installed(name):
    result = sp.run(
        [
            "dpkg-query",
            "-W",
            "-f",
            "${db:Status-Abbrev}|${Version}|${Architecture}",
            name,
        ],
        capture_output=True,
        text=True,
        check=False,
    )
    if result.returncode == 1 and "no packages found matching" in result.stderr:
        return None
    result.check_returncode()
    status, version, arch = result.stdout.split("|")
    if status == "hi ":
        print("Skipped (package held)")
        return None
    if status == "ii ":
        return version, arch
    return None


def local_version(name):
    binary = Path("/usr/local/bin") / name
    if not binary.is_file():
        return None
    # Query the client version even when a different Ollama daemon is running.
    if name == "ollama":
        text = output(
            binary,
            "--version",
            env={**os.environ, "OLLAMA_HOST": "127.0.0.1:1"},
            stderr=sp.STDOUT,
            timeout=10,
        )
    else:
        text = output(binary, "version", timeout=10)
    match = re.search(r"(?i)\bversion (?:is )?v?(" + VERSION + r")(?=\s|$)", text)
    if not match:
        raise ValueError("Cannot determine installed version")
    return match[1], None


def running(name):
    for entry in Path("/proc").glob("[0-9]*/exe"):
        try:
            if str(entry.readlink()).startswith(ROOTS[name] + "/"):
                return True
        except (FileNotFoundError, PermissionError, ProcessLookupError):
            continue
    return False


def upgrade(work, name, details, latest, assets, check=False):
    _, arch = details
    filename = (
        f"orca-ide_{latest}_{arch}.deb" if name == "orca-ide" else f"Openscreen-Linux-{latest}.deb"
    )
    url = f"https://github.com/{REPOS[name]}/releases/download/v{latest}/{filename}"
    digest = next((a.get("digest") for a in assets if a["browser_download_url"] == url), "")
    if not re.fullmatch("sha256:[a-f0-9]{64}", digest or ""):
        return print("Skipped (no matching .deb with upstream SHA-256)")
    if running(name):
        return print("Skipped (app running)")
    if check:
        return print("Check only (matching .deb and SHA-256 published)")
    package = work / filename
    fetch(url, package, 1_000_000_000, 240)
    with package.open("rb") as stream:
        if "sha256:" + hashlib.file_digest(stream, "sha256").hexdigest() != digest:
            raise ValueError("Release SHA-256 mismatch")
    fields = output(
        "dpkg-deb",
        "--show",
        "--showformat=${Package}|${Version}|${Architecture}",
        package,
    )
    if fields != f"{name}|{latest}|{arch}":
        raise ValueError("Unexpected package, version or architecture")
    # APT 3 needs its acquisition phase even for a local .deb. Give it no
    # remote sources and require a simulation that changes only the target.
    sources, parts = work / "empty.list", work / "empty.d"
    sources.touch(exist_ok=False)
    parts.mkdir()
    apt = [
        "apt-get",
        "-o",
        f"Dir::Etc::sourcelist={sources}",
        "-o",
        f"Dir::Etc::sourceparts={parts}",
        "--only-upgrade",
        "--no-remove",
        "-y",
        "install",
        package,
    ]
    changes = output(*apt, "--simulate")
    if re.findall(r"^Inst (\S+)", changes, re.MULTILINE) != [name]:
        return print("Skipped (APT would change other packages or skip upgrade)")
    if installed(name) != details or running(name):
        return print("Skipped (app running or package state changed)")
    sp.run(["sudo", "-n", "env", "DEBIAN_FRONTEND=noninteractive", *apt], check=True)
    if installed(name) != (latest, arch):
        raise ValueError("Cannot verify installed version")
    print(f"Verified installation: {latest}")


def main(name, check, work):
    details = local_version(name) if name in ("ollama", "vicinae") else installed(name)
    if not details:
        return print("No eligible installation")
    current, arch = details
    if name in ROOTS:
        binary = Path(ROOTS[name]) / name
        if (
            not binary.is_file()
            or binary.resolve() != binary
            or (output("dpkg-query", "-S", binary) != f"{name}: {binary}")
        ):
            return print("Skipped (unrecognized installation)")
    if name == "discord":
        if arch != "amd64":
            return print("Skipped (unsupported Discord architecture)")
        url = output(
            *CURL,
            "-I",
            "--max-time",
            "30",
            "-o",
            "/dev/null",
            "-w",
            "%{url_effective}",
            "https://discord.com/api/download?platform=linux&format=deb",
        )
        match = re.fullmatch(
            r"https://stable\.dl2\.discordapp\.net/distro/app/stable/linux/x64/("
            + VERSION
            + r")/Discord\.deb",
            url,
        )
        if not match:
            raise ValueError("Unrecognized Discord release URL")
        latest = match[1]
    else:
        path = work / "latest.json"
        fetch(f"https://api.github.com/repos/{REPOS[name]}/releases/latest", path)
        release = json.loads(path.read_bytes())
        latest = release["tag_name"].removeprefix("v")
        if release["draft"] or release["prerelease"] or not re.fullmatch(VERSION, latest):
            raise ValueError("Unexpected upstream release")
    result = sp.run(["dpkg", "--compare-versions", current, "ge", latest], check=False)
    if result.returncode == 0:
        return print(f"{current} is current or newer")
    if result.returncode != 1:
        raise ValueError("Invalid version comparison")
    print(f"Update available: {current} → {latest}", flush=True)
    if name == "discord":
        return print("Manual update via https://discord.com/download (installer may stop Discord)")
    if name not in ROOTS:
        return print(f"Manual update via https://github.com/{REPOS[name]}/releases/latest")
    upgrade(work, name, details, latest, release["assets"], check)


if __name__ == "__main__":
    os.environ.update(PATH="/usr/bin:/bin", LC_ALL="C")
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("name", choices=["discord", *REPOS])
    parser.add_argument("--check-only", action="store_true")
    args = parser.parse_args()
    try:
        with tempfile.TemporaryDirectory(prefix="update-extra-") as directory:
            main(args.name, args.check_only, Path(directory))
    except sp.CalledProcessError as error:
        tool = (
            "apt-get"
            if error.cmd[0] == "sudo" and error.returncode == 100
            else Path(error.cmd[0]).name
        )
        sys.exit(f"{args.name}: {tool} failed (exit {error.returncode})")
    except (OSError, ValueError, KeyError, TypeError, sp.TimeoutExpired) as error:
        sys.exit(f"{args.name}: {error}")
