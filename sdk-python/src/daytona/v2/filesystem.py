# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

from __future__ import annotations

import asyncio
import contextlib
import contextvars
import functools
import inspect
import os
import secrets
import stat
import time
from dataclasses import replace
from pathlib import Path
from typing import (
    AsyncIterator,
    Awaitable,
    BinaryIO,
    Callable,
    Dict,
    Final,
    Mapping,
    NamedTuple,
    Optional,
    Protocol,
    Sequence,
)
from urllib.parse import quote

from typing_extensions import Buffer

from ._body_limit import FILE_READ_HINT, validated_max_response_bytes, with_per_call_hint
from ._bridge import BridgeError, on_a_bridge_loop
from ._core import (
    RequestSpec,
    TransportPayload,
    above_timer_maximum,
    bulk_download_spec,
    checked_seconds,
    expect_file_info,
    file_bulk_upload_spec,
    file_download_spec,
    file_upload_spec,
    list_shape,
    parse_bulk_read_result,
    parse_bulk_write_result,
    parse_glob_response,
    parse_grep_response,
    parse_replace_result,
    parse_sse_events_bounded,
    sse_json,
    stream_event_too_large,
    wait_budget,
)
from ._filesystem_inputs import boolean_option, buffer_bytes, path_sequence, sandbox_path, transfer_options
from ._filesystem_watch_events import (
    check_overflow_event as _check_overflow_event,
)
from ._filesystem_watch_events import (
    parse_filesystem_event as _parse_filesystem_event,
)
from ._filesystem_watch_events import (
    parse_watch_error,
)
from ._timestamps import parse_timestamp
from ._transfer_cancel import raise_if_transfer_cancelled as _raise_if_transfer_cancelled
from ._transfer_cancel import transfer_scope
from ._transport import AsyncTransport
from ._transport_errors import stream_failure
from .errors import (
    ConnectionError,
    DaytonaError,
    PayloadTooLargeError,
    TextDecodeError,
    TransferCancelledError,
    create_error,
)
from .types import (
    BulkReadResult,
    BulkWriteResult,
    FileInfo,
    FileMatch,
    FileSearchResult,
    FilesystemEvent,
    JsonValue,
    ListResult,
    ReplaceResult,
    TransferCancelSignal,
    TransferProgressCallback,
)

WATCH_STOP_JOIN_TIMEOUT_SECONDS: Final[float] = 5.0
# The most fs / overflow events a watch holds before its stream's `start`
# (delivered after it); one more is a malformed stream. Raising it is additive.
WATCH_MAX_EVENTS_BEFORE_START: Final[int] = 4096
# The most bytes a watch's stream may send before `start` (every byte,
# counted as it arrives, so one never-ending event is bounded too): 4096
# events of 256 bytes, about twice a typical event. One byte more is a
# malformed stream, like the count cap.
WATCH_MAX_BYTES_BEFORE_START: Final[int] = 1_048_576
_FILE_TRANSFER_CHUNK_BYTES: Final[int] = 64 * 1024
_UPLOAD_BOUNDARY_PREFIX: Final[str] = "daytona-upload-"


class _ByteStream(Protocol):
    def iter_bytes(self) -> AsyncIterator[bytes]: ...

    async def close(self) -> None: ...


WatchEventCallback = Callable[[FilesystemEvent], Optional[Awaitable[None]]]
"""``watch_dir()`` event callback; may be a coroutine function."""
WatchOverflowCallback = Callable[[], Optional[Awaitable[None]]]
"""``watch_dir()`` overflow callback: the sandbox dropped events; may be a coroutine function."""
WatchExitCallback = Callable[[Optional[Exception]], Optional[Awaitable[None]]]
"""``watch_dir()`` exit callback: ``None`` after ``stop()``, else the error that ended the watch."""


async def _invoke(result: None | Awaitable[None]) -> None:
    if inspect.isawaitable(result):
        await result


def _watch_spec(path: str, *, recursive: bool) -> RequestSpec:
    params: Dict[str, JsonValue] = {"path": path}
    if recursive:
        params["recursive"] = True
    return RequestSpec(
        "GET",
        "/files/watch",
        params=params,
        timeout=None,
        unbounded_read=True,
        headers={"Accept": "text/event-stream"},
    )


# The delivery a watch callback (or ``on_exit``) runs in: set for exactly
# that call and inherited by the tasks it starts, so a ``stop()`` /
# ``wait_for_exit()`` the callback makes, directly or from a child task, is
# told apart from an external one.
class _Delivery:
    """One callback delivery's token: it names its watch, so a task the
    callback started is still the watch's own after the callback returned."""

    __slots__ = ("watch",)

    def __init__(self, watch: AsyncWatchHandle) -> None:
        self.watch = watch


_WATCH_DELIVERY: contextvars.ContextVar[object | None] = contextvars.ContextVar(
    "_WATCH_DELIVERY", default=None
)


