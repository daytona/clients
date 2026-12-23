# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

from __future__ import annotations

import base64
import binascii
import contextlib
import dataclasses
from collections import deque
from collections.abc import Mapping
from typing import AsyncIterator, Deque, Final, List, Optional, Sequence, Set, Union

import anyio
from typing_extensions import Self

from . import _clock
from . import _codes as codes
from ._core import (
    PROCESS_WAIT_ROUND_SECONDS,
    RequestSpec,
    delete_process_spec,
    enum_str,
    expect_exit_result,
    expect_kill_processes_response,
    expect_process_dto,
    logs_spec,
    parse_log_frame,
    parse_log_page,
    parse_process,
    parse_process_page,
    parse_sse_events_bounded,
    parse_wait,
    path_segment,
    process_create_spec,
    process_kill_spec,
    process_list_spec,
    process_record_read_timeout,
    process_wait_hold,
    query_text,
    refuse_dot_segment,
    resize_spec,
    signal_spec,
    sse_json,
    stdin_spec,
    stream_event_too_large,
    timeout_millis_from_seconds,
    wait_budget,
    wait_spec,
)
from ._transport import AsyncTransport, WebSocketConnection
from .errors import ClientTimeoutError, ConnectionError, DaytonaError, UnsupportedOperationError, create_error
from .types import (
    JsonValue,
    KeepLogs,
    ListResult,
    LogEncoding,
    LogFrame,
    LogPage,
    ProcessHandleJSON,
    ProcessInfo,
    ProcessKind,
    ProcessReportedKind,
    ProcessResult,
    ProcessSignal,
    ProcessStateFilter,
    RunKeepLogs,
    SessionJSON,
    StdinMode,
    StreamLogEofEvent,
    StreamLogEvent,
    StreamLogFrameEvent,
    StreamLogStateEvent,
    StreamLogWarningEvent,
    TerminalSize,
    WaitResult,
    _is_process_info_kind_known,
)

# How long the SDK waits for a code execution to stop after interrupting it.
# Longer than the sandbox's own 10 s grace before it kills a TypeScript or
# JavaScript kernel that ignores the interrupt, so the caller gets that
# ``signaled`` result rather than a ``timed_out`` one. The sandbox ends the run
# only once the killed kernel is reaped, which usually takes a second or two
# but is bounded only at about 12 s more, so a stalled reap can still outlast
# this wait and the run is then reported ``timed_out``.
INTERRUPT_GRACE_SECONDS = 15.0
# How long an interrupt the sandbox refuses (an older sandbox, before the
# execution reached its kernel) keeps being retried.
INTERRUPT_RETRY_WINDOW_SECONDS = 10.0
INTERRUPT_RETRY_SECONDS = 0.25
WAIT_TRANSPORT_RETRY_LIMIT = 3

DEFAULT_TERMINAL_SIZE = TerminalSize(cols=80, rows=24)


def _run_keep_logs(keep_logs: Optional[RunKeepLogs]) -> RunKeepLogs:
    if keep_logs is None:
        return "on_exit_ttl"
    if keep_logs not in ("on_exit_ttl", "until_cleanup"):
        raise create_error(
            f"keep_logs={keep_logs!r} is not supported by run(); use 'on_exit_ttl' or 'until_cleanup' "
            "(start() accepts 'none')",
            400,
            "BAD_REQUEST",
            "SDK",
        )
    return keep_logs


# The TERM a PTY gets unless the caller's env sets one.
DEFAULT_PTY_TERM = "xterm-256color"


def _pty_env(env: Optional[Mapping[str, str]]) -> Mapping[str, str]:
    if env is not None and (
        not isinstance(env, Mapping)
        or not all(isinstance(key, str) and isinstance(value, str) for key, value in env.items())
    ):
        raise create_error("env must be a mapping of strings to strings", 400, "BAD_REQUEST", "SDK")
    return {"TERM": DEFAULT_PTY_TERM, **(env or {})}


def _run_stdin(stdin: StdinMode) -> StdinMode:
    """``run()`` returns no handle to write to, so it cannot keep stdin open."""
    if stdin != "closed":
        raise create_error(
            f"stdin={stdin!r} is not supported by run(); it returns no handle to write to. "
            "Use start() for a process with open stdin",
            400,
            "BAD_REQUEST",
            "SDK",
        )
    return stdin


def _remaining_timeout(timeout: Optional[float], started: float) -> Optional[float]:
    if timeout is None:
        return None
    if timeout == 0:
        return None
    return max(0.0, timeout - (_clock.monotonic() - started))


def _process_kind(value: object) -> Optional[ProcessKind]:
    """A serialized handle's optional ``kind``: an unknown string reads as
    absent (a newer SDK's kind), anything else that is present is refused."""
    if value is None:
        return None
    if not isinstance(value, str):
        raise create_error("process handle identity kind must be a string", 400, "BAD_REQUEST", "SDK")
    return value if _is_process_info_kind_known(value) else None


def _started_process_kind(reported: ProcessReportedKind, requested: ProcessKind) -> ProcessKind:
    """The kind a new handle carries. The API reports ``kind`` from an open
    vocabulary and the SDK normalizes an unlisted one to ``"unknown"``; a
    handle's kind gates the pty-only verbs and is serialized, so an unlisted
    kind falls back to the kind the request asked for (TS: startedProcessKind)."""
    if _is_process_info_kind_known(reported):
        return reported
    return requested


# How long pty.attach() spends deleting the PTY it started when the
# connection fails or the call is cancelled.
_PTY_CLEANUP_SECONDS: Final = 5.0

# Pages of logs fetched for a process that is STILL RUNNING when the caller
# budget expires. A live process can out-write the paginator, so the snapshot
# returned with a ``timed_out`` result is bounded instead of chasing the tail.
# Same value as the TS SDK's TIMED_OUT_LOG_PAGE_LIMIT.
TIMED_OUT_LOG_PAGE_LIMIT = 8
# The most of a log the SDK reads after its process ended: pages, and bytes
# of frame data (UTF-8 for text, decoded for a PTY's base64). Both sit far above what a sandbox keeps of
# one process's log, so only a log that never ends reaches them; the read then
# raises PayloadTooLargeError instead of returning part of the output. Same
# values as the TS SDK's LOG_COLLECTION_MAX_PAGES / _MAX_BYTES, the Go SDK's
# and the CLI's.
_LOG_COLLECTION_MAX_PAGES: Final = 4096
_LOG_COLLECTION_MAX_BYTES: Final = 256 * 1024 * 1024
# A followed log the server ends without eof, and one the HTTP client could
# not finish reading. The second names no cursor: a stream cut before its
# first event has none but the one the caller started from.
_LOG_STREAM_ENDED = "process log stream ended before eof; resume from the last event's cursor"
_LOG_STREAM_FAILED = "process log stream failed before eof"


