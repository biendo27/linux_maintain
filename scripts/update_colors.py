"""One terminal palette for update-all. Keep data and width calculations plain."""

import os
import re

COLORS = {
    "section": "1;35",
    "task": "1;34",
    "ok": "32",
    "failed": "31",
    "notice": "33",
    "retry": "33",
    "skipped": "90",
}
MARKER = re.compile(
    r"^(?P<source>\s*(?:(?:mise|npm|pnpm|yarn)\s+)?)"
    r"(?:(?P<notice>W:|WARN(?:ING)?:?|\[WARN(?:ING)?\])"
    r"|(?P<failed>E:|ERR(?:OR)?[!:]?|FAILED:?|\[ERROR\]|✗)"
    r"|(?P<ok>✓))(?=\s|$)",
    re.IGNORECASE,
)


class TerminalColors:
    def __init__(self, output):
        self.enabled = (
            output.isatty() and "NO_COLOR" not in os.environ and os.getenv("TERM") != "dumb"
        )
        self.rail = self.paint("│", "task") + "  "

    def paint(self, text, role):
        return f"\033[{COLORS[role]}m{text}\033[0m" if self.enabled else text

    def detail(self, text, role=None):
        if role:
            return self.rail + self.paint(text, role)
        if self.enabled and (match := MARKER.match(text)):
            mark = match.lastgroup
            text = match["source"] + self.paint(match[mark], mark) + text[match.end() :]
        return self.rail + text

    def reference(self, text):
        # Apply color only after wrapping the plain summary row.
        return re.sub(
            r"^(\s*)(#\d+)(?=\s|$)", lambda m: m[1] + self.paint(m[2], "task"), text, count=1
        )
