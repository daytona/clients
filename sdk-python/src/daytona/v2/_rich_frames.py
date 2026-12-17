# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Rejoins the interpreter's rich payloads that the sandbox splits across log frames.

The sandbox writes each ``display``, ``execute_result`` and ``error`` payload
as one compact JSON object, and splits one larger than a log frame into
consecutive frames of the same channel. Read frame by frame, such a payload is
never valid JSON. :class:`RichFrameJoiner` puts the pieces of each channel
back together: a frame that starts an object (``{"`` or ``{}``, JSON
whitespace allowed) opens a payload, which is complete once its outermost
object closes (brackets inside JSON strings do not count). Any other frame
while nothing on its channel is open passes through on its own. The consumer
decodes every payload it gets; one that is not an output object was cut short
or is unreadable.

A log read from its start is in step with the payloads: its first frame on a
channel starts one. After a gap (the log's head was removed by retention:
:meth:`gap`), a channel is out of step until a payload completes on it: a
surviving frame may be the tail of a payload whose head is gone, and a tail
can begin at a nested object. Each frame that starts an object is then a
candidate, and the oldest candidate that closes at the end of a frame as valid
JSON puts the channel back in step; the frames before it are one dropped
payload. A payload that closes before the end of its frame, or grows past
:data:`MAX_PAYLOAD_BYTES` (twice the largest output the sandbox writes), is
dropped too, and leaves its channel out of step.
"""

from __future__ import annotations

import re
import warnings

from ._core import loads_json
from .errors import DaytonaError

RICH_CHANNELS = frozenset({"display", "execute_result", "error"})

MAX_PAYLOAD_BYTES = 32 * 1024 * 1024

_HEAD = re.compile(r'[ \t\r\n]*\{[ \t\r\n]*(?:["}]|$)')
_JSON_WHITESPACE = " \t\r\n"
_OUTSIDE_STRING = re.compile(r'["{}\[\]]')
_INSIDE_STRING = re.compile(r'["\\]')


def _byte_length(data: str) -> int:
    return len(data) if data.isascii() else len(data.encode("utf-8", "surrogatepass"))


def _ends_frame(data: str, end: int) -> bool:
    """Whether a value closed at ``end`` ends the frame: a payload is never
    followed by anything else in its last frame."""
    return not data[end:].strip(_JSON_WHITESPACE)


def _is_json(payload: str) -> bool:
    try:
        loads_json(payload, "interpreter output")
    except ValueError:
        return False
    except DaytonaError:
        return True  # JSON nested too deeply, which the consumer's decode refuses
    return True


class _Candidate:
    """The scan of one possible payload, from the frame at ``start``."""

    __slots__ = ("depth", "escape", "in_string", "size", "start")

    def __init__(self, start: int) -> None:
        self.start = start
        self.size = 0
        self.depth = 0
        self.in_string = False
        self.escape = False

    def feed(self, data: str, size: int) -> int:
        """Scan ``data``; the index just past the close of the outermost value,
        ``-1`` while it is open."""
        self.size += size
        position = 0
        while position < len(data):
            if self.in_string:
                if self.escape:
                    self.escape = False
                    position += 1
                    continue
                match = _INSIDE_STRING.search(data, position)
                if match is None:
                    return -1
                if match.group() == "\\":
                    self.escape = True
                else:
                    self.in_string = False
                position = match.end()
                continue
            match = _OUTSIDE_STRING.search(data, position)
            if match is None:
                return -1
            token = match.group()
            if token == '"':
                self.in_string = True
            elif token in "{[":
                self.depth += 1
            else:
                self.depth -= 1
                if self.depth <= 0:
                    return match.end()
            position = match.end()
        return -1


class _Channel:
    __slots__ = ("candidates", "frames", "size")

    def __init__(self) -> None:
        self.frames: list[str] = []
        self.candidates: list[_Candidate] = []
        self.size = 0


class RichFrameJoiner:
    """Joins the frames of each rich channel into whole payloads, in the order
    they complete."""

    def __init__(self, *, max_payload_bytes: int = MAX_PAYLOAD_BYTES) -> None:
        self._max = max_payload_bytes
        self._open: dict[str, _Channel] = {}
        self._out_of_step: set[str] = set()

    def push(self, channel: str, data: str) -> list[tuple[str, str]]:
        """Add one frame of a rich channel; returns the payloads it completes
        or drops."""
        if not data:
            return []
        state = self._open.get(channel)
        out_of_step = channel in self._out_of_step
        head = _HEAD.match(data) is not None
        if state is None:
            if not head and not out_of_step:
                return [(channel, data)]
            state = self._open[channel] = _Channel()
        size = _byte_length(data)
        index = len(state.frames)
        state.frames.append(data)
        state.size += size
        if head and (out_of_step or not state.candidates):
            state.candidates.append(_Candidate(index))
        closes = [(candidate, candidate.feed(data, size)) for candidate in state.candidates]
        if not out_of_step:
            return self._in_step(channel, state, data, closes[0][1])
        return self._resync(channel, state, data, closes)

    def _in_step(self, channel: str, state: _Channel, data: str, end: int) -> list[tuple[str, str]]:
        if end < 0 and state.size <= self._max:
            return []
        del self._open[channel]
        if end < 0 or not _ends_frame(data, end):
            # Grown past any real payload, or closed before the frame ends:
            # the frames that follow may be the rest of something else.
            self._out_of_step.add(channel)
        return [(channel, "".join(state.frames))]

    def _resync(
        self, channel: str, state: _Channel, data: str, closes: list[tuple[_Candidate, int]]
    ) -> list[tuple[str, str]]:
        payloads: list[tuple[str, str]] = []
        for candidate, end in closes:
            if end < 0:
                continue
            state.candidates.remove(candidate)
            if not _ends_frame(data, end):
                continue
            payload = "".join(state.frames[candidate.start :])
            if _is_json(payload):
                del self._open[channel]
                self._out_of_step.discard(channel)
                if candidate.start > 0:
                    payloads.append((channel, "".join(state.frames[: candidate.start])))
                payloads.append((channel, payload))
                return payloads
        state.candidates = [candidate for candidate in state.candidates if candidate.size <= self._max]
        if state.candidates:
            first = state.candidates[0].start
            if first > 0:
                payloads.append((channel, "".join(state.frames[:first])))
                state.frames = state.frames[first:]
                state.size = state.candidates[0].size
                for candidate in state.candidates:
                    candidate.start -= first
        elif state.size > self._max:
            del self._open[channel]
            payloads.append((channel, "".join(state.frames)))
        return payloads

    def gap(self) -> list[tuple[str, str]]:
        """Retention removed frames before the next one: the payloads still
        open cannot complete (returned, to be dropped), and every channel is
        out of step until a payload completes on it."""
        dropped = self.flush()
        self._out_of_step = set(RICH_CHANNELS)
        return dropped

    def flush(self) -> list[tuple[str, str]]:
        """The payloads still incomplete (the log ended, or lost frames)."""
        flushed = [(channel, "".join(state.frames)) for channel, state in self._open.items()]
        self._open.clear()
        return flushed


def dropped_payload_message(channel: str, payload: str, process_id: str) -> str:
    """The warning for a rich payload that yields no output or error (the same
    text in Python and TypeScript; Go logs the same facts as attributes)."""
    size = len(payload.encode("utf-8", "surrogatepass"))
    return (
        f"interpreter output dropped: {size} bytes on channel {channel} from process {process_id} "
        "could not be decoded (cut short, or not an output object)"
    )


def warn_dropped_payload(channel: str, payload: str, process_id: str) -> None:
    warnings.warn(dropped_payload_message(channel, payload, process_id), RuntimeWarning, stacklevel=3)