async def _all_logs(handle: AsyncProcessHandle, *, max_pages: Optional[int] = None) -> List[LogFrame]:
    return [frame for page in await _all_log_pages(handle, max_pages=max_pages) for frame in page.items]


async def _all_log_pages(handle: AsyncProcessHandle, *, max_pages: Optional[int] = None) -> List[LogPage]:
    """The log's pages from its retained head (a page's ``truncated_head``
    marks frames removed before it).

    Ends at the log's end, an empty page, or a next cursor this walk already
    read from. Past ``_LOG_COLLECTION_MAX_PAGES`` pages or
    ``_LOG_COLLECTION_MAX_BYTES`` bytes of frame data it raises
    ``PayloadTooLargeError`` (413, ``PAYLOAD_TOO_LARGE``, source ``SDK``).
    """
    pages: List[LogPage] = []
    cursor: Optional[str] = None
    seen: Set[str] = set()
    data_bytes = 0
    while True:
        if max_pages is not None and len(pages) >= max_pages:
            return pages
        if len(pages) >= _LOG_COLLECTION_MAX_PAGES:
            raise _log_too_long(handle.id)
        page = await handle.logs(cursor=cursor)
        pages.append(page)
        data_bytes += sum(_utf8_length(frame.data) for frame in page.items)
        if data_bytes > _LOG_COLLECTION_MAX_BYTES:
            raise _log_too_long(handle.id)
        if cursor is not None:
            seen.add(cursor)
        if page.eof or not page.next_cursor or page.next_cursor in seen or not page.items:
            return pages
        cursor = page.next_cursor


def _utf8_length(text: str) -> int:
    # A lone surrogate (JSON allows one) counts as the 3 bytes it encodes to.
    return len(text.encode("utf-8", "surrogatepass"))


def _log_too_long(process_id: str) -> DaytonaError:
    return create_error(
        f"process {process_id} log is longer than the SDK reads after the process ends "
        f"({_LOG_COLLECTION_MAX_PAGES} pages or {_LOG_COLLECTION_MAX_BYTES // (1024 * 1024)} MiB); "
        "read it a page at a time with logs() or follow it with stream_logs()",
        413,
        "PAYLOAD_TOO_LARGE",
        "SDK",
    )


def _malformed_event(event: str, field: str) -> DaytonaError:
    return create_error(f"expected process log {event} event: {field} is required", 400, "BAD_REQUEST", "SDK")


def _stream_log_event(event: str, data: str, message_id: Optional[str]) -> Optional[StreamLogEvent]:
    """One SSE event of a followed process log; ``None`` for an event this release ignores.

    An event's cursor is its payload's, else the SSE ``id:`` line's; an event
    missing a field the contract requires raises the malformed-response error.
    """
    if event not in ("log", "state", "warning", "eof", "error"):
        return None
    payload = sse_json(event, data, f"process log {event} event")
    if event == "error":
        # The stream's own error is raised as its typed error; its cursor is
        # neither read nor returned, so a missing one does not mask it.
        message = payload.get("message")
        if not isinstance(message, str):
            raise _malformed_event(event, "message")
        code = payload.get("code")
        source = payload.get("source")
        raise create_error(
            message,
            None,
            code if isinstance(code, str) else None,
            source if isinstance(source, str) else "DAYTONA_DAEMON",
        )
    # The payload's cursor, else (only when the key is missing) the SSE id; a
    # JSON null is a present, invalid cursor.
    cursor_value = payload.get("cursor")
    if "cursor" not in payload:
        cursor = message_id
    elif isinstance(cursor_value, str) and cursor_value:
        cursor = cursor_value
    else:
        raise create_error(
            f"expected process log {event} event: cursor must be a non-empty string",
            400,
            "BAD_REQUEST",
            "SDK",
        )
    if not cursor:
        raise _malformed_event(event, "cursor")
    if event == "log":
        frame = parse_log_frame({**payload, "cursor": cursor})
        return StreamLogFrameEvent(frame=frame, cursor=cursor)
    if event == "state":
        # ProcessStateEventDto is the whole process record plus the cursor:
        # every field the record requires is checked, timestamps included.
        record = expect_process_dto(payload)
        parse_process(record)
        return StreamLogStateEvent(result=parse_wait(record), cursor=cursor)
    if event == "eof":
        return StreamLogEofEvent(cursor=cursor)
    message = payload.get("message")
    if not isinstance(message, str):
        raise _malformed_event(event, "message")
    first_available = payload.get("firstAvailableCursor")
    if not isinstance(first_available, str):
        raise _malformed_event(event, "firstAvailableCursor")
    return StreamLogWarningEvent(message=message, cursor=cursor, first_available_cursor=first_available)


def _required_id(value: object, field: str) -> str:
    if not isinstance(value, str) or not value:
        raise create_error(
            f"process handle identity needs a non-empty string {field}", 400, "BAD_REQUEST", "SDK"
        )
    if field == "processId":
        refuse_dot_segment(value, "process id")
    return value


