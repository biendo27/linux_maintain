"""Execution and local-only reporting for the update-all Zsh function."""

import codecs
import errno
import fcntl
import json
import os
import re
import selectors
import shutil
import signal
import subprocess as sp
import sys
import tempfile
import termios
import threading
import time
import tty
from contextlib import contextmanager
from datetime import UTC, datetime
from email.utils import parsedate_to_datetime
from pathlib import Path

import update_npm
from update_colors import TerminalColors
from update_display import Progress
from update_logs import RunLogs, prune_logs
from update_mise import inventory, report_versions
from update_report import app_result, failure, show_summary
from update_stream import CommandStream, FlatpakStream, TerminalStream, plain_text

HOME = Path.home()
SCRIPTS = Path(__file__).resolve().parent
STATE = Path(os.environ.get("XDG_STATE_HOME") or HOME / ".local/state") / "update-all"
PYTHON = ["/usr/bin/python3", "-IB"]
ENV = dict(
    os.environ,
    AK_NO_AUTO_UPDATE="1",
    DO_NOT_TRACK="1",
    DISABLE_TELEMETRY="1",
    DOTNET_CLI_TELEMETRY_OPTOUT="1",
    DART_SUPPRESS_ANALYTICS="true",
    FLUTTER_SUPPRESS_ANALYTICS="true",
    MISE_TELEMETRY="0",
    npm_config_update_notifier="false",
    PYTHONUNBUFFERED="1",
)
for key in ("AGENTKIT_KITS_DIR", "AGENTKIT_REGISTRY_URL"):
    ENV.pop(key, None)
TIMEOUT = 124
TRANSIENT = re.compile(
    r"temporary failure|temporary error|timeout was reached|timed out|connection (?:reset|refused)|"
    r"could not resolve|network is unreachable|name resolution|network request failed|"
    r"ECONNRESET|ETIMEDOUT|EAI_AGAIN|TLS handshake timeout|curl: \((?:5|6|7|18|28|52|55|56)\)|"
    r"(?:HTTP(?:/\S+)?|error|status|code|returned error)\s*[:=]?\s*(?:408|429|50[0234])\b|"
    r"too many requests|rate limit exceeded",
    re.IGNORECASE,
)
PERMANENT = re.compile(
    r"unauthorized|authentication failed|invalid (?:credential|config)|forbidden|permission denied|"
    r"certificate verify failed|payment required|signature (?:failed|invalid)|hash mismatch|"
    r"login required|no space left|could not get lock|requires login",
    re.IGNORECASE,
)


def retry_delay(output, attempt):
    if PERMANENT.search(output) or not TRANSIENT.search(output):
        return None
    header = re.search(r"(?im)^\s*retry-after:\s*([^\r\n]+)", output)
    if not header:
        return 2 ** (attempt + 1)
    value = header[1].strip()
    try:
        delay = (
            int(value)
            if value.isdecimal()
            else int(parsedate_to_datetime(value).timestamp() - time.time()) + 1
        )
        return max(1, delay) if delay <= 90 else None
    except (ValueError, TypeError, OverflowError):
        return None


def probe(cmd, seconds=15, cwd=HOME, *, env=ENV):
    """Quiet bounded read. Preserve the distinction between empty and failed."""
    try:
        proc = sp.run(
            ["/usr/bin/timeout", "-k", "5", str(seconds), *cmd],
            stdin=sp.DEVNULL,
            stdout=sp.PIPE,
            stderr=sp.DEVNULL,
            check=False,
            text=True,
            errors="replace",
            cwd=cwd,
            env=env,
        )
        if not proc.returncode:
            return proc.stdout.strip()
    except OSError:
        pass
    return None


def stop(proc):
    # SIGINT lets a transactional helper finish its rollback first.
    for sig, grace in ((signal.SIGINT, 45), (signal.SIGTERM, 10), (signal.SIGKILL, 5)):
        try:
            os.killpg(proc.pid, sig)
            proc.wait(grace)
            return
        except ProcessLookupError:
            return
        except sp.TimeoutExpired:
            pass


@contextmanager
def mise_terminal():
    """Give mise a real TTY with room for the three-column log gutter."""
    master, slave = os.openpty()
    with (
        os.fdopen(master, "rb", buffering=0) as reader,
        os.fdopen(slave, "wb", buffering=0) as writer,
    ):
        tty.setraw(slave)

        def resize(*_):
            columns, lines = shutil.get_terminal_size()
            termios.tcsetwinsize(master, (lines, max(1, columns - 3)))

        resize()
        previous = signal.signal(signal.SIGWINCH, resize)
        try:
            yield reader, writer
        finally:
            signal.signal(signal.SIGWINCH, previous)


