# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""PTY attach: start-and-attach replays from the start, a bare attach is live
only unless given a cursor, abnormal closes are errors, refusals are typed."""

from __future__ import annotations

import asyncio
import base64
import json
from collections.abc import AsyncIterator, Callable, Mapping
from typing import Optional, Union
from urllib.parse import parse_qs, urlsplit

import anyio
import httpx
import pytest
from websockets.datastructures import Headers
from websockets.exceptions import ConnectionClosedError, ConnectionClosedOK, InvalidStatus
from websockets.frames import Close
from websockets.http11 import Response

from daytona.v2 import (
    AsyncPtyConnection,
    BadRequestError,
    ClientClosedError,
    ConnectionError,
    DaytonaError,
    PayloadTooLargeError,
    ProcessNotFoundError,
    UnsupportedOperationError,
    _transport,
)
from daytona.v2 import process as process_module
from daytona.v2._transport import AsyncTransport
from daytona.v2.process import AsyncProcessService, AsyncPtyService
from daytona.v2.types import JsonObject

BASE = "http://toolbox.invalid/sbx"

Message = Union[str, bytes, Exception]


class FakeSocket:
    """A WebSocket the test drives: ``message()`` delivers output, ``server_close()``
    closes it from the sandbox's side."""

    def __init__(self, url: str, headers: Mapping[str, str]) -> None:
        self.url = url
        self.headers = dict(headers)
        self.sent: list[Union[str, bytes]] = []
        self.closed_by_client = False
        self._inbox: asyncio.Queue[Message] = asyncio.Queue()
        self._closed: Optional[Exception] = None
        # The close the next send raises, once either side has closed.
        self._send_closed: Optional[Exception] = None

    @property
    def query(self) -> dict[str, list[str]]:
        return parse_qs(urlsplit(self.url).query, keep_blank_values=True)

    def message(self, text: str) -> None:
        self._inbox.put_nowait(text.encode())

    def server_close(self, code: Optional[int], reason: str = "") -> None:
        if code is None:
            self._send_closed = ConnectionClosedError(None, None)
            self._inbox.put_nowait(self._send_closed)
            return
        frame = Close(code, reason)
        error: Exception = (
            ConnectionClosedOK(frame, frame, True)
            if code in (1000, 1001, 1005)
            else ConnectionClosedError(frame, frame, True)
        )
        self._send_closed = error
        self._inbox.put_nowait(error)

    async def recv(self) -> Union[str, bytes]:
        if self._closed is not None:
            raise self._closed
        item = await self._inbox.get()
        if isinstance(item, Exception):
            self._closed = item
            raise item
        return item

    async def send(self, message: Union[str, bytes]) -> None:
        if self._send_closed is not None:
            raise self._send_closed
        self.sent.append(message)

    async def close(self) -> None:
        if self.closed_by_client:
            return
        self.closed_by_client = True
        frame = Close(1000, "")
        self._send_closed = ConnectionClosedOK(frame, frame, False)
        self._inbox.put_nowait(self._send_closed)


class Sockets:
    def __init__(self) -> None:
        self.created: list[FakeSocket] = []
        self.refusal: Optional[Exception] = None

    async def connect(
        self, url: str, *, headers: Mapping[str, str], user_agent: str, max_size: Optional[int]
    ) -> FakeSocket:
        if self.refusal is not None:
            raise self.refusal
        socket = FakeSocket(url, {**headers, "User-Agent": user_agent})
        self.created.append(socket)
        return socket

    @property
    def last(self) -> FakeSocket:
        assert self.created, "no socket was opened"
        return self.created[-1]


class Toolbox:
    """The toolbox's HTTP side: log pages by cursor, the process record, create and delete."""

    def __init__(self) -> None:
        self.pages: dict[Optional[str], list[httpx.Response]] = {}
        self.calls: list[str] = []
        self.deleted = False
        self.kind = "pty"

    def page(self, cursor: Optional[str], response: httpx.Response) -> None:
        self.pages.setdefault(cursor, []).append(response)

    def handle(self, request: httpx.Request) -> httpx.Response:
        path = request.url.path.removeprefix("/sbx")
        query = request.url.query.decode()
        self.calls.append(f"{request.method} {path}" + (f"?{query}" if query else ""))
        if request.method == "POST" and path == "/processes":
            return httpx.Response(201, json=_record(self.kind))
        if request.method == "DELETE":
            self.deleted = True
            return httpx.Response(204)
        if path.endswith("/logs"):
            params = parse_qs(query, keep_blank_values=True)
            cursor = params["cursor"][0] if "cursor" in params else None
            queued = self.pages.get(cursor)
            if not queued:
                return httpx.Response(
                    500, json={"code": "INTERNAL", "message": f"unexpected cursor {cursor!r}"}
                )
            return queued.pop(0) if len(queued) > 1 else queued[0]
        return httpx.Response(200, json=_record(self.kind))

    @property
    def log_reads(self) -> list[str]:
        return [call for call in self.calls if "/logs" in call]