class AsyncWatchHandle:
    """A running directory watch, returned by ``fs.watch_dir()``.

    Callbacks run one at a time, in order, and are awaited. A failing event or
    overflow callback ends the watch: that error becomes :attr:`exit_error`
    and is passed to ``on_exit``. Never constructed directly.
    A server ``error`` event (for example, a macOS access denial) ends the
    watch with the typed error carried by that event.

    To stop a watch from an event, signal the code that holds the handle (an
    ``asyncio.Event``, or a ``threading.Event`` with the synchronous client)
    and call ``stop()`` there; this works in every case. As a shorthand, after
    a direct ``await watch_dir(...)`` a callback can call ``stop()`` on the
    returned handle itself: callbacks are held until ``watch_dir()`` has
    returned its handle. When ``watch_dir()`` runs inside another task
    (``asyncio.gather``, ``asyncio.create_task``, or ``asyncio.wait_for`` on
    Python 3.10-3.11), or with the synchronous client, the first events can
    reach the callback before the caller holds the handle.

    With the synchronous client, callbacks run on the SDK's event-loop thread:
    there a callback may call its own watch's ``stop()`` (which then returns
    without waiting), ``wait_for_exit()`` and ``exit_error`` (which return the
    current exit error), but no other synchronous SDK call (another watch's
    included): that raises ``BridgeError``.
    """

    # Called on the bridge loop thread (from a callback the SDK runs), the
    # synchronous twin's stop() / wait_for_exit() use these non-blocking
    # methods instead of blocking on the loop they run on.
    _SYNC_LOOP_VARIANTS: Mapping[str, str] = {"stop": "_stop_nowait", "wait_for_exit": "_exit_error_now"}
    # Called on the caller's thread as the synchronous twin's stop() is
    # handed to the loop: a blocking callback holds the loop, so the stop
    # coroutine itself only runs once the loop is free again.
    _SYNC_ON_SUBMIT: Mapping[str, str] = {"stop": "_request_stop"}

    def __init__(self, _stream: _ByteStream, _on_exit: Optional[WatchExitCallback] = None) -> None:
        self._stream = _stream
        self._reader: asyncio.Task[None] | None = None
        self._on_exit = _on_exit
        self._stopped = False
        self._closing = False
        self._stop_task: asyncio.Task[None] | None = None
        # The token of the callback (or on_exit) call in progress; None between calls.
        self._active_delivery: object | None = None
        self._exited = asyncio.Event()
        # Set once on_exit has returned: an external stop() returns after it.
        self._exit_done = asyncio.Event()
        self._exit_error: Exception | None = None
        self._exit_notified = False
        # Set once watch_dir() has handed the handle to its caller (or the
        # watch is stopped): no callback, on_exit included, runs before.
        self._published = asyncio.Event()

    def _publish(self) -> None:
        """Let callbacks run: watch_dir() has returned this handle (the
        synchronous twin calls it once it has built its own handle)."""
        self._published.set()

    @property
    def exit_error(self) -> Exception | None:
        """Why the watch ended: ``None`` while running or after ``stop()``."""
        return self._exit_error

    async def _record_exit(self, error: Exception | None, *, notify: bool = True) -> None:
        if self._exit_notified:
            return
        self._exit_notified = True
        self._exit_error = error
        self._exited.set()
        try:
            if notify and self._on_exit is not None:
                await self._published.wait()
                on_exit = self._on_exit
                # An on_exit failure is contained: the watch has already ended.
                with contextlib.suppress(Exception):
                    await self._deliver(lambda: on_exit(self._exit_error))
        finally:
            self._exit_done.set()

    async def _deliver(self, callback: Callable[[], None | Awaitable[None]]) -> None:
        """Run one callback as a delivery of this watch (see ``_WATCH_DELIVERY``)."""
        token = _Delivery(self)
        self._active_delivery = token
        reset = _WATCH_DELIVERY.set(token)
        try:
            await _invoke(callback())
        finally:
            _WATCH_DELIVERY.reset(reset)
            self._active_delivery = None

    def _own_call(self) -> bool:
        """Whether the caller is this watch's running callback (or a task it started)."""
        return self._active_delivery is not None and _WATCH_DELIVERY.get() is self._active_delivery

    async def wait_for_exit(self) -> Exception | None:
        """Wait until the watch ends and return :attr:`exit_error` (its own callback: at once).

        Called by the watch's own callback, it returns the current exit error
        without waiting for itself.
        """
        if self._own_call():
            return self.exit_error
        await self._exited.wait()
        return self.exit_error

    async def stop(self) -> None:
        """Stop the watch, once a running callback and ``on_exit`` finish (its own callback: at once).

        A callback (or ``on_exit``) may call ``stop()`` on its own watch, also
        from a task it started; that call returns without waiting for itself.
        """
        own = self._own_call()
        self._stopped = True
        # A reader holding an event for an unpublished handle drops it now.
        self._published.set()
        if not self._closing:
            self._closing = True
            # A stream that fails to close must not stop us from waiting for
            # the reader; after stop() the watch ends without an error.
            with contextlib.suppress(Exception):
                await self._stream.close()
        reader = self._reader
        if reader is None:
            await self._record_exit(None)
            return
        if own or reader is asyncio.current_task():
            return
        # Closing the stream ends the reader's iteration. Wait on the exit
        # EVENTS, not the task, so a reader failure is reported through
        # exit_error rather than raised here; the bound guards against a
        # reader stuck in stream I/O. A callback still running, and on_exit,
        # are waited for in full, so neither is in flight when stop() returns.
        with contextlib.suppress(asyncio.TimeoutError):
            await asyncio.wait_for(self._exited.wait(), timeout=WATCH_STOP_JOIN_TIMEOUT_SECONDS)
        if self._exited.is_set() or self._active_delivery is not None:
            await self._exit_done.wait()

    def _owns_caller(self) -> bool:
        """Whether the caller runs in a delivery of this watch, or in a task
        one started, even after that delivery returned (the token travels in
        the task's context)."""
        token = _WATCH_DELIVERY.get()
        return isinstance(token, _Delivery) and token.watch is self

    def _refuse_other_watch(self, method: str) -> None:
        if not self._owns_caller():
            raise BridgeError(
                f"a synchronous watch callback runs on the SDK's event-loop thread, where only its own "
                f"watch's stop() / wait_for_exit() work; {method}() on another watch cannot block there. "
                "Use the async client (AsyncDaytona) to coordinate several watches."
            )

    def _stop_nowait(self) -> None:
        """Stop without waiting: no event is delivered after this returns, and
        the stream closes in the background (see ``_SYNC_LOOP_VARIANTS``)."""
        self._refuse_other_watch("stop")
        self._stopped = True
        self._published.set()
        if self._stop_task is None:
            self._stop_task = asyncio.ensure_future(self.stop())

    def _request_stop(self) -> None:
        """Mark the watch stopped from any thread: the reader delivers nothing
        after the callback in flight. Touches no loop state (one attribute
        write); ``stop()``, running on the loop next, does the rest."""
        self._stopped = True

    def _exit_error_now(self) -> Exception | None:
        self._refuse_other_watch("wait_for_exit")
        return self._exit_error


# Server ceiling on a pre-signed file URL's lifetime (7 days). The API rejects
# an ``expires`` further ahead than this, so the SDK refuses it before the
# request; never-expiring links do not exist.
SIGNED_FILE_MAX_TTL_SECONDS = 604_800

# ``(method, path, expires) -> response body`` of the API's
# ``POST …/files/sign``: ``method`` is ``GET`` for a download link and ``POST``
# for an upload link, ``expires`` an absolute unix time in seconds.
FileUrlSigner = Callable[[str, str, int], Awaitable[TransportPayload]]


