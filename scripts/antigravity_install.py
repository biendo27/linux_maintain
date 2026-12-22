"""Validate Antigravity bundles before publishing a per-user Linux install."""
import ctypes
import json
import os
import re
import struct
import sys
from pathlib import Path


def validate(directory: Path, kind: str) -> None:
    """Read only bundle files. Never start a GUI or touch a user profile."""
    if directory.is_symlink() or not directory.is_dir():
        raise ValueError(f"missing or redirected {kind} bundle")
    root = directory.resolve()

    def required(name, executable=False):
        path = root / name
        # Absolute links to staging would break when the bundle is renamed.
        if name == "antigravity" and path.is_symlink() and path.readlink() == Path("antigravity-app"):
            path = root / "antigravity-app"
        if path.resolve(strict=True) != path or not path.is_file() or not path.stat().st_size:
            raise ValueError(f"invalid {kind} file {name}")
        if executable:
            with path.open("rb") as f:
                header = f.read(4)
            if not os.access(path, os.X_OK) or not header.startswith((b"\x7fELF", b"#!")):
                raise ValueError(f"{kind} file {name} is not executable")
        return path

    if kind == "IDE":
        required("antigravity-ide", executable=True)
        required("bin/antigravity-ide", executable=True)
        required("resources/app/out/cli.js")
        product = json.loads(required("resources/app/product.json").read_bytes())
        if not isinstance(product, dict) or not product.get("ideVersion"):
            raise ValueError("missing IDE version")
        extension = required("resources/app/extensions/agy/vscode/extension.js").read_bytes()
        if not re.search(rb"""["'`]--app_data_dir=antigravity["'`]""", extension):
            raise ValueError("cannot confirm IDE shared data directory")
    elif kind == "Hub":
        required("antigravity", executable=True)
        required("resources/bin/language_server", executable=True)
        with required("resources/app.asar").open("rb") as f:
            # Verify that the ASAR package metadata still identifies a release.
            try:
                _, size, _, length = struct.unpack("<IIII", f.read(16))
                info = json.loads(f.read(min(length, 16_000_000)))["files"]["package.json"]
                f.seek(8 + size + int(info["offset"]))
                if not json.loads(f.read(min(info["size"], 1_000_000)))["version"]:
                    raise ValueError("missing Hub version")
            except (KeyError, TypeError, OverflowError, struct.error) as exc:
                raise ValueError("invalid Hub package metadata") from exc
    else:
        raise ValueError(f"unknown Antigravity bundle {kind}")


def publish(staging: Path, dest: Path) -> None:
    kind = {"antigravity": "Hub", "antigravity-ide": "IDE"}[dest.name]
    if staging.parent != dest.parent or not staging.name.startswith(dest.name + ".new."):
        raise ValueError("expected sibling staging directory")
    validate(staging, kind)
    if dest.is_symlink() or (dest.exists() and not dest.is_dir()):
        raise ValueError(f"unexpected install target {dest}")

    # Recheck after extraction in case the app opened during the update.
    target = dest.resolve()
    for exe in Path("/proc").glob("[0-9]*/exe"):
        try:
            path = exe.readlink()
        except OSError:
            continue
        if path.is_relative_to(target):
            raise ValueError(f"close Antigravity {kind} before updating")

    # One atomic operation leaves the live path intact even on interruption.
    # On a successful exchange the caller removes the old tree at staging.
    libc = ctypes.CDLL(None, use_errno=True)
    rename = getattr(libc, "renameat2", None)
    if rename is None:
        raise OSError("renameat2 unavailable")
    at_fdcwd, no_replace, exchange = -100, 1, 2
    flags = exchange if dest.exists() else no_replace
    if rename(at_fdcwd, os.fsencode(staging), at_fdcwd, os.fsencode(dest), flags):
        err = ctypes.get_errno()
        raise OSError(err, os.strerror(err))


if __name__ == "__main__":
    try:
        publish(Path(sys.argv[1]), Path(sys.argv[2]))
    except (ValueError, OSError, KeyError) as exc:
        sys.exit(f"Antigravity install refused: {exc}")