def execute(cmd, seconds, cwd=HOME, *, visible=True, capture=None):
    """Stream optional output independently of the bounded tail used for classification."""
    try:
        if (
            (visible or capture is not None)
            and Path(cmd[0]).name == "mise"
            and cmd[1:2] == ["upgrade"]
            and sys.stdout.isatty()
            and sys.stderr.isatty()
        ):
            with mise_terminal() as terminal:
                return stream_command(cmd, seconds, cwd, visible, terminal, capture)
        return stream_command(cmd, seconds, cwd, visible, capture=capture)
    except OSError as exc:
        return 127, f"Cannot launch {cmd[0]}: {exc.strerror}"


def stream_command(cmd, seconds, cwd, visible, terminal=None, capture=None):
    tail = b""
    proc = sp.Popen(
        cmd,
        env=ENV,
        cwd=cwd,
        stdin=sp.DEVNULL,
        stdout=terminal[1] if terminal else sp.PIPE,
        stderr=sp.STDOUT,
        process_group=0,
    )
    if terminal:
        reader, writer = terminal
        writer.close()
        stream = TerminalStream() if visible else None
    else:
        reader = proc.stdout
        stream = CommandStream() if visible else None
    deadline = time.monotonic() + seconds
    with proc, selectors.DefaultSelector() as selector:
        selector.register(reader, selectors.EVENT_READ)
        try:
            while time.monotonic() < deadline:
                if not selector.select(0.3):
                    if proc.poll() is not None:
                        break
                    continue
                try:
                    chunk = os.read(reader.fileno(), 32768)
                except OSError as exc:
                    # Linux reports end of the slave TTY as EIO.
                    if terminal and exc.errno == errno.EIO:
                        break
                    raise
                if not chunk:
                    break
                if capture:
                    capture(chunk)
                if stream:
                    stream.write(chunk)
                tail = (tail + chunk)[-65536:]
            code = proc.wait(max(0, deadline - time.monotonic()))
        except sp.TimeoutExpired:
            stop(proc)
            code = TIMEOUT
        except BaseException:
            stop(proc)
            raise
        finally:
            if stream:
                stream.finish()
    output = tail.decode(errors="replace")
    return code, plain_text(output) if terminal else output


def atomic_json(path, obj):
    with tempfile.NamedTemporaryFile("w", dir=path.parent, delete=False) as f:
        tmp = Path(f.name)
        try:
            json.dump(obj, f, indent=2, ensure_ascii=False)
            f.write("\n")
            f.flush()
            os.replace(tmp, path)
        finally:
            tmp.unlink(missing_ok=True)


def load_json(path, default):
    try:
        data = json.loads(path.read_bytes())
        return data if type(data) is type(default) else default
    except (OSError, ValueError):
        return default


def lock_run():
    STATE.mkdir(parents=True, exist_ok=True, mode=0o700)
    fd = (STATE / "run.lock").open("a")
    try:
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        fd.close()
        return None
    return fd