class AsyncFileSystemService:
    """Sandbox filesystem namespace. All sandbox paths must be absolute strings
    starting with ``/``; relative paths are refused with ``BadRequestError``.
    Local upload/download paths are not subject to this rule.
    """

    # The synchronous watch_dir() publishes the watch once it has built its
    # own handle (see AsyncWatchHandle._publish).
    _SYNC_AFTER_WRAP: Mapping[str, str] = {"watch_dir": "_publish"}

    def __init__(
        self,
        _transport: AsyncTransport,
        *,
        _file_url_signer: Optional[FileUrlSigner] = None,
    ) -> None:
        self._transport = _transport
        self._file_url_signer = _file_url_signer

    async def read_bytes(self, path: str, /, *, max_response_bytes: Optional[int] = None) -> bytes:
        """Read a file as bytes, holding the whole file in memory.

        No total deadline (it fails only when no bytes move for the client's
        ``request_timeout``; with a ``request_timeout`` of ``0``, nothing
        bounds it). ``max_response_bytes`` replaces the client's cap on the
        body for this call (``None`` keeps the client's cap, ``0`` means no
        limit, and any other value (negative, fractional, boolean, string,
        above 2**53 - 1) is a ``BadRequestError``); a larger body raises
        ``PayloadTooLargeError`` before it is read in full. For large files, or
        content from a sandbox you do not trust, use :meth:`download_file`,
        which streams to disk with progress and cancellation.
        """
        spec = file_download_spec(sandbox_path(path), timeout=None)
        if max_response_bytes is not None:
            spec = replace(
                spec,
                max_response_bytes=validated_max_response_bytes("max_response_bytes", max_response_bytes),
            )
        try:
            return await self._transport.raw(spec)
        except PayloadTooLargeError as error:
            raise with_per_call_hint(error, FILE_READ_HINT) from error.__cause__

    async def read_text(self, path: str, /, *, max_response_bytes: Optional[int] = None) -> str:
        """Read a UTF-8 text file (see :meth:`read_bytes` for its bounds).

        Decoding is strict: content that is not valid UTF-8 raises
        ``TextDecodeError`` naming the path (read it with :meth:`read_bytes`
        instead). That error is a ``BadRequestError`` and also a
        ``UnicodeDecodeError`` carrying the decoder's fields, with the
        decoder's error as its cause. A leading byte-order mark is kept as
        ``\\ufeff``.
        """
        content = await self.read_bytes(path, max_response_bytes=max_response_bytes)
        try:
            return content.decode("utf-8")
        except UnicodeDecodeError as error:
            raise TextDecodeError(
                f"file {path} is not valid UTF-8; use read_bytes() for its bytes",
                encoding=error.encoding,
                object=error.object,
                start=error.start,
                end=error.end,
                reason=error.reason,
            ) from error

    async def write_bytes(self, path: str, content: Buffer, /, *, atomic: bool = False) -> None:
        """Write a bytes-like buffer to an absolute path, optionally atomically."""
        spec = file_upload_spec(
            sandbox_path(path),
            buffer_bytes(content, "content"),
            timeout=None,
            atomic=boolean_option(atomic, "atomic"),
        )
        await self._transport.send(spec)

    async def write_text(self, path: str, content: str, /, *, atomic: bool = False) -> None:
        """Write a UTF-8 text file, optionally via temp-file + rename."""
        if not isinstance(content, str):
            raise create_error("content must be a string", 400, "BAD_REQUEST", "SDK")
        await self.write_bytes(path, content.encode("utf-8"), atomic=atomic)

    async def presigned_download_url(self, path: str, /, *, expires_in_seconds: int = 3600) -> str:
        """Return a pre-signed download URL for a sandbox file.

        The signature is minted by the API; ``expires_in_seconds``
        must be between 1 and :data:`SIGNED_FILE_MAX_TTL_SECONDS` (7 days).
        """
        return await self._presigned_url("GET", "/files/download", path, expires_in_seconds)

    async def presigned_upload_url(self, path: str, /, *, expires_in_seconds: int = 3600) -> str:
        """Return a pre-signed upload URL for a sandbox file.

        The signature is minted by the API; ``expires_in_seconds``
        must be between 1 and :data:`SIGNED_FILE_MAX_TTL_SECONDS` (7 days).
        """
        return await self._presigned_url("POST", "/files/upload", path, expires_in_seconds)

    async def write_many(self, files: Mapping[str, Buffer], /, *, atomic: bool = False) -> BulkWriteResult:
        """Write absolute paths mapped to bytes-like buffers, optionally atomically per file."""
        if not isinstance(files, Mapping):
            raise create_error(
                "files must be a mapping of paths to bytes-like values", 400, "BAD_REQUEST", "SDK"
            )
        contents = {
            sandbox_path(path, "files key"): buffer_bytes(content, f"files[{path!r}]")
            for path, content in files.items()
        }
        spec = file_bulk_upload_spec(contents, timeout=None, atomic=boolean_option(atomic, "atomic"))
        payload = await self._transport.send(spec)
        if isinstance(payload, bytes):
            raise create_error("expected JSON object", 400, "BAD_REQUEST", "SDK")
        return parse_bulk_write_result(payload)

    async def upload_file(
        self,
        local_path: str | os.PathLike[str],
        remote_path: str,
        /,
        *,
        on_progress: TransferProgressCallback | None = None,
        cancel: TransferCancelSignal | None = None,
        atomic: bool = False,
    ) -> None:
        """Stream a local file into the sandbox without buffering it whole in memory.

        ``cancel`` is any object with ``is_set()`` and raises
        ``TransferCancelledError``, as for :meth:`download_file`. Without
        ``atomic=True`` the upload writes the destination in place, so a
        cancelled or failed upload can leave it truncated; use
        ``atomic=True`` (a temporary file renamed into place) when readers
        must see either the old file or the whole new one. On a filesystem
        that cannot rename atomically (such as a volume mount)
        ``atomic=True`` raises
        :class:`~daytona.v2.errors.AtomicUploadUnsupportedError`; the SDK
        never retries non-atomically.
        """
        if not isinstance(local_path, (str, os.PathLike)):
            raise create_error(
                "local_path must be a path to a local file; use write_bytes() or write_text() for in-memory content",
                400,
                "BAD_REQUEST",
                "SDK",
            )
        sandbox_path(remote_path, "remote_path")
        transfer_options(cancel, on_progress)
        boolean_option(atomic, "atomic")
        _raise_if_transfer_cancelled(cancel)
        source_path = Path(local_path)
        source_stat = source_path.stat()
        if not stat.S_ISREG(source_stat.st_mode):
            raise create_error("local_path must be a regular file", 400, "BAD_REQUEST", "SDK")
        total_bytes = source_stat.st_size
        filename = source_path.name or "file"
        boundary = _multipart_boundary()
        preamble = _multipart_preamble(boundary, filename)
        closing = _multipart_closing_boundary(boundary)
        headers = {
            "Content-Type": f"multipart/form-data; boundary={boundary}",
            "Content-Length": str(len(preamble) + total_bytes + len(closing)),
        }
        retry_progress = _RetryProgress(on_progress)
        # The body generator observes `cancel` while it streams; once it is
        # exhausted the request is still in flight (server-side processing),
        # so the send itself is raced against the signal too.
        async with transfer_scope(cancel) as watch:
            await watch.run(
                self._transport.request(
                    "POST",
                    "/files/upload",
                    transfer=True,
                    params=_atomic_params(path=remote_path, atomic=atomic),
                    headers=headers,
                    content_factory=lambda attempt: _upload_multipart_content(
                        source_path,
                        preamble=preamble,
                        closing=closing,
                        total_bytes=total_bytes,
                        on_progress=retry_progress.callback_for_attempt(attempt),
                        cancel=cancel,
                    ),
                ),
            )

    async def download_file(
        self,
        remote_path: str,
        local_path: str | os.PathLike[str],
        /,
        *,
        on_progress: TransferProgressCallback | None = None,
        cancel: TransferCancelSignal | None = None,
    ) -> None:
        """Stream ``remote_path`` to ``local_path`` without holding it in memory.

        Writes to a unique temporary file in the destination directory and
        renames it over ``local_path`` on success; on an error or a
        cancellation that temporary file is removed. A ``local_path`` that is
        a directory, or a symbolic link to one, raises ``BadRequestError``
        before any request; any other link is replaced by the downloaded
        file, which takes the permissions of the link's target when that is a
        file. ``on_progress(bytes,
        total)`` reports decoded file bytes (``total`` from ``Content-Length``
        when known and not compressed); ``cancel`` is any object with ``is_set()`` and
        raises ``TransferCancelledError``: a ``threading.Event`` stops a
        stalled transfer as soon as it is set, from any thread (on CPython
        3.10 to 3.15; elsewhere, and for subclasses, within 50 ms). Any other
        object, an ``asyncio.Event`` included, is checked every 50 ms while
        the transfer waits on the network.
        """
        sandbox_path(remote_path, "remote_path")
        transfer_options(cancel, on_progress)
        destination_path = Path(local_path)
        _raise_if_transfer_cancelled(cancel)
        # Read once, before the request: a directory is refused before any
        # byte is transferred, and the same read gives the final file mode.
        final_mode = _download_destination_mode(destination_path)
        bytes_written = 0
        progress_calls = 0
        temporary_path: Path | None = None
        async with transfer_scope(cancel) as watch:
            stream = await watch.run(
                self._transport.open_stream(file_download_spec(remote_path, timeout=None)),
            )
            total_bytes = _decoded_content_length(stream.headers)
            try:
                temporary_path, handle = _open_download_staging_file(destination_path)
                with handle:
                    iterator = stream.iter_bytes().__aiter__()
                    while True:
                        try:
                            chunk = await watch.run(anext(iterator))
                        except StopAsyncIteration:
                            break
                        _raise_if_transfer_cancelled(cancel)
                        await asyncio.to_thread(handle.write, chunk)
                        bytes_written += len(chunk)
                        if on_progress is not None:
                            _report_transfer_progress(on_progress, bytes_written, total_bytes)
                            progress_calls += 1
                    _raise_if_length_mismatch(bytes_written, total_bytes)
                    _raise_if_transfer_cancelled(cancel)
                    if final_mode is not None and hasattr(os, "fchmod"):
                        await asyncio.to_thread(os.fchmod, handle.fileno(), final_mode)
                if (
                    on_progress is not None
                    and total_bytes is not None
                    and (progress_calls == 0 or bytes_written != total_bytes)
                ):
                    _report_transfer_progress(on_progress, bytes_written, total_bytes)
                assert temporary_path is not None
                await asyncio.to_thread(os.replace, temporary_path, destination_path)
            except TransferCancelledError:
                if temporary_path is not None:
                    with contextlib.suppress(FileNotFoundError):
                        temporary_path.unlink()
                await stream.close()
                raise
            except BaseException:
                if temporary_path is not None:
                    with contextlib.suppress(FileNotFoundError):
                        temporary_path.unlink()
                raise
            finally:
                await stream.close()

    async def read_many(
        self, paths: Sequence[str], /, *, max_response_bytes: Optional[int] = None
    ) -> BulkReadResult:
        """Read multiple files, buffering each returned file in memory before returning.

        The whole response is held in memory. For large files, or content from a
        sandbox you do not trust, use :meth:`download_file`, which streams to disk
        with progress and cancellation.

        Non-200 responses raise the typed SDK error inside the transport;
        only a 200 multipart body reaches the parser. The limits are those of
        :meth:`read_bytes`; ``max_response_bytes`` applies to the whole
        multipart body.

        Each path is read once, and the result holds one entry per path, in
        ``files`` or in ``errors``, under the path as it was passed (a Windows
        sandbox's backslash spelling is mapped back to it). A file that fails
        while it is sent is in ``errors`` only. A response that answers a path
        that was not asked for, answers a path twice (other than a file
        followed by its error), leaves one out, has a part without a name or
        with malformed headers, or carries data after its end raises
        ``BadRequestError``.
        """
        limit = (
            None
            if max_response_bytes is None
            else validated_max_response_bytes("max_response_bytes", max_response_bytes)
        )
        checked_paths = [
            sandbox_path(path, f"paths[{index}]") for index, path in enumerate(path_sequence(paths, "paths"))
        ]
        spec = bulk_download_spec(checked_paths, timeout=None)
        request_kwargs = {"json": spec.json_body}
        if spec.timeout is not None:
            request_kwargs["timeout"] = spec.timeout
        try:
            if limit is None:
                response = await self._transport.request(
                    spec.method, spec.path, transfer=True, **request_kwargs
                )
            else:
                response = await self._transport.request(
                    spec.method, spec.path, transfer=True, max_response_bytes=limit, **request_kwargs
                )
        except PayloadTooLargeError as error:
            raise with_per_call_hint(error, FILE_READ_HINT) from error.__cause__
        return parse_bulk_read_result(
            response.content, paths=checked_paths, content_type=response.headers.get("content-type")
        )

    async def list(self, path: str, /, *, depth: Optional[int] = None) -> ListResult[FileInfo]:
        """List directory entries as typed ``FileInfo`` items (``items``, ``next_cursor``).

        ``depth`` is how many levels to descend: omitted lists ``path``'s own
        entries (``1``); the sandbox accepts 1 to 32 and refuses a recursive
        listing of more than 10,000 entries with
        :class:`~daytona.v2.errors.BadRequestError` (try a smaller depth).
        """
        params: Dict[str, JsonValue] = {"path": sandbox_path(path)}
        if depth is not None:
            if isinstance(depth, bool) or not isinstance(depth, int):
                raise create_error("depth must be an integer", 400, "BAD_REQUEST", "SDK")
            params["depth"] = depth
        raw_items, next_cursor = list_shape(
            await self._transport.send(RequestSpec("GET", "/files", params=params)),
            description="file list response",
        )
        items = [expect_file_info(item) for item in raw_items]
        return ListResult(items=items, next_cursor=next_cursor)

    async def stat(self, path: str, /) -> FileInfo:
        """Return file metadata."""
        return expect_file_info(
            await self._transport.send(RequestSpec("GET", "/files/info", params={"path": sandbox_path(path)}))
        )

    async def mkdir(self, path: str, /, *, mode: str = "0755") -> None:
        """Create a directory."""
        await self._transport.send(
            RequestSpec("POST", "/files/folder", params={"path": sandbox_path(path), "mode": mode})
        )

    async def remove(self, path: str, /, *, recursive: bool = False, timeout: Optional[float] = None) -> None:
        """Remove a file, or a directory with ``recursive=True``.

        Work over a large tree can take longer than the client's
        ``request_timeout``; ``timeout`` replaces it for this call, as a total
        deadline in seconds. ``0``, or a value above 2,147,483.647 (about 24.8
        days), means no limit; omitted, the client's request timeout applies.
        A negative, non-finite or boolean value raises ``BadRequestError``
        before any request. A timeout ends the call, not the work in the
        sandbox.
        """
        await self._transport.send(
            RequestSpec(
                "DELETE",
                "/files",
                params={"path": sandbox_path(path), "recursive": recursive},
                timeout=wait_budget(timeout),
            )
        )

    async def move(self, source: str, destination: str, /, *, timeout: Optional[float] = None) -> None:
        """Move or rename a file or directory.

        ``timeout`` replaces the client's ``request_timeout`` for this call,
        which a move to another file system (a copy in the sandbox) can
        outlast: a total deadline in seconds; ``0``, or a value above
        2,147,483.647 (about 24.8 days), means no limit; omitted, the client's
        request timeout applies. A negative, non-finite or boolean value
        raises ``BadRequestError`` before any request.

        The SDK does not retry a move that timed out or failed (only a 401,
        which the sandbox refuses before moving anything, is re-sent once with
        a fresh token). A timeout ends the call, not the move: the move may
        still be running in the sandbox, or have finished, so check the
        destination (for example with :meth:`stat`) before moving again.
        """
        spec = RequestSpec(
            "POST",
            "/files/move",
            params={
                "source": sandbox_path(source, "source"),
                "destination": sandbox_path(destination, "destination"),
            },
        )
        if timeout is not None:
            seconds = checked_seconds(timeout)
            spec = replace(spec, timeout=0 if seconds == 0 or above_timer_maximum(seconds) else seconds)
        await self._transport.send(spec)

    async def grep(
        self, path: str, pattern: str, /, *, timeout: Optional[float] = None
    ) -> FileSearchResult[FileMatch]:
        """Search file contents under ``path`` for the literal substring ``pattern``.

        Returns matches with one-based line numbers, as the sandbox user sees
        them. Directories and files below ``path`` that the sandbox user cannot
        read are not searched; ``skipped`` lists their absolute paths (at most
        1000). Only an unreadable ``path`` itself raises
        :class:`~daytona.v2.errors.FileAccessDeniedError`.

        Work over a large tree can take longer than the client's
        ``request_timeout``; ``timeout`` replaces it for this call, as a total
        deadline in seconds. ``0``, or a value above 2,147,483.647 (about 24.8
        days), means no limit; omitted, the client's request timeout applies.
        A negative, non-finite or boolean value raises ``BadRequestError``
        before any request. A timeout ends the call, not the work in the
        sandbox.
        """
        return parse_grep_response(
            await self._transport.send(
                RequestSpec(
                    "GET",
                    "/files/find",
                    params={"path": sandbox_path(path), "pattern": pattern},
                    timeout=wait_budget(timeout),
                )
            )
        )

    async def glob(
        self, path: str, pattern: str, /, *, timeout: Optional[float] = None
    ) -> FileSearchResult[str]:
        """Return the absolute paths under ``path`` whose base name matches the glob ``pattern``.

        The walk is recursive and matches every entry it visits: files,
        directories, and ``path`` itself. ``pattern`` supports ``*`` (any run of
        characters) and ``?`` (one character) only; there are no character
        classes or braces, and ``**`` is the same as ``*``. Symbolic links are
        not followed. Directories below ``path`` that the sandbox user cannot read are not
        searched; ``skipped`` lists their absolute paths (at most 1000). Only an
        unreadable ``path`` itself raises
        :class:`~daytona.v2.errors.FileAccessDeniedError`.

        Work over a large tree can take longer than the client's
        ``request_timeout``; ``timeout`` replaces it for this call, as a total
        deadline in seconds. ``0``, or a value above 2,147,483.647 (about 24.8
        days), means no limit; omitted, the client's request timeout applies.
        A negative, non-finite or boolean value raises ``BadRequestError``
        before any request. A timeout ends the call, not the work in the
        sandbox.
        """
        return parse_glob_response(
            await self._transport.send(
                RequestSpec(
                    "GET",
                    "/files/search",
                    params={"path": sandbox_path(path), "pattern": pattern},
                    timeout=wait_budget(timeout),
                )
            )
        )

    async def replace(
        self, files: Sequence[str], pattern: str, new_value: str, /, *, timeout: Optional[float] = None
    ) -> ListResult[ReplaceResult]:
        """Replace the literal substring ``pattern`` with ``new_value`` in ``files``.

        Work over a large tree can take longer than the client's
        ``request_timeout``; ``timeout`` replaces it for this call, as a total
        deadline in seconds. ``0``, or a value above 2,147,483.647 (about 24.8
        days), means no limit; omitted, the client's request timeout applies.
        A negative, non-finite or boolean value raises ``BadRequestError``
        before any request. A timeout ends the call, not the work in the
        sandbox.
        """
        checked_files = [
            sandbox_path(path, f"files[{index}]") for index, path in enumerate(path_sequence(files, "files"))
        ]
        items, next_cursor = list_shape(
            await self._transport.send(
                RequestSpec(
                    "POST",
                    "/files/replace",
                    json_body={"files": checked_files, "pattern": pattern, "newValue": new_value},
                    timeout=wait_budget(timeout),
                )
            ),
            description="replace response",
        )
        return ListResult(items=[parse_replace_result(item) for item in items], next_cursor=next_cursor)

    async def chmod(
        self,
        path: str,
        /,
        *,
        mode: Optional[str] = None,
        owner: Optional[str] = None,
        group: Optional[str] = None,
        timeout: Optional[float] = None,
    ) -> None:
        """Set file permissions and ownership.

        ``timeout`` replaces the client's ``request_timeout`` for this call,
        as a total deadline in seconds (a slow sandbox file system can outlast
        it). ``0``, or a value above 2,147,483.647 (about 24.8 days), means no
        limit; omitted, the client's request timeout applies. A negative,
        non-finite or boolean value raises ``BadRequestError`` before any
        request. A timeout ends the call, not the work in the sandbox.
        """
        params: Dict[str, JsonValue] = {"path": sandbox_path(path)}
        if mode is not None:
            params["mode"] = mode
        if owner is not None:
            params["owner"] = owner
        if group is not None:
            params["group"] = group
        await self._transport.send(
            RequestSpec("POST", "/files/permissions", params=params, timeout=wait_budget(timeout))
        )

    async def watch_dir(
        self,
        path: str,
        on_event: WatchEventCallback,
        /,
        *,
        recursive: bool = False,
        on_overflow: Optional[WatchOverflowCallback] = None,
        on_exit: Optional[WatchExitCallback] = None,
    ) -> AsyncWatchHandle:
        """Watch ``path`` for changes, calling ``on_event`` for each one.

        Returns once the watch is established; callbacks are held until it has
        returned its handle (see :class:`AsyncWatchHandle` for stopping a watch
        from an event). Callbacks (plain or coroutine functions) run one at a
        time, in order.
        A failing ``on_event`` or
        ``on_overflow`` ends the watch with that error; ``on_exit`` runs once
        when the watch ends, and its own failure is ignored. A server ``error``
        event (for example, a macOS access denial) ends the watch with its typed
        error. A failure before ``start``, including a server ``error`` event,
        is raised from this call and does not call ``on_exit``;
        a stream that sends more than 4096 events, or more than 1 MiB, before
        ``start`` is one (``BadRequestError``). After ``start`` an event larger
        than the client's ``max_response_bytes`` ends the watch with
        ``PayloadTooLargeError``.
        """
        sandbox_path(path)
        if not isinstance(recursive, bool):
            raise create_error("recursive must be a boolean", 400, "BAD_REQUEST", "SDK")
        if not callable(on_event):
            raise create_error("on_event must be callable", 400, "BAD_REQUEST", "SDK")
        stream = await self._transport.open_stream(_watch_spec(path, recursive=recursive))
        handle = AsyncWatchHandle(stream, on_exit)
        ready = asyncio.Event()
        reader_error: list[Exception] = []
        callback_error: list[Exception] = []

        # The stream's bytes are counted as they arrive: before start the
        # whole stream (every frame, data-less and comment-only ones too) may
        # not pass WATCH_MAX_BYTES_BEFORE_START, after it each event is
        # bounded by the client's max_response_bytes.
        started = False

        def event_limit(completed: int) -> Optional[int]:
            if started:
                return client_limit or None
            remaining = WATCH_MAX_BYTES_BEFORE_START - completed
            return remaining if client_limit <= 0 else min(remaining, client_limit)

        def event_too_large(completed: int) -> Exception:
            remaining = WATCH_MAX_BYTES_BEFORE_START - completed
            if started or 0 < client_limit < remaining:
                return stream_event_too_large("filesystem watch stream", client_limit)
            return create_error(
                f"expected filesystem watch stream: it sent more than {WATCH_MAX_BYTES_BEFORE_START} bytes before start",
                400,
                "BAD_REQUEST",
                "SDK",
            )

        # Events read before start, delivered after it (none, from a
        # well-behaved toolbox): the reader must keep reading until start, but
        # holds at most WATCH_MAX_EVENTS_BEFORE_START of them.
        held: list[Callable[[], None | Awaitable[None]]] = []

        async def deliver(callback: Callable[[], None | Awaitable[None]] | None) -> None:
            # No callback runs before watch_dir() has handed out the handle
            # (events arriving with start wait here); a watch stopped
            # meanwhile delivers nothing more.
            await handle._published.wait()
            pending = [*held, *([] if callback is None else [callback])]
            held.clear()
            for next_callback in pending:
                if handle._stopped:
                    return
                try:
                    await handle._deliver(next_callback)
                except Exception as exc:
                    callback_error.append(exc)
                    raise
                # A plain callback never suspends, and a buffered backlog is
                # read without suspending either: hand the loop to its other
                # tasks (an external stop(), other calls) between deliveries.
                await asyncio.sleep(0)

        client_limit = self._transport.max_response_bytes

        async def read_events() -> None:
            nonlocal started
            early_events = 0
            exit_error: Exception | None = None
            try:
                async for event_name, data, _id, _size in parse_sse_events_bounded(
                    stream.iter_bytes(), limit=event_limit, too_large=event_too_large
                ):
                    if handle._stopped:
                        break
                    if event_name == "error":
                        raise parse_watch_error(data)
                    callback: Callable[[], None | Awaitable[None]] | None = None
                    if event_name in ("fs", "overflow") and not started:
                        # Every listed event before start counts toward the
                        # cap, whether or not a callback handles it.
                        early_events += 1
                        if early_events > WATCH_MAX_EVENTS_BEFORE_START:
                            raise create_error(
                                f"expected filesystem watch stream: it sent more than "
                                f"{WATCH_MAX_EVENTS_BEFORE_START} events before start",
                                400,
                                "BAD_REQUEST",
                                "SDK",
                            )
                    if event_name == "start":
                        if not started:
                            started = True
                            ready.set()
                            if held:
                                await deliver(None)
                        continue
                    if event_name == "fs":
                        event = _parse_filesystem_event(sse_json("fs", data, "filesystem watch event"))
                        callback = functools.partial(on_event, event)
                    elif event_name == "overflow":
                        _check_overflow_event(data)
                        callback = on_overflow
                    if callback is None:
                        continue
                    if started:
                        await deliver(callback)
                    else:
                        held.append(callback)
                # A stream that ends on its own is a dropped connection, as a
                # truncated body is (the transport raises ConnectionError).
                if started:
                    if not handle._stopped:
                        exit_error = ConnectionError("filesystem watch stream ended unexpectedly")
                else:
                    # Ended before start: watch_dir() raises it (no handle was
                    # returned), unless watch_dir() itself stopped the handle.
                    if not handle._stopped:
                        reader_error.append(ConnectionError("filesystem watch stream ended before start"))
                    ready.set()
            except Exception as caught:
                # A body the HTTP client could not finish reading is reported
                # in the SDK's words, with the client's error as the cause; a
                # callback's own error is kept as it is.
                exc = (
                    caught
                    if caught in callback_error
                    else stream_failure(caught, "filesystem watch stream failed")
                )
                if not started:
                    # watch_dir() raises this; the watch never started, so the
                    # exit callback does not run (as in the TypeScript SDK).
                    if not handle._stopped:
                        reader_error.append(exc)
                    ready.set()
                elif not handle._stopped or caught in callback_error:
                    # A failing callback ends the watch with its error, even
                    # when stop() was called while it ran.
                    exit_error = exc
            finally:
                # _record_exit must run whatever close() does: it is what wakes
                # wait_for_exit()/stop() and fires on_exit. A close() failure is
                # the exit error if nothing earlier already was, unless the
                # caller stopped the watch (then it ends without an error).
                try:
                    await stream.close()
                except Exception as close_error:
                    if not handle._stopped:
                        exit_error = exit_error or close_error
                # The exit callback belongs to a watch watch_dir() returned:
                # a failure before start is raised from watch_dir() instead.
                await handle._record_exit(exit_error, notify=started)

        reader = asyncio.ensure_future(read_events())
        handle._reader = reader
        try:
            await ready.wait()
        except BaseException:
            # Cancelled (or torn down) before watch_dir() returned, before or
            # after the start frame: the detached reader would otherwise keep
            # the HTTP stream open. No handle was returned, so the exit
            # callback never runs.
            handle._on_exit = None
            await handle.stop()
            raise
        if reader_error:
            raise reader_error[0]
        # Release the deliveries as the last step: asyncio runs nothing else
        # until the caller's next await, so it has stored the handle by then.
        # The synchronous twin publishes once it has built its own handle.
        if not on_a_bridge_loop():
            handle._publish()
        return handle

    async def _presigned_url(self, method: str, route: str, path: str, expires_in_seconds: int) -> str:
        sandbox_path(path)
        # Validate before any network: the server would answer 400 for an
        # out-of-range ``expires`` anyway, but a bad argument is the caller's
        # bug and should not cost a round trip or depend on clock skew.
        expires = _expires_unix_seconds(expires_in_seconds)
        # The link is built on the toolbox URL, so a toolbox URL the client
        # refuses is refused here too, before the signing request.
        self._transport.check_base_url()
        signed = _signed_file_url_from_payload(await self._require_file_url_signer()(method, path, expires))
        # The URL is composed from the handle's OWN toolbox base, not the
        # server's ``url`` field: a client configured with a direct proxy
        # ``toolbox_url`` keeps receiving links on that base. The signature
        # covers the server's ``expires``, so that value is echoed, not ours.
        return (
            f"{self._transport.base_url}{route}"
            f"?path={quote(path, safe='')}&expires={signed.expires}&signature={signed.signature}"
        )

    def _require_file_url_signer(self) -> FileUrlSigner:
        if self._file_url_signer is None:
            raise create_error("filesystem handle has no pre-signed URL signer", 400, "BAD_REQUEST", "SDK")
        return self._file_url_signer