class AsyncProcessHandle:
    """Handle for one sandbox process.

    Returned by ``process.start()`` / ``process.connect()`` and the PTY and
    session namespaces, never constructed directly. :meth:`to_json` gives a
    JSON-safe identity that ``sandbox.process.connect()`` accepts on any worker.
    """

    def __init__(
        self,
        _sandbox_id: str,
        _process_id: str,
        _transport: Optional[AsyncTransport] = None,
        _kind: Optional[ProcessKind] = None,
    ) -> None:
        self.sandbox_id: str = _sandbox_id
        self.id: str = _process_id
        self.kind: Optional[ProcessKind] = _kind
        self._transport = _transport
        # Whether a record of this process showed no execution timeout (its
        # create response, a `get()`, or a record a wait read): then a
        # `timed_out` wait round is an expired long poll, never the process's
        # own deadline. The timeout is fixed at create.
        self._no_execution_timeout = False

    def __repr__(self) -> str:
        return f"AsyncProcessHandle(sandbox_id={self.sandbox_id!r}, id={self.id!r}, kind={self.kind!r})"

    def to_json(self) -> ProcessHandleJSON:
        """Return the handle's JSON-safe identity for ``process.connect()``."""
        payload: ProcessHandleJSON = {"sandboxId": self.sandbox_id, "processId": self.id}
        if self.kind is not None:
            payload["kind"] = self.kind
        return payload

    async def get(self) -> ProcessInfo:
        """Fetch current process metadata."""
        info = parse_process(
            expect_process_dto(
                await self._send(RequestSpec("GET", f"/processes/{path_segment(self.id, 'process id')}"))
            )
        )
        self._no_execution_timeout = not info.execution_timeout
        return info

    async def wait(self, *, timeout: Optional[float] = None) -> WaitResult:
        """Wait for terminal state using the process long-poll contract.

        ``timeout`` is the caller wait budget in seconds; omitted or ``0``
        waits until the process ends. The wait is a series of requests the
        sandbox holds for at most 30 seconds each (each read is bounded at 35
        seconds), so no single request stays open for the whole budget; a
        dropped or stalled round is retried within the budget. A round that
        ends ``timed_out`` is followed by a read of the process record, which
        tells an expired round from the process's own execution timeout,
        unless a record already showed that the process has none and the round
        answered a bare ``timed_out`` (no exit code, no signal). A timed-out
        wait may return a few seconds past the budget: the process record is
        read once after the last round, so a process that ended with it is
        reported.
        """
        timeout = wait_budget(timeout)
        deadline = None if timeout is None or timeout == 0 else _clock.monotonic() + timeout
        consecutive_transport_failures = 0
        while True:
            if deadline is None:
                remaining_timeout = None
            else:
                remaining_timeout = deadline - _clock.monotonic()
                if remaining_timeout <= 0:
                    return WaitResult(reason="timed_out")
            # One retried unit: the long-poll plus, on `timed_out`, the
            # record read; the failure streak resets only when both succeed.
            try:
                result = parse_wait(
                    expect_exit_result(await self._send(wait_spec(self.id, timeout=remaining_timeout)))
                )
                if result.reason != "timed_out":
                    return result
                # `timed_out` is either an expired long-poll or a command its
                # own deadline stopped, and the record says which. A process
                # with no execution timeout has no deadline of its own, so a
                # bare `timed_out` (no exit code, no signal: the expired hold's
                # answer) needs no record. The record is read after the round
                # that spends the budget too (the round whose hold is the rest
                # of the budget, or one answered after the budget ran out), so
                # a process that ended with that round is reported, not
                # `timed_out`. The read is bounded like a round, never by the
                # whole budget.
                if (
                    self._no_execution_timeout
                    and result.exit_code is None
                    and result.signal is None
                    and not (
                        remaining_timeout is not None and remaining_timeout <= PROCESS_WAIT_ROUND_SECONDS
                    )
                    and (deadline is None or _clock.monotonic() < deadline)
                ):
                    consecutive_transport_failures = 0
                    continue
                record = expect_process_dto(
                    await self._send(
                        RequestSpec(
                            "GET",
                            f"/processes/{path_segment(self.id, 'process id')}",
                            timeout=process_record_read_timeout(
                                None if deadline is None else deadline - _clock.monotonic()
                            ),
                        )
                    )
                )
            except (ConnectionError, ClientTimeoutError):
                consecutive_transport_failures += 1
                if deadline is not None and _clock.monotonic() >= deadline:
                    return WaitResult(reason="timed_out")
                if consecutive_transport_failures > WAIT_TRANSPORT_RETRY_LIMIT:
                    raise
                continue
            consecutive_transport_failures = 0
            # The re-read record is checked in full (id, timestamps), as
            # every other process record is.
            self._no_execution_timeout = not parse_process(record).execution_timeout
            if enum_str(record.state) == "terminal":
                return parse_wait(record)
            if deadline is not None and _clock.monotonic() >= deadline:
                return WaitResult(reason="timed_out")

    async def logs(
        self,
        *,
        cursor: Optional[str] = None,
        limit: Optional[int] = None,
        encoding: LogEncoding = "text",
    ) -> LogPage:
        """Read a cursor-replayable process log page.

        With ``encoding="base64"`` each frame's ``data`` is standard padded
        base64 (RFC 4648 section 4, ``+/`` alphabet with ``=`` padding), which
        :func:`base64.b64decode` decodes.
        """
        return parse_log_page(
            await self._send(logs_spec(self.id, cursor=cursor, limit=limit, encoding=encoding, follow=False))
        )

    async def stream_logs(
        self,
        *,
        cursor: Optional[str] = None,
        limit: Optional[int] = None,
        encoding: LogEncoding = "text",
    ) -> AsyncIterator[StreamLogEvent]:
        """Follow the process log as it is written, replaying from ``cursor``.

        Yields one :data:`StreamLogEvent` per server event: ``log`` (a frame),
        ``state`` (the process became terminal), ``warning`` (frames before
        ``first_available_cursor`` were evicted) and ``eof``. A stream error
        raises the typed error for its code. The server ends the stream with
        ``eof``, so an iteration that ends normally has the whole log; a stream
        cut short, or one that ends without ``eof``, raises ``ConnectionError``:
        resume with ``stream_logs(cursor=...)`` from the last event's cursor.
        With ``encoding="base64"`` each frame's ``data`` is standard padded
        base64, which :func:`base64.b64decode` decodes.
        """
        transport = self._require_transport()
        # Every event is bounded by the client's max_response_bytes as its bytes
        # arrive, so no single event (a huge or never-terminated one) is unbounded.
        event_limit = transport.max_response_bytes
        # A body the HTTP client cannot finish reading is reported in the
        # SDK's words, with the client's error as the cause; a stream that
        # cannot be opened raises the transport's own error.
        async for event, data, message_id, _size in parse_sse_events_bounded(
            transport.stream_bytes(
                logs_spec(self.id, cursor=cursor, limit=limit, encoding=encoding, follow=True),
                failure_message=_LOG_STREAM_FAILED,
            ),
            limit=lambda _completed: event_limit or None,
            too_large=lambda _completed: stream_event_too_large("process log stream", event_limit),
        ):
            parsed = _stream_log_event(event, data, message_id)
            if parsed is not None:
                yield parsed
                if parsed.type == "eof":
                    # The log is complete: nothing after eof is read.
                    return
        # The server ends a followed log with eof (or an error event); a body
        # that ends without one was cut short, like a watch stream that ends.
        raise ConnectionError(_LOG_STREAM_ENDED)

    async def write_stdin(self, data: Union[str, bytes], /) -> None:
        """Write to the stdin of an exec or PTY process created with stdin='open'."""
        self._require_stdin_kind("write_stdin")
        await self._send(stdin_spec(self.id, data, eof=False))

    async def close_stdin(self) -> None:
        """Close the stdin of an exec process (EOF).

        On a code or session handle it raises
        :class:`~daytona.v2.errors.UnsupportedOperationError` before any
        request. A PTY has no end-of-input signal of its own: on a PTY handle
        the sandbox answers :class:`~daytona.v2.errors.BadRequestError` (400,
        "send ^D (0x04) as data instead"). Write ``"\\x04"`` (Ctrl-D) with
        :meth:`write_stdin` instead: in the terminal's default (canonical) mode, at the start of a
        line, the program reads it as end of input; a program that puts the
        terminal in raw mode receives the byte as data.
        """
        self._require_stdin_kind("close_stdin")
        await self._send(stdin_spec(self.id, "", eof=True))

    async def kill(
        self,
        *,
        signal: ProcessSignal = "TERM",
        escalate_after: Optional[float] = None,
        escalate_to: Optional[ProcessSignal] = None,
    ) -> None:
        """Send a signal, optionally escalating to ``escalate_to`` (default
        ``KILL``) after ``escalate_after`` seconds.

        Signals are bare names (``TERM``, not ``SIGTERM``; case-insensitive).
        ``escalate_after`` is at most 600 seconds, and ``escalate_to`` needs
        ``escalate_after``; anything else raises ``BadRequestError`` before
        any request. An interactive shell (a PTY started with no command)
        ignores ``TERM``: stop one with ``signal="HUP"`` or ``"KILL"``, or pass
        ``escalate_after`` to follow ``TERM`` with ``KILL``.
        """
        await self._send(
            signal_spec(self.id, signal=signal, escalate_after=escalate_after, escalate_to=escalate_to)
        )

    async def resize(self, cols: int, rows: int, /) -> None:
        """Resize a PTY process.

        ``cols`` and ``rows`` are each an integer from 1 to 65535; a Windows
        sandbox takes at most 32767 and refuses a larger value with
        :class:`~daytona.v2.errors.BadRequestError`.
        """
        self._require_pty_kind("resize")
        await self._send(resize_spec(self.id, cols=cols, rows=rows))

    async def attach(self, *, cursor: Optional[str] = None) -> AsyncPtyConnection:
        """Connect to a PTY's terminal.

        Without ``cursor`` the connection carries live output only; with one
        (from :meth:`logs` or :meth:`stream_logs`), the output written after
        it is replayed first. Reading the connection returns ``b""`` once the
        terminal closes, and raises ``ConnectionError`` when the connection is
        lost or the sandbox refuses ``cursor``. A refused connection raises
        the process's own error (``ProcessNotFoundError`` for a process that
        does not exist), else ``ConnectionError``. Close the connection when
        done (``async with``); closing it does not stop the process.
        """
        self._require_pty_kind("attach")
        if cursor is not None:
            if not isinstance(cursor, str) or not cursor:
                raise create_error("cursor must be a non-empty string", 400, "BAD_REQUEST", "SDK")
            query_text(cursor, "cursor")
        return await self._open_terminal(cursor, [])

    async def _attach_from_start(self) -> AsyncPtyConnection:
        """``pty.attach()``: replay the terminal from its first output.

        The cursor is opaque, so it comes from a first-page log read, whose
        frames are delivered before the connection's (an empty next cursor is
        still a replay position: the start of the log). A log whose start the
        sandbox no longer keeps (``keep_logs="none"`` drops it when the
        process ends) is replayed from its first available position, or, when
        there is none, the connection is live only, as an attach without a
        cursor is.
        """
        try:
            page = await self.logs(encoding="base64")
        except DaytonaError as exc:
            if exc.code != codes.CURSOR_EXPIRED:
                raise
            return await self._open_terminal(exc.first_available_cursor or None, [])
        return await self._open_terminal(page.next_cursor, _log_frame_bytes(page.items))

    async def _open_terminal(self, cursor: Optional[str], initial: Sequence[bytes]) -> AsyncPtyConnection:
        transport = self._require_transport()
        socket = await transport.open_websocket(
            f"/processes/{path_segment(self.id, 'process id')}/attach",
            params=None if cursor is None else {"cursor": cursor},
        )
        connection = AsyncPtyConnection(self, socket, cursor, initial)
        try:
            transport.track(connection)
        except BaseException:
            with anyio.CancelScope(shield=True):
                await socket.close()
            raise
        return connection

    async def delete(self) -> None:
        """Delete the process record and retained logs, stopping it first.

        Raises ``UnsupportedOperationError`` for a running code cell and for a
        session command that has not stopped within 5 s: delete its session.
        """
        await self._send(delete_process_spec(self.id))

    async def _send(self, spec: RequestSpec) -> JsonValue | bytes:
        return await self._require_transport().send(spec)

    def _require_transport(self) -> AsyncTransport:
        if self._transport is None:
            raise create_error(
                "process handle is not bound to a sandbox transport", 400, "BAD_REQUEST", "SDK"
            )
        return self._transport

    def _require_pty_kind(self, verb: str) -> None:
        if self.kind is not None and self.kind != "pty":
            raise UnsupportedOperationError(
                f"process.{verb}() is only supported for pty handles; handle kind is {self.kind}",
                status_code=400,
                code=codes.UNSUPPORTED_OPERATION,
                source="SDK",
            )

    def _require_stdin_kind(self, verb: str) -> None:
        if self.kind in ("code", "session"):
            raise UnsupportedOperationError(
                f"process.{verb}() is only supported for exec and pty handles; handle kind is {self.kind}",
                status_code=400,
                code=codes.UNSUPPORTED_OPERATION,
                source="SDK",
            )