class Run:
    def __init__(self, mode="auto", *, preview=False):
        self.mode = mode
        self.verbose = True
        self.ui = None
        self.group = "Setup"
        self.tails = {}
        self.logs = None
        self.log_error = None
        self.started = time.monotonic()
        self.steps = {}
        self.details = {}
        self.labels = {}
        self.deferred = []
        self.schedule_lock = threading.Lock()
        self.output_lock = threading.RLock()
        self.numbers = {}
        self.opened = {}
        self.exit_code = None
        self.dates = load_json(STATE / "schedule.json", {})
        self.summary = {
            "started": datetime.now(UTC).isoformat(timespec="seconds"),
            "mode": mode,
            "steps": self.steps,
        }
        self.colors = TerminalColors(sys.stdout)
        if not preview:
            try:
                self.logs = RunLogs(STATE)
                self.summary["log_id"] = self.logs.log_id
            except OSError as exc:
                self.log_error = str(exc)

    def start(self, stages, verbose):
        self.verbose = verbose
        self.ui = Progress(self, stages)

    @contextmanager
    def pause(self):
        if self.ui:
            with self.ui.pause():
                yield
        else:
            yield

    def _save(self, action, *args):
        if self.logs and not self.log_error:
            try:
                getattr(self.logs, action)(*args)
            except OSError as exc:
                self.log_error = str(exc)

    def prompt(self, text):
        print(text, flush=True)

    def detail(self, text, role=None, *, step=None):
        with self.output_lock:
            current = step or next(iter(self.opened), None)
            if current:
                self._save("write", self.numbers[current], text + "\n")
            print(self.colors.detail(text, role), file=self.ui, flush=True)

    def heading(self, label):
        width = min(78, shutil.get_terminal_size().columns - 1)
        title = f"━━ {label} ".ljust(width, "━")
        with self.output_lock:
            print("\n" + self.colors.paint(title, "section"), file=self.ui, flush=True)

    def number(self, name):
        with self.output_lock:
            number = self.numbers.setdefault(name, len(self.numbers) + 1)
            return f"#{number:02d}"

    def begin(self, name):
        with self.output_lock:
            if name in self.opened:
                return
            self.opened[name] = time.monotonic()
            label = self.labels.get(name, name)
            row = f"╭─ {self.number(name)}  {label}"
            print(self.colors.paint(row, "task"), file=self.ui, flush=True)

    def fail_active(self, fallback, detail, **metrics):
        # Attribute exceptions to the step the user just saw on screen.
        self.record(next(iter(self.opened), fallback), "failed", detail, **metrics)

    def due(self, key, days):
        if self.mode == "full" or (self.mode == "update" and key.startswith("app-")):
            return True
        stamp = self.dates.get(key)
        return not isinstance(stamp, (int, float)) or not 0 <= time.time() - stamp < days * 86400

    def done(self, key):
        with self.schedule_lock:
            self.dates[key] = int(time.time())
            atomic_json(STATE / "schedule.json", self.dates)

    def description(self, name, *, styled=False):
        # Project labels stay out of the history index.
        label = self.labels.get(name, name)
        if styled:
            label = self.colors.paint(label, "task")
        detail = self.details.get(name, "")
        if "\n" in detail:
            return label + "\n" + detail
        return label + (f" · {detail}" if detail else "")

    def record(self, name, status, detail="", **metrics):
        # Parallel release checks only write completed results, one at a time.
        with self.output_lock:
            number = self.number(name)
            opened = self.opened.pop(name, None)
            if opened is not None:
                metrics.setdefault("seconds", round(time.monotonic() - opened, 1))
            if metrics.get("reason") == "upgraded":
                metrics["changed"] = True
            if name == "Mole update" and (v := self.summary.get("mole")):
                metrics["changed"] = v["before"] != v["after"]
            if name == "mise tools" and (info := self.summary.get("mise")):
                metrics["changed"] = bool(info["changes"])
                if info["complete"] and not detail:
                    detail = f"{info['installed']} installed · {len(info['changes'])} changes"
            if name == "Codex agent models" and (agents := self.summary.get("codex_agents")):
                metrics["changed"] = bool(agents["upgraded"])
                detail = detail or f"{agents['verified']} verified · {agents['upgraded']} upgraded"
            if name == "Global packages · npm" and metrics.get("packages"):
                metrics["changed"] = any(metrics["packages"].values()) or metrics.get(
                    "changed", False
                )
                detail = ", ".join(f"{n} {key}" for key, n in metrics["packages"].items())
            group = self.steps.get(name, {}).get("group", self.group)
            self.steps[name] = dict(
                status=status, number=self.numbers[name], group=group, **metrics
            )
            lines = detail.splitlines() if metrics.get("components") else [detail]
            self.details[name] = "\n".join(" ".join(line.split()) for line in lines)
            sign = {
                "ok": "OK",
                "failed": "FAIL",
                "skipped": "SKIP",
                "notice": "NOTE",
                "retry": "WAIT",
            }[status]
            if status == "ok" and metrics.get("changed"):
                sign = "CHANGED"
            self._save("result", self.numbers[name], self.details[name])
            if self.ui and not self.verbose and (not self.ui.tty or status == "failed"):
                self.ui.clear()
                print(
                    f"{number} {self.colors.paint(sign, status):<8} {self.description(name)}",
                    flush=True,
                )
                if not self.ui.in_screen:
                    return status == "ok"
            tag = self.colors.paint(f"[{sign}]", status)
            timing = []
            if metrics.get("attempts", 1) > 1:
                timing.append(f"{metrics['attempts']} attempts")
            if "seconds" in metrics:
                timing.append(f"{metrics['seconds']:.1f}s")
            suffix = "  " + " · ".join(timing) if timing else ""
            if opened is None:
                header = f"   {self.colors.paint(number, 'task')}  {tag}"
                body = self.description(name, styled=True)
            else:
                header = self.colors.paint("╰─", "task") + " " + tag
                body = self.details[name]
                if metrics.get("components"):
                    body = ", ".join(metrics["components"]) + " failed"
            if metrics.get("reason") == "manual_update":
                body = body.partition(" · Manual update via ")[0] + " · manual update"
            print(header + ("  " + body if body else "") + suffix, file=self.ui, flush=True)
            return status == "ok"

    def _execute(self, name, cmd, seconds, cwd, visible):
        decoder = codecs.getincrementaldecoder("utf-8")(errors="replace")
        output = None
        if self.ui and visible:
            if name == "mise tools" and sys.stdout.isatty() and sys.stderr.isatty():
                output = TerminalStream(self.ui)
            elif name == "Flatpak":
                output = FlatpakStream(self.ui)
            else:
                output = CommandStream(self.ui)
        preview = []

        def receive(chunk):
            text = decoder.decode(chunk, final=not chunk)
            if name == "Mole preview":
                preview.append(text)
            self._save("write", self.numbers[name], text)
            if output:
                with self.output_lock:
                    output.write(chunk)

        try:
            code, tail = execute(
                cmd, seconds, cwd, visible=visible and not self.ui, capture=receive
            )
        finally:
            receive(b"")
            if output:
                with self.output_lock:
                    output.finish()
        tail = plain_text(tail)
        if name.startswith("Mole "):
            self.tails[name] = plain_text("".join(preview)) or tail
        return code, tail

    def step(
        self,
        name,
        cmd,
        seconds=300,
        *,
        cwd=HOME,
        retry=True,
        defer=False,
        attempt=0,
        schedule=None,
        visible=True,
        classify=False,
        verify_later=False,
        elapsed=0.0,
    ):
        start = time.monotonic()
        if visible:
            self.begin(name)
        if name == "mise tools":
            before = inventory(probe, ENV)
            displayed = set()
        self.number(name)
        npm = name in ("Global packages · npm", "Global packages") and shutil.which("npm")
        if npm and not hasattr(self, "_npm_before"):
            self._npm_before = update_npm.inventory(probe, ENV)
        while True:
            code, tail = self._execute(name, cmd, seconds, cwd, visible)
            wait = (
                retry_delay(tail, attempt)
                if code and retry and code not in (TIMEOUT, 126, 127, 130)
                else None
            )
            if name == "mise tools":
                displayed.update(" ".join(row.split()) for row in tail.splitlines() if "→" in row)
                if wait is None or attempt >= 3:
                    report_versions(self, before, inventory(probe, ENV), displayed, tail, code)
            if name == "Codex agent models":
                stats = re.search(r"Codex agents verified: (\d+), upgraded: (\d+)\s*$", tail)
                if stats:
                    self.summary["codex_agents"] = {
                        "verified": int(stats[1]),
                        "upgraded": int(stats[2]),
                    }
            duration = elapsed + time.monotonic() - start
            metrics = {"attempts": attempt + 1, "seconds": round(duration, 1)}
            if npm and (wait is None or attempt >= 3):
                after = update_npm.inventory(probe, ENV)
                if self._npm_before is None or after is None:
                    self.detail(
                        "Could not verify individual global npm versions", "notice", step=name
                    )
                else:
                    changes = update_npm.changes(self._npm_before, after)
                    metrics["changed"] = bool(changes)
                    for package, old, new in changes:
                        self.detail(
                            f"{package} · {old or 'not installed'} → {new or 'removed'}", step=name
                        )
                    if not changes:
                        self.detail("No top-level npm version changes observed", step=name)
            if not visible and tail:
                # Keep brief checks together even when they run in parallel.
                # Their normal result is already shown by record().
                extra = [
                    row
                    for row in tail.splitlines()
                    if code or re.search(r"(?i)\b(?:warn(?:ing)?|error|failed)\b", row)
                ]
                if extra and name != "Mole preview":
                    with self.output_lock:
                        label = self.labels.get(name, name)
                        row = self.colors.paint(f"   {self.number(name)}  {label}", "task")
                        print(row, file=self.ui)
                        for row in extra:
                            print(self.colors.detail(row), file=self.ui, flush=True)
            if code == 0:
                if verify_later:
                    return True
                status, detail, info = "ok", "", {}
                if classify:
                    status, detail, info = app_result(tail)
                elif name == "Global packages · npm":
                    counts = re.findall(r"\b(added|removed|changed) (\d{1,9}) packages?\b", tail)
                    if counts:
                        info["packages"] = {verb: int(count) for verb, count in counts}
                elif name == "Local Docker health" and re.fullmatch(r"[0-9.]+", tail.strip()):
                    detail = "server " + tail.strip()
                elif name == "Global packages · yarn" and "skip yarn global update" in tail:
                    status, detail, info = (
                        "skipped",
                        "Yarn Classic required",
                        {"reason": "yarn_modern"},
                    )
                if (
                    schedule
                    and status != "skipped"
                    and info.get("reason")
                    not in ("in_use", "state_changed", "check_only", "unknown_result")
                ):
                    self.done(schedule)
                return self.record(name, status, detail, **metrics, **info)
            if wait is None or attempt >= 3:
                detail, info = failure(name, code, tail, seconds)
                return self.record(name, "failed", detail, code=code, **metrics, **info)
            attempt += 1
            if defer and attempt == 3:
                self.deferred.append(
                    (
                        time.monotonic() + wait,
                        name,
                        cmd,
                        seconds,
                        {
                            "cwd": cwd,
                            "attempt": attempt,
                            "schedule": schedule,
                            "visible": visible,
                            "classify": classify,
                            "elapsed": duration,
                        },
                    )
                )
                return self.record(name, "retry", "final retry queued", **metrics)
            self.detail(
                f"↻ {name} · temporary network error · retry {attempt}/3 in {wait}s",
                "retry",
                step=name,
            )
            time.sleep(wait)

    def retry_later(self):
        if self.deferred:
            self.heading("Retry independent downloads")
        for when, name, cmd, seconds, options in self.deferred:
            time.sleep(max(0, when - time.monotonic()))
            self.step(name, cmd, seconds, **options)
        self.deferred.clear()

    def finish(self):
        if self.exit_code is not None:
            return self.exit_code
        if self.ui:
            self.ui.close()
        elapsed = int(time.monotonic() - self.started)
        for name in list(self.opened):
            self.record(name, "failed", "step ended without a result")
        for name, result in self.steps.items():
            if result["status"] == "retry":
                result.update(status="skipped", reason="retry_interrupted")
                self.details[name] = "interrupted before the final retry"
                self._save("result", self.numbers[name], self.details[name])

        def group_steps():
            return {
                k: [n for n, r in self.steps.items() if r["status"] == k]
                for k in ("ok", "failed", "skipped", "notice")
            }

        for label, task in (
            ("AgentKit", "AgentKit CLI"),
            ("Claude Code", "Claude Code update"),
            ("scrcpy", "scrcpy"),
            ("Mole", "Mole update"),
        ):
            if task in self.steps and label in self.summary.get("versions", {}):
                self.steps[task]["changed"] = True
        self._save("finish")
        if self.log_error:
            self.record("Step logs", "failed", self.log_error)
        groups = group_steps()
        self.summary.update(elapsed_s=elapsed, counts={k: len(v) for k, v in groups.items()})
        history = STATE / "history.json"
        try:
            previous = load_json(history, [])
            atomic_json(history, previous[-9:] + [self.summary])
            try:
                prune_logs(STATE, previous[:-9])
            except OSError as exc:
                print(f"Could not expire old step logs: {exc}", file=sys.stderr)
        except OSError as exc:
            self.record("Local history", "failed", exc.strerror or "could not write history")
            groups = group_steps()
            self.summary["counts"] = {k: len(v) for k, v in groups.items()}
            history = None
        failed = groups["failed"]
        msg = show_summary(self, groups)
        if history is not None:
            print(
                "\nView step log  ›  maintain --history"
                if self.ui
                else f"\nLocal history · {history}",
                flush=True,
            )
        self.exit_code = int(bool(failed))
        if os.environ.get("DBUS_SESSION_BUS_ADDRESS") and shutil.which("gdbus"):
            title = "Maintain" + (
                " · errors" if failed else " · needs attention" if groups["notice"] else ""
            )
            probe(
                [
                    "gdbus",
                    "call",
                    "--session",
                    "--dest",
                    "org.freedesktop.Notifications",
                    "--object-path",
                    "/org/freedesktop/Notifications",
                    "--method",
                    "org.freedesktop.Notifications.Notify",
                    "maintain",
                    "0",
                    "system-software-update",
                    title,
                    msg,
                    "[]",
                    "{}",
                    "8000",
                ],
                4,
            )
        return self.exit_code