def _record(kind: str = "pty") -> JsonObject:
    return {
        "id": "p",
        "kind": kind,
        "state": "running",
        "cwd": "/",
        "stdin": "open",
        "keepLogs": "until_cleanup",
        "createdAt": "2026-01-01T00:00:00Z",
        "truncatedHead": False,
    }


def _page(next_cursor: str, eof: bool, *chunks: str) -> httpx.Response:
    return httpx.Response(
        200,
        json={
            "frames": [
                {
                    "cursor": f"{next_cursor}-{index}",
                    "channel": "pty",
                    "timestamp": 1,
                    "data": base64.b64encode(chunk.encode()).decode(),
                }
                for index, chunk in enumerate(chunks)
            ],
            "nextCursor": next_cursor,
            "truncatedHead": False,
            "eof": eof,
        },
    )


def _expired(first_available: Optional[str]) -> httpx.Response:
    body: JsonObject = {"code": "CURSOR_EXPIRED", "message": "cursor expired", "source": "DAYTONA_DAEMON"}
    if first_available is not None:
        body["firstAvailableCursor"] = first_available
    return httpx.Response(409, json=body)


async def _read_all(connection: AsyncPtyConnection) -> str:
    return b"".join([chunk async for chunk in connection]).decode()


async def _until(predicate: Callable[[], bool]) -> None:
    for _ in range(200):
        if predicate():
            return
        await asyncio.sleep(0)
    raise AssertionError("condition never held")


@pytest.fixture
def sockets(monkeypatch: pytest.MonkeyPatch) -> Sockets:
    fake = Sockets()
    monkeypatch.setattr(_transport, "_websocket_connect", fake.connect)
    return fake


@pytest.fixture
def toolbox() -> Toolbox:
    return Toolbox()


@pytest.fixture
async def transport(toolbox: Toolbox) -> AsyncIterator[AsyncTransport]:
    async with httpx.AsyncClient(transport=httpx.MockTransport(toolbox.handle)) as client:
        yield AsyncTransport(BASE, "token", client=client)


@pytest.fixture
def process(transport: AsyncTransport) -> AsyncProcessService:
    return AsyncProcessService("sbx", transport)


@pytest.fixture
def pty(process: AsyncProcessService) -> AsyncPtyService:
    return AsyncPtyService(process)


@pytest.mark.anyio
async def test_replays_the_output_a_started_pty_wrote_before_its_connection_opened(
    pty: AsyncPtyService, sockets: Sockets, toolbox: Toolbox
) -> None:
    # Given
    toolbox.page(None, _page("c 1", False, "early ", "prompt$ "))
    # When
    connection = await pty.attach("bash")
    sockets.last.message("live")
    sockets.last.server_close(1005)
    # Then
    assert await _read_all(connection) == "early prompt$ live"
    assert toolbox.log_reads == ["GET /processes/p/logs?encoding=base64"]
    assert sockets.last.query == {"cursor": ["c 1"]}
    assert connection.handle.id == "p"
    assert connection.handle.kind == "pty"


@pytest.mark.anyio
async def test_reads_the_log_after_the_cursor_when_the_process_ended_before_the_connection_opened(
    pty: AsyncPtyService, sockets: Sockets, toolbox: Toolbox
) -> None:
    # Given: the first page is empty; the sandbox closes the connection with no replay.
    toolbox.page(None, _page("c1", False))
    toolbox.page("c1", _page("c2", False, "CMD-"))
    toolbox.page("c2", _page("c3", True, "ATTACH"))
    # When
    connection = await pty.attach("echo CMD-ATTACH; exit 3")
    sockets.last.server_close(1005)
    # Then
    assert await _read_all(connection) == "CMD-ATTACH"
    assert toolbox.log_reads == [
        "GET /processes/p/logs?encoding=base64",
        "GET /processes/p/logs?encoding=base64&cursor=c1",
        "GET /processes/p/logs?encoding=base64&cursor=c2",
    ]