# Close codes that end a terminal connection normally: a normal close, going
# away, and a close frame with no status (how the sandbox ends a terminal).
_NORMAL_CLOSE_CODES: Final = frozenset({1000, 1001, 1005})


def _log_frame_bytes(frames: Sequence[LogFrame]) -> List[bytes]:
    """The exact bytes of ``base64`` log frames; anything but standard padded
    base64 (RFC 4648 section 4, zero pad bits) is a malformed response."""
    chunks: List[bytes] = []
    for frame in frames:
        try:
            decoded = base64.b64decode(frame.data, validate=True)
        except (binascii.Error, ValueError):
            decoded = None
        if decoded is None or base64.b64encode(decoded).decode("ascii") != frame.data:
            raise create_error(
                "process log page: frame data must be standard padded base64", 400, "BAD_REQUEST", "SDK"
            )
        chunks.append(decoded)
    return chunks


def _close_error(code: int, reason: str) -> ConnectionError:
    status = f"WebSocket close {code}"
    if reason:
        return ConnectionError(f"the terminal connection closed: {reason} ({status})")
    return ConnectionError(f"the terminal connection closed ({status})")


class AsyncPtyConnection:
    """A live connection to a PTY's terminal.

    Returned by ``handle.attach()`` and ``pty.attach()``, never constructed
    directly. :meth:`read` returns the terminal's next output bytes, ``b""``
    once the terminal has closed; iterating the connection (``async for chunk
    in connection``) yields the same chunks until then. A lost connection, or
    a replay cursor the sandbox refuses, raises ``ConnectionError`` from the
    read that observes it. :meth:`close` (or leaving ``async with``)
    disconnects without stopping the process; reads then end normally, and
    :meth:`write` raises ``ConnectionError`` once the connection has ended.
    """

    def __init__(
        self,
        _handle: AsyncProcessHandle,
        _socket: WebSocketConnection,
        _cursor: Optional[str] = None,
        _initial: Sequence[bytes] = (),
    ) -> None:
        self.handle: AsyncProcessHandle = _handle
        self._socket = _socket
        # The replay position the connection was opened with (None: live
        # only; "" is the start of the log).
        self._cursor = _cursor
        self._pending: Deque[bytes] = deque(chunk for chunk in _initial if chunk)
        self._received = False
        self._closed_locally = False
        self._ended = False
        self._failure: Optional[BaseException] = None
        # The log position still to read once the socket closed, a page per
        # read that needs more. `_tail_seen` holds the cursors it has read
        # from: a repeated one ends it, as in every cursor walk; it stops at
        # the log collection ceiling of pages and decoded bytes.
        self._tail: Optional[str] = None
        self._tail_seen: Set[str] = set()
        self._tail_pages = 0
        self._tail_bytes = 0
        self._read_lock = anyio.Lock()
        # The close the socket raises (`websockets` is imported only once a
        # terminal is attached, not with the SDK).
        from websockets.exceptions import ConnectionClosed, WebSocketException

        self._closed_error = ConnectionClosed
        self._socket_error = WebSocketException

    def __repr__(self) -> str:
        return f"AsyncPtyConnection(sandbox_id={self.handle.sandbox_id!r}, id={self.handle.id!r})"

    async def __aenter__(self) -> Self:
        return self

    async def __aexit__(self, *exc: object) -> None:
        await self.close()

    def __aiter__(self) -> AsyncIterator[bytes]:
        return self._chunks()

    async def _chunks(self) -> AsyncIterator[bytes]:
        while chunk := await self.read():
            yield chunk

    async def read(self) -> bytes:
        """The terminal's next output bytes; ``b""`` once the terminal has closed.

        Raises ``ConnectionError`` when the connection is lost (or closed with
        an error status, such as 1008 for a refused cursor); the reads after
        that error return ``b""``.
        """
        async with self._read_lock:
            while True:
                if self._pending:
                    return self._pending.popleft()
                if self._tail is not None:
                    await self._read_tail_page(self._tail)
                    continue
                if self._ended:
                    failure, self._failure = self._failure, None
                    if failure is not None:
                        raise failure
                    return b""
                try:
                    message = await self._socket.recv()
                except self._closed_error as exc:
                    self._on_close(exc)
                    continue
                self._received = True
                data = message.encode("utf-8") if isinstance(message, str) else bytes(message)
                if data:
                    return data

    async def write(self, data: Union[str, bytes], /) -> None:
        """Send input to the terminal: text as a text message, bytes exactly.

        Raises ``ConnectionError`` once the connection has ended (the terminal
        closed, the connection was lost, or :meth:`close` was called): the
        input is not sent. Once the client is closed it raises
        ``ClientClosedError``.
        """
        if isinstance(data, str):
            payload: Union[str, bytes] = data
        else:
            try:
                payload = bytes(memoryview(data))
            except TypeError:
                raise create_error("data must be str or bytes", 400, "BAD_REQUEST", "SDK") from None
        self._ensure_writable()
        try:
            await self._socket.send(payload)
        except (self._socket_error, OSError) as exc:
            # The client may have closed the connection while this was sent.
            self._ensure_writable()
            raise ConnectionError("the terminal connection has ended; the input was not sent") from exc

    def _ensure_writable(self) -> None:
        transport = self.handle._transport
        if transport is not None:
            transport.ensure_open()
        if self._closed_locally:
            raise ConnectionError("the terminal connection was closed; the input was not sent")

    async def resize(self, cols: int, rows: int, /) -> None:
        """Resize the terminal (:meth:`AsyncProcessHandle.resize`)."""
        await self.handle.resize(cols, rows)

    async def close(self) -> None:
        """Disconnect. Idempotent; the process keeps running."""
        if self._closed_locally:
            return
        self._closed_locally = True
        if self._tail is not None:
            self._end(None)
        transport = self.handle._transport
        if transport is not None:
            transport.untrack(self)
        with contextlib.suppress(Exception):
            await self._socket.close()

    def _end(self, failure: Optional[BaseException]) -> None:
        self._ended = True
        self._tail = None
        self._failure = failure

    def _on_close(self, closed: Exception) -> None:
        if self._closed_locally:
            self._end(None)
            return
        rcvd = getattr(closed, "rcvd", None)
        sent = getattr(closed, "sent", None)
        if rcvd is None or rcvd.code not in _NORMAL_CLOSE_CODES:
            # No close frame from the sandbox (a dropped connection: 1006),
            # or an error status: the code the sandbox sent, else ours.
            code = rcvd.code if rcvd is not None else sent.code if sent is not None else 1006
            reason = rcvd.reason if rcvd is not None else ""
            failure = _close_error(int(code), reason)
            failure.__cause__ = closed
            self._end(failure)
            return
        if self._cursor is None or self._received:
            self._end(None)
            return
        # A process that ended before the connection opened gets no replay
        # over it: its output after the cursor is read from the log.
        self._tail = self._cursor

    async def _read_tail_page(self, cursor: str) -> None:
        """Read one page of the log after ``cursor`` into the pending output.

        A position the sandbox no longer keeps moves on to its first available
        one, or ends the log when there is none.
        """
        if self._tail_pages >= _LOG_COLLECTION_MAX_PAGES:
            self._end(_log_too_long(self.handle.id))
            return
        self._tail_pages += 1
        self._tail_seen.add(cursor)
        try:
            page = await self.handle.logs(cursor=cursor, encoding="base64")
            chunks = _log_frame_bytes(page.items)
        except DaytonaError as exc:
            if self._closed_locally:
                return
            if exc.code != codes.CURSOR_EXPIRED:
                self._end(exc)
                return
            resume = exc.first_available_cursor
            if resume and resume not in self._tail_seen:
                self._tail = resume
            else:
                self._end(None)
            return
        if self._closed_locally:
            return
        self._tail_bytes += sum(len(chunk) for chunk in chunks)
        if self._tail_bytes > _LOG_COLLECTION_MAX_BYTES:
            self._end(_log_too_long(self.handle.id))
            return
        self._pending.extend(chunk for chunk in chunks if chunk)
        if page.eof or not page.next_cursor or page.next_cursor in self._tail_seen:
            self._end(None)
        else:
            self._tail = page.next_cursor


