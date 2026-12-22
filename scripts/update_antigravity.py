"""Keep the CLI and IDE on one tested executable and check their shared profile."""
import hashlib
import json
import os
import shlex
import sys
import tarfile
from pathlib import Path
import re
import shutil
import subprocess
import tempfile

if __name__ == "__main__":
    sys.path.insert(0, str(Path(__file__).resolve().parent))
from antigravity_install import validate

SYSTEM_ROOT = Path("/opt")
LAUNCHERS = Path(".local/opt/antigravity-bin")
ACTIVE = Path(".gemini/bin/agy")
ERRORS = (OSError, ValueError, RuntimeError, subprocess.SubprocessError, tarfile.TarError)


def managed(home):
    # A missing launcher must still be reported for an existing system installation.
    return (home / LAUNCHERS).is_dir() or (
        (SYSTEM_ROOT / "antigravity").is_dir()
        and (SYSTEM_ROOT / "antigravity-ide").is_dir()
    )


def _run(program, home, *args):
    # Run from an empty workspace without the login, credentials or project environment.
    result = subprocess.run(
        [program, *args], cwd=home, env={"HOME": str(home), "PATH": "/usr/bin:/bin"},
        stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
        timeout=10, text=True, errors="replace",
    )
    if result.returncode:
        raise ValueError(f"CLI probe failed ({args[-1]})")
    return result.stdout.strip()


def _version(program, home):
    value = _run(program, home, "--version")
    if not re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+", value):
        raise ValueError("unrecognized CLI version")
    return tuple(map(int, value.split(".")))


def verify_cli(home, binary):
    """A version check alone cannot tell which directory 'agy' reads."""
    launcher = home / LAUNCHERS / "agy"
    with tempfile.TemporaryDirectory(prefix="check-agy-") as directory:
        test = Path(directory)
        (test / ACTIVE).parent.mkdir(parents=True)
        (test / ACTIVE).symlink_to(binary)
        conv = test / ".gemini/antigravity/conversations"
        conv.mkdir(parents=True)
        sample = "31ccff99-0c47-4bd0-b3bf-25b67c955d37"
        (conv / (sample + ".pb")).touch()
        config = test / ".gemini/config"
        config.mkdir()
        (config / "mcp_config.json").write_text(
            '{"mcpServers":{"profile-check":{"command":"/bin/false","disabled":true}}}'
        )
        version = _version(launcher, test)
        if sample not in _run(launcher, test, "conversations", "list"):
            raise ValueError("CLI no longer finds the shared conversations directory")
        if "profile-check" not in _run(launcher, test, "mcp", "list"):
            raise ValueError("CLI no longer finds the shared MCP config")
        if "--hub " not in _run(launcher, test, "--help"):
            raise ValueError("CLI Hub flag unavailable")
        return version


def _identity(path):
    try:
        st = path.lstat()
        return st.st_dev, st.st_ino, st.st_mtime_ns
    except FileNotFoundError:
        return None


RELEASE = "https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests/linux_amd64.json"
CURL = ["/usr/bin/curl", "--proto", "=https", "--proto-redir", "=https", "-fsSL",
        "--connect-timeout", "12"]


def release_info():
    """Use the same stable Linux release manifest as Google's installer."""
    response = subprocess.check_output([*CURL, "--max-time", "30", RELEASE])
    doc = json.loads(response)
    if not isinstance(doc, dict):
        raise ValueError("missing Antigravity release manifest")
    version, url, checksum = (str(doc.get(k, "")) for k in ("version", "url", "sha512"))
    if (not re.fullmatch(r"\d+\.\d+\.\d+", version)
            or not re.fullmatch(r"[0-9a-fA-F]{128}", checksum)
            or not url.startswith("https://storage.googleapis.com/antigravity-public/antigravity-cli/")
            or not url.endswith("/linux-x64/cli_linux_x64.tar.gz")):
        raise ValueError("unrecognized Google CLI release manifest")
    return tuple(map(int, version.split("."))), url, checksum.lower()