@pytest.mark.anyio
async def test_reads_past_an_empty_page_that_is_not_the_end_and_stops_where_the_cursor_stops(
    pty: AsyncPtyService, sockets: Sockets, toolbox: Toolbox
) -> None:
    toolbox.page(None, _page("c1", False))
    toolbox.page("c1", _page("c2", False))
    toolbox.page("c2", _page("c2", False, "done"))
    connection = await pty.attach()
    sockets.last.server_close(1005)
    assert await _read_all(connection) == "done"
    assert len(toolbox.log_reads) == 3


@pytest.mark.anyio
async def test_ends_the_log_tail_when_its_cursors_repeat(
    pty: AsyncPtyService, sockets: Sockets, toolbox: Toolbox
) -> None:
    toolbox.page(None, _page("c1", False))
    toolbox.page("c1", _page("c2", False, "a"))
    toolbox.page("c2", _page("c1", False, "b"))
    connection = await pty.attach()
    sockets.last.server_close(1005)
    assert await _read_all(connection) == "ab"
    assert len(toolbox.log_reads) == 3


@pytest.mark.anyio
async def test_ends_the_log_tail_on_a_three_cursor_cycle(
    pty: AsyncPtyService, sockets: Sockets, toolbox: Toolbox
) -> None:
    toolbox.page(None, _page("c1", False))
    toolbox.page("c1", _page("c2", False, "a"))
    toolbox.page("c2", _page("c3", False, "b"))
    toolbox.page("c3", _page("c1", False, "c"))
    connection = await pty.attach()
    sockets.last.server_close(1005)
    assert await _read_all(connection) == "abc"
    assert len(toolbox.log_reads) == 4


@pytest.mark.anyio
@pytest.mark.parametrize("chunk", ["x", None], ids=["output on every page", "empty pages"])
async def test_ends_the_log_tail_with_payload_too_large_at_the_page_ceiling(
    pty: AsyncPtyService,
    sockets: Sockets,
    toolbox: Toolbox,
    monkeypatch: pytest.MonkeyPatch,
    chunk: Optional[str],
) -> None:
    # Given: every page names a cursor the tail has not read, past a ceiling of 5 pages.
    monkeypatch.setattr(process_module, "_LOG_COLLECTION_MAX_PAGES", 5)
    chunks = () if chunk is None else (chunk,)
    toolbox.page(None, _page("c0", False))
    for index in range(10):
        toolbox.page(f"c{index}", _page(f"c{index + 1}", False, *chunks))
    connection = await pty.attach()
    sockets.last.server_close(1005)
    # When
    with pytest.raises(PayloadTooLargeError) as raised:
        await _read_all(connection)
    # Then
    assert raised.value.code == "PAYLOAD_TOO_LARGE"
    assert raised.value.source == "SDK"
    assert len(toolbox.log_reads) == 1 + 5


@pytest.mark.anyio
async def test_ends_the_log_tail_with_payload_too_large_past_the_byte_ceiling(
    pty: AsyncPtyService, sockets: Sockets, toolbox: Toolbox, monkeypatch: pytest.MonkeyPatch
) -> None:
    # Given: tail pages of 2 decoded bytes each, past a ceiling of 5 bytes.
    monkeypatch.setattr(process_module, "_LOG_COLLECTION_MAX_BYTES", 5)
    toolbox.page(None, _page("c0", False))
    for index in range(10):
        toolbox.page(f"c{index}", _page(f"c{index + 1}", False, "ab"))
    connection = await pty.attach()
    sockets.last.server_close(1005)
    # When: the first two pages arrive; the third would pass the ceiling.
    received = b""
    with pytest.raises(PayloadTooLargeError):
        async for chunk in connection:
            received += chunk
    # Then
    assert received == b"abab"
    assert len(toolbox.log_reads) == 1 + 3


@pytest.mark.anyio
async def test_reads_no_log_for_a_replaying_connection_that_delivered_output(
    pty: AsyncPtyService, sockets: Sockets, toolbox: Toolbox
) -> None:
    toolbox.page(None, _page("c1", False))
    connection = await pty.attach()
    sockets.last.message("replayed")
    sockets.last.server_close(1000)
    assert await _read_all(connection) == "replayed"
    assert toolbox.log_reads == ["GET /processes/p/logs?encoding=base64"]


@pytest.mark.anyio
async def test_replays_from_the_start_of_the_log_when_the_first_pages_next_cursor_is_empty(
    pty: AsyncPtyService, sockets: Sockets, toolbox: Toolbox
) -> None:
    # Given: an empty next cursor is a replay position (the start), never a live-only attach.
    toolbox.page(None, _page("", False))
    toolbox.page("", _page("c1", True, "from start"))
    # When
    connection = await pty.attach()
    sockets.last.server_close(1005)
    # Then
    assert sockets.last.query == {"cursor": [""]}
    assert await _read_all(connection) == "from start"