def _expires_unix_seconds(expires_in_seconds: int) -> int:
    _assert_expires_in_seconds(expires_in_seconds)
    return int(time.time()) + expires_in_seconds


def _assert_expires_in_seconds(expires_in_seconds: int) -> None:
    if (
        isinstance(expires_in_seconds, bool)
        or not isinstance(expires_in_seconds, int)
        or not 1 <= expires_in_seconds <= SIGNED_FILE_MAX_TTL_SECONDS
    ):
        raise create_error(
            f"expires_in_seconds must be an integer between 1 and {SIGNED_FILE_MAX_TTL_SECONDS} (7 days)",
            400,
            "BAD_REQUEST",
            "SDK",
        )


class _SignedFileUrl(NamedTuple):
    signature: str
    expires: int


def _signed_file_url_from_payload(payload: TransportPayload) -> _SignedFileUrl:
    # Takes the raw decoded body, whatever JSON type it is: a response that
    # breaks the contract is ``BadRequestError`` naming the field, with the TS
    # SDK's messages (``readSignedFileUrl``).
    if not isinstance(payload, dict):
        raise create_error("signed file URL response is not a JSON object", 400, "BAD_REQUEST", "SDK")
    signature = payload.get("signature")
    expires_at = payload.get("expires_at")
    if not isinstance(signature, str) or not signature:
        raise create_error(
            "signed file URL response signature must be a non-empty string", 400, "BAD_REQUEST", "SDK"
        )
    if not isinstance(expires_at, str):
        raise create_error(
            "signed file URL response expires_at must be an RFC 3339 timestamp", 400, "BAD_REQUEST", "SDK"
        )
    try:
        parsed_expiry = parse_timestamp(expires_at, "signed file URL response: expires_at")
    except DaytonaError:
        raise create_error(
            "signed file URL response expires_at must be an RFC 3339 timestamp", 400, "BAD_REQUEST", "SDK"
        ) from None
    return _SignedFileUrl(signature=signature, expires=int(parsed_expiry.timestamp()))