def fetch_binary(url, checksum, staged):
    archive = staged.parent / "cli.tar.gz"
    subprocess.run([*CURL, "--max-time", "420", "-o", archive, url], check=True)
    with archive.open("rb") as stream:
        if hashlib.file_digest(stream, "sha512").hexdigest() != checksum:
            raise ValueError("Antigravity CLI download checksum mismatch")
    with tarfile.open(archive, "r:gz") as bundle:
        member = next((item for item in bundle if item.name == "antigravity"), None)
        if member is None or not member.isfile() or not member.size:
            raise ValueError("Google package does not contain the CLI")
        with bundle.extractfile(member) as src, staged.open("xb") as dst:
            shutil.copyfileobj(src, dst)
            os.fchmod(dst.fileno(), 0o755)
            dst.flush()
            os.fsync(dst.fileno())


def activate(home):
    """Only publish a verified update, without racing an independent IDE update."""
    target = home / ACTIVE
    initial = _identity(target)
    if target.is_symlink() or (initial and not target.is_file()):
        raise ValueError("unrecognized IDE CLI link or file left untouched")
    version, url, checksum = release_info()
    if initial:
        with tempfile.TemporaryDirectory(prefix="check-agy-") as tmp:
            if _version(target, tmp) >= version:
                return False
    target.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(prefix=".agy-", dir=target.parent) as directory:
        staged = Path(directory) / "agy"
        fetch_binary(url, checksum, staged)
        if verify_cli(home, staged) != version:
            raise ValueError("CLI binary does not match the advertised version")
        if _identity(target) != initial:
            raise ValueError("IDE changed its CLI during verification, retry later")
        os.replace(staged, target)
    return True


def check_config(home):
    # Test readability without logging values or rewriting preferences.
    folder = home / ".gemini/config"
    for name in ("config.json", "mcp_config.json"):
        path = folder / name
        if not path.exists() and not path.is_symlink():
            continue
        if not path.is_file() or not os.access(path, os.R_OK | os.W_OK):
            raise ValueError(f"cannot read or write ~/.gemini/config/{name}")
        try:
            parsed = json.loads(path.read_text(encoding="utf-8-sig"))
        except (ValueError, UnicodeError) as error:
            raise ValueError(f"invalid JSON in ~/.gemini/config/{name}") from error
        if not isinstance(parsed, dict):
            raise ValueError(f"expected a JSON object in ~/.gemini/config/{name}")
        if name == "mcp_config.json" and not isinstance(parsed.get("mcpServers", {}), dict):
            raise ValueError("invalid mcpServers map in ~/.gemini/config/mcp_config.json")


def manager_path():
    """Inspect the user manager when available, preserving only PATH."""
    runtime = os.environ.get("XDG_RUNTIME_DIR")
    if not runtime or not (Path(runtime) / "systemd/private").exists():
        return None
    proc = subprocess.run(
        ["/usr/bin/systemctl", "--user", "show-environment"], timeout=5, text=True,
        stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, errors="replace",
    )
    if proc.returncode:
        raise ValueError("could not check the desktop service environment")
    for line in proc.stdout.splitlines():
        if line.startswith("PATH="):
            return shlex.split(line[5:])[0] if line[5:] else ""
    return ""


def check_commands(home, path=None, label="shell"):
    opt = SYSTEM_ROOT
    hub = opt / "antigravity/antigravity"
    ide = opt / "antigravity-ide/bin/antigravity-ide"
    for name, expected in (
        ("agy", home / LAUNCHERS / "agy"), ("agy-ide", ide), ("agy-hub", hub),
        ("antigravity", hub), ("antigravity-ide", ide),
    ):
        actual = shutil.which(name, path=path)
        if not actual or not expected.samefile(actual):
            raise ValueError(f"{name} resolves outside the shared installation, check {label} PATH")
        public = home / ".local/bin" / name
        if not public.is_file() or not public.samefile(expected):
            raise ValueError(f"unexpected ~/.local/bin/{name} launcher")


