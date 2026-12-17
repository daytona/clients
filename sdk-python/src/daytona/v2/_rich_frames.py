# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Rejoins the interpreter's rich payloads that the sandbox splits across log frames.

The sandbox writes each ``display``, ``execute_result`` and ``error`` payload
as one JSON object, and splits one larger than a log frame into consecutive
frames of the same channel. Read frame by frame, such a payload is never valid
JSON. :class:`RichFrameJoiner` puts the pieces of each channel back together:
a payload is complete once its outermost object closes (brackets inside JSON
strings do not count). A frame that does not start an object while nothing on
its channel is pending (a whole non-object value, or the tail of a payload
whose head the log no longer holds) passes through on its own. The consumer
decodes every payload it gets; one that is not valid JSON was cut short or is
unreadable.
"""

from __future__ import annotations

import re
import warnings

RICH_CHANNELS = frozenset({"display", "execute_result", "error"})

_HEAD = re.compile(r"[ \t\r\n]*\{")
_OUTSIDE_STRING = re.compile(r'["{}\[\]]')
_INSIDE_STRING = re.compile(r'["\\]')


class _Pending:
    __slots__ = ("depth", "escape", "in_string", "parts")

    def __init__(self) -> None:
        self.parts: list[str] = []
        self.depth = 0
        self.in_string = False
        self.escape = False

    def feed(self, data: str) -> bool:
        """Scan ``data``; ``True`` once the outermost value has closed (the
        payload ends here: anything after the close makes it invalid JSON,
        which the consumer's decode reports)."""
        self.parts.append(data)
        position = 0
        while position < len(data):
            if self.in_string:
                if self.escape:
                    self.escape = False
                    position += 1
                    continue
                match = _INSIDE_STRING.search(data, position)
                if match is None:
                    return False
                if match.group() == "\\":
                    self.escape = True
                else:
                    self.in_string = False
                position = match.end()
                continue
            match = _OUTSIDE_STRING.search(data, position)
            if match is None:
                return False
            token = match.group()
            if token == '"':
                self.in_string = True
            elif token in "{[":
                self.depth += 1
            else:
                self.depth -= 1
                if self.depth <= 0:
                    return True
            position = match.end()
        return False


class RichFrameJoiner:
    """Joins the frames of each rich channel into whole payloads, in the order
    they complete."""

    def __init__(self) -> None:
        self._pending: dict[str, _Pending] = {}

    def push(self, channel: str, data: str) -> list[tuple[str, str]]:
        """Add one frame of a rich channel; returns the payloads it completes."""
        pending = self._pending.get(channel)
        if pending is None:
            if not data:
                return []
            if _HEAD.match(data) is None:
                return [(channel, data)]
            pending = _Pending()
            self._pending[channel] = pending
        if not pending.feed(data):
            return []
        del self._pending[channel]
        return [(channel, "".join(pending.parts))]

    def flush(self) -> list[tuple[str, str]]:
        """The payloads still incomplete (the log ended, or lost frames)."""
        flushed = [(channel, "".join(pending.parts)) for channel, pending in self._pending.items()]
        self._pending.clear()
        return flushed


def dropped_payload_message(channel: str, payload: str, process_id: str) -> str:
    """The warning for a rich payload that is not valid JSON (the same text in every SDK)."""
    size = len(payload.encode("utf-8", "surrogatepass"))
    return (
        f"interpreter output dropped: a {channel} payload of {size} bytes from process {process_id} "
        "is not valid JSON (cut short or unreadable)"
    )


def warn_dropped_payload(channel: str, payload: str, process_id: str) -> None:
    warnings.warn(dropped_payload_message(channel, payload, process_id), RuntimeWarning, stacklevel=3)