def _multipart_boundary() -> str:
    return f"{_UPLOAD_BOUNDARY_PREFIX}{secrets.token_hex(16)}"


def _multipart_preamble(boundary: str, filename: str) -> bytes:
    escaped = _multipart_filename(filename)
    return (
        f"--{boundary}\r\n"
        f'Content-Disposition: form-data; name="file"; filename="{escaped}"\r\n'
        "Content-Type: application/octet-stream\r\n\r\n"
    ).encode()


def _multipart_filename(filename: str) -> str:
    return filename.replace("\\", "\\\\").replace('"', '\\"').replace("\r", "\\r").replace("\n", "\\n")


def _multipart_closing_boundary(boundary: str) -> bytes:
    return f"\r\n--{boundary}--\r\n".encode()


def _atomic_params(*, path: str, atomic: bool) -> Dict[str, JsonValue]:
    params: Dict[str, JsonValue] = {"path": path}
    if atomic:
        params["atomic"] = True
    return params


async def _upload_multipart_content(
    source_path: Path,
    *,
    preamble: bytes,
    closing: bytes,
    total_bytes: int,
    on_progress: TransferProgressCallback | None,
    cancel: TransferCancelSignal | None,
) -> AsyncIterator[bytes]:
    yield preamble
    sent = 0
    progress_calls = 0
    with source_path.open("rb") as handle:
        while sent < total_bytes:
            _raise_if_transfer_cancelled(cancel)
            remaining = total_bytes - sent
            chunk = await asyncio.to_thread(handle.read, min(_FILE_TRANSFER_CHUNK_BYTES, remaining))
            if not chunk:
                raise create_error(
                    "source file changed size during upload",
                    400,
                    "BAD_REQUEST",
                    "SDK",
                )
            sent += len(chunk)
            if on_progress is not None:
                on_progress(sent, total_bytes)
                progress_calls += 1
            yield chunk
    # Final progress report (empty files, or a source that shrank) runs BEFORE
    # the closing boundary so a callback that cancels can still stop the request.
    if on_progress is not None and (progress_calls == 0 or sent != total_bytes):
        on_progress(sent, total_bytes)
    _raise_if_transfer_cancelled(cancel)
    yield closing