async def wait_or_interrupt(
    handle: AsyncProcessHandle, *, timeout: Optional[float], expired: bool = False
) -> WaitResult:
    """Wait for a code execution within the caller's deadline.

    ``timeout`` is the caller wait budget in seconds (``None``/``0`` = unbounded).
    On expiry, the execution is interrupted and the interrupted result is
    returned. Without a deadline, waits until terminal across long-poll
    rounds.
    """
    # ``timeout`` follows ProcessHandle.wait(): ``None``/``0`` = unbounded. A
    # caller whose positive budget was already spent (e.g. on process
    # start-up) says so with ``expired=True`` — a computed zero must never be
    # confused with an explicit unbounded ``0``.
    wait = WaitResult(reason="timed_out") if expired else await handle.wait(timeout=timeout)
    if wait.reason != "timed_out" or wait.exit_code is not None:
        return wait
    if wait.reason == "timed_out" and wait.exit_code is None:
        interrupt_deadline = _clock.monotonic() + INTERRUPT_RETRY_WINDOW_SECONDS
        interrupted = False
        while not interrupted and _clock.monotonic() < interrupt_deadline:
            try:
                await handle.kill(signal="INT")
                interrupted = True
            except DaytonaError as exc:
                if exc.code == codes.PROCESS_TERMINAL:
                    return await handle.wait(timeout=INTERRUPT_GRACE_SECONDS)
                if exc.code != codes.UNSUPPORTED_OPERATION:
                    raise
                wait = await handle.wait(timeout=INTERRUPT_RETRY_SECONDS)
                if wait.reason != "timed_out":
                    return wait
        if not interrupted:
            return wait
        wait = await handle.wait(timeout=INTERRUPT_GRACE_SECONDS)
    return wait


