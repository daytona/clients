# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Collecting a finished process's log ends on a cursor the walk already read
from, and raises PayloadTooLargeError past its page or byte ceiling instead of
reading without end. The TypeScript twin is tests/process-log-collection.test.ts;
Go's is process_log_collection_test.go; the CLI's is
cli/internal/toolbox/process_log_collection_test.go."""

from __future__ import annotations

from collections.abc import Callable
from typing import Optional

import pytest

from daytona.v2 import PayloadTooLargeError
from daytona.v2 import process as process_module
from daytona.v2._core import RequestSpec, parse_log_page
from daytona.v2.interpreter import AsyncInterpreterService
from daytona.v2.process import AsyncProcessService, _all_log_pages
from daytona.v2.types import WaitResult

_MAX_PAGES = 4096


def _guard(reads: list[Optional[str]]) -> None:
    # A collection that does not stop fails the test instead of hanging it.
    if len(reads) > _MAX_PAGES:
        raise AssertionError(f"still reading after {len(reads) - 1} pages")


def _page(next_cursor: str, data: str = "x") -> dict[str, object]:
    frame_cursor = next_cursor or "end"
    return {
        "frames": [{"cursor": frame_cursor, "channel": "stdout", "data": data, "timestamp": 1}],
        "nextCursor": next_cursor,
        "eof": False,
        "truncatedHead": False,
    }


def _cycle(*cursors: str) -> Callable[[Optional[str]], str]:
    """The next cursor after each read: the first read goes to cursors[0],
    each later one to the cursor after it, wrapping around."""

    def next_cursor(cursor: Optional[str]) -> str:
        if cursor is None:
            return cursors[0]
        return cursors[(cursors.index(cursor) + 1) % len(cursors)]

    return next_cursor


def _endless(cursor: Optional[str]) -> str:
    return "c1" if cursor is None else f"c{int(cursor[1:]) + 1}"


class _Transport:
    """Answers the create (or session) requests from a list and every log
    read from ``next_cursor``, recording the cursors read."""

    request_timeout_seconds = 30.0
    max_response_bytes = 0

    def __init__(self, responses: list[object], next_cursor: Callable[[Optional[str]], str]) -> None:
        self.responses = responses
        self.next_cursor = next_cursor
        self.reads: list[Optional[str]] = []

    async def send(self, spec: RequestSpec) -> object:
        if spec.path.endswith("/logs"):
            cursor = (spec.params or {}).get("cursor")
            assert cursor is None or isinstance(cursor, str)
            self.reads.append(cursor)
            _guard(self.reads)
            return _page(self.next_cursor(cursor))
        return self.responses.pop(0)


class _Handle:
    id = "proc"

    def __init__(self, next_cursor: Callable[[Optional[str]], str], data: str = "x") -> None:
        self.next_cursor = next_cursor
        self.data = data
        self.reads: list[Optional[str]] = []

    async def logs(self, *, cursor: Optional[str] = None, **_: object) -> object:
        self.reads.append(cursor)
        _guard(self.reads)
        return parse_log_page(_page(self.next_cursor(cursor), self.data))


def _process_payload(kind: str, state: str, **extra: object) -> dict[str, object]:
    payload: dict[str, object] = {
        "id": "proc",
        "kind": kind,
        "state": state,
        "createdAt": "2026-01-01T00:00:00Z",
        "cwd": "/workspace",
        "stdin": "closed",
        "keepLogs": "on_exit_ttl",
        "truncatedHead": False,
    }
    payload.update(extra)
    return payload


@pytest.mark.anyio
@pytest.mark.parametrize(
    ("cursors", "expected_reads"),
    [
        (("c1",), [None, "c1"]),
        (("c1", "c2"), [None, "c1", "c2"]),
        (("c1", "c2", "c3"), [None, "c1", "c2", "c3"]),
    ],
    ids=["self-loop", "two-cursor cycle", "three-cursor cycle"],
)
async def test_collection_ends_on_a_cursor_it_already_read(
    cursors: tuple[str, ...], expected_reads: list[Optional[str]]
) -> None:
    handle = _Handle(_cycle(*cursors))

    pages = await _all_log_pages(handle)  # type: ignore[arg-type]

    assert handle.reads == expected_reads
    assert len(pages) == len(expected_reads)


@pytest.mark.anyio
async def test_collection_raises_at_the_page_ceiling_when_every_page_has_a_new_cursor() -> None:
    handle = _Handle(_endless)

    with pytest.raises(PayloadTooLargeError) as raised:
        await _all_log_pages(handle)  # type: ignore[arg-type]

    assert len(handle.reads) == _MAX_PAGES
    assert raised.value.status_code == 413
    assert raised.value.code == "PAYLOAD_TOO_LARGE"
    assert raised.value.source == "SDK"
    assert "process proc log is longer than the SDK reads" in raised.value.message


@pytest.mark.anyio
async def test_collection_raises_past_the_byte_ceiling(monkeypatch: pytest.MonkeyPatch) -> None:
    # Two-byte characters: 3 frames of "é" are 6 bytes of UTF-8, over a 5-byte ceiling.
    monkeypatch.setattr(process_module, "_LOG_COLLECTION_MAX_BYTES", 5)
    handle = _Handle(_endless, data="é")

    with pytest.raises(PayloadTooLargeError):
        await _all_log_pages(handle)  # type: ignore[arg-type]

    assert len(handle.reads) == 3


@pytest.mark.anyio
async def test_collection_keeps_a_log_at_the_byte_ceiling(monkeypatch: pytest.MonkeyPatch) -> None:
    # Three pages of "é" are exactly 6 bytes: a log at the ceiling is returned whole.
    monkeypatch.setattr(process_module, "_LOG_COLLECTION_MAX_BYTES", 6)
    handle = _Handle(_cycle("c1", "c2"), data="é")

    pages = await _all_log_pages(handle)  # type: ignore[arg-type]

    assert [frame.data for page in pages for frame in page.items] == ["é", "é", "é"]


@pytest.mark.anyio
async def test_timed_out_snapshot_keeps_its_page_limit_below_the_ceiling() -> None:
    handle = _Handle(_endless)

    pages = await _all_log_pages(handle, max_pages=process_module.TIMED_OUT_LOG_PAGE_LIMIT)  # type: ignore[arg-type]

    assert len(pages) == process_module.TIMED_OUT_LOG_PAGE_LIMIT


@pytest.mark.anyio
async def test_run_ends_on_a_three_cursor_cycle() -> None:
    transport = _Transport(
        [_process_payload("exec", "terminal", reason="exited", exitCode=0)], _cycle("c1", "c2", "c3")
    )

    result = await AsyncProcessService("sbx", transport).run("true")  # type: ignore[arg-type]

    assert transport.reads == [None, "c1", "c2", "c3"]
    assert result.stdout == "xxxx"
    assert result.exit_code == 0


@pytest.mark.anyio
async def test_run_raises_at_the_ceiling_when_every_page_has_a_new_cursor() -> None:
    transport = _Transport([_process_payload("exec", "terminal", reason="exited", exitCode=0)], _endless)

    with pytest.raises(PayloadTooLargeError):
        await AsyncProcessService("sbx", transport).run("true")  # type: ignore[arg-type]

    assert len(transport.reads) == _MAX_PAGES


@pytest.mark.anyio
async def test_interpreter_run_raises_at_the_ceiling_when_every_page_has_a_new_cursor(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    transport = _Transport([_process_payload("code", "running", language="python")], _endless)
    interpreter = AsyncInterpreterService("sbx", transport, AsyncProcessService("sbx", transport))  # type: ignore[arg-type]

    async def exited(*_args: object, **_kwargs: object) -> WaitResult:
        return WaitResult(reason="exited", exit_code=0)

    monkeypatch.setattr("daytona.v2.interpreter.wait_or_interrupt", exited)
    with pytest.raises(PayloadTooLargeError):
        await interpreter.run("print(1)", language="python")

    assert len(transport.reads) == _MAX_PAGES


@pytest.mark.parametrize(
    ("next_cursor", "expected_reads"),
    [(_cycle("c1", "c2"), 3), (_endless, _MAX_PAGES)],
    ids=["two-cursor cycle", "new cursor on every page"],
)
def test_the_sync_twin_ends_or_raises_like_the_async_run(
    next_cursor: Callable[[Optional[str]], str], expected_reads: int
) -> None:
    from daytona.v2._bridge import SyncBridge
    from daytona.v2._sync.process import ProcessService

    transport = _Transport([_process_payload("exec", "terminal", reason="exited", exitCode=0)], next_cursor)
    bridge = SyncBridge(name="ProcessService")
    try:
        service = ProcessService(AsyncProcessService("sbx", transport), bridge)  # type: ignore[arg-type]
        if expected_reads == _MAX_PAGES:
            with pytest.raises(PayloadTooLargeError):
                service.run("true")
        else:
            assert service.run("true").stdout == "x" * expected_reads
    finally:
        bridge.close()

    assert len(transport.reads) == expected_reads