class _RetryProgress:
    def __init__(self, on_progress: TransferProgressCallback | None) -> None:
        self._on_progress = on_progress
        self._furthest_sent = 0

    def callback_for_attempt(self, attempt: int) -> TransferProgressCallback | None:
        if self._on_progress is None:
            return None
        on_progress = self._on_progress

        def callback(sent: int, total: int | None) -> None:
            if attempt > 0 and sent <= self._furthest_sent:
                return
            self._furthest_sent = max(self._furthest_sent, sent)
            _report_transfer_progress(on_progress, sent, total)

        return callback


def _report_transfer_progress(
    on_progress: TransferProgressCallback,
    sent: int,
    total: int | None,
) -> None:
    try:
        on_progress(sent, total)
    except Exception:
        return


def _open_download_staging_file(destination: Path) -> tuple[Path, BinaryIO]:
    """Exclusively create a random `.daytona-dl-*` sibling of `destination`.

    `O_CREAT | O_EXCL` never follows a planted symlink; mode `0o600` keeps the
    staging file private to the owner while streaming — the intended final mode
    (destination's mode or `0o666 & ~umask`, from ``_download_destination_mode``)
    is applied immediately before ``os.replace``.
    """
    flags = os.O_WRONLY | os.O_CREAT | os.O_EXCL | getattr(os, "O_BINARY", 0) | getattr(os, "O_NOFOLLOW", 0)
    for _ in range(16):
        candidate = destination.parent / f".daytona-dl-{secrets.token_hex(8)}"
        try:
            fd = os.open(candidate, flags, 0o600)
        except FileExistsError:
            continue
        return candidate, os.fdopen(fd, "wb")
    raise FileExistsError(f"could not allocate a staging file next to {destination}")