class AsyncProcessService:
    """Sandbox process namespace."""

    def __init__(
        self,
        _sandbox_id: str,
        _transport: AsyncTransport,
        _language: Optional[str] = None,
        *,
        _session_id: Optional[str] = None,
    ) -> None:
        self._sandbox_id = _sandbox_id
        self._transport = _transport
        self._language = _language
        self._session_id = _session_id

    async def create_session(
        self,
        *,
        cwd: Optional[str] = None,
        env: Optional[Mapping[str, str]] = None,
        shell: Optional[str] = None,
        login: Optional[bool] = None,
        name: Optional[str] = None,
        tag: Optional[str] = None,
    ) -> AsyncSession:
        """Create one persistent shell; cwd and env apply to all its commands.

        Every command in the session and everything it starts can read ``env``;
        pass credentials for HTTPS APIs as project secrets attached to the
        sandbox instead.

        ``shell`` must be a POSIX shell (bash, sh, dash, zsh, ksh) on Linux
        and macOS; another shell is refused when the session is created.
        """
        handle = await self._start_process(
            kind="session",
            cwd=cwd,
            env=env,
            shell=shell,
            login=login,
            name=name,
            tag=tag,
        )
        return AsyncSession(self._sandbox_id, handle.id, self._transport)

    def connect_session(self, session: str | SessionJSON, /) -> AsyncSession:
        """Reconnect a shell session by id or by ``session.to_json()``, without a request."""
        if isinstance(session, Mapping):
            identity = AsyncSession._from_json(session)
            if identity.sandbox_id != self._sandbox_id:
                raise create_error("session belongs to a different sandbox", 400, "BAD_REQUEST", "SDK")
            return AsyncSession(self._sandbox_id, identity.id, self._transport)
        return AsyncSession(self._sandbox_id, _require_session_id(session, "sessionId"), self._transport)

    async def start(
        self,
        command: Optional[str] = None,
        *,
        argv: Optional[Sequence[str]] = None,
        name: Optional[str] = None,
        cwd: Optional[str] = None,
        env: Optional[Mapping[str, str]] = None,
        user: Optional[str] = None,
        shell: Optional[str] = None,
        login: Optional[bool] = None,
        stdin: StdinMode = "closed",
        execution_timeout: Optional[float] = None,
        keep_logs: KeepLogs = "on_exit_ttl",
        tag: Optional[str] = None,
    ) -> AsyncProcessHandle:
        """Start a detached process and return a handle immediately.

        Unlike :meth:`run`, this returns as soon as the sandbox has started the
        process. Use the returned :class:`ProcessHandle` to stream logs
        (``handle.stream_logs()``), wait for exit (``handle.wait()``), or kill
        (``handle.kill()``). This is the right choice for long-running servers —
        call ``start()`` once, then poll the port or stream logs to confirm the
        server is ready.

        **Shell selection.** A string ``command`` runs through the sandbox shell
        (``bash``, else ``sh``; pin another with ``shell=``). Quote globs and brackets
        (``pip install -e '.[test]'``). Use ``argv=`` to bypass the shell for
        untrusted input. For persistent shell state, use :meth:`create_session`.

        :param command: Shell command string; mutually exclusive with ``argv``.
        :param argv: Argument vector for shell-free execution.
        :param cwd: Working directory inside the sandbox.
        :param env: Extra environment variables merged into the process environment.
            The process and everything it starts can read them; pass credentials
            for HTTPS APIs as project secrets attached to the sandbox instead.
        :param shell: Shell binary to use (e.g. ``"bash"``); overrides auto-detection.
        :param stdin: ``"open"`` keeps stdin open for ``handle.write_stdin()``;
            ``"closed"`` (default) gives the process an empty stdin.
        :param execution_timeout: Server-side deadline in seconds. The sandbox kills
            the process tree when this expires. Omitted or ``0`` means no deadline.
        :param keep_logs: How long the sandbox keeps the process record and log:
            ``"on_exit_ttl"`` (default, a while after the process exits),
            ``"until_cleanup"`` (until it is deleted) or ``"none"`` (no log).
        :returns: Bound :class:`ProcessHandle` — logs, wait, and kill are available
            immediately.

        Example — start an HTTP server and wait for it to be ready::

            handle = await sandbox.process.start("python3 -m http.server 8000")
            # poll or stream logs; the process keeps running in the background
        """
        return await self._start_process(
            command,
            argv=argv,
            name=name,
            session_id=self._session_id,
            cwd=cwd,
            env=env,
            user=user,
            shell=shell,
            login=login,
            stdin=stdin,
            execution_timeout=execution_timeout,
            keep_logs="on_exit_ttl" if keep_logs is None else keep_logs,
            tag=tag,
        )

    async def _start_process(
        self,
        command: Optional[str] = None,
        *,
        argv: Optional[Sequence[str]] = None,
        code: Optional[str] = None,
        language: Optional[str] = None,
        kind: Optional[ProcessKind] = None,
        name: Optional[str] = None,
        session_id: Optional[str] = None,
        cwd: Optional[str] = None,
        env: Optional[Mapping[str, str]] = None,
        user: Optional[str] = None,
        shell: Optional[str] = None,
        login: Optional[bool] = None,
        stdin: StdinMode = "closed",
        execution_timeout: Optional[float] = None,
        terminal: Optional[TerminalSize] = None,
        keep_logs: Optional[KeepLogs] = None,
        request_timeout: Optional[float] = None,
        tag: Optional[str] = None,
    ) -> AsyncProcessHandle:
        requested_kind: ProcessKind
        if kind is not None:
            requested_kind = kind
        else:
            requested_kind = "code" if code is not None else "exec"
        spec = process_create_spec(
            command,
            argv=argv,
            code=code,
            language=None if requested_kind == "session" else language or self._language,
            kind=requested_kind,
            name=name,
            session_id=session_id,
            cwd=cwd,
            env=env,
            user=user,
            shell=shell,
            login=login,
            stdin=stdin,
            execution_timeout=execution_timeout,
            terminal=terminal,
            keep_logs=keep_logs,
            request_timeout=request_timeout,
            tag=tag,
        )
        info = parse_process(expect_process_dto(await self._transport.send(spec)))
        handle = AsyncProcessHandle(
            self._sandbox_id, info.id, self._transport, _started_process_kind(info.kind, requested_kind)
        )
        handle._no_execution_timeout = not info.execution_timeout
        return handle

    async def run(
        self,
        command: Optional[str] = None,
        *,
        argv: Optional[Sequence[str]] = None,
        cwd: Optional[str] = None,
        env: Optional[Mapping[str, str]] = None,
        user: Optional[str] = None,
        shell: Optional[str] = None,
        login: Optional[bool] = None,
        stdin: StdinMode = "closed",
        timeout: Optional[float] = None,
        execution_timeout: Optional[float] = None,
        name: Optional[str] = None,
        keep_logs: Optional[RunKeepLogs] = None,
        tag: Optional[str] = None,
    ) -> ProcessResult:
        """Start a process, wait for its shell to exit, and collect its output.

        The common case is one round trip: the sandbox starts the process, holds
        the request until it exits (for at most 30 seconds, or ``timeout`` if
        shorter), and returns the output inline. A process that outlives that
        window is waited for in further rounds of at most 30 seconds each until
        ``timeout``, and output larger than one page is read in further calls.
        The start request itself is never retried: a failed start may still
        have started the process.

        The result holds the output available when the call returns:
        its per-process log is bounded, so very large output loses its oldest
        frames, and a result that timed out collects only the first few log
        pages. Once the process has ended, a log that does not end after
        4,096 pages or 256 MiB of frame data raises ``PayloadTooLargeError``
        rather than return part of it.

        **Shell selection.** A string ``command`` runs through the sandbox shell
        (``bash``, else ``sh``; pin another with ``shell=``). Quote globs and brackets
        (``pip install -e '.[test]'``) so the command means the same under any
        shell. Use ``argv=`` to bypass the shell entirely, which is the safe
        form for untrusted arguments. For persistent shell state, use :meth:`create_session`.

        **Background processes.** The call returns when the shell exits. If the
        command forks a background child that holds its output descriptors open
        (e.g. ``python3 -m http.server 8000 &``), the call waits at most ~2
        seconds for output to drain and then returns; output the child writes
        later is not part of the result. For a long-running server prefer
        :meth:`start`, which returns a :class:`ProcessHandle` immediately, or
        redirect: ``nohup cmd > server.log 2>&1 &``.

        :param command: Shell command string; mutually exclusive with ``argv``.
        :param argv: Argument vector for shell-free execution.
        :param cwd: Working directory inside the sandbox.
        :param env: Extra environment variables merged into the process environment.
            The process and everything it starts can read them; pass credentials
            for HTTPS APIs as project secrets attached to the sandbox instead.
        :param shell: Shell binary to use (e.g. ``"bash"``); overrides auto-detection.
        :param timeout: Caller wait budget in seconds. Omit to wait until the process
            ends. Does not kill the process on expiry.
        :param stdin: Only ``"closed"`` (default): ``run()`` returns no handle to
            write to, so ``"open"`` is refused; use :meth:`start` for that.
        :param execution_timeout: Server-side deadline in seconds. The sandbox kills
            the process tree when this expires. Omitted or ``0`` means no deadline.
        :param keep_logs: How long the sandbox keeps the process log: ``"on_exit_ttl"``
            (default) or ``"until_cleanup"``. ``"none"`` is not accepted: the output is
            read back from the log; use :meth:`start` for a process without one.
        :returns: :class:`~daytona.v2.types.ProcessResult` with ``stdout``, ``stderr``,
            ``output``, ``logs``, ``exit_code``, and ``reason``.

        Example::

            result = await sandbox.process.run("pip install httpx")
            if result.exit_code != 0:
                raise RuntimeError(result.stderr)
        """
        timeout = wait_budget(timeout)
        spec = process_create_spec(
            command,
            argv=argv,
            code=None,
            language=None,
            kind="exec",
            name=name,
            tag=tag,
            session_id=self._session_id,
            cwd=cwd,
            env=env,
            user=user,
            shell=shell,
            login=login,
            stdin=_run_stdin(stdin),
            execution_timeout=execution_timeout,
            terminal=None,
            keep_logs=_run_keep_logs(keep_logs),
            wait_ms=timeout_millis_from_seconds(process_wait_hold(timeout or None)),
            inline_logs=True,
        )
        started = _clock.monotonic()
        payload = expect_process_dto(await self._transport.send(spec))
        info = parse_process(payload)
        handle = AsyncProcessHandle(
            self._sandbox_id, info.id, self._transport, _started_process_kind(info.kind, "exec")
        )
        handle._no_execution_timeout = not info.execution_timeout
        inline = payload.logs
        settled = payload.state.value == "terminal"
        remaining_timeout = _remaining_timeout(timeout, started)
        if settled:
            wait = parse_wait(payload)
        elif remaining_timeout is not None and remaining_timeout <= 0:
            wait = WaitResult(reason="timed_out")
        else:
            wait = await handle.wait(timeout=remaining_timeout)
        if settled and inline is not None and inline.eof:
            logs = parse_log_page(inline).items
        else:
            logs = await _all_logs(
                handle, max_pages=TIMED_OUT_LOG_PAGE_LIMIT if wait.reason == "timed_out" else None
            )
        stdout = "".join(frame.data for frame in logs if frame.channel in ("stdout", "pty"))
        stderr = "".join(frame.data for frame in logs if frame.channel == "stderr")
        output = "".join(frame.data for frame in logs if frame.channel in ("stdout", "stderr", "pty"))
        return ProcessResult(
            process_id=handle.id,
            reason=wait.reason,
            exit_code=wait.exit_code,
            signal=wait.signal,
            raw_reason=wait.raw_reason,
            stdout=stdout,
            stderr=stderr,
            output=output,
            logs=tuple(logs),
        )

    def connect(self, process: Union[str, ProcessHandleJSON], /) -> AsyncProcessHandle:
        """Reconnect a process by id or by ``handle.to_json()``, without a request."""
        if isinstance(process, Mapping):
            if _required_id(process.get("sandboxId"), "sandboxId") != self._sandbox_id:
                raise create_error("process handle belongs to a different sandbox", 400, "BAD_REQUEST", "SDK")
            return AsyncProcessHandle(
                self._sandbox_id,
                _required_id(process.get("processId"), "processId"),
                self._transport,
                _process_kind(process.get("kind")),
            )
        return AsyncProcessHandle(self._sandbox_id, _required_id(process, "processId"), self._transport)

    async def get(self, process_id: str, /) -> ProcessInfo:
        """Fetch current process metadata by id or live name alias."""
        return parse_process(
            expect_process_dto(
                await self._transport.send(
                    RequestSpec("GET", f"/processes/{path_segment(process_id, 'process id')}")
                )
            )
        )

    async def list(
        self,
        *,
        state: Optional[ProcessStateFilter] = None,
        kind: Optional[ProcessKind] = None,
        session_id: Optional[str] = None,
        name: Optional[str] = None,
        pid: Optional[int] = None,
        tag: Optional[str] = None,
    ) -> ListResult[ProcessInfo]:
        page = parse_process_page(
            await self._transport.send(
                process_list_spec(state=state, kind=kind, session_id=session_id, name=name, pid=pid, tag=tag)
            )
        )
        if tag is not None:
            # A sandbox whose daemon predates tags ignores the filter and
            # returns every process: keep only the tagged ones.
            page = dataclasses.replace(page, items=[item for item in page.items if item.tag == tag])
        return page

    async def kill_all(self, *, tag: str, timeout: Optional[float] = None) -> List[str]:
        """Kill every process with the tag and everything those processes started.

        Returns their process ids once nothing started under the tag is running,
        including detached descendants and survivors of exited processes. The tag
        is reusable after this call. Records and logs are kept. Survivors of
        deleted or expired records are killed too but not listed. A session
        created with the tag is itself a tagged process: this ends its shell
        along with its commands, and the session cannot run more commands.

        ``tag`` is a safe identifier (``[A-Za-z0-9._-]``, 1-128 characters, not
        ``.`` or ``..``). ``timeout`` is how long to wait for them to exit, in
        seconds: more than 0 and at most 60 (fractions allowed, default 10).
        Anything else raises ``BadRequestError`` before any request.
        Raises ``ProcessKillIncompleteError`` when some were still running at
        the timeout, or another start or kill under the tag was in progress;
        retrying is safe. Raises ``UnsupportedOperationError`` on macOS and
        sandboxes without process containment.
        """
        return list(
            expect_kill_processes_response(
                await self._transport.send(process_kill_spec(tag=tag, timeout=timeout))
            ).process_ids
        )