@pytest.mark.anyio
async def test_attaches_live_only_when_the_first_page_names_no_kept_position(
    pty: AsyncPtyService, sockets: Sockets, toolbox: Toolbox
) -> None:
    toolbox.page(None, _expired(None))
    connection = await pty.attach()
    sockets.last.server_close(1005)
    assert await _read_all(connection) == ""
    assert sockets.last.query == {}
    assert len(toolbox.log_reads) == 1


@pytest.mark.anyio
async def test_replays_from_the_first_available_position_the_first_page_names(
    pty: AsyncPtyService, sockets: Sockets, toolbox: Toolbox
) -> None:
    toolbox.page(None, _expired("c5"))
    connection = await pty.attach()
    sockets.last.message("kept")
    sockets.last.server_close(1005)
    assert await _read_all(connection) == "kept"
    assert sockets.last.query == {"cursor": ["c5"]}


@pytest.mark.anyio
async def test_ends_the_log_tail_normally_when_it_names_no_kept_position(
    pty: AsyncPtyService, sockets: Sockets, toolbox: Toolbox
) -> None:
    toolbox.page(None, _page("c1", False, "first "))
    toolbox.page("c1", _expired(None))
    connection = await pty.attach()
    sockets.last.server_close(1005)
    assert await _read_all(connection) == "first "


@pytest.mark.anyio
async def test_continues_the_log_tail_from_the_first_available_position_it_names(
    pty: AsyncPtyService, sockets: Sockets, toolbox: Toolbox
) -> None:
    toolbox.page(None, _page("c1", False))
    toolbox.page("c1", _expired("c4"))
    toolbox.page("c4", _page("c5", True, "kept"))
    connection = await pty.attach()
    sockets.last.server_close(1005)
    assert await _read_all(connection) == "kept"


@pytest.mark.anyio
async def test_raises_the_log_tails_own_error(
    pty: AsyncPtyService, sockets: Sockets, toolbox: Toolbox
) -> None:
    toolbox.page(None, _page("c1", False))
    toolbox.page(
        "c1",
        httpx.Response(
            404, json={"code": "PROCESS_NOT_FOUND", "message": "gone", "source": "DAYTONA_DAEMON"}
        ),
    )
    connection = await pty.attach()
    sockets.last.server_close(1005)
    with pytest.raises(ProcessNotFoundError):
        await connection.read()
    assert await connection.read() == b""


@pytest.mark.anyio
async def test_ends_normally_when_the_caller_closes_the_connection_while_a_log_tail_read_fails(
    process: AsyncProcessService, sockets: Sockets, toolbox: Toolbox, monkeypatch: pytest.MonkeyPatch
) -> None:
    # Given: a tail read that is still in flight when the caller closes.
    started = asyncio.Event()
    release = asyncio.Event()

    async def failing_logs(**_: object) -> None:
        started.set()
        await release.wait()
        raise ConnectionError("offline")

    connection = await process.connect("p").attach(cursor="c1")
    monkeypatch.setattr(connection.handle, "logs", failing_logs)
    sockets.last.server_close(1005)
    read = asyncio.ensure_future(connection.read())
    await started.wait()
    # When
    await connection.close()
    release.set()
    # Then
    assert await read == b""


@pytest.mark.anyio
@pytest.mark.parametrize("data", ["not base64!", "AB==", "ABC=", "QQ"])
async def test_deletes_the_pty_when_the_first_log_page_carries_malformed_frame_data(
    pty: AsyncPtyService, sockets: Sockets, toolbox: Toolbox, data: str
) -> None:
    # Given
    toolbox.page(
        None,
        httpx.Response(
            200,
            json={
                "frames": [{"cursor": "c0", "channel": "pty", "timestamp": 1, "data": data}],
                "nextCursor": "c1",
                "truncatedHead": False,
                "eof": False,
            },
        ),
    )
    # When / Then
    with pytest.raises(BadRequestError, match="standard padded base64"):
        await pty.attach()
    assert toolbox.deleted
    assert sockets.created == []


@pytest.mark.anyio
async def test_attaches_live_only_with_no_request_when_no_cursor_is_given(
    process: AsyncProcessService, sockets: Sockets, toolbox: Toolbox
) -> None:
    # Given
    connection = await process.connect("p").attach()
    # When
    sockets.last.server_close(1005)
    # Then
    assert await _read_all(connection) == ""
    assert sockets.last.query == {}
    assert sockets.last.url == "ws://toolbox.invalid/sbx/processes/p/attach"
    assert toolbox.calls == []


