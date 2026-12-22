"""Incremental terminal output, with a small index for paging through older rows."""

import re
from array import array

from update_stream import ANSI, plain_text

REPLAY_CONTROL = re.compile(rf"{ANSI.pattern}|[\r\033]")
CURSOR_UP = re.compile(r"\033\[(\d{0,6})A")
BLOCK = 128
# A single process may emit megabytes without a newline. Each saved segment has
# at most 4096 Unicode code points and never introduces an extra line break.
SEGMENT = 4096


class Transcript:
    """Keep recent rows editable for native redraws. Archive older rows in UTF-8 blocks."""

    def __init__(self, file):
        self.file = file
        self.offsets = array("Q", [0])
        self.recent = []
        self.pending = []
        self.partial_size = 0

    def store(self, text):
        data = text.encode()
        self.file.write(data)
        self.offsets.append(self.offsets[-1] + len(data))

    def archive(self, count):
        self.store("\n".join(self.recent[:count]) + "\n")
        del self.recent[:count]

    def spill(self, text):
        if self.recent:
            self.archive(len(self.recent))
        start = 0
        while len(text) - start > SEGMENT:
            self.store(text[start : start + SEGMENT])
            start += SEGMENT
        return text[start:]

    def partial(self, text):
        self.pending.append(text)
        self.partial_size += len(text)
        if self.partial_size > SEGMENT:
            rest = self.spill(clean("".join(self.pending)))
            self.pending = [rest]
            self.partial_size = len(rest)

    def write(self, text):
        if "\n" not in text:
            if text:
                self.partial(text)
            return
        parts = text.split("\n")
        tail = parts.pop()
        if self.pending:
            parts[0] = "".join(self.pending) + parts[0]
            self.pending.clear()
            self.partial_size = 0
        for line in parts:
            if "\033" in line or "\r" in line:
                # mise erases its previous frame before printing the next one.
                for count in CURSOR_UP.findall(line):
                    for _ in range(min(len(self.recent), int(count or 1))):
                        if not plain_text(self.recent[-1]).startswith("│"):
                            break
                        self.recent.pop()
                line = clean(line)
            if len(line) > SEGMENT:
                line = self.spill(line)
            self.recent.append(line)
            if len(self.recent) >= 2 * BLOCK:
                self.archive(BLOCK)
        if tail:
            self.partial(tail)

    def tail(self):
        pending = clean("".join(self.pending))
        return self.recent + ([pending] if pending else [])

    def block(self, index):
        start, end = self.offsets[index : index + 2]
        try:
            self.file.seek(start)
            return self.file.read(end - start).decode()
        finally:
            # The command may continue writing while the user reads an old page.
            self.file.seek(0, 2)

    def replay(self, output, limit=None, columns=120):
        """Only a live screen needs a window. The final shell transcript stays complete."""
        if limit is None:
            for index in range(len(self.offsets) - 1):
                output.write(self.block(index))
            if self.recent:
                output.write("\n".join(self.recent) + "\n")
            if self.pending:
                output.write(clean("".join(self.pending)))
        else:
            # Leave older text available to PgUp without flooding the terminal,
            # even when a single line spans thousands of screen rows.
            budget = max(SEGMENT, limit * (columns + 24))
            rows = self.recent[-limit:]
            text = ("\n".join(rows) + "\n" if rows else "") + clean("".join(self.pending))
            needed = limit - len(rows)
            index = len(self.offsets) - 1
            while needed and index and len(text) < budget:
                index -= 1
                block = self.block(index)
                count = block.count("\n")
                if count > needed:
                    block = "\n".join(block.split("\n")[-needed - 1 :])
                text = block + text
                needed = max(0, needed - count)
            output.write(text[-budget:])


def clean(line):
    """Keep SGR colors, never replay old cursor movements on the new screen."""
    return REPLAY_CONTROL.sub(lambda m: m[0] if m[0].endswith("m") else "", line)


class LogPages:
    """Freeze the current tail. Previous blocks are already immutable on disk."""

    def __init__(self, log, width):
        self.log = log
        self.width = width
        self.last = len(log.offsets) - 1
        self.tail = log.tail()
        self.index = self.last
        self.rows = self.load(self.index)
        self.top = len(self.rows)

    def load(self, index):
        lines = (
            self.tail
            if index == self.last
            else self.log.block(index).removesuffix("\n").split("\n")
        )
        rows = []
        for line in lines:
            text = plain_text(line).expandtabs(4)
            if len(text) <= self.width:
                rows.append(text)
            else:
                rows.extend(text[i : i + self.width] for i in range(0, len(text), self.width))
        return rows

    def move(self, offset, page):
        if offset is None:  # Home
            self.index = self.top = 0
            self.rows = self.load(0)
        else:
            self.top += offset
            while self.top < 0 and self.index:
                self.index -= 1
                self.rows = self.load(self.index)
                self.top += len(self.rows)
            self.top = max(0, self.top)
            while self.top >= len(self.rows) and self.index < self.last:
                self.top -= len(self.rows)
                self.index += 1
                self.rows = self.load(self.index)
        visible = self.rows[self.top : self.top + page]
        index = self.index
        at_end = self.top + page >= len(self.rows)
        while len(visible) < page and index < self.last:
            index += 1
            rows = self.load(index)
            at_end = len(rows) <= page - len(visible)
            visible.extend(rows[: page - len(visible)])
        if offset and offset > 0 and index == self.last and at_end:
            return None
        return visible
