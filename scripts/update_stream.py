"""Frame command output without taking over the child process’s progress display."""

import codecs
import re
import sys

from update_colors import TerminalColors

# Forward terminal movement first so a redraw erases the previous rail too.
OSC = r"\033\][^\a\033]*(?:\a|\033\\)"
CSI = r"\033\[[0-?]*[ -/]*"
ANSI = re.compile(rf"{CSI}[@-~]|{OSC}")
MOVEMENT = re.compile(rf"(?:\r|{CSI}(?!m)[@-~]|{OSC})*")


def plain_text(text):
    return ANSI.sub("", text)


class TerminalStream:
    """Keep every native control sequence. Add a rail only at the start of a row."""

    def __init__(self, out=None):
        self.out = out if out is not None else sys.stdout
        self.rail = TerminalColors(self.out).rail
        self.decoder = codecs.getincrementaldecoder("utf-8")(errors="replace")
        self.pending = ""
        self.open_line = False

    def write(self, chunk):
        rows = (self.pending + self.decoder.decode(chunk)).split("\n")
        self.pending = ""
        for i, row in enumerate(rows):
            if i:
                self.out.write("\n" if self.open_line else self.rail.rstrip() + "\n")
                self.open_line = False
            if row and not self.open_line:
                pos = MOVEMENT.match(row).end()
                self.out.write(row[:pos])
                row = row[pos:]
                # An escape sequence may span two reads.
                if row.startswith("\033") and not ANSI.match(row) and i == len(rows) - 1:
                    self.pending = row
                    break
                if row:
                    self.out.write(self.rail)
                    self.open_line = True
            self.out.write(row)
        self.out.flush()

    def finish(self):
        self.out.write(self.pending + self.decoder.decode(b"", final=True))
        if self.open_line:
            self.out.write("\n")
        self.out.flush()


class CommandStream:
    def __init__(self, out=None):
        self.out = out if out is not None else sys.stdout
        self.colors = TerminalColors(self.out)
        self.decoder = codecs.getincrementaldecoder("utf-8")(errors="replace")
        self.open_line = False
        self.pending_cr = ""

    def write(self, chunk: bytes):
        self._render(self.decoder.decode(chunk))
        self.out.flush()

    def finish(self):
        self._render(self.decoder.decode(b"", final=True) + "\n")
        self.out.flush()

    def _render(self, text):
        # A carriage return and its newline can arrive in two separate reads.
        text = self.pending_cr + text
        self.pending_cr = "\r" if text.endswith("\r") else ""
        lines = text.removesuffix("\r").split("\n")
        for index, line in enumerate(lines):
            line = line.removesuffix("\r")
            if line:
                self.out.write(line if self.open_line else self.colors.detail(line))
                self.open_line = True
            if index < len(lines) - 1 and self.open_line:
                self.out.write("\n")
                self.open_line = False


# Flatpak writes one newline per progress sample when stdout is a pipe.
FLATPAK_PROGRESS = re.compile(
    r"(?:Updating|Installing|Uninstalling)(?: \d+/\d+)?(?:…|\.{3})|"
    r"[^:\t\n]+(?:…|\.{3})[\s\u2580-\u259f]*\d{1,3}\s*%(?:\s.*)?"
)


class FlatpakStream(CommandStream):
    """Keep table rows, diagnostics and results separate from the moving bar."""

    def __init__(self, ui):
        super().__init__(ui)
        self.pending = ""

    def _render(self, text):
        rows = (self.pending + text).split("\n")
        self.pending = rows.pop()
        for row in rows:
            line = plain_text(row).strip()
            if FLATPAK_PROGRESS.fullmatch(line):
                self.out.progress(line)
            else:
                self.out.progress("")
                super()._render(row + "\n")

    def finish(self):
        super().finish()
        self.out.progress("")