def _raise_if_length_mismatch(bytes_written: int, total_bytes: int | None) -> None:
    if total_bytes is not None and bytes_written != total_bytes:
        # A truncated transfer, as when the socket drops mid-body.
        raise ConnectionError("download_file() ended before the declared Content-Length was received")


def _download_destination_mode(destination: Path) -> int | None:
    """The mode ``download_file`` gives the file it renames over ``destination``.

    Read through a symbolic link, as the TypeScript and Go SDKs read it. For an
    existing regular file: its permission bits. For a new destination, or a
    symbolic link that does not resolve (dangling, a loop, a target the user
    cannot reach), which the rename replaces: ``0o666 & ~umask`` (ordinary
    creation mode). For any other kind of file: ``None``, and the staging file
    keeps ``0o600``. A directory, or a link to one, is refused with
    ``BadRequestError``: the path names a directory, which a download does not
    write into.
    """
    try:
        destination_stat = destination.stat()
    except OSError as error:
        if not isinstance(error, FileNotFoundError) and not destination.is_symlink():
            raise
        mask = os.umask(0)
        os.umask(mask)
        return 0o666 & ~mask
    if stat.S_ISDIR(destination_stat.st_mode):
        raise create_error("local_path must not be a directory", 400, "BAD_REQUEST", "SDK")
    if not stat.S_ISREG(destination_stat.st_mode):
        return None
    return stat.S_IMODE(destination_stat.st_mode) & 0o777


def _decoded_content_length(headers: Mapping[str, str]) -> int | None:
    # The transport checks HTTP framing and decodes compressed bodies. The
    # encoded Content-Length is not the number of bytes written to disk.
    encoding = headers.get("Content-Encoding") or headers.get("content-encoding", "")
    if any(token.strip().lower() not in ("", "identity") for token in encoding.split(",")):
        return None
    raw = headers.get("Content-Length")
    if raw is None:
        raw = headers.get("content-length")
    if raw is None:
        return None
    try:
        parsed = int(raw)
    except ValueError:
        return None
    return parsed if parsed >= 0 else None