@pytest.mark.anyio
async def test_sends_the_callers_cursor(
    process: AsyncProcessService, sockets: Sockets, toolbox: Toolbox
) -> None:
    connection = await process.connect("p").attach(cursor="c9")
    sockets.last.message("replayed")
    sockets.last.server_close(1005)
    assert await _read_all(connection) == "replayed"
    assert sockets.last.query == {"cursor": ["c9"]}
    assert toolbox.calls == []


@pytest.mark.anyio
async def test_sends_the_bearer_and_the_client_identity(
    process: AsyncProcessService, sockets: Sockets
) -> None:
    connection = await process.connect("p").attach()
    headers = sockets.last.headers
    assert headers["Authorization"] == "Bearer token"
    assert headers["X-Daytona-Source"] == "sdk-python-async"
    assert headers["User-Agent"].startswith("sdk-python-async/")
    await connection.close()


@pytest.mark.anyio
@pytest.mark.parametrize("cursor", ["", 5, "\ud800"])
async def test_refuses_an_invalid_cursor_before_connecting(
    process: AsyncProcessService, sockets: Sockets, cursor: object
) -> None:
    with pytest.raises(BadRequestError):
        await process.connect("p").attach(cursor=cursor)  # type: ignore[arg-type]
    assert sockets.created == []


@pytest.mark.anyio
async def test_refuses_a_handle_that_is_not_a_pty_before_connecting(
    process: AsyncProcessService, sockets: Sockets
) -> None:
    handle = process.connect({"sandboxId": "sbx", "processId": "p", "kind": "exec"})
    with pytest.raises(UnsupportedOperationError):
        await handle.attach()
    assert sockets.created == []


@pytest.mark.anyio
@pytest.mark.parametrize(("code", "reason"), [(1008, "invalid cursor"), (None, ""), (1011, "internal error")])
async def test_ends_with_connection_error_on_an_abnormal_close(
    process: AsyncProcessService, sockets: Sockets, toolbox: Toolbox, code: Optional[int], reason: str
) -> None:
    # Given
    connection = await process.connect("p").attach(cursor="c1")
    # When
    sockets.last.message("partial")
    sockets.last.server_close(code, reason)
    # Then
    assert await connection.read() == b"partial"
    with pytest.raises(ConnectionError, match=f"WebSocket close {code or 1006}") as raised:
        await connection.read()
    if reason:
        assert reason in str(raised.value)
    assert await connection.read() == b""
    assert toolbox.calls == []


@pytest.mark.anyio
async def test_raises_to_a_read_that_is_already_waiting_when_the_connection_is_lost(
    process: AsyncProcessService, sockets: Sockets
) -> None:
    connection = await process.connect("p").attach()
    read = asyncio.ensure_future(connection.read())
    await asyncio.sleep(0)
    sockets.last.server_close(None)
    with pytest.raises(ConnectionError):
        await read


@pytest.mark.anyio
async def test_ends_normally_when_the_caller_closes_the_connection(
    process: AsyncProcessService, sockets: Sockets, toolbox: Toolbox
) -> None:
    async with await process.connect("p").attach(cursor="c1") as connection:
        pass
    assert sockets.last.closed_by_client
    assert await _read_all(connection) == ""
    assert toolbox.calls == []


@pytest.mark.anyio
async def test_a_waiting_read_ends_normally_when_the_caller_closes(
    process: AsyncProcessService, sockets: Sockets
) -> None:
    connection = await process.connect("p").attach()
    read = asyncio.ensure_future(connection.read())
    await asyncio.sleep(0)
    await connection.close()
    assert await read == b""


@pytest.mark.anyio
async def test_writes_text_as_text_and_bytes_exactly(process: AsyncProcessService, sockets: Sockets) -> None:
    connection = await process.connect("p").attach()
    await connection.write("ls\n")
    await connection.write(b"\x03")
    await connection.write(bytearray(b"\x04"))
    with pytest.raises(BadRequestError):
        await connection.write(5)  # type: ignore[arg-type]
    assert sockets.last.sent == ["ls\n", b"\x03", b"\x04"]
    await connection.close()