def restore_links(home):
    """Recreate only missing links that belong to this local installation."""
    root = home / LAUNCHERS
    if not (root / "agy").is_file():
        raise ValueError("shared CLI launcher missing")
    links = {
        "agy-ide": SYSTEM_ROOT / "antigravity-ide/bin/antigravity-ide",
        "agy-hub": SYSTEM_ROOT / "antigravity/antigravity",
        "antigravity-ide": "agy-ide", "antigravity": "agy-hub",
    }
    pairs = [(root / name, target) for name, target in links.items()]
    pairs.extend((home / ".local/bin" / name, f"../opt/antigravity-bin/{name}")
                 for name in ("agy", *links))
    for link, target in pairs:
        if link.is_symlink() or link.exists():
            continue
        if (link.parent / target).is_file():
            link.symlink_to(target)


def desktop_entry(home, name):
    """Follow desktop precedence so a stale user override cannot hide a system entry."""
    data_home = os.environ.get("XDG_DATA_HOME") or home / ".local/share"
    system_dirs = os.environ.get("XDG_DATA_DIRS") or "/usr/local/share:/usr/share"
    for directory in (data_home, *system_dirs.split(":")):
        if not Path(directory).is_absolute():
            continue
        entry = Path(directory) / "applications" / (name + ".desktop")
        if entry.exists() or entry.is_symlink():
            return entry
    raise ValueError(f"missing desktop launcher for {name}")


def check(home):
    opt = SYSTEM_ROOT
    validate(opt / "antigravity", "Hub")
    validate(opt / "antigravity-ide", "IDE")
    hub = opt / "antigravity/antigravity"
    ide = opt / "antigravity-ide/bin/antigravity-ide"
    check_commands(home)
    service_path = manager_path()
    if service_path is not None:
        check_commands(home, path=service_path, label="desktop service")
    check_config(home)
    for name, command in (
        ("antigravity", f"{hub} %U"), ("antigravity-ide", f"{ide} %F"),
        ("antigravity-url-handler", f"{hub} --open-url %U"),
    ):
        entry = desktop_entry(home, name)
        if f"Exec={command}" not in entry.read_text().splitlines():
            raise ValueError(f"unexpected desktop launcher for {name}")
    for folder in ("config", "antigravity", "antigravity/conversations", "antigravity-ide"):
        path = home / ".gemini" / folder
        if not path.is_dir() or not os.access(path, os.R_OK | os.W_OK | os.X_OK):
            raise ValueError(f"missing or inaccessible ~/.gemini/{folder}")
    active = home / ACTIVE
    if not active.is_file() or not os.access(active, os.X_OK):
        raise ValueError("missing IDE CLI, run maintain --update")
    version = verify_cli(home, active)
    check_history(home)
    return ".".join(map(str, version))


def check_history(home):
    # The secondary index is normal. Only actual conversation files indicate a split.
    shared = home / ".gemini/antigravity/conversations"
    for name in ("antigravity-cli", "antigravity-ide"):
        other = home / ".gemini" / name / "conversations"
        if other.is_dir() and not other.samefile(shared):
            if any(p.suffix in {".pb", ".db"} for p in other.iterdir()):
                raise ValueError(f"separate conversations in {name}, files left untouched")


def report(run, home):
    label = "Antigravity shared profile"
    try:
        version = check(home)
        run.record(label, "ok", f"CLI {version} · system IDE and Hub · shared chat and MCP paths")
    except ERRORS as exc:
        run.record(label, "failed", str(exc))


if __name__ == "__main__":
    if sys.argv[1:] != ["--update-cli"]:
        sys.exit("Expected --update-cli")
    try:
        home = Path.home()
        restore_links(home)
        changed = activate(home)
        print("Verified Antigravity CLI update installed" if changed else "Antigravity CLI current")
    except ERRORS as exc:
        sys.exit(f"Antigravity CLI update stopped · {exc}")
