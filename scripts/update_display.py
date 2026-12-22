"""Separate dashboard and live log views on the terminal's alternate screen."""

import os
import re
import select
import shutil
import sys
import tempfile
import termios
import threading
import time
import tty
import unicodedata
from contextlib import ExitStack, contextmanager

from update_transcript import LogPages, Transcript

RESET_VIEW = "\033[?2026l\033[0m\033[?25h\033[H\033[2J"
KEYS = re.compile(rb"[vV]|\x1b\[(?:[56]~|[ABHF])")


def fit(text, width):
    result = []
    for char in text:
        if not char.isprintable():
            continue
        width -= 2 if unicodedata.east_asian_width(char) in ("W", "F") else 1
        if width < 1:
            return "".join(result) + "…"
        result.append(char)
    return "".join(result)


class Progress:
    def __init__(self, run, stages):
        self.run = run
        self.stages = stages
        self.finished = {}
        self.current = None
        self.lines = 0
        self.backlog = None
        self.transient = ""
        self.in_screen = False
        self.scroll = None
        self.tty = sys.stdout.isatty() and os.getenv("TERM") != "dumb"
        self.fd = None
        self.paused = False
        self.stop = threading.Event()
        if not self.tty:
            return
        with ExitStack() as resources:
            try:
                if sys.stdin.isatty() and os.tcgetpgrp(sys.stdin.fileno()) == os.getpgrp():
                    self.fd = sys.stdin.fileno()
                    self.attrs = termios.tcgetattr(self.fd)
                    tty.setcbreak(self.fd, termios.TCSANOW)
            except (AttributeError, ValueError, OSError, termios.error):
                self.fd = None
            if self.fd is not None:
                resources.callback(termios.tcsetattr, self.fd, termios.TCSANOW, self.attrs)
                # Rebuild either view without appending to the user's shell scrollback.
                file = resources.enter_context(tempfile.SpooledTemporaryFile(max_size=1024 * 1024))
                self.backlog = Transcript(file)
                self.wake, self.wakeup = os.pipe()
                resources.callback(os.close, self.wake)
                resources.callback(os.close, self.wakeup)
                resources.callback(self.leave_screen)
                self.enter_screen()
            self.thread = threading.Thread(target=self.tick, daemon=True)
            self.thread.start()
            self.resources = resources.pop_all()

    def isatty(self):
        return self.tty

    def write(self, text):
        if self.stop.is_set():
            return sys.stdout.write(text)
        if self.backlog is not None:
            try:
                self.backlog.write(text)
            except OSError:
                # An unavailable temporary filesystem must never abort a package transaction.
                self.backlog = None
        if self.run.verbose and self.scroll is None:
            return sys.stdout.write(text)
        return len(text)

    def flush(self):
        if self.run.verbose or self.stop.is_set():
            sys.stdout.flush()

    def progress(self, text):
        """A single replaceable row, excluded from the verbose backlog."""
        if self.run.verbose and not self.tty and self.transient and not text:
            print(self.run.colors.detail(self.transient), flush=True)
        self.transient = text
        if self.tty and self.run.verbose and self.scroll is None:
            self.clear()
            width = shutil.get_terminal_size().columns - 4
            if text and width > 0:
                print(self.run.colors.detail(fit(text, width)), flush=True)
                self.lines = 1

    def clear(self):
        if self.lines:
            sys.stdout.write(f"\r\033[{self.lines}A\033[J")
            self.lines = 0
            sys.stdout.flush()

    def enter_screen(self):
        self.in_screen = True
        sys.stdout.write("\033[?1049h")
        self.redraw()

    def leave_screen(self):
        if self.in_screen:
            self.in_screen = False
            self.lines = 0
            sys.stdout.write("\033[?2026l\033[0m\033[?25h\033[?1049l")
            sys.stdout.flush()

    def close(self):
        self.stop.set()
        if self.tty:
            with self.resources:
                if self.fd is not None:
                    os.write(self.wakeup, b"x")
                self.thread.join()
                self.clear()
                if self.in_screen:
                    self.leave_screen()
                    # Keep only the selected output on the shell's original screen.
                    if self.run.verbose:
                        self.replay()

    @contextmanager
    def pause(self):
        """Give the terminal back to sudo and explicit cleanup confirmation."""
        with self.run.output_lock:
            self.paused = True
            self.clear()
            if self.fd is not None:
                self.leave_screen()
                termios.tcsetattr(self.fd, termios.TCSANOW, self.attrs)
        try:
            yield
        finally:
            with self.run.output_lock:
                if self.fd is not None:
                    tty.setcbreak(self.fd, termios.TCSANOW)
                    self.enter_screen()
                self.paused = False

    def toggle(self):
        self.run.verbose = not self.run.verbose
        self.redraw()

    def redraw(self):
        self.scroll = None
        self.lines = 0
        if self.in_screen:
            sys.stdout.write(RESET_VIEW)
        if self.run.verbose:
            print("━━ Live log · [v] progress · PgUp scroll")
            self.replay()
            self.progress(self.transient)
        elif self.in_screen:
            self.render()
        sys.stdout.flush()

    def replay(self):
        if self.backlog is not None:
            try:
                if self.in_screen:
                    cols, height = shutil.get_terminal_size()
                    self.backlog.replay(sys.stdout, 2 * max(1, height), cols)
                else:
                    self.backlog.replay(sys.stdout)
            except OSError:
                self.backlog = None
        if self.backlog is None:
            print("Live replay unavailable. Check maintain --history after this run.")

    def navigate(self, key):
        """The alternate screen has no shell scrollback. Freeze just the viewed page."""
        if not self.run.verbose or self.backlog is None:
            return
        if key == b"\033[F":
            if self.scroll is not None:
                self.redraw()
            return
        cols, height = shutil.get_terminal_size()
        width, page = max(1, cols - 1), max(1, height - 2)
        moves = {b"\033[A": -1, b"\033[B": 1, b"\033[5~": -page, b"\033[6~": page}
        offset = moves.get(key)
        try:
            if self.scroll is None or self.scroll.width != width:
                if offset is not None and offset > 0:
                    self.redraw()
                    return
                self.scroll = LogPages(self.backlog, width)
                if offset is not None:
                    offset -= page
            rows = self.scroll.move(offset, page)
        except OSError:
            self.backlog = None
            rows = None
        if rows is None:
            self.redraw()
            return
        self.lines = 0
        title = "━━ Log · PgUp/PgDn scroll · End live · [v] progress"
        print(RESET_VIEW + fit(title, width))
        print("\n".join(rows), flush=True)

    def tick(self):
        while not self.stop.is_set():
            if self.fd is None or self.paused:
                if self.stop.wait(0.16):
                    return
            else:
                # Wake on a key immediately, independent of the dashboard refresh rate.
                ready, _, _ = select.select([self.fd, self.wake], [], [], 0.16)
                if self.wake in ready:
                    return
            with self.run.output_lock:
                if self.paused:
                    continue
                if self.fd is not None and select.select([self.fd], [], [], 0)[0]:
                    for key in KEYS.findall(os.read(self.fd, 64)):
                        if key in (b"v", b"V"):
                            self.toggle()
                        else:
                            self.navigate(key)
                elif not self.run.verbose:
                    self.render()

    def render(self):
        run = self.run
        width, height = shutil.get_terminal_size()
        width = min(90, width - 2)
        if width < 20 or height < 5:
            self.clear()
            return
        now = time.monotonic()
        duration = int(now - run.started)
        stage = self.current or "Setup"
        label = next(iter(run.opened), None)
        active = label or self.current or "Checking environment…"
        if label:
            active = f"{run.number(label)} {label} · {now - run.opened[label]:.0f}s"
        counter = ""
        if stage in self.stages:
            counter = f"{self.stages.index(stage) + 1}/{len(self.stages)} "
        line = f"Maintain  ·  {counter}{stage}  ·  {duration // 60}m {duration % 60:02d}s"
        rows = [(line, "section")]
        if height >= len(self.stages) + 5 and width >= 42:
            for name in self.stages:
                if name in self.finished:
                    icon, note, role = self.finished[name]
                elif name == stage:
                    icon, note, role = "›", "Running", "task"
                else:
                    icon, note, role = "·", "Waiting", "skipped"
                rows.append((f" {icon}  {name:<17} {note}", role))
        spin = "⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏"[int(now * 6) % 10]
        rows.append((f" {spin}  {active}", "task"))
        if self.fd is not None:
            rows.append(("    [v] Live log   Ctrl+C Cancel", "skipped"))
        self.clear()
        print("\n".join(run.colors.paint(fit(row, width), role) for row, role in rows), flush=True)
        self.lines = len(rows)

    def complete(self, name):
        with self.run.output_lock:
            items = [s for s in self.run.steps.values() if s.get("group") == name]
            if not items:
                result = ("·", "Nothing due", "skipped")
            else:
                failures = sum(t["status"] == "failed" for t in items)
                notices = sum(t["status"] in ("notice", "retry") for t in items)
                skipped = sum(t["status"] == "skipped" for t in items)
                note = "1 step" if len(items) == 1 else f"{len(items)} steps"
                if failures:
                    result = ("×", f"{note} · {failures} failed", "failed")
                elif notices:
                    result = ("!", f"{note} · {notices} to review", "notice")
                elif skipped == len(items):
                    result = ("–", "Skipped", "skipped")
                else:
                    result = ("✓", note + (f" · {skipped} skipped" if skipped else ""), "ok")
            self.finished[name] = result