class AsyncPtyService:
    """PTY namespace: interactive terminals."""

    def __init__(self, _process: AsyncProcessService) -> None:
        self._process = _process

    async def start(
        self,
        command: Optional[str] = None,
        *,
        terminal: Optional[TerminalSize] = None,
        cwd: Optional[str] = None,
        env: Optional[Mapping[str, str]] = None,
        name: Optional[str] = None,
        user: Optional[str] = None,
        shell: Optional[str] = None,
        login: Optional[bool] = None,
        stdin: StdinMode = "open",
        execution_timeout: Optional[float] = None,
        keep_logs: KeepLogs = "until_cleanup",
        tag: Optional[str] = None,
    ) -> AsyncProcessHandle:
        """Start a detached PTY process; without ``command`` it runs the sandbox shell.

        ``terminal`` defaults to 80 columns by 24 rows (see
        :class:`~daytona.v2.types.TerminalSize` for the limits). ``TERM`` is
        ``xterm-256color`` unless ``env`` sets it. ``execution_timeout`` is a
        server-side deadline in seconds; omitted or ``0`` means no deadline.
        The PTY's process and everything it starts can read ``env``; pass
        credentials for HTTPS APIs as project secrets attached to the sandbox
        instead.
        """
        return await self._process._start_process(
            command,
            kind="pty",
            cwd=cwd,
            env=_pty_env(env),
            name=name,
            user=user,
            shell=shell,
            login=login,
            stdin=stdin,
            execution_timeout=execution_timeout,
            terminal=terminal if terminal is not None else DEFAULT_TERMINAL_SIZE,
            keep_logs=keep_logs,
            tag=tag,
        )

    async def attach(
        self,
        command: Optional[str] = None,
        *,
        terminal: Optional[TerminalSize] = None,
        cwd: Optional[str] = None,
        env: Optional[Mapping[str, str]] = None,
        name: Optional[str] = None,
        user: Optional[str] = None,
        shell: Optional[str] = None,
        login: Optional[bool] = None,
        stdin: StdinMode = "open",
        execution_timeout: Optional[float] = None,
        keep_logs: KeepLogs = "until_cleanup",
        tag: Optional[str] = None,
    ) -> AsyncPtyConnection:
        """Start a PTY (the options of :meth:`start`) and connect to its terminal.

        The connection delivers the terminal's output from its start,
        including what it wrote before the connection opened. With
        ``keep_logs="none"`` the sandbox drops the log when the process ends,
        so the output of one that ends before the connection opens is not
        delivered. ``connection.handle`` is the started process. If the
        connection fails, the SDK attempts to delete the PTY (best effort).
        """
        handle = await self.start(
            command,
            terminal=terminal,
            cwd=cwd,
            env=env,
            name=name,
            user=user,
            shell=shell,
            login=login,
            stdin=stdin,
            execution_timeout=execution_timeout,
            keep_logs=keep_logs,
            tag=tag,
        )
        try:
            return await handle._attach_from_start()
        except BaseException:
            with anyio.move_on_after(_PTY_CLEANUP_SECONDS, shield=True), contextlib.suppress(Exception):
                await handle.delete()
            raise

    def connect(self, process: Union[str, ProcessHandleJSON], /) -> AsyncProcessHandle:
        """Reconnect a PTY by id or by ``handle.to_json()``, without a request."""
        return self._process.connect(process)

    async def list(self) -> ListResult[ProcessInfo]:
        return await self._process.list(kind="pty")

    async def delete(self, process: Union[str, ProcessHandleJSON], /) -> None:
        """Stop a PTY and delete it and its log."""
        handle = self.connect(process)
        # The pty namespace only owns PTYs: refuse to kill an exec/code process by id.
        info = await handle.get()
        if info.kind != "pty":
            raise UnsupportedOperationError(
                f"pty.delete() is only supported for pty handles; handle kind is {info.kind}",
                status_code=400,
                code=codes.UNSUPPORTED_OPERATION,
                source="SDK",
            )
        try:
            await handle.kill()
        except DaytonaError as exc:
            if exc.code != "PROCESS_TERMINAL":
                raise
        await handle.delete()


# At the end of the module because .session imports AsyncProcessHandle and
# AsyncProcessService from here, also at the end of its module.
from .session import AsyncSession
from .session import _require_id as _require_session_id