@pytest.mark.anyio
@pytest.mark.parametrize("code", [1005, 1008, None])
async def test_a_write_after_the_terminal_ended_raises_connection_error(
    process: AsyncProcessService, sockets: Sockets, code: Optional[int]
) -> None:
    # Given: the sandbox ended the connection (normally, with an error, or dropped).
    connection = await process.connect("p").attach()
    sockets.last.server_close(code)
    # When / Then
    with pytest.raises(ConnectionError, match="the input was not sent") as raised:
        await connection.write("ls\n")
    assert raised.value.source == "SDK"
    assert isinstance(raised.value.__cause__, (ConnectionClosedOK, ConnectionClosedError))
    assert sockets.last.sent == []


@pytest.mark.anyio
async def test_a_write_after_close_raises_connection_error(
    process: AsyncProcessService, sockets: Sockets
) -> None:
    connection = await process.connect("p").attach()
    await connection.close()
    with pytest.raises(ConnectionError, match="was closed") as raised:
        await connection.write(b"x")
    assert raised.value.source == "SDK"
    assert sockets.last.sent == []


@pytest.mark.anyio
async def test_a_write_raises_connection_error_when_the_send_fails(
    process: AsyncProcessService, sockets: Sockets, monkeypatch: pytest.MonkeyPatch
) -> None:
    connection = await process.connect("p").attach()

    async def broken(_message: object) -> None:
        raise OSError("broken pipe")

    monkeypatch.setattr(sockets.last, "send", broken)
    with pytest.raises(ConnectionError) as raised:
        await connection.write("x")
    assert isinstance(raised.value.__cause__, OSError)
    await connection.close()


@pytest.mark.anyio
async def test_a_write_after_the_client_closed_raises_client_closed_error(sockets: Sockets) -> None:
    # Given: a terminal attached through a sandbox scope of a root transport.
    root = AsyncTransport(BASE, "token")
    connection = await AsyncProcessService("sbx", root.scoped(BASE)).connect("p").attach()
    # When
    await root.close()
    # Then
    with pytest.raises(ClientClosedError):
        await connection.write("x")
    assert sockets.last.sent == []


@pytest.mark.anyio
async def test_the_client_closing_during_the_handshake_raises_client_closed_error(
    sockets: Sockets, monkeypatch: pytest.MonkeyPatch
) -> None:
    # Given: the client closes while the WebSocket handshake is in flight.
    root = AsyncTransport(BASE, "token")
    connect = sockets.connect

    async def closing_connect(
        url: str, *, headers: Mapping[str, str], user_agent: str, max_size: Optional[int]
    ) -> FakeSocket:
        socket = await connect(url, headers=headers, user_agent=user_agent, max_size=max_size)
        await root.close()
        return socket

    monkeypatch.setattr(_transport, "_websocket_connect", closing_connect)
    # When / Then: the socket it opened is closed, and the error is the client's.
    with pytest.raises(ClientClosedError):
        await AsyncProcessService("sbx", root).connect("p").attach()
    assert sockets.last.closed_by_client


@pytest.mark.anyio
async def test_resizes_the_terminal(process: AsyncProcessService, sockets: Sockets, toolbox: Toolbox) -> None:
    connection = await process.connect("p").attach()
    await connection.resize(120, 40)
    assert toolbox.calls == ["POST /processes/p/resize"]
    await connection.close()


@pytest.mark.anyio
async def test_the_client_closing_closes_the_connection(toolbox: Toolbox, sockets: Sockets) -> None:
    # Given: a root transport that owns its terminal connections.
    root = AsyncTransport(BASE, "token")
    connection = await AsyncProcessService("sbx", root).connect("p").attach()
    # When
    await root.close()
    # Then
    assert sockets.last.closed_by_client
    assert await connection.read() == b""


