"""Private, line-oriented maintenance logs scoped to retained history entries."""

import os
import re
import stat
import threading
import uuid
from contextlib import contextmanager
from pathlib import Path

from update_stream import plain_text

HOME = str(Path.home())
SECRET_KEY = (
    r"""(?:token|password|passwd|secret|api[_-]?key|access[_-]?key|"""
    r"""authorization|cookie|_auth|credential|signature|proxy[_-]?auth)["']?[ \t]*[:=][ \t]*"""
)
SECRET_ARG = r"--(?:token|password|api-key|secret)[ \t]+|\b(?:bearer|basic)[ \t]+"
# Every match contains a marker. Skip the expensive prefix scan on ordinary output.
SECRET_MARKER = re.compile(rf"(?ix){SECRET_KEY}|{SECRET_ARG}")
SECRET = re.compile(rf"(?ix)(\b[\w.-]{{0,128}}{SECRET_KEY}|{SECRET_ARG})[^\n]*")
TOKEN = re.compile(
    r"(?:npm_|gh[pousr]_|github_pat_|sk-|glpat-|xox[baprs]-)[\w-]{10,}|eyJ[\w-]+\.[\w-]+\.[\w-]+"
)
LOG_ID = re.compile(r"[0-9a-f]{12}4[0-9a-f]{3}[89ab][0-9a-f]{15}")


def sanitize(text):
    text = plain_text(text).replace("\r\n", "\n").replace("\r", "\n")
    text = re.sub(r"[\x00-\x08\x0b-\x1f\x7f-\x9f]", "", text)
    if HOME != "/":
        text = text.replace(HOME, "~")
    text = re.sub(r"/(?:home|Users)/[^/\s]+", "~", text)
    text = re.sub(r"(://)[^\s/]+@", r"\1[redacted]@", text)
    text = re.sub(r"\?[^?\s]*=[^\s]*", "?[redacted]", text)
    if SECRET_MARKER.search(text):
        text = SECRET.sub(r"\1[redacted]", text)
    return TOKEN.sub("[redacted]", text)


@contextmanager
def _directory(path, parent=None):
    fd = os.open(path, os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=parent)
    try:
        if os.fstat(fd).st_uid != os.getuid():
            raise PermissionError("Unexpected log owner")
        yield fd
    finally:
        os.close(fd)


class RunLogs:
    def __init__(self, state: Path):
        self.root = state / "logs"
        self.root.mkdir(mode=0o700, parents=True, exist_ok=True)
        self.log_id = uuid.uuid4().hex
        self.pending = {}
        self.lock = threading.Lock()
        with _directory(self.root) as root:
            os.fchmod(root, 0o700)
            os.mkdir(self.log_id, mode=0o700, dir_fd=root)

    def _save(self, number, suffix, text):
        name = f"{number:d}.{suffix}"
        flags = os.O_WRONLY | os.O_CREAT | os.O_NOFOLLOW | os.O_NONBLOCK | os.O_APPEND
        with _directory(self.root) as root, _directory(self.log_id, root) as folder:
            fd = os.open(name, flags, 0o600, dir_fd=folder)
            with os.fdopen(fd, "a", encoding="utf-8", errors="replace") as out:
                meta = os.fstat(fd)
                if (
                    not stat.S_ISREG(meta.st_mode)
                    or meta.st_nlink != 1
                    or meta.st_uid != os.getuid()
                ):
                    raise PermissionError("Unexpected log file")
                if suffix == "result":
                    out.truncate(0)
                out.write(sanitize(text))

    def write(self, number: int, text: str):
        with self.lock:
            data = self.pending.get(number, "") + text
            # Keep a trailing CR until we know whether it belongs to CRLF.
            end = max(data.rfind("\n"), data.rfind("\r", 0, -1)) + 1
            if end:
                self._save(number, "log", data[:end])
            self.pending[number] = data[end:]

    def _flush(self, number):
        tail = self.pending.pop(number, "")
        self._save(number, "log", tail)

    def result(self, number: int, detail: str):
        with self.lock:
            self._flush(number)
            self._save(number, "result", detail.rstrip("\r\n") + "\n")

    def finish(self):
        with self.lock:
            for number in list(self.pending):
                self._flush(number)


def prune_logs(state: Path, expired_records):
    root_path = state / "logs"
    if root_path.is_symlink() or not root_path.exists():
        return
    with _directory(root_path) as root:
        for record in expired_records:
            log_id = record.get("log_id") if isinstance(record, dict) else None
            if not isinstance(log_id, str) or not LOG_ID.fullmatch(log_id):
                continue
            try:
                with _directory(log_id, root) as folder:
                    files = os.listdir(folder)
                    if not all(
                        re.fullmatch(r"[0-9]+\.(log|result)", name)
                        and stat.S_ISREG(
                            os.stat(name, dir_fd=folder, follow_symlinks=False).st_mode
                        )
                        for name in files
                    ):
                        continue
                    for name in files:
                        os.unlink(name, dir_fd=folder)
                os.rmdir(log_id, dir_fd=root)
            except (FileNotFoundError, NotADirectoryError):
                continue