class TestARefusedConnection:
    @pytest.mark.anyio
    async def test_raises_the_processs_own_error(
        self, process: AsyncProcessService, sockets: Sockets
    ) -> None:
        # Given
        body = json.dumps(
            {"code": "PROCESS_NOT_FOUND", "message": "process not found", "source": "DAYTONA_DAEMON"}
        ).encode()
        sockets.refusal = InvalidStatus(
            Response(404, "Not Found", Headers({"Content-Type": "application/json"}), body)
        )
        # When
        with pytest.raises(ProcessNotFoundError) as raised:
            await process.connect("p").attach()
        # Then
        assert raised.value.code == "PROCESS_NOT_FOUND"
        assert raised.value.status_code == 404
        assert isinstance(raised.value.__cause__, InvalidStatus)

    @pytest.mark.anyio
    async def test_raises_the_status_error_for_a_body_that_is_not_json(
        self, process: AsyncProcessService, sockets: Sockets
    ) -> None:
        sockets.refusal = InvalidStatus(
            Response(503, "Unavailable", Headers({"Content-Type": "text/plain"}), b"")
        )
        with pytest.raises(DaytonaError) as raised:
            await process.connect("p").attach()
        assert raised.value.status_code == 503

    @pytest.mark.anyio
    async def test_refuses_a_redirect(self, process: AsyncProcessService, sockets: Sockets) -> None:
        sockets.refusal = InvalidStatus(
            Response(302, "Found", Headers({"Location": "https://elsewhere"}), b"")
        )
        with pytest.raises(DaytonaError, match="does not follow redirects") as raised:
            await process.connect("p").attach()
        assert raised.value.status_code == 302

    @pytest.mark.anyio
    async def test_raises_connection_error_when_the_connection_cannot_open(
        self, process: AsyncProcessService, sockets: Sockets
    ) -> None:
        sockets.refusal = OSError("connection refused")
        with pytest.raises(ConnectionError) as raised:
            await process.connect("p").attach()
        assert isinstance(raised.value.__cause__, OSError)

    @pytest.mark.anyio
    async def test_deletes_a_started_pty_whose_connection_is_refused(
        self, pty: AsyncPtyService, sockets: Sockets, toolbox: Toolbox
    ) -> None:
        toolbox.page(None, _page("c1", False))
        sockets.refusal = OSError("connection refused")
        with pytest.raises(ConnectionError):
            await pty.attach()
        assert toolbox.deleted


def test_the_sync_twin_reads_writes_and_iterates(
    toolbox: Toolbox, sockets: Sockets, monkeypatch: pytest.MonkeyPatch
) -> None:
    from daytona.v2 import PtyConnection
    from daytona.v2._bridge import SyncBridge
    from daytona.v2._sync.process import PtyService

    bridge = SyncBridge(name="PtyService")
    try:
        transport = bridge.call_sync(
            lambda: AsyncTransport(
                BASE, "token", client=httpx.AsyncClient(transport=httpx.MockTransport(toolbox.handle))
            )
        )
        toolbox.page(None, _page("c1", False, "early "))
        service = PtyService(AsyncPtyService(AsyncProcessService("sbx", transport)), bridge)
        with service.attach("bash") as connection:
            assert isinstance(connection, PtyConnection)
            assert connection.handle.id == "p"
            connection.write("exit\n")
            bridge.call_sync(lambda: sockets.last.message("live"))
            bridge.call_sync(lambda: sockets.last.server_close(1005))
            assert b"".join(connection) == b"early live"
            assert connection.read() == b""
        assert sockets.last.sent == ["exit\n"]
        assert sockets.last.closed_by_client
    finally:
        bridge.close()


class TestOverARealWebSocket:
    """The same paths through the ``websockets`` client against a local server."""

    @pytest.mark.anyio
    async def test_carries_output_input_and_an_error_close(self) -> None:
        from websockets.asyncio.server import ServerConnection, serve

        seen: dict[str, object] = {}

        async def terminal(socket: ServerConnection) -> None:
            seen["path"] = socket.request.path if socket.request is not None else None
            seen["headers"] = socket.request.headers if socket.request is not None else None
            await socket.send(b"out")
            seen["binary"] = await socket.recv()
            seen["text"] = await socket.recv()
            await socket.close(1008, "invalid cursor")

        async with serve(terminal, "127.0.0.1", 0) as server:
            port = server.sockets[0].getsockname()[1]
            transport = AsyncTransport(f"http://127.0.0.1:{port}/sbx", "token")
            try:
                connection = await AsyncProcessService("sbx", transport).connect("p").attach(cursor="c 1")
                assert await connection.read() == b"out"
                await connection.write(b"\x03")
                await connection.write("ls\n")
                with pytest.raises(ConnectionError, match=r"invalid cursor \(WebSocket close 1008\)"):
                    await connection.read()
                await connection.close()
            finally:
                await transport.close()

        assert seen["path"] == "/sbx/processes/p/attach?cursor=c+1"
        headers = seen["headers"]
        assert isinstance(headers, Headers)
        assert headers["Authorization"] == "Bearer token"
        assert headers["X-Daytona-Source"] == "sdk-python-async"
        assert headers.get_all("User-Agent") == [headers["User-Agent"]]
        assert headers["User-Agent"].startswith("sdk-python-async/")
        assert seen["binary"] == b"\x03"
        assert seen["text"] == "ls\n"

    @pytest.mark.anyio
    async def test_delivers_every_message_the_sandbox_sent_before_it_closed(self) -> None:
        # Given: a terminal that writes several messages, then ends with a close
        # frame, all before the caller reads anything.
        from websockets.asyncio.server import ServerConnection, serve

        sent = [f"line {index}\r\n" for index in range(6)]

        async def terminal(socket: ServerConnection) -> None:
            for text in sent:
                await socket.send(text.encode())
            await socket.close()

        async with serve(terminal, "127.0.0.1", 0) as server:
            port = server.sockets[0].getsockname()[1]
            transport = AsyncTransport(f"http://127.0.0.1:{port}", "token")
            try:
                connection = await AsyncProcessService("sbx", transport).connect("p").attach()
                # When: the caller reads only once the connection has closed.
                with anyio.fail_after(5):
                    await connection._socket.wait_closed()  # type: ignore[attr-defined]
                # Then: nothing the sandbox sent before its close is lost.
                assert await _read_all(connection) == "".join(sent)
            finally:
                await transport.close()

    @pytest.mark.anyio
    async def test_ends_normally_on_a_normal_close(self) -> None:
        from websockets.asyncio.server import ServerConnection, serve

        async def terminal(socket: ServerConnection) -> None:
            await socket.send("prompt$ ")
            await socket.close()

        async with serve(terminal, "127.0.0.1", 0) as server:
            port = server.sockets[0].getsockname()[1]
            transport = AsyncTransport(f"http://127.0.0.1:{port}", "token")
            try:
                connection = await AsyncProcessService("sbx", transport).connect("p").attach()
                assert await _read_all(connection) == "prompt$ "
            finally:
                await transport.close()

    @pytest.mark.anyio
    async def test_a_write_after_the_terminal_ended_raises_connection_error(self) -> None:
        from websockets.asyncio.server import ServerConnection, serve

        async def terminal(socket: ServerConnection) -> None:
            await socket.close()

        async with serve(terminal, "127.0.0.1", 0) as server:
            port = server.sockets[0].getsockname()[1]
            transport = AsyncTransport(f"http://127.0.0.1:{port}", "token")
            try:
                connection = await AsyncProcessService("sbx", transport).connect("p").attach()
                assert await connection.read() == b""
                with pytest.raises(ConnectionError, match="the input was not sent") as raised:
                    await connection.write("exit\n")
                assert isinstance(raised.value.__cause__, ConnectionClosedOK)
            finally:
                await transport.close()

    @pytest.mark.anyio
    async def test_raises_the_typed_error_of_a_refused_handshake(self) -> None:
        from websockets.asyncio.server import ServerConnection, serve
        from websockets.http11 import Request

        body = json.dumps(
            {"code": "PROCESS_NOT_FOUND", "message": "process not found", "source": "DAYTONA_DAEMON"}
        ).encode()

        def refuse(_connection: ServerConnection, _request: Request) -> Response:
            return Response(
                404,
                "Not Found",
                Headers({"Content-Type": "application/json", "Content-Length": str(len(body))}),
                body,
            )

        async def terminal(_socket: ServerConnection) -> None:
            raise AssertionError("the handshake was refused")

        async with serve(terminal, "127.0.0.1", 0, process_request=refuse) as server:
            port = server.sockets[0].getsockname()[1]
            transport = AsyncTransport(f"http://127.0.0.1:{port}", "token")
            try:
                with pytest.raises(ProcessNotFoundError, match="process not found"):
                    await AsyncProcessService("sbx", transport).connect("p").attach()
            finally:
                await transport.close()


def test_the_sync_twin_raises_sdk_errors_from_write(toolbox: Toolbox, sockets: Sockets) -> None:
    from daytona.v2._bridge import SyncBridge
    from daytona.v2._sync.process import ProcessService

    bridge = SyncBridge(name="ProcessService")
    try:
        root = bridge.call_sync(lambda: AsyncTransport(BASE, "token"))
        service = ProcessService(AsyncProcessService("sbx", root), bridge)
        # After the sandbox ended the terminal.
        ended = service.connect("p").attach()
        bridge.call_sync(lambda: sockets.last.server_close(1005))
        assert ended.read() == b""
        with pytest.raises(ConnectionError, match="the input was not sent"):
            ended.write("x")
        # After close().
        closed = service.connect("p").attach()
        closed.close()
        with pytest.raises(ConnectionError, match="was closed"):
            closed.write("x")
        # After the client closed.
        open_one = service.connect("p").attach()
        bridge.call(root.close)
        with pytest.raises(ClientClosedError):
            open_one.write("x")
    finally:
        bridge.close()
