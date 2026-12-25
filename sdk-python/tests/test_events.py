# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Tests for sandbox state events.

Uses a fake WebSocket transport so no real server is needed.
respx intercepts ticket POST requests.
"""

from __future__ import annotations

import asyncio
import contextlib
import gc
import itertools
import json
from typing import Callable, Dict, List, Literal, Optional, Tuple

import httpx
import pytest
import respx
from _handles import lazy_sandbox
from _repo import _repo_file
from test_core import RecordingTransport, _sandbox_detail_payload, bind_api

from daytona.v2._core import RequestSpec
from daytona.v2._events import (
    _HUB_REGISTRY,
    _KNOWN_IDS_CAP,
    _MAX_CREDENTIAL_REFUSALS,
    WaitHub,
    WaitOutcome,
    _evaluate,
    _learned_key,
    _region_key,
    _SocketState,
    _TargetPredicate,
    _ws_url,
    attach_hub,
    detach_hub,
    region_of,
)
from daytona.v2.errors import (
    AuthenticationError,
    BadRequestError,
    ClientClosedError,
    DaytonaError,
    NotFoundError,
    QueueTimeoutError,
    RequestTimeoutError,
    SandboxTerminalStateError,
)
from daytona.v2.types import SandboxEventsConfig


def _started_predicate() -> _TargetPredicate:
    """What every create/start wait registers: reach `started`, reject on a
    terminal state (the SDK's DEFAULT_SANDBOX_TERMINAL_STATES)."""
    return _TargetPredicate(
        states=frozenset({"started"}),
        terminal_states=frozenset({"destroying", "destroyed", "error"}),
    )


_API_URL = "https://api.test"


@pytest.fixture(autouse=True)
def _v2_api_url_is_the_test_host(monkeypatch: pytest.MonkeyPatch) -> None:
    # The v2 client reads its API URL from the environment (no config field).
    monkeypatch.setenv("DAYTONA_V2_API_URL", _API_URL)


_API_KEY = "dtn_test_key"

_CONTRACT = "contract/sandbox-events-protocol.json"


# ---------------------------------------------------------------------------
# Fake WebSocket
# ---------------------------------------------------------------------------


class FakeWS:
    """A fake WebSocket connection for testing."""

    def __init__(self) -> None:
        self._rx: asyncio.Queue[str | Exception] = asyncio.Queue()
        self._sent: List[tuple[float, str]] = []
        self._closed = False

    async def recv(self) -> str:
        item = await self._rx.get()
        if isinstance(item, Exception):
            raise item
        return item

    async def send(self, data: str) -> None:
        self._sent.append((asyncio.get_running_loop().time(), data))

    async def close(self) -> None:
        self._closed = True

    @property
    def closed(self) -> bool:
        return self._closed

    def inject(self, frame: dict) -> None:
        self._rx.put_nowait(json.dumps(frame))

    def inject_close(self, exc: Optional[Exception] = None) -> None:
        self._rx.put_nowait(exc or ConnectionError("closed"))

    def sent_frames(self) -> List[dict]:
        return [json.loads(data) for _, data in self._sent]

    def sent_frame_records(self) -> List[tuple[float, dict]]:
        return [(at, json.loads(data)) for at, data in self._sent]


class FakeConnector:
    """Injectable connector that produces FakeWS instances."""

    def __init__(self) -> None:
        self._connections: List[Tuple[str, List[str], FakeWS]] = []
        self._queue: asyncio.Queue[FakeWS] = asyncio.Queue()

    def prepare(self, ws: Optional[FakeWS] = None) -> FakeWS:
        w = ws or FakeWS()
        self._queue.put_nowait(w)
        return w

    async def __call__(self, uri: str, subprotocols: List[str]) -> FakeWS:
        ws = await self._queue.get()
        self._connections.append((uri, subprotocols, ws))
        return ws

    @property
    def last(self) -> FakeWS:
        return self._connections[-1][2]

    @property
    def last_uri(self) -> str:
        return self._connections[-1][0]

    @property
    def last_subprotocols(self) -> List[str]:
        return self._connections[-1][1]

    def connection_count(self) -> int:
        return len(self._connections)


def detail_mock(status: str, error: Optional[str] = None, sandbox_id: str = "abc-region-a") -> respx.Route:
    """The plain read that confirms a terminal report."""
    return respx.get(f"{_API_URL}/sandboxes/{sandbox_id}").mock(
        return_value=httpx.Response(200, json={**_sandbox_detail_payload(sandbox_id, status), "error": error})
    )


def ticket_mock(region: str = "region-a", status: int = 200) -> respx.Route:
    url = f"{_API_URL}/events/{region}/ticket"
    if status == 200:
        return respx.post(url).mock(
            return_value=httpx.Response(
                200,
                json={"ticket": "t0k3n", "expires_in_ms": 30000, "subprotocol": "daytona.events.v1"},
            )
        )
    return respx.post(url).mock(return_value=httpx.Response(status))


def batch_mock(status: Callable[[str], Optional[str]]) -> respx.Route:
    """``GET /sandboxes/batch-wait`` answering every id with ``status(id)``
    (an id whose status is ``None`` is omitted: not found)."""

    def answer(request: httpx.Request) -> httpx.Response:
        ids = request.url.params["ids"].split(",")
        found = [
            {"id": sandbox_id, "status": state}
            for sandbox_id in ids
            if (state := status(sandbox_id)) is not None
        ]
        return httpx.Response(
            200, json={"sandboxes": [_sandbox_detail_payload(f["id"], f["status"]) for f in found]}
        )

    return respx.get(f"{_API_URL}/sandboxes/batch-wait").mock(side_effect=answer)


def make_hub(
    connector: FakeConnector,
    *,
    enabled: bool = True,
    reconcile_interval: float = 0.0,
    idle_close: Optional[float] = None,
    final_check: bool = False,
) -> WaitHub:
    cfg = SandboxEventsConfig(enabled=enabled, reconcile_interval=reconcile_interval, idle_close=idle_close)
    hub = WaitHub(
        _API_URL,
        _API_KEY,
        config=cfg,
        connector=connector,
    )
    if not final_check:
        # The final check would read a silent socket's short waits; the tests
        # that cover it say so.
        hub._final_check_reserve_s = 0.0
    return hub


async def drain() -> None:
    for _ in range(5):
        await asyncio.sleep(0)


async def _wait_for(predicate: Callable[[], bool]) -> None:
    while not predicate():
        await asyncio.sleep(0.01)


def _subscribes(ws: FakeWS) -> int:
    return sum(1 for f in ws.sent_frames() if f.get("type") == "subscribe")


async def _answer_every_subscribe(ws: FakeWS, sid: str) -> None:
    """Answer each subscribe of ``sid`` with a pre-target snapshot."""
    seen = version = 0
    while True:
        n = sum(
            1
            for f in ws.sent_frames()
            if f.get("type") == "subscribe" and any(e["id"] == sid for e in f["ids"])
        )
        if n > seen:
            seen = n
            version += 1
            ws.inject({"type": "snapshot", "id": sid, "status": "booting", "version": version})
        await asyncio.sleep(0.005)


# ---------------------------------------------------------------------------
# region_of tests
# ---------------------------------------------------------------------------


class TestWsUrl:
    """The socket URL keeps the API's base path — a deployment behind
    `https://host/platform/api` answers the upgrade there, not at the host
    root, and the ticket was minted through the full path. Same table as the
    TypeScript twin."""

    @pytest.mark.parametrize(
        ("api_url", "region", "expected"),
        [
            ("https://api.example.com", "region-a", "wss://api.example.com/events/region-a"),
            ("https://host/platform/api", "region-a", "wss://host/platform/api/events/region-a"),
            ("https://host/platform/api/", "region-a", "wss://host/platform/api/events/region-a"),
            ("http://127.0.0.1:8080", "_", "ws://127.0.0.1:8080/events/_"),
            ("http://127.0.0.1:8080/base", "_", "ws://127.0.0.1:8080/base/events/_"),
            ("https://host/platform/api?trace=1", "region-a", "wss://host/platform/api/events/region-a"),
            ("https://host/platform/api#frag", "region-a", "wss://host/platform/api/events/region-a"),
        ],
    )
    def test_ws_url(self, api_url: str, region: str, expected: str) -> None:
        assert _ws_url(api_url, region) == expected

    @pytest.mark.parametrize(
        ("region", "segment"),
        [("a/b", "a%2Fb"), ("a?b", "a%3Fb"), ("a#b", "a%23b"), ("a/../b", "a%2F..%2Fb"), ("a b", "a%20b")],
    )
    def test_ws_url_carries_the_region_as_one_segment(self, region: str, segment: str) -> None:
        assert _ws_url("https://host/api", region) == f"wss://host/api/events/{segment}"

    @pytest.mark.parametrize("region", [".", "..", "", " "])
    def test_ws_url_refuses_a_region_no_segment_can_carry(self, region: str) -> None:
        with pytest.raises(BadRequestError, match="^events region ") as caught:
            _ws_url("https://host/api", region)
        error = caught.value
        assert (error.status_code, error.code, error.source) == (400, "BAD_REQUEST", "SDK")


@pytest.mark.anyio
class TestEventsRegionPath:
    """The region of a sandbox id reaches the ticket request as one
    percent-encoded path segment; a region no segment can carry (blank, ``.``,
    ``..``) mints nothing and its waits are read in batches. Same cases as the
    TypeScript twin."""

    @pytest.mark.parametrize(
        ("sandbox_id", "path"),
        [
            ("abc-a/b", "/events/a%2Fb/ticket"),
            ("abc-a?b", "/events/a%3Fb/ticket"),
            ("abc-a#b", "/events/a%23b/ticket"),
            ("abc-a/../b", "/events/a%2F..%2Fb/ticket"),
        ],
    )
    async def test_region_is_one_segment_of_the_ticket_path(self, sandbox_id: str, path: str) -> None:
        hub = make_hub(FakeConnector())
        with respx.mock:
            mint = respx.post(url__startswith=f"{_API_URL}/").mock(return_value=httpx.Response(404))
            batch_mock(lambda _sid: "running")
            result = await hub.wait(sandbox_id, _started_predicate(), timeout=5)
        assert result.state == "started"
        assert [call.request.url.raw_path.decode() for call in mint.calls] == [path]

    @pytest.mark.parametrize("sandbox_id", ["abc-.", "abc-..", "abc- "])
    async def test_region_no_segment_can_carry_mints_nothing_and_reads_in_batches(
        self, sandbox_id: str
    ) -> None:
        hub = make_hub(FakeConnector())
        with respx.mock:
            mint = respx.post(url__startswith=f"{_API_URL}/").mock(return_value=httpx.Response(200))
            batch = batch_mock(lambda _sid: "running")
            result = await hub.wait(sandbox_id, _started_predicate(), timeout=5)
        assert result.state == "started"
        assert mint.call_count == 0
        assert batch.call_count == 1


class TestRegionOf:
    """Sandbox IDs select the same event region in both SDKs."""

    @pytest.mark.parametrize(
        ("sandbox_id", "expected", "why"),
        [
            ("7fJkQ2mN8pL3xR5tV9wA1b-region-a", "region-a", "tagged id"),
            ("550e8400-e29b-41d4-a716-446655440000", "_", "bare UUID carries no tag"),
            ("nodash", "_", "no delimiter"),
            ("abc-reg-extra", "reg-extra", "the slug may contain dashes"),
            ("", "_", "empty"),
            ("-region-a", "_", "a leading dash is not a tag"),
            ("abc-", "_", "a trailing dash is an empty tag"),
            ("-", "_", "a lone dash"),
        ],
    )
    def test_region_of(self, sandbox_id: str, expected: str, why: str) -> None:
        assert region_of(sandbox_id) == expected, why


# ---------------------------------------------------------------------------
# Predicate evaluation tests
# ---------------------------------------------------------------------------


class TestEvaluate:
    def test_in_progress_keeps_waiting(self) -> None:
        p = _started_predicate()
        assert _evaluate(p, "creating", "id") == "keep"
        assert _evaluate(p, "starting", "id") == "keep"

    def test_target_resolves_and_terminal_rejects(self) -> None:
        p = _started_predicate()
        assert _evaluate(p, "started", "id") == "resolve"
        assert _evaluate(p, "error", "id") == "reject"
        # A rest state that is neither the target nor terminal keeps waiting:
        # someone may yet start this sandbox.
        assert _evaluate(p, "stopped", "id") == "keep"

    def test_unknown_keeps_waiting(self) -> None:
        assert _evaluate(_started_predicate(), "unknown", "id") == "keep"

    def test_target_matches(self) -> None:
        p = _TargetPredicate(
            states=frozenset({"started"}),
            terminal_states=frozenset({"destroying", "destroyed", "error"}),
        )
        assert _evaluate(p, "started", "id") == "resolve"

    def test_target_terminal_rejects(self) -> None:
        p = _TargetPredicate(
            states=frozenset({"started"}),
            terminal_states=frozenset({"destroying", "destroyed", "error"}),
        )
        assert _evaluate(p, "error", "id") == "reject"
        assert _evaluate(p, "destroyed", "id") == "reject"

    def test_target_unknown_keeps(self) -> None:
        p = _TargetPredicate(
            states=frozenset({"started"}),
            terminal_states=frozenset({"error"}),
        )
        assert _evaluate(p, "unknown", "id") == "keep"

    def test_target_stopped_not_terminal(self) -> None:
        p = _TargetPredicate(
            states=frozenset({"started"}),
            terminal_states=frozenset({"destroying", "destroyed", "error"}),
        )
        assert _evaluate(p, "stopped", "id") == "keep"


# ---------------------------------------------------------------------------
# Hub tests
# ---------------------------------------------------------------------------


@pytest.mark.anyio
class TestHubSnapshotThenLive:
    async def test_create_wait_snapshot_then_event(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)

        with respx.mock:
            ticket_mock("region-a")
            ws = fc.prepare()
            task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=5))
            await drain()
            ws.inject(
                {"type": "snapshot", "id": "abc-region-a", "status": "pending", "version": 1, "error": None}
            )
            await drain()
            ws.inject(
                {"type": "event", "id": "abc-region-a", "status": "running", "version": 2, "error": None}
            )
            result = await task

        assert result.state == "started"

    async def test_snapshot_satisfies_immediately(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)

        with respx.mock:
            ticket_mock("region-a")
            ws = fc.prepare()
            task = asyncio.create_task(
                hub.wait(
                    "abc-region-a",
                    _TargetPredicate(
                        states=frozenset({"started"}),
                        terminal_states=frozenset({"error", "destroyed"}),
                    ),
                    timeout=5,
                )
            )
            await drain()
            ws.inject(
                {"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 3, "error": None}
            )
            result = await task

        assert result.state == "started"

    async def test_a_frames_error_message_comes_with_its_outcome_and_with_the_held_state(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)
        stopped = _TargetPredicate(states=frozenset({"stopped"}), terminal_states=frozenset({"error"}))

        with respx.mock:
            ticket_mock("region-a")
            ws = fc.prepare()
            # A waiter that keeps the subscription, so later waits read the held state.
            background = asyncio.create_task(
                hub.wait(
                    "abc-region-a",
                    _TargetPredicate(states=frozenset({"destroyed"}), terminal_states=frozenset()),
                    timeout=5,
                )
            )
            first = asyncio.create_task(hub.wait("abc-region-a", stopped, timeout=5))
            await drain()
            ws.inject(
                {
                    "type": "snapshot",
                    "id": "abc-region-a",
                    "status": "stopped",
                    "version": 1,
                    "error": "the guest stopped",
                }
            )
            assert await first == WaitOutcome("stopped", "stopped", "the guest stopped", version=1)
            # Resolved from the state the hub held when the wait registered.
            assert await hub.wait("abc-region-a", stopped, timeout=5) == WaitOutcome(
                "stopped", "stopped", "the guest stopped", version=1
            )
            # A frame without an error message clears it.
            ws.inject(
                {"type": "event", "id": "abc-region-a", "status": "running", "version": 2, "error": None}
            )
            await drain()
            assert await hub.wait("abc-region-a", _started_predicate(), timeout=5) == WaitOutcome(
                "started", "running", version=2
            )
            background.cancel()
            with contextlib.suppress(asyncio.CancelledError):
                await background

    async def test_a_terminal_frames_error_message_reaches_the_raised_error(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)

        with respx.mock:
            ticket_mock("region-a")
            read = detail_mock("failed", "the guest crashed")
            ws = fc.prepare()
            background = asyncio.create_task(
                hub.wait(
                    "abc-region-a",
                    _TargetPredicate(states=frozenset({"destroyed"}), terminal_states=frozenset()),
                    timeout=5,
                )
            )
            live = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=5))
            await asyncio.wait_for(_wait_for(lambda: _subscribes(ws) == 1), timeout=2)
            failed = {
                "type": "snapshot",
                "id": "abc-region-a",
                "status": "failed",
                "version": 1,
                "error": "the guest crashed",
            }
            ws.inject(failed)
            # The live frame, confirmed by one read, then the state the hub
            # holds, which that read already decided: each names it.
            with pytest.raises(SandboxTerminalStateError) as from_frame:
                await live
            held = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=5))
            with pytest.raises(SandboxTerminalStateError) as from_held:
                await asyncio.wait_for(held, timeout=2)
            assert read.call_count == 1
            background.cancel()
            with contextlib.suppress(asyncio.CancelledError):
                await background

        assert (from_frame.value.raw_state, from_frame.value.reason) == ("failed", "the guest crashed")
        assert (from_held.value.raw_state, from_held.value.reason) == ("failed", "the guest crashed")

    async def test_a_moved_state_without_a_reason_clears_the_destinations(self) -> None:
        hub = make_hub(FakeConnector())
        hub._ensure_socket_task = lambda _sock: None  # type: ignore[method-assign]
        source = _SocketState(key=_region_key("region-a"), region="region-a")
        destination = _SocketState(key=_learned_key("endpoint-a"), region="region-a")
        hub._sockets.update({_region_key("region-a"): source, _learned_key("endpoint-a"): destination})
        for sock, (state, raw) in ((source, ("started", "running")), (destination, ("error", "failed"))):
            sock.subscriptions.add("abc-region-a")
            sock.states["abc-region-a"] = state  # type: ignore[assignment]
            sock.raw_states["abc-region-a"] = raw
        destination.reasons["abc-region-a"] = "the guest crashed"

        hub._move_socket_subscriptions(_region_key("region-a"), source, destination, preserve_state=True)

        # The moved state carried no error message: none labels it.
        assert (destination.states["abc-region-a"], destination.raw_states["abc-region-a"]) == (
            "started",
            "running",
        )
        assert "abc-region-a" not in destination.reasons

    async def test_version_rule_lower_dropped(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)

        with respx.mock:
            ticket_mock("region-a")
            ws = fc.prepare()
            task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=5))
            await drain()
            ws.inject(
                {"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 5, "error": None}
            )
            await drain()
            ws.inject(
                {"type": "event", "id": "abc-region-a", "status": "stopped", "version": 3, "error": None}
            )
            result = await task

        assert result.state == "started"

    async def test_version_rule_equal_applied(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)

        with respx.mock:
            ticket_mock("region-a")
            ws = fc.prepare()
            task = asyncio.create_task(
                hub.wait(
                    "abc-region-a",
                    _TargetPredicate(
                        states=frozenset({"stopped"}),
                        terminal_states=frozenset({"error"}),
                    ),
                    timeout=5,
                )
            )
            await drain()
            ws.inject(
                {"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 3, "error": None}
            )
            await drain()
            ws.inject(
                {"type": "event", "id": "abc-region-a", "status": "stopped", "version": 3, "error": None}
            )
            result = await task

        assert result.state == "stopped"

    async def test_unknown_keeps_waiting(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)

        with respx.mock:
            ticket_mock("region-a")
            ws = fc.prepare()
            task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=2))
            await drain()
            ws.inject(
                {
                    "type": "snapshot",
                    "id": "abc-region-a",
                    "status": "unknownstate",
                    "version": 1,
                    "error": None,
                }
            )
            await drain()
            assert not task.done()
            ws.inject(
                {"type": "event", "id": "abc-region-a", "status": "running", "version": 2, "error": None}
            )
            result = await task

        assert result.state == "started"

    async def test_target_rejects_on_terminal(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)

        with respx.mock:
            ticket_mock("region-a")
            read = detail_mock("failed")
            ws = fc.prepare()
            task = asyncio.create_task(
                hub.wait(
                    "abc-region-a",
                    _TargetPredicate(
                        states=frozenset({"started"}),
                        terminal_states=frozenset({"destroying", "destroyed", "error"}),
                    ),
                    timeout=5,
                )
            )
            await asyncio.wait_for(_wait_for(lambda: _subscribes(ws) == 1), timeout=2)
            ws.inject(
                {"type": "snapshot", "id": "abc-region-a", "status": "failed", "version": 1, "error": None}
            )
            # A terminal state a report shows is confirmed by one plain read.
            with pytest.raises(SandboxTerminalStateError) as exc_info:
                await task
        assert exc_info.value.state == "error"
        assert read.call_count == 1
        assert read.calls[0].request.url.query == b""


@pytest.mark.anyio
class TestHubNotFound:
    async def test_not_found_was_known_true_rejects_target(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)

        with respx.mock:
            ticket_mock("region-a")
            ws = fc.prepare()
            task = asyncio.create_task(
                hub.wait(
                    "abc-region-a",
                    _TargetPredicate(
                        states=frozenset({"started"}),
                        terminal_states=frozenset({"error"}),
                    ),
                    timeout=5,
                )
            )
            await drain()
            ws.inject({"type": "error", "id": "abc-region-a", "code": "NOT_FOUND", "was_known": True})
            with pytest.raises(NotFoundError):
                await task

    async def test_not_found_was_known_false_hands_the_wait_to_the_batched_reads(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)

        with respx.mock:
            ticket_mock("region-a")
            batch = batch_mock(lambda _sid: "running")
            ws = fc.prepare()
            task = asyncio.create_task(
                hub.wait(
                    "abc-region-a",
                    _TargetPredicate(
                        states=frozenset({"started"}),
                        terminal_states=frozenset({"error"}),
                    ),
                    timeout=2,
                )
            )
            await drain()
            ws.inject({"type": "error", "id": "abc-region-a", "code": "NOT_FOUND", "was_known": False})
            result = await asyncio.wait_for(task, timeout=1)

        assert result.state == "started"
        assert batch.call_count == 1
        await asyncio.sleep(0.06)
        assert {"type": "unsubscribe", "ids": ["abc-region-a"]} in ws.sent_frames()

    async def test_real_frame_makes_client_knowledge_authoritative_for_not_found(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)

        with respx.mock:
            ticket_mock("region-a")
            ws = fc.prepare()
            task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=5))
            await drain()
            ws.inject(
                {"type": "snapshot", "id": "abc-region-a", "status": "pending", "version": 1, "error": None}
            )
            await drain()
            ws.inject({"type": "error", "id": "abc-region-a", "code": "NOT_FOUND", "was_known": False})
            with pytest.raises(NotFoundError):
                await task


@pytest.mark.anyio
class TestHubTimeout:
    async def test_timeout_raises_request_timeout_error(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)

        with respx.mock:
            ticket_mock("region-a")
            fc.prepare()
            task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=0.1))
            await drain()
            with pytest.raises(RequestTimeoutError):
                await task

    async def test_a_closed_hub_refuses_a_wait(self) -> None:
        # Nothing runs a socket loop or a batched read on a closed hub; a
        # handle whose hub closed reads the sandbox itself (test_core).
        hub = make_hub(FakeConnector())
        await hub._close_hub()
        with pytest.raises(ClientClosedError):
            await hub.wait("abc-region-a", _started_predicate(), timeout=1)


@pytest.mark.anyio
class TestHubReconnect:
    async def test_reconnect_resubscribes_with_known(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)

        with respx.mock:
            ticket_mock("region-a")
            ws1 = fc.prepare()
            task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=10))
            await drain()

            ws1.inject(
                {"type": "snapshot", "id": "abc-region-a", "status": "pending", "version": 1, "error": None}
            )
            await drain()
            assert "abc-region-a" in hub._known

            ws2 = fc.prepare()
            ws1.inject_close()
            await asyncio.sleep(0.5)
            await drain()

            assert fc.connection_count() == 2
            sub_frames = [f for f in ws2.sent_frames() if f.get("type") == "subscribe"]
            assert len(sub_frames) >= 1
            ids = {entry["id"]: entry["known"] for entry in sub_frames[0]["ids"]}
            assert ids.get("abc-region-a") is True

            ws2.inject(
                {"type": "event", "id": "abc-region-a", "status": "running", "version": 2, "error": None}
            )
            result = await task

        assert result.state == "started"

    async def test_reconnect_requires_a_fresh_snapshot_before_reusing_cached_state(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)

        with respx.mock:
            ticket_mock("region-a")
            ws1 = fc.prepare()
            keep_waiting = asyncio.create_task(
                hub.wait(
                    "abc-region-a",
                    _TargetPredicate(
                        states=frozenset({"paused"}),
                        terminal_states=frozenset({"destroying", "destroyed", "error"}),
                    ),
                    timeout=5,
                )
            )
            await drain()
            ws1.inject(
                {"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 1, "error": None}
            )
            await drain()

            ws2 = fc.prepare()
            ws1.inject_close()
            await asyncio.sleep(0.5)
            await drain()

            fresh_wait = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=5))
            await drain()
            assert not fresh_wait.done()

            ws2.inject(
                {"type": "event", "id": "abc-region-a", "status": "running", "version": 1, "error": None}
            )
            await drain()
            assert not fresh_wait.done()

            ws2.inject(
                {"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 1, "error": None}
            )
            result = await fresh_wait

        keep_waiting.cancel()
        with contextlib.suppress(asyncio.CancelledError):
            await keep_waiting
        assert result.state == "started"

    async def test_reconnect_accepts_a_newer_event_before_the_fresh_snapshot(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)

        with respx.mock:
            ticket_mock("region-a")
            ws1 = fc.prepare()
            task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=5))
            await drain()
            ws1.inject(
                {"type": "snapshot", "id": "abc-region-a", "status": "pending", "version": 1, "error": None}
            )
            await drain()

            ws2 = fc.prepare()
            ws1.inject_close()
            await asyncio.sleep(0.5)
            await drain()

            ws2.inject(
                {"type": "event", "id": "abc-region-a", "status": "running", "version": 2, "error": None}
            )
            result = await task

        assert result.state == "started"

    async def test_a_rate_limited_ticket_mint_reads_waits_in_batches_and_mints_after_the_hint(
        self, monkeypatch: pytest.MonkeyPatch
    ) -> None:
        from test_events_socket_only import _VirtualTime

        import daytona.v2._events as events_module

        # On virtual time, with the hint's lengthening pinned to none, so the
        # times are exact.
        clock = _VirtualTime(monkeypatch)
        monkeypatch.setattr(events_module, "_backoff", lambda attempt: 0.0)
        monkeypatch.setattr(events_module.random, "uniform", lambda low, _high: low)
        fc = FakeConnector()
        hub = make_hub(fc)
        # Scaled down so the 600 ms hint is further away than the minimum
        # interval: the waits read only then.
        hub._batch_min_interval_s = 0.3
        ws = fc.prepare()
        mint_times: List[float] = []
        read_params: List[Dict[str, str]] = []

        async def advance_until(predicate: Callable[[], bool]) -> None:
            for _ in range(5_000):
                if predicate():
                    return
                await clock.advance(0.001)
            assert predicate()

        async def waited(task: asyncio.Task[WaitOutcome]) -> WaitOutcome:
            await advance_until(task.done)
            return task.result()

        def mint_response(request: httpx.Request) -> httpx.Response:
            mint_times.append(clock.now)
            if len(mint_times) == 1:
                return httpx.Response(
                    429,
                    json={"message": "request rate limit exceeded", "retryAfterMs": 600},
                )
            return httpx.Response(
                200,
                json={"ticket": "t0k3n", "expires_in_ms": 30000, "subprotocol": "daytona.events.v1"},
            )

        def batch(request: httpx.Request) -> httpx.Response:
            read_params.append(dict(request.url.params))
            status = "running" if len(read_params) <= 2 else "booting"
            return httpx.Response(
                200,
                json={"sandboxes": [_sandbox_detail_payload("abc-region-a", status, region="region-a")]},
            )

        with respx.mock:
            respx.post(f"{_API_URL}/events/region-a/ticket").mock(side_effect=mint_response)
            respx.get(f"{_API_URL}/sandboxes/batch-wait").mock(side_effect=batch)
            # A wait registered when the mint is refused is read at once...
            started = clock.now
            first = await waited(
                asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=30))
            )
            assert first.state == "started"
            assert clock.now - started < 0.3
            # ...as is one that arrives during the pause, which mints nothing.
            second = await waited(
                asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=30))
            )
            assert second.state == "started"
            assert len(mint_times) == 1
            # Both are held batched reads, not plain reads.
            assert [p["wait"] for p in read_params] == ["running", "running"]
            assert all(0 < int(p["timeout_ms"]) <= 30_000 for p in read_params)
            # A refused mint is no failed connect.
            (sock,) = hub._sockets.values()
            assert sock.consecutive_failures == 0
            third = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=30))
            await advance_until(lambda: len(mint_times) == 2 and bool(ws.sent_frames()))
            ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 1})
            assert (await waited(third)).state == "started"
            # The third wait was read during the pause; once the socket
            # opened, nothing was read any more.
            reads = len(read_params)
            assert reads >= 3
            await clock.advance(0.5)
            assert len(read_params) == reads
        # The next mint waits for the hint, and no longer.
        assert mint_times[1] - mint_times[0] == pytest.approx(0.6)
        await hub._close_hub()

    async def test_a_session_frame_resets_the_reconnect_backoff_to_the_first_attempt(
        self, monkeypatch: pytest.MonkeyPatch
    ) -> None:
        import daytona.v2._events as events_module

        fc = FakeConnector()
        hub = make_hub(fc)
        mint_calls = 0

        def mint_response(request: httpx.Request) -> httpx.Response:
            nonlocal mint_calls
            mint_calls += 1
            return httpx.Response(
                200,
                json={"ticket": "t0k3n", "expires_in_ms": 30000, "subprotocol": "daytona.events.v1"},
            )

        monkeypatch.setattr(events_module, "_backoff", lambda attempt: 0.25 * (2**attempt))

        with respx.mock:
            respx.post(f"{_API_URL}/events/region-a/ticket").mock(side_effect=mint_response)
            ws1 = fc.prepare()
            ws2 = fc.prepare()
            ws3 = fc.prepare()
            task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=30))
            await drain()
            assert mint_calls == 1

            ws1.inject(
                {"type": "snapshot", "id": "abc-region-a", "status": "pending", "version": 1, "error": None}
            )
            ws1.inject_close(ConnectionError("closed 1001"))
            await asyncio.sleep(0.2)
            await drain()
            assert mint_calls == 1
            await asyncio.wait_for(_wait_for(lambda: mint_calls == 2), timeout=1.0)

            ws2.inject(
                {"type": "snapshot", "id": "abc-region-a", "status": "pending", "version": 2, "error": None}
            )
            ws2.inject_close(ConnectionError("closed 1001"))
            await asyncio.sleep(0.2)
            await drain()
            assert mint_calls == 2
            await asyncio.wait_for(_wait_for(lambda: mint_calls == 3), timeout=1.0)

            ws3.inject(
                {"type": "event", "id": "abc-region-a", "status": "running", "version": 3, "error": None}
            )
            assert (await asyncio.wait_for(task, timeout=5)).state == "started"

        await hub._close_hub()


@pytest.mark.anyio
class TestHubReconcile:
    async def test_reconcile_resubscribes(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc, reconcile_interval=0.1)

        with respx.mock:
            ticket_mock("region-a")
            ws = fc.prepare()
            task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=5))
            await drain()

            len(ws.sent_frames())
            await asyncio.sleep(0.3)

            subs = [f for f in ws.sent_frames() if f.get("type") == "subscribe"]
            assert len(subs) > 1

            ws.inject(
                {"type": "event", "id": "abc-region-a", "status": "running", "version": 2, "error": None}
            )
            await task

    async def test_a_waiter_that_hears_no_event_is_resubscribed_while_keepalives_flow(
        self, monkeypatch: pytest.MonkeyPatch
    ) -> None:
        # The server answers the subscribe with a pre-target snapshot, then
        # sends only keepalives, and the reconcile timer is off; the stale
        # sweep still asks again.
        import daytona.v2._events as events_module

        monkeypatch.setattr(events_module, "_jittered", lambda value, fraction=0.1: value)
        fc = FakeConnector()
        hub = make_hub(fc)
        hub._stale_after_s, hub._stale_sweep_tick_s = 0.1, 0.05

        def subscribes() -> int:
            return sum(1 for f in ws.sent_frames() if f.get("type") == "subscribe")

        with respx.mock:
            ticket_mock("region-a")
            ws = fc.prepare()
            task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=5))
            await asyncio.wait_for(_wait_for(lambda: subscribes() == 1), timeout=1)
            ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "booting", "version": 1})

            async def keepalives() -> None:
                while True:
                    await asyncio.sleep(0.02)
                    ws.inject({"type": "ping"})

            pinger = asyncio.create_task(keepalives())
            try:
                await asyncio.wait_for(_wait_for(lambda: subscribes() == 2), timeout=1)
                ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 2})
                result = await asyncio.wait_for(task, timeout=1)
            finally:
                pinger.cancel()

        assert result.state == "started"

    def test_the_sweep_stays_within_the_subscribe_rate(self) -> None:
        # The server takes 2,000 subscribe ids per second per socket.
        hub = make_hub(FakeConnector())
        assert hub._stale_sweep_cap() == 1_500
        assert hub._stale_sweep_cap() / hub._stale_sweep_tick_s <= 0.75 * 2_000
        # A shorter tick sends fewer ids per tick, not more per second.
        hub._stale_sweep_tick_s = 0.3
        assert hub._stale_sweep_cap() == 450
        assert hub._stale_sweep_cap() / hub._stale_sweep_tick_s <= 0.75 * 2_000

    async def test_one_tick_resubscribes_at_most_its_cap_oldest_first(
        self, monkeypatch: pytest.MonkeyPatch
    ) -> None:
        import daytona.v2._events as events_module

        monkeypatch.setattr(events_module, "_jittered", lambda value, fraction=0.1: value)
        fc = FakeConnector()
        hub = make_hub(fc)
        hub._stale_sweep_max_ids = 2
        hub._stale_after_s, hub._stale_sweep_tick_s = 0.2, 10.0
        ids = ["a-region-a", "b-region-a", "c-region-a"]

        def subscribed(frames: List[dict]) -> List[str]:
            return [e["id"] for f in frames if f.get("type") == "subscribe" for e in f["ids"]]

        with respx.mock:
            ticket_mock("region-a")
            ws = fc.prepare()
            tasks = [asyncio.create_task(hub.wait(i, _started_predicate(), timeout=5)) for i in ids]
            await asyncio.wait_for(_wait_for(lambda: len(subscribed(ws.sent_frames())) == 3), timeout=1)
            # `c` is the oldest: the others hear a snapshot later.
            await asyncio.sleep(0.05)
            for version, sid in enumerate(ids[:2], start=1):
                ws.inject({"type": "snapshot", "id": sid, "status": "booting", "version": version})
            await asyncio.sleep(0.3)
            before = len(ws.sent_frames())
            sock = next(iter(hub._sockets.values()))
            sock.stale_task.cancel()  # type: ignore[union-attr]
            hub._stale_sweep_tick_s = 0.0
            sock.stale_task = asyncio.create_task(hub._stale_resubscribe_loop(sock))
            await asyncio.wait_for(_wait_for(lambda: len(ws.sent_frames()) > before), timeout=1)
            sock.stale_task.cancel()
            swept = subscribed(ws.sent_frames()[before : before + 1])
            for task in tasks:
                task.cancel()
            await asyncio.gather(*tasks, return_exceptions=True)

        assert swept == ["c-region-a", "a-region-a"]

    async def test_the_sweep_sends_under_the_flush_lock(self, monkeypatch: pytest.MonkeyPatch) -> None:
        # A waiter that leaves while the sweep waits for the lock is not
        # re-subscribed after its unsubscribe.
        import daytona.v2._events as events_module

        monkeypatch.setattr(events_module, "_jittered", lambda value, fraction=0.1: value)
        fc = FakeConnector()
        hub = make_hub(fc)
        hub._stale_after_s, hub._stale_sweep_tick_s = 0.1, 0.05

        with respx.mock:
            ticket_mock("region-a")
            ws = fc.prepare()
            task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=5))
            await asyncio.wait_for(
                _wait_for(lambda: any(f.get("type") == "subscribe" for f in ws.sent_frames())), timeout=1
            )
            sock = next(iter(hub._sockets.values()))
            async with sock.flush_send_lock:
                await asyncio.sleep(0.25)  # the sweep finds the id stale and waits
                task.cancel()
                await asyncio.gather(task, return_exceptions=True)
            await asyncio.sleep(0.2)

        kinds = [f["type"] for f in ws.sent_frames() if f.get("type") in ("subscribe", "unsubscribe")]
        assert kinds == ["subscribe", "unsubscribe"]

    async def test_the_sweep_stops_without_waiters_and_a_new_waiter_restarts_it(
        self, monkeypatch: pytest.MonkeyPatch
    ) -> None:
        import daytona.v2._events as events_module

        monkeypatch.setattr(events_module, "_jittered", lambda value, fraction=0.1: value)
        fc = FakeConnector()
        hub = make_hub(fc)
        hub._stale_after_s, hub._stale_sweep_tick_s = 0.1, 0.05

        def subscribes_for(sid: str) -> int:
            return sum(
                1
                for f in ws.sent_frames()
                if f.get("type") == "subscribe" and any(e["id"] == sid for e in f["ids"])
            )

        with respx.mock:
            ticket_mock("region-a")
            ws = fc.prepare()
            first = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=5))
            await asyncio.wait_for(_wait_for(lambda: subscribes_for("abc-region-a") == 1), timeout=1)
            ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 1})
            await asyncio.wait_for(first, timeout=1)
            sock = next(iter(hub._sockets.values()))
            await asyncio.wait_for(
                _wait_for(lambda: sock.stale_task is not None and sock.stale_task.done()), timeout=1
            )
            assert sock.ws is not None
            assert not sock.heard_at

            second = asyncio.create_task(hub.wait("def-region-a", _started_predicate(), timeout=5))
            await drain()
            assert sock.stale_task is not None and not sock.stale_task.done()
            await asyncio.wait_for(_wait_for(lambda: subscribes_for("def-region-a") >= 2), timeout=1)
            second.cancel()
            await asyncio.gather(second, return_exceptions=True)

    async def test_a_young_wait_is_resubscribed_sooner_than_an_old_one(
        self, monkeypatch: pytest.MonkeyPatch
    ) -> None:
        # Threshold = half the wait's age, between the two bounds: with
        # 0.1 s / 0.4 s the re-subscribes come about 0.1, 0.2, 0.4, 0.8 s in,
        # then every ~0.4 s.
        import daytona.v2._events as events_module

        monkeypatch.setattr(events_module, "_jittered", lambda value, fraction=0.1: value)
        fc = FakeConnector()
        hub = make_hub(fc)
        hub._stale_after_min_s, hub._stale_after_s, hub._stale_sweep_tick_s = 0.1, 0.4, 0.01

        with respx.mock:
            ticket_mock("region-a")
            ws = fc.prepare()
            task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=5))
            # The server answers every subscribe at once (an unanswered one is
            # not asked again until the ceiling has passed).
            answering = asyncio.create_task(_answer_every_subscribe(ws, "abc-region-a"))
            await asyncio.sleep(1.6)
            answering.cancel()
            task.cancel()
            await asyncio.gather(task, answering, return_exceptions=True)

        at = [t for t, f in ws.sent_frame_records() if f.get("type") == "subscribe"]
        gaps = [b - a for a, b in itertools.pairwise(at)]
        assert len(gaps) >= 5, gaps
        assert gaps[0] < 0.2, gaps
        assert all(g < 0.5 for g in gaps), gaps
        assert gaps[-1] > 0.3, gaps

    async def test_a_new_waiter_restarts_the_young_schedule(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)
        with respx.mock:
            ticket_mock("region-a")
            fc.prepare()
            first = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=5))
            await drain()
            sock = next(iter(hub._sockets.values()))
            started = sock.waited_since["abc-region-a"]
            await asyncio.sleep(0.05)
            second = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=5))
            await drain()
            assert sock.waited_since["abc-region-a"] > started
            for task in (first, second):
                task.cancel()
            await asyncio.gather(first, second, return_exceptions=True)

    async def test_a_moved_subscription_keeps_its_wait_start(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)
        hub.learn("abc-region-a", "endpoint-a")
        with respx.mock:
            ticket_mock("region-a")
            fc.prepare()
            fc.prepare()
            task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=5))
            await drain()
            started = hub._sockets[_learned_key("endpoint-a")].waited_since["abc-region-a"]
            hub.learn("abc-region-a", "endpoint-b")
            await drain()
            assert _learned_key("endpoint-a") not in hub._sockets
            assert hub._sockets[_learned_key("endpoint-b")].waited_since["abc-region-a"] == started
            task.cancel()
            await asyncio.gather(task, return_exceptions=True)

    async def test_a_subscription_moved_onto_an_idle_connected_socket_is_swept(
        self, monkeypatch: pytest.MonkeyPatch
    ) -> None:
        import daytona.v2._events as events_module

        monkeypatch.setattr(events_module, "_jittered", lambda value, fraction=0.1: value)
        fc = FakeConnector()
        hub = make_hub(fc)
        hub._stale_after_min_s, hub._stale_after_s, hub._stale_sweep_tick_s = 0.05, 0.1, 0.02

        def subscribes_for(ws: FakeWS, sid: str) -> int:
            return sum(
                1
                for f in ws.sent_frames()
                if f.get("type") == "subscribe" and any(e["id"] == sid for e in f["ids"])
            )

        with respx.mock:
            ticket_mock("region-a")
            ticket_mock("region-b")
            # Connect endpoint-b for another id, settle it: the socket stays
            # open with no waiter, so its sweep stops.
            hub.learn("other-region-b", "endpoint-b")
            ws_b = fc.prepare()
            other = asyncio.create_task(hub.wait("other-region-b", _started_predicate(), timeout=5))
            await asyncio.wait_for(_wait_for(lambda: subscribes_for(ws_b, "other-region-b") == 1), timeout=1)
            ws_b.inject({"type": "snapshot", "id": "other-region-b", "status": "running", "version": 1})
            await asyncio.wait_for(other, timeout=1)
            sock_b = hub._sockets[_learned_key("endpoint-b")]
            await asyncio.wait_for(
                _wait_for(lambda: sock_b.stale_task is not None and sock_b.stale_task.done()), timeout=1
            )

            hub.learn("abc-region-a", "endpoint-a")
            ws_a = fc.prepare()
            task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=5))
            await asyncio.wait_for(_wait_for(lambda: subscribes_for(ws_a, "abc-region-a") == 1), timeout=1)
            hub.learn("abc-region-a", "endpoint-b")
            # The move's own subscribe, then the destination's sweep.
            await asyncio.wait_for(_wait_for(lambda: subscribes_for(ws_b, "abc-region-a") >= 3), timeout=1)
            task.cancel()
            await asyncio.gather(task, return_exceptions=True)

    def _sweep_hub(self, monkeypatch: pytest.MonkeyPatch) -> tuple[FakeConnector, WaitHub]:
        import daytona.v2._events as events_module

        monkeypatch.setattr(events_module, "_jittered", lambda value, fraction=0.1: value)
        fc = FakeConnector()
        hub = make_hub(fc)
        hub._stale_after_min_s, hub._stale_after_s, hub._stale_sweep_tick_s = 0.05, 0.1, 0.01
        hub._stale_after_slow_s, hub._stale_slow_after_s = 1.0, 0.5
        return fc, hub

    @staticmethod
    def _subscribes_for(ws: FakeWS, sid: str) -> int:
        return sum(
            1
            for f in ws.sent_frames()
            if f.get("type") == "subscribe" and any(e["id"] == sid for e in f["ids"])
        )

    async def test_an_id_whose_answer_is_outstanding_is_not_asked_again_early(
        self, monkeypatch: pytest.MonkeyPatch
    ) -> None:
        # The server answers nothing: until the ceiling (0.1 s) passes after
        # the subscribe, the sweep does not ask again.
        fc, hub = self._sweep_hub(monkeypatch)
        with respx.mock:
            ticket_mock("region-a")
            ws = fc.prepare()
            task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=5))
            await asyncio.wait_for(
                _wait_for(lambda: self._subscribes_for(ws, "abc-region-a") == 1), timeout=1
            )
            sent = [t for t, f in ws.sent_frame_records() if f.get("type") == "subscribe"]
            await asyncio.wait_for(
                _wait_for(lambda: self._subscribes_for(ws, "abc-region-a") >= 3), timeout=2
            )
            task.cancel()
            await asyncio.gather(task, return_exceptions=True)
        sent = [t for t, f in ws.sent_frame_records() if f.get("type") == "subscribe"]
        assert all(b - a >= 0.09 for a, b in itertools.pairwise(sent)), sent

    async def test_an_id_queued_for_the_refused_retry_is_not_swept(
        self, monkeypatch: pytest.MonkeyPatch
    ) -> None:
        import daytona.v2._events as events_module

        fc, hub = self._sweep_hub(monkeypatch)
        monkeypatch.setattr(events_module, "_REFUSED_RETRY_S", 0.3)
        with respx.mock:
            ticket_mock("region-a")
            ws = fc.prepare()
            task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=5))
            await asyncio.wait_for(
                _wait_for(lambda: self._subscribes_for(ws, "abc-region-a") == 1), timeout=1
            )
            ws.inject({"type": "error", "id": "abc-region-a", "code": "LIMIT"})
            # Only the refused retry (at 0.3 s) asks again, not the sweep.
            await asyncio.sleep(0.25)
            assert self._subscribes_for(ws, "abc-region-a") == 1
            await asyncio.wait_for(
                _wait_for(lambda: self._subscribes_for(ws, "abc-region-a") == 2), timeout=1
            )
            task.cancel()
            await asyncio.gather(task, return_exceptions=True)

    async def test_an_old_wait_is_asked_again_less_often(self, monkeypatch: pytest.MonkeyPatch) -> None:
        # The id is answered (booting) at every subscribe and never reaches
        # its target: the stale sweep asks again at half the wait's age, at
        # least 0.05 s and at most the 0.1 s ceiling while the wait is young,
        # and up to 1.0 s once it is older than 0.5 s. On virtual time, the
        # subscribes go out at exact instants.
        from test_events_socket_only import _answer_on_send, _ClockedWS, _VirtualTime

        clock = _VirtualTime(monkeypatch)
        fc, hub = self._sweep_hub(monkeypatch)
        with respx.mock:
            ticket_mock("region-a")
            ws = fc.prepare(_ClockedWS())
            _answer_on_send(ws, lambda _sid: "booting")
            began = clock.now
            task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=10))
            await clock.advance(2.0)
            task.cancel()
            await asyncio.gather(task, return_exceptions=True)
        at = [round(t - began, 6) for t, kind in ws.at if kind == "subscribe"]
        # Young: every 0.05-0.11 s (the ceiling plus one sweep tick). Older
        # than 0.5 s: half the wait's age (0.42 s, then 0.84 s).
        assert at == [0.0, 0.05, 0.1, 0.2, 0.31, 0.42, 0.84, 1.68]
        young = [b - a for a, b in itertools.pairwise(at) if a < 0.4]
        old = [b - a for a, b in itertools.pairwise(at) if a > 0.6]
        assert young and max(young) < 0.2, young
        assert old and min(old) > 0.8, old

    async def test_another_ids_events_do_not_slow_this_wait(self, monkeypatch: pytest.MonkeyPatch) -> None:
        # Another id gets events all along; this id's event never comes. Its
        # young schedule (ceiling 0.1 s) must hold regardless.
        fc, hub = self._sweep_hub(monkeypatch)
        hub._stale_slow_after_s = 10.0
        with respx.mock:
            ticket_mock("region-a")
            ws = fc.prepare()
            other = asyncio.create_task(hub.wait("other-region-a", _started_predicate(), timeout=5))
            task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=5))
            await asyncio.wait_for(
                _wait_for(lambda: self._subscribes_for(ws, "abc-region-a") == 1), timeout=1
            )
            answering = asyncio.create_task(_answer_every_subscribe(ws, "abc-region-a"))

            async def other_events() -> None:
                for version in range(1, 100):
                    ws.inject(
                        {"type": "event", "id": "other-region-a", "status": "booting", "version": version}
                    )
                    await asyncio.sleep(0.05)

            streaming = asyncio.create_task(other_events())
            await asyncio.sleep(1.0)
            for t in (streaming, answering, task, other):
                t.cancel()
            await asyncio.gather(streaming, answering, task, other, return_exceptions=True)
        at = [
            t
            for t, f in ws.sent_frame_records()
            if f.get("type") == "subscribe" and any(e["id"] == "abc-region-a" for e in f["ids"])
        ]
        gaps = [b - a for a, b in itertools.pairwise(at)]
        assert len(gaps) >= 5 and max(gaps) < 0.2, gaps

    async def test_a_moved_wait_that_times_out_releases_the_destination(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)
        hub.learn("abc-region-a", "endpoint-a")
        with respx.mock:
            ticket_mock("region-a")
            fc.prepare()
            ws_b = fc.prepare()
            task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=0.3))
            await drain()
            hub.learn("abc-region-a", "endpoint-b")
            await drain()
            with pytest.raises(RequestTimeoutError):
                await task
            await asyncio.sleep(hub._subscribe_flush_s + 0.05)
            sock = hub._sockets[_learned_key("endpoint-b")]
            assert "abc-region-a" not in sock.subscriptions
            assert "abc-region-a" not in sock.heard_at
            assert "abc-region-a" not in sock.waited_since
            assert any(
                f.get("type") == "unsubscribe" and "abc-region-a" in f["ids"] for f in ws_b.sent_frames()
            )

    async def test_a_waiter_that_keeps_hearing_events_is_not_resubscribed(
        self, monkeypatch: pytest.MonkeyPatch
    ) -> None:
        import daytona.v2._events as events_module

        monkeypatch.setattr(events_module, "_jittered", lambda value, fraction=0.1: value)
        fc = FakeConnector()
        hub = make_hub(fc)
        hub._stale_after_s, hub._stale_sweep_tick_s = 0.1, 0.05

        with respx.mock:
            ticket_mock("region-a")
            ws = fc.prepare()
            task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=5))
            await asyncio.wait_for(
                _wait_for(lambda: any(f.get("type") == "subscribe" for f in ws.sent_frames())), timeout=1
            )
            # Events every 0.03 s for over three sweep ticks.
            for version in range(1, 14):
                ws.inject({"type": "event", "id": "abc-region-a", "status": "booting", "version": version})
                await asyncio.sleep(0.03)
            ws.inject({"type": "event", "id": "abc-region-a", "status": "running", "version": 14})
            result = await asyncio.wait_for(task, timeout=1)

        assert result.state == "started"
        assert sum(1 for f in ws.sent_frames() if f.get("type") == "subscribe") == 1

    async def test_batched_reads_pace_with_the_module_sleep_not_patched_asyncio_sleep(
        self, monkeypatch: pytest.MonkeyPatch
    ) -> None:
        import daytona.v2._events as events_module

        monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "0")
        fc = FakeConnector()
        hub = make_hub(fc)
        calls = 0
        pauses: List[float] = []

        async def fake_send(_request: object) -> dict[str, object]:
            nonlocal calls
            calls += 1
            status = "pending" if calls == 1 else "running"
            return {"sandboxes": [_sandbox_detail_payload("abc-region-a", status)]}

        async def fake_sleep(delay: float) -> None:
            pauses.append(delay)

        real_sleep = asyncio.sleep

        async def patched_asyncio_sleep(delay: float) -> None:
            if delay > 0:
                raise AssertionError("batched read pacing used asyncio.sleep")
            await real_sleep(0)

        monkeypatch.setattr(hub._api, "send", fake_send)
        monkeypatch.setattr(events_module, "_sleep", fake_sleep)
        monkeypatch.setattr(asyncio, "sleep", patched_asyncio_sleep)

        result = await hub.wait("abc-region-a", _started_predicate(), timeout=10)
        assert result.state == "started"
        assert calls == 2
        assert pauses

    async def test_batched_reads_for_destroyed_hold_an_exact_long_poll_and_name_the_reason(
        self, monkeypatch: pytest.MonkeyPatch
    ) -> None:
        import daytona.v2._events as events_module

        monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "0")
        fc = FakeConnector()
        hub = make_hub(fc)
        requests: List[RequestSpec] = []
        failed = _sandbox_detail_payload("abc-region-a", "failed")
        failed["error"] = "sandbox deletion did not finish"
        answers = [_sandbox_detail_payload("abc-region-a", "deleting"), failed]

        async def fake_send(request: RequestSpec) -> dict[str, object]:
            requests.append(request)
            return {"sandboxes": [answers.pop(0)]}

        async def fake_sleep(_delay: float) -> None:
            await asyncio.sleep(0)

        monkeypatch.setattr(hub._api, "send", fake_send)
        monkeypatch.setattr(events_module, "_sleep", fake_sleep)
        predicate = _TargetPredicate(states=frozenset({"destroyed"}), terminal_states=frozenset({"error"}))

        with pytest.raises(SandboxTerminalStateError) as exc_info:
            await hub.wait("abc-region-a", predicate, timeout=5)

        # The loose `wait=deleted` is already met by `deleting`; the exact form
        # holds the long poll until the deletion ends.
        assert [r.params.get("wait_exact") for r in requests] == ["deleted", "deleted"]
        assert all("wait" not in r.params for r in requests)
        assert exc_info.value.state == "error"
        assert exc_info.value.raw_state == "failed"
        assert exc_info.value.reason == "sandbox deletion did not finish"
        assert str(exc_info.value) == (
            "sandbox abc-region-a reached terminal state error: sandbox deletion did not finish"
        )

    async def test_batched_reads_for_destroyed_keep_the_loose_poll_for_another_terminal_state(
        self, monkeypatch: pytest.MonkeyPatch
    ) -> None:
        monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "0")
        fc = FakeConnector()
        hub = make_hub(fc)
        requests: List[RequestSpec] = []

        async def fake_send(request: RequestSpec) -> dict[str, object]:
            requests.append(request)
            return {"sandboxes": [_sandbox_detail_payload("abc-region-a", "stopped")]}

        monkeypatch.setattr(hub._api, "send", fake_send)
        predicate = _TargetPredicate(
            states=frozenset({"destroyed"}), terminal_states=frozenset({"stopped", "error"})
        )

        with pytest.raises(SandboxTerminalStateError) as exc_info:
            await hub.wait("abc-region-a", predicate, timeout=5)

        assert exc_info.value.state == "stopped"
        assert requests[0].params.get("wait") == "deleted"
        assert "wait_exact" not in requests[0].params


@pytest.mark.anyio
class TestHubSharing:
    async def test_shared_hub_same_identity(self) -> None:
        fc = FakeConnector()
        cfg = SandboxEventsConfig(enabled=True, reconcile_interval=0.0)

        with respx.mock:
            ticket_mock("region-a")
            ws = fc.prepare()

            hub1 = attach_hub(
                _API_URL, _API_KEY, None, shared=True, source="sdk-python-async", config=cfg, connector=fc
            )
            hub2 = attach_hub(
                _API_URL, _API_KEY, None, shared=True, source="sdk-python-async", config=cfg, connector=fc
            )

            assert hub1 is hub2

            task1 = asyncio.create_task(hub1.wait("abc-region-a", _started_predicate(), timeout=5))
            task2 = asyncio.create_task(hub2.wait("abc-region-a", _started_predicate(), timeout=5))
            await drain()

            ws.inject(
                {"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 1, "error": None}
            )
            r1, r2 = await asyncio.gather(task1, task2)

            assert r1.state == r2.state == "started"

            await detach_hub(hub1, _API_URL, _API_KEY, None, shared=True)
            await detach_hub(hub2, _API_URL, _API_KEY, None, shared=True)

    async def test_close_one_does_not_break_other(self) -> None:
        fc = FakeConnector()
        cfg = SandboxEventsConfig(enabled=True, reconcile_interval=0.0)

        with respx.mock:
            ticket_mock("region-a")
            ws = fc.prepare()

            hub1 = attach_hub(
                _API_URL, _API_KEY, None, shared=True, source="sdk-python-async", config=cfg, connector=fc
            )
            hub2 = attach_hub(
                _API_URL, _API_KEY, None, shared=True, source="sdk-python-async", config=cfg, connector=fc
            )

            task = asyncio.create_task(hub2.wait("abc-region-a", _started_predicate(), timeout=5))
            await drain()

            await detach_hub(hub1, _API_URL, _API_KEY, None, shared=True)
            assert not hub1._closed

            ws.inject(
                {"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 1, "error": None}
            )
            result = await task
            assert result.state == "started"

            await detach_hub(hub2, _API_URL, _API_KEY, None, shared=True)

    async def test_shared_hub_different_event_config_uses_a_distinct_hub(self) -> None:
        first = SandboxEventsConfig(enabled=True, reconcile_interval=0.0)
        second = SandboxEventsConfig(enabled=True, reconcile_interval=5.0)

        hub1 = attach_hub(
            _API_URL,
            _API_KEY,
            None,
            shared=True,
            source="sdk-python-async",
            config=first,
        )
        hub2 = attach_hub(
            _API_URL,
            _API_KEY,
            None,
            shared=True,
            source="sdk-python-async",
            config=second,
        )

        assert hub1 is not hub2

        await detach_hub(hub1, _API_URL, _API_KEY, None, shared=True)
        await detach_hub(hub2, _API_URL, _API_KEY, None, shared=True)

    async def test_hub_identity_lowercases_scheme_and_host_only(self) -> None:
        config = SandboxEventsConfig(enabled=True, reconcile_interval=0.0)

        hub1 = attach_hub(
            "HTTPS://API.EXAMPLE.com/Case/Path/",
            _API_KEY,
            None,
            shared=True,
            source="sdk-python-async",
            config=config,
        )
        hub2 = attach_hub(
            "https://api.example.com/Case/Path",
            _API_KEY,
            None,
            shared=True,
            source="sdk-python-async",
            config=config,
        )
        hub3 = attach_hub(
            "https://api.example.com/case/path",
            _API_KEY,
            None,
            shared=True,
            source="sdk-python-async",
            config=config,
        )

        assert hub1 is hub2
        assert hub3 is not hub1

        await detach_hub(hub1, "https://api.example.com/Case/Path", _API_KEY, None, shared=True)
        await detach_hub(hub2, "https://api.example.com/Case/Path", _API_KEY, None, shared=True)
        await detach_hub(hub3, "https://api.example.com/case/path", _API_KEY, None, shared=True)

    def test_shared_hub_prunes_closed_asyncio_run_loops(self, monkeypatch: pytest.MonkeyPatch) -> None:
        from daytona.v2.daytona import AsyncDaytona
        from daytona.v2.types import DaytonaConfig

        api_url = "https://api.loop-prune.test"
        monkeypatch.setenv("DAYTONA_V2_API_URL", api_url)
        hub_holder: list = []

        async def create_and_hold() -> None:
            daytona = AsyncDaytona(DaytonaConfig(api_key=_API_KEY))
            hub = daytona._acquire_hub()
            if hub is not None:
                hub_holder.append(hub)

        asyncio.run(create_and_hold())
        matching = [key for key in _HUB_REGISTRY if key[1][0] == api_url]
        assert len(matching) == 1, "hub in registry while a strong reference exists"

        hub_holder.clear()
        gc.collect()
        gc.collect()
        matching = [key for key in _HUB_REGISTRY if key[1][0] == api_url]
        assert len(matching) == 0, "hub pruned from registry once GC'd (WeakValueDictionary)"

    async def test_private_hub_isolated(self) -> None:
        fc = FakeConnector()
        cfg = SandboxEventsConfig(enabled=True, reconcile_interval=0.0)

        hub1 = attach_hub(
            _API_URL, _API_KEY, None, shared=False, source="sdk-python-async", config=cfg, connector=fc
        )
        hub2 = attach_hub(
            _API_URL, _API_KEY, None, shared=False, source="sdk-python-async", config=cfg, connector=fc
        )

        assert hub1 is not hub2

        await hub1._close_hub()
        await hub2._close_hub()


@pytest.mark.anyio
class TestEndpointRekeying:
    async def test_region_socket_rekeyed_to_endpoint(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)

        with respx.mock:
            ticket_mock("region-a")
            ws = fc.prepare()
            task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=5))
            await drain()

            assert _region_key("region-a") in hub._sockets

            hub.learn("abc-region-a", "endpoint-1")
            assert _learned_key("endpoint-1") in hub._sockets
            assert _region_key("region-a") not in hub._sockets

            ws.inject(
                {"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 1, "error": None}
            )
            result = await task
        assert result.state == "started"

    async def test_two_regions_with_the_same_endpoint_share_socket(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)

        hub.learn("id1-region-a", "endpoint-x")
        hub.learn("id2-region-b", "endpoint-x")

        with respx.mock:
            ticket_mock("region-a")
            ws = fc.prepare()
            task1 = asyncio.create_task(hub.wait("id1-region-a", _started_predicate(), timeout=5))
            task2 = asyncio.create_task(hub.wait("id2-region-b", _started_predicate(), timeout=5))
            await drain()

            assert fc.connection_count() == 1

            ws.inject(
                {"type": "snapshot", "id": "id1-region-a", "status": "running", "version": 1, "error": None}
            )
            ws.inject(
                {"type": "snapshot", "id": "id2-region-b", "status": "running", "version": 1, "error": None}
            )
            r1, r2 = await asyncio.gather(task1, task2)

        assert r1.state == r2.state == "started"

    async def test_remapping_a_region_moves_waiters_off_the_old_socket(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)

        hub.learn("abc-region-a", "endpoint-a")

        with respx.mock:
            ticket_mock("region-a")
            ws_old = fc.prepare()
            task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=5))
            await drain()

            ws_new = fc.prepare()
            hub.learn("abc-region-a", "endpoint-b")
            await drain()

            assert fc.connection_count() == 2

            ws_old.inject(
                {"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 1, "error": None}
            )
            await drain()
            assert not task.done()

            ws_new.inject(
                {"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 1, "error": None}
            )
            result = await task

        assert result.state == "started"


@pytest.mark.anyio
class TestMapEvictionAndRetry:
    async def test_not_found_on_map_routed_evicts_and_retries(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)

        hub.learn("abc-region-a", "endpoint-1")

        with respx.mock:
            ticket_mock("region-a")
            ws_primary = fc.prepare()
            task = asyncio.create_task(
                hub.wait(
                    "abc-region-a",
                    _TargetPredicate(
                        states=frozenset({"started"}),
                        terminal_states=frozenset({"error"}),
                    ),
                    timeout=5,
                )
            )
            await drain()

            ws_edge = fc.prepare()
            ws_primary.inject({"type": "error", "id": "abc-region-a", "code": "NOT_FOUND", "was_known": True})
            await drain()

            assert "region-a" not in hub._learned
            assert not task.done()

            ws_edge.inject(
                {"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 1, "error": None}
            )
            result = await task

            # The stale endpoint keeps the subscription — against this socket's and
            # the project's budgets — until it is told otherwise.
            await asyncio.sleep(0.06)
            assert {"type": "unsubscribe", "ids": ["abc-region-a"]} in ws_primary.sent_frames()

        assert result.state == "started"

    async def test_late_map_routed_not_found_does_not_re_subscribe_after_waiter_left(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)

        hub.learn("abc-region-a", "endpoint-1")

        with respx.mock:
            ticket_mock("region-a")
            ws_primary = fc.prepare()
            timed_out = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=0.05))
            await drain()

            with pytest.raises(RequestTimeoutError):
                await timed_out

            ws_primary.inject({"type": "error", "id": "abc-region-a", "code": "NOT_FOUND", "was_known": True})
            await drain()

            assert _region_key("region-a") not in hub._sockets

    async def test_stale_endpoint_frame_cannot_resolve_a_waiter_after_map_eviction(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)

        hub.learn("abc-region-a", "endpoint-1")

        with respx.mock:
            ticket_mock("region-a")
            ws_primary = fc.prepare()
            task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=5))
            await drain()

            ws_edge = fc.prepare()
            ws_primary.inject({"type": "error", "id": "abc-region-a", "code": "NOT_FOUND", "was_known": True})
            await drain()

            ws_primary.inject(
                {"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 2, "error": None}
            )
            await drain()
            assert not task.done()

            ws_edge.inject(
                {"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 1, "error": None}
            )
            result = await task

        assert result.state == "started"


@pytest.mark.anyio
class TestFallback:
    async def test_404_ticket_uses_the_batched_reads(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)

        with respx.mock:
            ticket_mock("region-a", status=404)
            batch = batch_mock(lambda _sid: "running")

            result = await hub.wait("abc-region-a", _started_predicate(), timeout=5)

        assert result.state == "started"
        assert batch.call_count == 1
        params = dict(batch.calls[0].request.url.params)
        # Held for the target, no longer than the wait's remaining budget.
        assert (params["ids"], params["wait"]) == ("abc-region-a", "running")
        assert 4000 < int(params["timeout_ms"]) <= 5000

    async def test_multi_target_fallback_skips_wait_query_params(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)
        seen_queries: list[dict[str, str]] = []

        def sandbox_detail(request: httpx.Request) -> httpx.Response:
            seen_queries.append(dict(request.url.params.multi_items()))
            status = "booting" if len(seen_queries) == 1 else "stopped"
            return httpx.Response(200, json={"sandboxes": [_sandbox_detail_payload("abc-region-a", status)]})

        with respx.mock:
            ticket_mock("region-a", status=404)
            respx.get(f"{_API_URL}/sandboxes/batch-wait").mock(side_effect=sandbox_detail)

            result = await hub.wait(
                "abc-region-a",
                _TargetPredicate(
                    states=frozenset({"started", "stopped"}),
                    terminal_states=frozenset({"destroying", "destroyed", "error"}),
                ),
                timeout=5,
            )

        assert result.state == "stopped"
        # Several targets: the server answers at once, with no wait target.
        assert seen_queries == [{"ids": "abc-region-a"}, {"ids": "abc-region-a"}]

    async def test_three_failures_triggers_transient_fallback(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)

        call_count = 0

        async def failing_connector(uri: str, subprotocols: list) -> FakeWS:
            nonlocal call_count
            call_count += 1
            if call_count <= 3:
                raise ConnectionError("network error")
            ws = FakeWS()
            asyncio.get_event_loop().call_soon(
                lambda: ws.inject(
                    {
                        "type": "snapshot",
                        "id": "abc-region-a",
                        "status": "running",
                        "version": 1,
                        "error": None,
                    }
                )
            )
            return ws

        hub._connector = failing_connector

        with respx.mock:
            ticket_mock("region-a")
            batch = batch_mock(lambda _sid: "running")

            result = await hub.wait("abc-region-a", _started_predicate(), timeout=30)

        assert result.state == "started"
        assert call_count == 3
        assert batch.call_count == 1

    async def test_sockets_that_open_and_never_send_still_reach_the_fallback(self) -> None:
        # A server that answers 101 and then says nothing: each socket opens
        # and dies with no frame. Opening must not reset the failure count, or
        # the 3-strike fallback is never reached and the wait just times out.
        fc = FakeConnector()
        hub = make_hub(fc)
        opened = 0

        class SilentWS(FakeWS):
            # Open, delivers nothing, then dies the way `websockets` ends a
            # socket whose pings go unanswered (ping_timeout): a closed error
            # after a while, with no frame ever received.
            async def recv(self) -> str:
                await asyncio.sleep(0.2)
                raise ConnectionError("keepalive ping timeout")

        async def silent_connector(uri: str, subprotocols: list) -> FakeWS:
            nonlocal opened
            opened += 1
            return SilentWS()

        hub._connector = silent_connector

        with respx.mock:
            ticket_mock("region-a")
            batch_mock(lambda _sid: "running")
            result = await asyncio.wait_for(
                hub.wait("abc-region-a", _started_predicate(), timeout=60), timeout=15
            )

        assert result.state == "started"
        assert opened >= 3

    async def test_ping_and_pong_frames_refresh_the_liveness_watchdog(
        self, monkeypatch: pytest.MonkeyPatch
    ) -> None:
        import daytona.v2._events as events_module

        fc = FakeConnector()
        hub = make_hub(fc)
        ws = fc.prepare()
        del events_module
        # A ping after 0.05 s of silence, dead 0.1 s after it: frames every
        # 0.04 s keep the socket.
        hub._client_ping_after_s = 0.05
        hub._pong_deadline_s = 0.1

        async def inject_liveness_frame(frame: dict[str, object]) -> None:
            ws.inject(frame)
            await asyncio.sleep(0.03)
            await drain()

        with respx.mock:
            ticket_mock("region-a")
            task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=1.0))
            await drain()

            await asyncio.sleep(0.04)
            await inject_liveness_frame({"type": "ping"})

            await asyncio.sleep(0.04)
            await inject_liveness_frame({"type": "pong"})

            await asyncio.sleep(0.04)
            await inject_liveness_frame({"type": "ping"})

            await asyncio.sleep(0.04)
            await inject_liveness_frame(
                {"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 1, "error": None}
            )
            result = await asyncio.wait_for(task, timeout=1.0)

        assert result.state == "started"
        assert fc.connection_count() == 1
        assert [frame for frame in ws.sent_frames() if frame.get("type") == "pong"] == [
            {"type": "pong"},
            {"type": "pong"},
        ]

    async def test_client_ping_sends_once_per_quiet_window_and_pong_rearms_it(
        self, monkeypatch: pytest.MonkeyPatch
    ) -> None:
        import daytona.v2._events as events_module

        fc = FakeConnector()
        hub = make_hub(fc)
        ws = fc.prepare()
        del events_module
        hub._pong_deadline_s = 10.0
        # Real time, with margins a loaded runner keeps (scaled by ten).
        hub._client_ping_after_s = 0.2

        with respx.mock:
            ticket_mock("region-a")
            task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=10.0))
            await drain()
            await asyncio.wait_for(
                _wait_for(
                    lambda: (
                        [frame for frame in ws.sent_frames() if frame.get("type") == "ping"]
                        == [{"type": "ping"}]
                    )
                ),
                timeout=5.0,
            )
            await asyncio.sleep(0.3)
            assert [frame for frame in ws.sent_frames() if frame.get("type") == "ping"] == [{"type": "ping"}]

            ws.inject({"type": "pong"})
            await drain()
            await asyncio.sleep(0.1)
            assert [frame for frame in ws.sent_frames() if frame.get("type") == "ping"] == [{"type": "ping"}]
            # The pong re-armed the ping: after another quiet window, a second one.
            await asyncio.wait_for(
                _wait_for(lambda: len([f for f in ws.sent_frames() if f.get("type") == "ping"]) == 2),
                timeout=5.0,
            )

            ws.inject(
                {"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 1, "error": None}
            )
            result = await asyncio.wait_for(task, timeout=1.0)

        assert result.state == "started"

    async def test_a_new_connection_resets_the_liveness_watchdog(
        self, monkeypatch: pytest.MonkeyPatch
    ) -> None:
        import daytona.v2._events as events_module

        fc = FakeConnector()
        hub = make_hub(fc)
        fc.prepare()
        second = fc.prepare()
        hub._client_ping_after_s = 0.02
        hub._pong_deadline_s = 0.03
        monkeypatch.setattr(events_module, "_backoff", lambda attempt: 0.0)

        with respx.mock:
            ticket_mock("region-a")
            task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=1.0))
            await drain()
            await asyncio.wait_for(_wait_for(lambda: fc.connection_count() >= 2), timeout=1.0)
            await asyncio.sleep(0.03)
            second.inject(
                {"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 1, "error": None}
            )
            result = await asyncio.wait_for(task, timeout=1.0)

        assert result.state == "started"
        assert fc.connection_count() == 2

    async def test_auth_error_on_ticket_raises(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)

        with respx.mock:
            ticket_mock("region-a", status=401)
            with pytest.raises(AuthenticationError):
                await hub.wait("abc-region-a", _started_predicate(), timeout=5)


@pytest.mark.anyio
class TestProtocolParity:
    """Parity test: verify the hub correctly parses every fixture frame."""

    def test_fixture_exists(self) -> None:
        contract = _repo_file(_CONTRACT)
        assert contract.exists(), f"fixture not found: {contract}"

    async def test_server_frames_parsed(self) -> None:
        fixture = json.loads(_repo_file(_CONTRACT).read_text())
        server_frames = fixture["server_frames"]
        sdk_state_decoding = fixture["sdk_state_decoding"]

        for frame_def in server_frames:
            fc = FakeConnector()
            hub = make_hub(fc)
            frame = dict(frame_def["frame"])
            if (
                frame_def["name"]
                not in {"error_malformed_frame", "error_malformed_id", "error_limit_inbound", "ping", "pong"}
                and frame.get("id") is not None
            ):
                frame["id"] = "abc-region-a"
            with respx.mock:
                ticket_mock("region-a")
                detail_mock(str(frame.get("status") or "failed"))
                ws = fc.prepare()
                task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=5))
                await drain()
                match frame_def["name"]:
                    case "snapshot" | "event" | "event_failed":
                        assert isinstance(frame.get("status"), str), frame_def["name"]
                        wire = str(frame.get("status") or "")
                        expected_sdk = sdk_state_decoding.get(wire, sdk_state_decoding.get("*", "unknown"))
                        ws.inject(frame)
                        for _ in range(30):
                            await drain()
                        if expected_sdk == "started":
                            assert task.done(), frame_def["name"]
                            result = await task
                            assert result.state == "started"
                            assert result.raw_state == wire
                        elif expected_sdk == "error":
                            # A terminal state a report shows is confirmed by
                            # one read, which shows it too.
                            with pytest.raises(SandboxTerminalStateError):
                                await asyncio.wait_for(task, timeout=2)
                        else:
                            assert not task.done(), frame_def["name"]
                            ws.inject(
                                {
                                    "type": "event",
                                    "id": "abc-region-a",
                                    "status": "running",
                                    "version": 99,
                                    "error": None,
                                }
                            )
                            result = await task
                            assert result.state == "started"
                    case "event_start_timed_out":
                        # A wait that is no fenced start keeps waiting through
                        # a resting state; the fenced start's verdict is
                        # TestWakeFence's.
                        ws.inject(frame)
                        await drain()
                        assert not task.done(), frame_def["name"]
                        ws.inject(
                            {
                                "type": "event",
                                "id": "abc-region-a",
                                "status": "running",
                                "version": 99,
                                "error": None,
                            }
                        )
                        result = await task
                        assert result.state == "started"
                    case "error_not_found":
                        ws.inject(frame)
                        with pytest.raises(NotFoundError):
                            await task
                    case (
                        "error_limit"
                        | "error_limit_inbound"
                        | "error_malformed_frame"
                        | "error_malformed_id"
                        | "ping"
                        | "pong"
                    ):
                        ws.inject(frame)
                        await drain()
                        assert not task.done(), frame_def["name"]
                        ws.inject(
                            {
                                "type": "event",
                                "id": "abc-region-a",
                                "status": "running",
                                "version": 99,
                                "error": None,
                            }
                        )
                        result = await task
                        assert result.state == "started"
                    case other:
                        raise AssertionError(f"unhandled fixture frame {other}")

    async def test_client_subscribe_frame_shape(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)

        with respx.mock:
            ticket_mock("region-a")
            ws = fc.prepare()
            task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=5))
            await drain()

            sent = ws.sent_frames()
            sub = next((f for f in sent if f.get("type") == "subscribe"), None)
            assert sub is not None
            assert "ids" in sub
            assert isinstance(sub["ids"], list)
            for entry in sub["ids"]:
                assert "id" in entry
                assert "known" in entry

            ws.inject(
                {"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 1, "error": None}
            )
            await task

    async def test_pong_sent_on_ping(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)

        with respx.mock:
            ticket_mock("region-a")
            ws = fc.prepare()
            task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=5))
            await drain()

            ws.inject({"type": "ping"})
            await drain()

            sent = ws.sent_frames()
            pongs = [f for f in sent if f.get("type") == "pong"]
            assert len(pongs) >= 1

            ws.inject(
                {"type": "event", "id": "abc-region-a", "status": "running", "version": 2, "error": None}
            )
            await task


@pytest.mark.anyio
class TestUnsubscribeOnNoWaiters:
    async def test_unsubscribe_sent_when_no_more_waiters(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)

        with respx.mock:
            ticket_mock("region-a")
            ws = fc.prepare()
            task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=5))
            await drain()
            ws.inject(
                {"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 1, "error": None}
            )
            await task

        await asyncio.sleep(0.06)
        await drain()
        unsubs = [f for f in ws.sent_frames() if f.get("type") == "unsubscribe"]
        assert len(unsubs) >= 1
        assert "abc-region-a" in unsubs[0]["ids"]
        assert hub._sockets[_region_key("region-a")].versions == {}

    async def test_four_hundred_resolutions_in_one_tick_send_one_unsubscribe_frame(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)
        ws = fc.prepare()

        with respx.mock:
            ticket_mock("region-a")
            respx.route(method="GET", url__regex=r"https://api\.test/sandboxes/.*").mock(
                return_value=httpx.Response(200, json={"id": "fallback", "status": "running"})
            )
            bootstrap = asyncio.create_task(hub.wait("bootstrap-region-a", _started_predicate(), timeout=30))
            await drain()
            await asyncio.wait_for(_wait_for(lambda: fc.connection_count() == 1), timeout=1.0)
            await asyncio.sleep(0.06)
            ws.inject(
                {
                    "type": "snapshot",
                    "id": "bootstrap-region-a",
                    "status": "running",
                    "version": 1,
                    "error": None,
                }
            )
            assert (await asyncio.wait_for(bootstrap, timeout=5)).state == "started"
            await asyncio.sleep(0.06)

            baseline = len([frame for frame in ws.sent_frames() if frame.get("type") == "unsubscribe"])
            ids = [f"id{index}-region-a" for index in range(400)]
            waits = [
                asyncio.create_task(hub.wait(sandbox_id, _started_predicate(), timeout=30))
                for sandbox_id in ids
            ]
            await asyncio.wait_for(
                _wait_for(lambda: sum(len(waiters) for waiters in hub._waiters.values()) == 400),
                timeout=1.0,
            )
            await asyncio.sleep(0.06)
            # The batching window is time-based: widen it so all 400
            # resolutions land in one window even on a slow runner (at 50 ms a
            # loaded CI host could split them across two flushes).
            hub._subscribe_flush_s = 1.0
            for index, sandbox_id in enumerate(ids, start=1):
                ws.inject(
                    {
                        "type": "snapshot",
                        "id": sandbox_id,
                        "status": "running",
                        "version": index,
                        "error": None,
                    }
                )
            results = await asyncio.gather(*waits)
            assert len(results) == 400

            def unsubscribe_count() -> int:
                return len([frame for frame in ws.sent_frames() if frame.get("type") == "unsubscribe"])

            await asyncio.wait_for(_wait_for(lambda: unsubscribe_count() > baseline), timeout=5)

            unsubscribe_frames = [frame for frame in ws.sent_frames() if frame.get("type") == "unsubscribe"][
                baseline:
            ]
            assert len(unsubscribe_frames) == 1
            assert len(unsubscribe_frames[0]["ids"]) == len(ids)
            assert set(unsubscribe_frames[0]["ids"]) == set(ids)

        await hub._close_hub()

    async def test_steady_resolved_stream_stays_within_fifty_frames_per_second(self) -> None:
        hub = make_hub(FakeConnector())
        ws = FakeWS()
        sock = hub._ensure_socket(_region_key("region-a"), "region-a")
        sock.ws = ws
        baseline = len(ws.sent_frame_records())
        ids = [f"steady-{index}-region-a" for index in range(300)]

        async def simulate_wait(sandbox_id: str, start_delay_s: float) -> None:
            await asyncio.sleep(start_delay_s)
            hub._waiters[sandbox_id] = [object()]  # type: ignore[list-item]
            hub._subscribe_id(sock, sandbox_id)
            hub._enqueue_subscribe_ids(sock, [sandbox_id])
            await asyncio.sleep(0.08)
            hub._pop_waiters(sandbox_id)
            hub._release_subscription(sock, sandbox_id)

        await asyncio.gather(
            *(
                asyncio.create_task(simulate_wait(sandbox_id, index * 0.004))
                for index, sandbox_id in enumerate(ids)
            )
        )
        await asyncio.sleep(0.10)

        frame_records = [
            (at, frame)
            for at, frame in ws.sent_frame_records()[baseline:]
            if frame.get("type") in {"subscribe", "unsubscribe"}
        ]
        for at, _frame in frame_records:
            frames_in_window = [record for record in frame_records if at <= record[0] < at + 1.0]
            assert len(frames_in_window) <= 50

        unsubscribe_ids = [
            sandbox_id
            for _, frame in frame_records
            if frame.get("type") == "unsubscribe"
            for sandbox_id in frame["ids"]
        ]
        assert len(unsubscribe_ids) == len(ids)
        assert set(unsubscribe_ids) == set(ids)
        for sandbox_id in ids:
            assert unsubscribe_ids.count(sandbox_id) == 1

        await hub._close_hub()


class TestKnownIds:
    def test_known_ids_are_lru_bounded(self) -> None:
        hub = make_hub(FakeConnector())

        for index in range(_KNOWN_IDS_CAP + 5):
            hub._remember_known(f"id-{index}")

        assert len(hub._known) == _KNOWN_IDS_CAP
        assert "id-0" not in hub._known
        assert f"id-{_KNOWN_IDS_CAP + 4}" in hub._known

        hub._remember_known("id-5")

        assert next(iter(hub._known)) == "id-6"


@pytest.mark.anyio
class TestCancelWait:
    async def test_cancel_removes_waiter(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)

        with respx.mock:
            ticket_mock("region-a")
            fc.prepare()
            task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=10))
            await drain()

            task.cancel()
            with pytest.raises(asyncio.CancelledError):
                await task

            assert not hub._waiters.get("abc-region-a")


@pytest.mark.anyio
class TestRefusedSubscription:
    """A refusal is an answer, not silence: the server said it is sending no
    snapshot for this id, so a waiter that keeps waiting waits forever."""

    async def test_limit_retries_the_subscribe(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)
        ws = fc.prepare()
        with respx.mock:
            ticket_mock("region-a")
            task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=30))
            await drain()
            ws.inject(
                {
                    "type": "error",
                    "id": "abc-region-a",
                    "code": "LIMIT",
                    "message": "subscriptions per socket",
                }
            )
            # The hub pauses, then asks again rather than waiting for a
            # snapshot the server already said it would not send.
            for _ in range(60):
                await asyncio.sleep(0.05)
                if len([f for f in ws.sent_frames() if f.get("type") == "subscribe"]) >= 2:
                    break
            subs = [f for f in ws.sent_frames() if f.get("type") == "subscribe"]
            assert len(subs) >= 2, subs
            ws.inject(
                {"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 1, "error": None}
            )
            assert (await asyncio.wait_for(task, timeout=5)).state == "started"
        await hub._close_hub()

    async def test_limit_retries_are_batched_per_socket(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)
        ws = fc.prepare()
        with respx.mock:
            ticket_mock("region-a")
            first = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=30))
            second = asyncio.create_task(hub.wait("def-region-a", _started_predicate(), timeout=30))
            await drain()
            initial_frames = len([f for f in ws.sent_frames() if f.get("type") == "subscribe"])
            ws.inject(
                {
                    "type": "error",
                    "id": "abc-region-a",
                    "code": "LIMIT",
                    "message": "subscriptions per socket",
                }
            )
            ws.inject(
                {
                    "type": "error",
                    "id": "def-region-a",
                    "code": "LIMIT",
                    "message": "subscriptions per socket",
                }
            )
            for _ in range(60):
                await asyncio.sleep(0.05)
                if len([f for f in ws.sent_frames() if f.get("type") == "subscribe"]) > initial_frames:
                    break
            retry_frames = [f for f in ws.sent_frames() if f.get("type") == "subscribe"]
            assert len(retry_frames) == initial_frames + 1
            ids = {entry["id"] for entry in retry_frames[-1]["ids"]}
            assert ids == {"abc-region-a", "def-region-a"}
            ws.inject(
                {"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 1, "error": None}
            )
            ws.inject(
                {"type": "snapshot", "id": "def-region-a", "status": "running", "version": 1, "error": None}
            )
            results = await asyncio.gather(first, second)
            assert [result.state for result in results] == ["started", "started"]
        await hub._close_hub()

    async def test_inbound_limit_retries_live_subscriptions(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)
        ws = fc.prepare()
        with respx.mock:
            ticket_mock("region-a")
            task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=30))
            await drain()
            ws.inject({"type": "error", "id": None, "code": "LIMIT", "message": "inbound frame rate"})
            for _ in range(60):
                await asyncio.sleep(0.05)
                if len([f for f in ws.sent_frames() if f.get("type") == "subscribe"]) >= 2:
                    break
            subs = [f for f in ws.sent_frames() if f.get("type") == "subscribe"]
            assert len(subs) >= 2, subs
            ws.inject(
                {"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 1, "error": None}
            )
            assert (await asyncio.wait_for(task, timeout=5)).state == "started"
        await hub._close_hub()

    async def test_malformed_fails_the_waiter(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)
        ws = fc.prepare()
        with respx.mock:
            ticket_mock("region-a")
            task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=30))
            await drain()
            ws.inject(
                {"type": "error", "id": "abc-region-a", "code": "MALFORMED", "message": "invalid sandbox id"}
            )
            with pytest.raises(DaytonaError):
                await asyncio.wait_for(task, timeout=5)

            # The optimistic local subscription is released: a later wait on
            # the same id must send a subscribe, not assume it already has one
            # and wait out its timeout.
            sent_before = len([f for f in ws.sent_frames() if f.get("type") == "subscribe"])
            again = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=30))
            await drain()
            await asyncio.sleep(0.06)
            assert len([f for f in ws.sent_frames() if f.get("type") == "subscribe"]) == sent_before + 1
            ws.inject(
                {"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 1, "error": None}
            )
            assert (await asyncio.wait_for(again, timeout=5)).state == "started"
        await hub._close_hub()


@pytest.mark.anyio
class TestFreshSubscribeBatching:
    async def test_many_waits_share_one_subscribe_frame_per_flush(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)
        hub._subscribe_flush_s = 0.01
        ws = fc.prepare()
        with respx.mock:
            ticket_mock("region-a")
            bootstrap = asyncio.create_task(hub.wait("bootstrap-region-a", _started_predicate(), timeout=30))
            await drain()
            await asyncio.wait_for(_wait_for(lambda: fc.connection_count() == 1), timeout=1.0)
            await asyncio.sleep(0.02)
            ws.inject(
                {
                    "type": "snapshot",
                    "id": "bootstrap-region-a",
                    "status": "running",
                    "version": 1,
                    "error": None,
                }
            )
            assert (await asyncio.wait_for(bootstrap, timeout=5)).state == "started"
            initial_frames = len([frame for frame in ws.sent_frames() if frame.get("type") == "subscribe"])
            waits = [
                asyncio.create_task(hub.wait(f"id{index}-region-a", _started_predicate(), timeout=0))
                for index in range(300)
            ]
            await asyncio.wait_for(
                _wait_for(lambda: sum(len(waiters) for waiters in hub._waiters.values()) == 300),
                timeout=1.0,
            )
            await asyncio.sleep(0.02)
            subscribe_frames = [frame for frame in ws.sent_frames() if frame.get("type") == "subscribe"]
            assert len(subscribe_frames) == initial_frames + 1
            assert len(subscribe_frames[-1]["ids"]) == 300
            await hub._close_hub()
            await asyncio.gather(*waits, return_exceptions=True)

    async def test_two_thousand_five_hundred_waits_chunk_into_three_frames(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)
        hub._subscribe_flush_s = 0.01
        ws = fc.prepare()
        with respx.mock:
            ticket_mock("region-a")
            bootstrap = asyncio.create_task(hub.wait("bootstrap-region-a", _started_predicate(), timeout=30))
            await drain()
            await asyncio.wait_for(_wait_for(lambda: fc.connection_count() == 1), timeout=1.0)
            await asyncio.sleep(0.02)
            ws.inject(
                {
                    "type": "snapshot",
                    "id": "bootstrap-region-a",
                    "status": "running",
                    "version": 1,
                    "error": None,
                }
            )
            assert (await asyncio.wait_for(bootstrap, timeout=5)).state == "started"
            initial_frames = len([frame for frame in ws.sent_frames() if frame.get("type") == "subscribe"])
            waits = [
                asyncio.create_task(hub.wait(f"id{index}-region-a", _started_predicate(), timeout=0))
                for index in range(2_500)
            ]
            await asyncio.wait_for(
                _wait_for(lambda: sum(len(waiters) for waiters in hub._waiters.values()) == 2_500),
                timeout=1.0,
            )
            await asyncio.sleep(0.02)
            subscribe_frames = [frame for frame in ws.sent_frames() if frame.get("type") == "subscribe"]
            assert [len(frame["ids"]) for frame in subscribe_frames[initial_frames:]] == [1000, 1000, 500]
            await hub._close_hub()
            await asyncio.gather(*waits, return_exceptions=True)

    async def test_an_id_subscribed_and_released_within_one_flush_window_sends_neither_frame(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)
        hub._subscribe_flush_s = 0.05
        ws = fc.prepare()
        with respx.mock:
            ticket_mock("region-a")
            bootstrap = asyncio.create_task(hub.wait("bootstrap-region-a", _started_predicate(), timeout=30))
            await drain()
            await asyncio.wait_for(_wait_for(lambda: fc.connection_count() == 1), timeout=1.0)
            await asyncio.sleep(0.03)
            ws.inject(
                {
                    "type": "snapshot",
                    "id": "bootstrap-region-a",
                    "status": "running",
                    "version": 1,
                    "error": None,
                }
            )
            assert (await asyncio.wait_for(bootstrap, timeout=5)).state == "started"
            await asyncio.sleep(0.06)
            sent_before = len([frame for frame in ws.sent_frames() if frame.get("type") == "subscribe"])
            unsub_before = len([frame for frame in ws.sent_frames() if frame.get("type") == "unsubscribe"])
            wait = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=0.01))
            await asyncio.wait_for(
                _wait_for(lambda: sum(len(waiters) for waiters in hub._waiters.values()) == 1),
                timeout=1.0,
            )
            with pytest.raises(RequestTimeoutError):
                await asyncio.wait_for(wait, timeout=1)
            await asyncio.sleep(0.06)
            assert (
                len([frame for frame in ws.sent_frames() if frame.get("type") == "subscribe"]) == sent_before
            )
            assert (
                len([frame for frame in ws.sent_frames() if frame.get("type") == "unsubscribe"])
                == unsub_before
            )
        await hub._close_hub()

    async def _held_and_released(self, hub: WaitHub, fc: FakeConnector, ws: FakeWS) -> None:
        """Bootstrap a socket, then hold abc-region-a on the server and release it.

        After this the id's unsubscribe is pending in the current flush window
        and the server still holds the id."""
        bootstrap = asyncio.create_task(hub.wait("bootstrap-region-a", _started_predicate(), timeout=30))
        await drain()
        await asyncio.wait_for(_wait_for(lambda: fc.connection_count() == 1), timeout=1.0)
        await asyncio.sleep(0.03)
        ws.inject(
            {"type": "snapshot", "id": "bootstrap-region-a", "status": "running", "version": 1, "error": None}
        )
        assert (await asyncio.wait_for(bootstrap, timeout=5)).state == "started"
        first = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=30))
        await asyncio.wait_for(
            _wait_for(
                lambda: any(
                    f.get("type") == "subscribe" and any(i["id"] == "abc-region-a" for i in f["ids"])
                    for f in ws.sent_frames()
                )
            ),
            timeout=1.0,
        )
        ws.inject(
            {"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 1, "error": None}
        )
        assert (await asyncio.wait_for(first, timeout=5)).state == "started"

    async def test_a_released_id_re_awaited_and_dropped_in_one_window_is_still_unsubscribed(self) -> None:
        # release -> re-await -> drop within one flush window: the re-await
        # cancels the pending unsubscribe, the drop cancels the pending
        # subscribe, but the server still holds the id from the first wait.
        fc = FakeConnector()
        hub = make_hub(fc)
        hub._subscribe_flush_s = 0.05
        ws = fc.prepare()
        with respx.mock:
            ticket_mock("region-a")
            await self._held_and_released(hub, fc, ws)
            again = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=30))
            await drain()
            again.cancel()
            with contextlib.suppress(asyncio.CancelledError):
                await again
            await asyncio.sleep(0.12)
            unsubscribed = [
                i
                for f in ws.sent_frames()
                if f.get("type") == "unsubscribe"
                for i in f["ids"]
                if i == "abc-region-a"
            ]
            assert unsubscribed == ["abc-region-a"], (
                "the server still held the id; it must be unsubscribed once"
            )
        await hub._close_hub()

    async def test_ids_enqueued_while_a_flush_is_sending_get_their_own_flush(self) -> None:
        # send() yields while the write buffer is above its high-water mark.
        # Ids enqueued during that await must not wait for an unrelated
        # later enqueue to be flushed.
        fc = FakeConnector()
        hub = make_hub(fc)
        hub._subscribe_flush_s = 0.02
        ws = fc.prepare()
        gate = asyncio.Event()
        original_send = ws.send
        slow = {"on": False}

        async def send(data: str) -> None:
            if slow["on"] and json.loads(data).get("type") == "subscribe":
                slow["on"] = False
                await gate.wait()
            await original_send(data)

        ws.send = send  # type: ignore[method-assign]
        with respx.mock:
            ticket_mock("region-a")
            bootstrap = asyncio.create_task(hub.wait("bootstrap-region-a", _started_predicate(), timeout=30))
            await drain()
            await asyncio.wait_for(_wait_for(lambda: fc.connection_count() == 1), timeout=1.0)
            await asyncio.sleep(0.03)
            ws.inject(
                {
                    "type": "snapshot",
                    "id": "bootstrap-region-a",
                    "status": "running",
                    "version": 1,
                    "error": None,
                }
            )
            assert (await asyncio.wait_for(bootstrap, timeout=5)).state == "started"

            slow["on"] = True
            first = asyncio.create_task(hub.wait("one-region-a", _started_predicate(), timeout=30))
            await asyncio.sleep(0.05)  # the flush is now blocked inside send()
            second = asyncio.create_task(hub.wait("two-region-a", _started_predicate(), timeout=30))
            await asyncio.sleep(0.01)
            gate.set()
            await asyncio.wait_for(
                _wait_for(
                    lambda: any(
                        f.get("type") == "subscribe" and any(i["id"] == "two-region-a" for i in f["ids"])
                        for f in ws.sent_frames()
                    )
                ),
                timeout=1.0,
            )
            first.cancel()
            second.cancel()
            for task in (first, second):
                with contextlib.suppress(asyncio.CancelledError):
                    await task
        await hub._close_hub()


@pytest.mark.anyio
class TestCredentialRefusal:
    """A `4401` means "mint a fresh ticket" — once. If the mint keeps
    succeeding and the socket keeps being refused, minting again as fast as
    the loop allows is a hot loop against the API."""

    async def test_repeated_4401_fails_the_waiters_instead_of_spinning(self) -> None:
        import websockets.exceptions as ws_exc
        import websockets.frames as ws_frames

        fc = FakeConnector()
        hub = make_hub(fc)
        with respx.mock:
            ticket_mock("region-a")
            for _ in range(6):
                fc.prepare()
            task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=30))
            seen: set[int] = set()
            for _ in range(40):
                if task.done():
                    break
                await drain()
                # Every socket the hub opens is closed 4401 by the server.
                # The hub backs off between attempts, so give real time.
                if fc.connection_count() > 0 and id(fc.last) not in seen:
                    seen.add(id(fc.last))
                    fc.last.inject_close(
                        ws_exc.ConnectionClosedError(
                            ws_frames.Close(4401, "credential no longer valid"), None
                        )
                    )
                await asyncio.sleep(0.1)
            with pytest.raises(AuthenticationError):
                await asyncio.wait_for(task, timeout=5)
            # Exactly one connection per refusal, and the last one ends the
            # loop: "mint a fresh ticket — once, then give up". A `<=` here
            # would also pass if the hub gave up on the FIRST 4401.
            assert fc.connection_count() == _MAX_CREDENTIAL_REFUSALS
        await hub._close_hub()

    async def test_frames_reset_credential_refusals(self) -> None:
        import websockets.exceptions as ws_exc
        import websockets.frames as ws_frames

        fc = FakeConnector()
        hub = make_hub(fc)
        with respx.mock:
            ticket_mock("region-a")
            ws1 = fc.prepare()
            ws2 = fc.prepare()
            ws3 = fc.prepare()
            ws4 = fc.prepare()
            waiting = asyncio.create_task(
                hub.wait(
                    "abc-region-a",
                    _TargetPredicate(
                        states=frozenset({"paused"}),
                        terminal_states=frozenset({"destroying", "destroyed", "error"}),
                    ),
                    timeout=10,
                )
            )
            await drain()

            ws1.inject(
                {"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 1, "error": None}
            )
            ws1.inject({"type": "ping"})
            ws1.inject_close(ws_exc.ConnectionClosedError(ws_frames.Close(4401, "credential expired"), None))

            await asyncio.sleep(0.2)
            await drain()
            ws2.inject(
                {"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 2, "error": None}
            )
            ws2.inject({"type": "ping"})
            ws2.inject_close(ws_exc.ConnectionClosedError(ws_frames.Close(4401, "credential expired"), None))

            await asyncio.sleep(0.2)
            await drain()
            ws3.inject(
                {"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 3, "error": None}
            )
            ws3.inject({"type": "ping"})
            ws3.inject_close(ws_exc.ConnectionClosedError(ws_frames.Close(4401, "credential expired"), None))

            await asyncio.sleep(0.2)
            await drain()
            ws4.inject(
                {"type": "snapshot", "id": "abc-region-a", "status": "paused", "version": 4, "error": None}
            )

            outcome = await asyncio.wait_for(waiting, timeout=5)
            assert outcome.state == "paused"
            assert outcome.raw_state == "paused"
            assert fc.connection_count() == 4
        await hub._close_hub()

    async def test_post_open_failures_back_off_before_reconnecting(
        self, monkeypatch: pytest.MonkeyPatch
    ) -> None:
        import websockets.exceptions as ws_exc
        import websockets.frames as ws_frames

        import daytona.v2._events as events_module

        fc = FakeConnector()
        hub = make_hub(fc)
        mint_calls = 0

        def mint_response(request: httpx.Request) -> httpx.Response:
            nonlocal mint_calls
            mint_calls += 1
            return httpx.Response(
                200,
                json={"ticket": "t0k3n", "expires_in_ms": 30000, "subprotocol": "daytona.events.v1"},
            )

        monkeypatch.setattr(events_module, "_backoff", lambda attempt: 0.1 if attempt == 0 else 0.2)

        with respx.mock:
            respx.post(f"{_API_URL}/events/region-a/ticket").mock(side_effect=mint_response)
            ws1 = fc.prepare()
            ws2 = fc.prepare()
            ws3 = fc.prepare()
            task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=30))
            await drain()
            assert mint_calls == 1

            ws1.inject_close(ws_exc.ConnectionClosedError(ws_frames.Close(1013, "try again later"), None))
            await asyncio.sleep(0.05)
            await drain()
            assert mint_calls == 1
            await asyncio.sleep(0.08)
            await drain()
            assert mint_calls == 2

            ws2.inject_close(ConnectionError("transport failed"))
            await asyncio.sleep(0.15)
            await drain()
            assert mint_calls == 2
            await asyncio.wait_for(_wait_for(lambda: mint_calls == 3), timeout=1.0)
            assert mint_calls == 3

            ws3.inject(
                {"type": "event", "id": "abc-region-a", "status": "running", "version": 3, "error": None}
            )
            assert (await asyncio.wait_for(task, timeout=5)).state == "started"

        await hub._close_hub()


@pytest.mark.anyio
class TestIdleClose:
    """Sockets without waiters stay open unless ``idle_close`` is configured."""

    async def test_socket_stays_open_by_default(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)
        ws = fc.prepare()
        with respx.mock:
            ticket_mock("region-a")
            task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=5))
            await drain()
            ws.inject(
                {"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 1, "error": None}
            )
            await task
            await asyncio.sleep(0.05)
            assert not ws.closed
        await hub._close_hub()

    async def test_socket_stays_open_past_the_ping_timer_armed_for_a_waiter(self) -> None:
        # The receive timeout armed for the client ping while a waiter was
        # registered fires after the last waiter left: the idle socket must
        # outlive it, so the next wait reuses it instead of minting a ticket.
        fc = FakeConnector()
        hub = make_hub(fc)
        hub._client_ping_after_s = 0.15
        ws = fc.prepare()
        with respx.mock:
            mint = ticket_mock("region-a")
            task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=0.1))
            await drain()
            ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "booting", "version": 1})
            with pytest.raises(RequestTimeoutError):
                await task
            await asyncio.sleep(0.2)
            assert not ws.closed
            assert not any(f.get("type") == "ping" for f in ws.sent_frames())
            second = asyncio.create_task(hub.wait("other-region-a", _started_predicate(), timeout=5))
            await drain()
            ws.inject(
                {"type": "snapshot", "id": "other-region-a", "status": "running", "version": 1, "error": None}
            )
            await asyncio.wait_for(second, timeout=1)
            assert mint.call_count == 1
            assert fc.connection_count() == 1
            assert not ws.closed
        await hub._close_hub()

    async def test_idle_close_counts_from_the_last_waiter_past_the_ping_timer(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc, idle_close=0.4)
        hub._client_ping_after_s = 0.15
        ws = fc.prepare()
        with respx.mock:
            ticket_mock("region-a")
            task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=0.1))
            await drain()
            ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "booting", "version": 1})
            with pytest.raises(RequestTimeoutError):
                await task
            left_at = asyncio.get_running_loop().time()
            # The ping timer (0.15 s) fires about 0.05 s after the waiter left;
            # the socket outlives it and closes once idle_close has passed.
            await asyncio.sleep(0.3)
            assert not ws.closed
            await asyncio.wait_for(_wait_for(lambda: ws.closed), timeout=1)
            assert asyncio.get_running_loop().time() - left_at < 0.4 + 0.25
        await hub._close_hub()

    async def test_idle_close_closes_after_the_last_waiter(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc, idle_close=0.02)
        ws = fc.prepare()
        with respx.mock:
            ticket_mock("region-a")
            task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=5))
            await drain()
            ws.inject(
                {"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 1, "error": None}
            )
            await task
            assert not ws.closed
            for _ in range(50):
                await asyncio.sleep(0.01)
                if ws.closed:
                    break
            assert ws.closed
        await hub._close_hub()

    async def test_a_new_waiter_keeps_the_socket(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc, idle_close=0.05)
        ws = fc.prepare()
        with respx.mock:
            ticket_mock("region-a")
            first = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=5))
            await drain()
            ws.inject(
                {"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 1, "error": None}
            )
            await first
            second = asyncio.create_task(hub.wait("other-region-a", _started_predicate(), timeout=5))
            await drain()
            await asyncio.sleep(0.09)
            assert not ws.closed
            ws.inject(
                {"type": "snapshot", "id": "other-region-a", "status": "running", "version": 1, "error": None}
            )
            await second
        await hub._close_hub()


@pytest.mark.anyio
class TestEndpointLearnedThroughTheTransport:
    """The hub learns the event endpoint from a response header on non-GET responses,
    through the transport every public client actually runs on. The re-keying
    tests above call `hub.learn()` directly, which is why they never noticed
    the async transport ignoring the callback."""

    async def test_a_lifecycle_mutation_teaches_the_hub_the_endpoint(
        self, monkeypatch: pytest.MonkeyPatch
    ) -> None:
        from daytona.v2.daytona import AsyncDaytona

        # The wait reads through the batched reads: no socket to open here.
        monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "0")
        from daytona.v2.types import DaytonaConfig

        client = AsyncDaytona(DaytonaConfig(api_key="key"))
        sandbox = lazy_sandbox(client, "abc-region-a")
        sandbox._update(sandbox_class="macos")
        sandbox._update(persistent=True)
        with respx.mock:
            respx.post(f"{_API_URL}/sandboxes/abc-region-a/pause").mock(
                return_value=httpx.Response(200, json={}, headers={"x-daytona-cell": "endpoint-a"})
            )
            respx.get(f"{_API_URL}/sandboxes/batch-wait").mock(
                return_value=httpx.Response(
                    200,
                    json={
                        "sandboxes": [
                            {
                                **_sandbox_detail_payload("abc-region-a", "paused"),
                                "class": "macos",
                                "persistent": True,
                            }
                        ]
                    },
                )
            )
            await sandbox.pause()
        hub = client._acquire_hub()
        assert hub is not None
        assert hub._learned.get("region-a") == "endpoint-a"
        await client.close()

    @pytest.mark.parametrize(
        ("headers", "expected"),
        [
            ({"x-daytona-cell": "endpoint-new"}, "endpoint-new"),
            ({"x-unrelated-header": "other-value"}, None),
            ({"x-daytona-cell": "endpoint-new", "x-unrelated-header": "other-value"}, "endpoint-new"),
        ],
        ids=["current", "other-header-ignored", "both"],
    )
    async def test_only_the_endpoint_header_teaches_the_hub(
        self, headers: Dict[str, str], expected: Optional[str], monkeypatch: pytest.MonkeyPatch
    ) -> None:
        from daytona.v2.daytona import AsyncDaytona

        monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "0")
        from daytona.v2.types import DaytonaConfig

        client = AsyncDaytona(DaytonaConfig(api_key="key"))
        sandbox = lazy_sandbox(client, "abc-region-a")
        sandbox._update(sandbox_class="macos")
        sandbox._update(persistent=True)
        with respx.mock:
            respx.post(f"{_API_URL}/sandboxes/abc-region-a/pause").mock(
                return_value=httpx.Response(200, json={}, headers=headers)
            )
            respx.get(f"{_API_URL}/sandboxes/batch-wait").mock(
                return_value=httpx.Response(
                    200,
                    json={
                        "sandboxes": [
                            {
                                **_sandbox_detail_payload("abc-region-a", "paused"),
                                "class": "macos",
                                "persistent": True,
                            }
                        ]
                    },
                )
            )
            await sandbox.pause()
        hub = client._acquire_hub()
        assert hub is not None
        assert hub._learned.get("region-a") == expected
        await client.close()

    async def test_a_failed_request_teaches_nothing(self) -> None:
        from daytona.v2.daytona import AsyncDaytona
        from daytona.v2.types import DaytonaConfig

        client = AsyncDaytona(DaytonaConfig(api_key="key"))
        sandbox = lazy_sandbox(client, "abc-region-a")
        sandbox._update(sandbox_class="macos")
        sandbox._update(persistent=True)
        with respx.mock:
            respx.post(f"{_API_URL}/sandboxes/abc-region-a/pause").mock(
                return_value=httpx.Response(
                    409, json={"code": "CONFLICT", "message": "no"}, headers={"x-daytona-cell": "endpoint-a"}
                )
            )
            with pytest.raises(DaytonaError):
                await sandbox.pause()
        hub = client._acquire_hub()
        assert hub is not None
        assert "region-a" not in hub._learned
        await client.close()

    async def test_create_followed_by_wait_uses_the_socket_not_long_poll(
        self, monkeypatch: pytest.MonkeyPatch
    ) -> None:
        import daytona.v2._events as events_module
        from daytona.v2.daytona import AsyncDaytona
        from daytona.v2.types import DaytonaConfig

        seen_queries: list[dict[str, str]] = []
        fc = FakeConnector()
        monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "1")
        monkeypatch.setattr(events_module, "_default_connector", fc)

        def sandbox_detail(request: httpx.Request) -> httpx.Response:
            seen_queries.append(dict(request.url.params.multi_items()))
            return httpx.Response(200, json=_sandbox_detail_payload("abc-region-a", "running"))

        client = AsyncDaytona(DaytonaConfig(api_key="key"))
        try:
            with respx.mock:
                respx.post(f"{_API_URL}/sandboxes").mock(
                    return_value=httpx.Response(
                        202,
                        json={"id": "abc-region-a", "status": "pending", "wait_cap_seconds": 0},
                        headers={"x-daytona-cell": "endpoint-a"},
                    )
                )
                respx.post(f"{_API_URL}/events/region-a/ticket").mock(
                    return_value=httpx.Response(
                        200,
                        json={"ticket": "t0k3n", "expires_in_ms": 30000, "subprotocol": "daytona.events.v1"},
                    )
                )
                respx.get(f"{_API_URL}/sandboxes/abc-region-a").mock(side_effect=sandbox_detail)
                ws = fc.prepare()
                sandbox = await client.create("python:3.12", wait_seconds=0)
                task = asyncio.create_task(sandbox.wait(timeout=5))
                await drain()
                ws.inject(
                    {
                        "type": "snapshot",
                        "id": "abc-region-a",
                        "status": "running",
                        "version": 1,
                        "error": None,
                    }
                )
                await asyncio.wait_for(task, timeout=1.0)

            assert fc.connection_count() == 1
            # The subprotocol and ticket names.
            assert fc.last_subprotocols == ["daytona.events.v1", "daytona.ticket.t0k3n"]
            # The frame decided the wait: no long poll, and no read after it.
            assert seen_queries == []
            assert client._acquire_hub()._learned.get("region-a") == "endpoint-a"  # type: ignore[union-attr]
        finally:
            await client.close()

    async def test_not_found_known_false_404s_fast_via_one_poll_for_bounded_and_unbounded_waits(
        self, monkeypatch: pytest.MonkeyPatch
    ) -> None:
        import daytona.v2._events as events_module
        from daytona.v2.daytona import AsyncDaytona
        from daytona.v2.types import DaytonaConfig

        monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "1")
        for timeout in (3, 0):
            fc = FakeConnector()
            monkeypatch.setattr(events_module, "_default_connector", fc)
            client = AsyncDaytona(DaytonaConfig(api_key=_API_KEY))
            # The batched read omits the sandbox: it is not found.
            api = RecordingTransport([{"sandboxes": []}])
            bind_api(client, api)
            sandbox = lazy_sandbox(client, "abc-region-a")
            with respx.mock(assert_all_called=False):
                ticket_mock("region-a")
                ws = fc.prepare()
                task = asyncio.create_task(sandbox.wait(timeout=timeout))
                await drain()
                ws.inject({"type": "error", "id": "abc-region-a", "code": "NOT_FOUND", "was_known": False})
                with pytest.raises(NotFoundError):
                    await asyncio.wait_for(task, timeout=1)
                assert len(api.specs) == 1
            await client.close()

    async def test_wait_after_close_is_refused_without_minting_a_new_ticket(
        self, monkeypatch: pytest.MonkeyPatch
    ) -> None:
        import daytona.v2._events as events_module
        from daytona.v2.daytona import AsyncDaytona
        from daytona.v2.errors import ClientClosedError
        from daytona.v2.types import DaytonaConfig

        fc = FakeConnector()
        monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "1")
        monkeypatch.setattr(events_module, "_default_connector", fc)

        client = AsyncDaytona(DaytonaConfig(api_key=_API_KEY))
        api = RecordingTransport([_sandbox_detail_payload("abc-region-a", "running")])
        bind_api(client, api)
        sandbox = lazy_sandbox(client, "abc-region-a")

        async def no_close() -> None:
            return None

        client._api.close = no_close  # type: ignore[method-assign]
        client._toolbox.close = no_close  # type: ignore[method-assign]
        await client.close()

        with respx.mock:
            ticket = ticket_mock("region-a")
            with pytest.raises(ClientClosedError):
                await sandbox.wait(timeout=3)

        assert ticket.call_count == 0
        assert len(api.specs) == 0
        assert fc.connection_count() == 0


class TestSyncSurfaceSharesTheHub:
    """A handle made on the sync client runs on the caller's thread, where no event
    loop runs. Attaching the hub there made it PRIVATE (keyed to no loop) and
    raced between threads: 20 concurrent cold calls opened 20 hubs. The hub is
    now attached on first use, on the bridge loop."""

    def test_handles_made_on_many_threads_share_one_hub(self) -> None:
        import concurrent.futures

        from daytona.v2._sync import Daytona
        from daytona.v2.types import DaytonaConfig

        client = Daytona(DaytonaConfig(api_key="key"))
        try:
            with concurrent.futures.ThreadPoolExecutor(max_workers=20) as pool:
                handles = list(pool.map(lambda i: lazy_sandbox(client, f"abc{i}-region-a"), range(20)))
            # Nothing is attached at construction off the loop...
            assert all(h._impl._hub is None for h in handles)
            # ...and on first use every handle resolves the SAME hub, the one
            # the bridged surface uses.
            hubs = {id(client._bridge.call(lambda h=h: _resolve(h._impl))) for h in handles}
            assert len(hubs) == 1
            assert hubs == {id(client._bridge.call(lambda: _resolve_client(client._impl)))}
        finally:
            client.close()


async def _resolve(sandbox: object) -> object:
    return sandbox._events_hub()  # type: ignore[attr-defined]


async def _resolve_client(impl: object) -> object:
    return impl._acquire_hub()  # type: ignore[attr-defined]


@pytest.mark.anyio
async def test_a_frame_nested_too_deeply_is_skipped_and_the_hub_keeps_reading() -> None:
    # A frame the decoder cannot unwind is skipped like any undecodable one,
    # never a RecursionError out of the hub's reader.
    fc = FakeConnector()
    hub = make_hub(fc)
    with respx.mock:
        ticket_mock("region-a")
        ws = fc.prepare()
        task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=5))
        await drain()
        ws._rx.put_nowait("[" * 100_000 + "]" * 100_000)
        await drain()
        ws.inject(
            {"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 1, "error": None}
        )
        result = await task
    assert result.state == "started"


def _nested_snapshot(depth: int, version: int) -> str:
    # A running snapshot (depth 1) carrying an unknown field nested to `depth`.
    nested = "[" * (depth - 1) + "]" * (depth - 1)
    return f'{{"type": "snapshot", "id": "abc-region-a", "status": "running", "version": {version}, "extra": {nested}}}'


@pytest.mark.anyio
async def test_a_frame_nested_past_json_max_depth_is_skipped_and_a_later_snapshot_resolves() -> None:
    # JSON_MAX_DEPTH (600) is the limit in both SDKs: a 601-deep frame is
    # skipped like an undecodable one, so it cannot resolve the wait. The
    # TypeScript twin is in tests/events.test.ts.
    fc = FakeConnector()
    hub = make_hub(fc)
    with respx.mock:
        ticket_mock("region-a")
        ws = fc.prepare()
        task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=5))
        await drain()
        ws._rx.put_nowait(_nested_snapshot(601, 1))
        await drain()
        assert not task.done()
        ws.inject(
            {"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 2, "error": None}
        )
        result = await task
    assert result.state == "started"


@pytest.mark.anyio
async def test_a_frame_nested_exactly_json_max_depth_is_read() -> None:
    fc = FakeConnector()
    hub = make_hub(fc)
    with respx.mock:
        ticket_mock("region-a")
        ws = fc.prepare()
        task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=5))
        await drain()
        ws._rx.put_nowait(_nested_snapshot(600, 1))
        result = await asyncio.wait_for(task, 5)
    assert result.state == "started"


@pytest.mark.anyio
@pytest.mark.parametrize("constant", ["NaN", "Infinity", "-Infinity"])
async def test_a_frame_with_a_non_json_constant_is_skipped_and_the_hub_keeps_reading(constant: str) -> None:
    # Not JSON: skipped like any undecodable frame.
    fc = FakeConnector()
    hub = make_hub(fc)
    with respx.mock:
        ticket_mock("region-a")
        ws = fc.prepare()
        task = asyncio.create_task(hub.wait("abc-region-a", _started_predicate(), timeout=5))
        await drain()
        ws._rx.put_nowait(
            f'{{"type": "snapshot", "id": "abc-region-a", "status": "running", "version": {constant}, "error": null}}'
        )
        await drain()
        assert not task.done()
        ws.inject(
            {"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 1, "error": None}
        )
        result = await task
    assert result.state == "started"


def _wake_predicate(version: int) -> _TargetPredicate:
    """What a start registers when the server answered with its version."""
    return _TargetPredicate(
        states=frozenset({"started"}),
        terminal_states=frozenset({"destroying", "destroyed", "error"}),
        wake_version=version,
    )


def _timed_out_detail(sandbox_id: str = "abc-region-a", *, version: int = 12) -> respx.Route:
    """The plain read of a sandbox whose start timed out in the queue."""
    return respx.get(f"{_API_URL}/sandboxes/{sandbox_id}").mock(
        return_value=httpx.Response(
            200,
            json={
                **_sandbox_detail_payload(sandbox_id, "stopped"),
                "error": "start was not placed on any runner within 300 s",
                "start_pending": False,
                "last_error": "QUEUE_TIMEOUT",
                "version": version,
            },
        )
    )


def _start_timed_out_frame() -> Dict[str, object]:
    fixture = json.loads(_repo_file(_CONTRACT).read_text())
    frame = next(f for f in fixture["server_frames"] if f["name"] == "event_start_timed_out")["frame"]
    return {**frame, "id": "abc-region-a"}


@pytest.mark.anyio
class TestWakeFence:
    """The start, resume and restart wait rule over the events stream."""

    async def test_the_start_timed_out_frame_raises_queue_timeout(self) -> None:
        # Given a start accepted at version 11, and the fixture's timeout frame.
        fc = FakeConnector()
        hub = make_hub(fc)
        with respx.mock:
            ticket_mock("region-a")
            _timed_out_detail()
            ws = fc.prepare()
            task = asyncio.create_task(hub.wait("abc-region-a", _wake_predicate(11), timeout=5))
            await drain()
            # When the stream reports it.
            ws.inject(_start_timed_out_frame())
            # Then the confirming read agrees and the wait raises the queue timeout.
            with pytest.raises(QueueTimeoutError) as raised:
                await asyncio.wait_for(task, timeout=2)
        assert raised.value.state == "stopped"
        assert raised.value.raw_state == "stopped"
        assert isinstance(raised.value, SandboxTerminalStateError)

    @pytest.mark.parametrize("held", [False, True], ids=["live", "held"])
    async def test_a_timeout_frame_whose_confirming_read_fails_reaches_the_handle(self, held: bool) -> None:
        # Given a timeout frame at version 12, live or held by the socket
        # before the start's wait (fenced at 11) registers, and a confirming
        # read that fails.
        fc = FakeConnector()
        hub = make_hub(fc)
        observed: List[WaitOutcome] = []
        with respx.mock:
            ticket_mock("region-a")
            detail = respx.get(f"{_API_URL}/sandboxes/abc-region-a").mock(
                return_value=httpx.Response(503, json={"error": "unavailable"})
            )
            ws = fc.prepare()
            keeper = asyncio.create_task(
                hub.wait(
                    "abc-region-a",
                    _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"destroyed"})),
                    timeout=10,
                )
            )
            await drain()
            frame = {**_start_timed_out_frame(), "version": 12}
            if held:
                ws.inject(frame)
                await drain()
            task = asyncio.create_task(
                hub.wait("abc-region-a", _wake_predicate(11), timeout=5, on_observed=observed.append)
            )
            await drain()
            if not held:
                ws.inject(frame)
            # Then the report raises the queue timeout, and the handle took it.
            with pytest.raises(QueueTimeoutError):
                await asyncio.wait_for(task, timeout=2)
            keeper.cancel()
            await asyncio.gather(keeper, return_exceptions=True)
        assert detail.call_count == 1
        assert [(o.raw_state, o.version, o.start_pending, o.last_error) for o in observed] == [
            ("stopped", 12, False, "QUEUE_TIMEOUT")
        ]

    async def test_a_frame_says_whether_it_sent_last_error(self) -> None:
        # Given frames that send `last_error: null`, then omit it.
        fc = FakeConnector()
        hub = make_hub(fc)
        observed: List[WaitOutcome] = []
        held: List[WaitOutcome] = []
        with respx.mock:
            ticket_mock("region-a")
            ws = fc.prepare()
            task = asyncio.create_task(
                hub.wait("abc-region-a", _started_predicate(), timeout=10, on_observed=observed.append)
            )
            await drain()
            for frame in [
                {"type": "event", "id": "abc-region-a", "status": "stopped", "version": 6, "last_error": None},
                {"type": "event", "id": "abc-region-a", "status": "stopped", "version": 7, "start_pending": True},
            ]:
                ws.inject(frame)
                await drain()
                (sock,) = hub._sockets.values()
                held.append(hub._held_outcome(sock, "abc-region-a"))
            task.cancel()
            await asyncio.gather(task, return_exceptions=True)
        # Then, live and held, the first says it sent last_error (null) and
        # nothing about start_pending; the second, the other way round.
        expected = [(6, None, None, True), (7, True, None, False)]
        assert [(o.version, o.start_pending, o.last_error, o.last_error_sent) for o in observed] == expected
        assert [(o.version, o.start_pending, o.last_error, o.last_error_sent) for o in held] == expected

    async def test_a_newer_read_that_settles_the_wake_at_the_other_resting_state_decides(self) -> None:
        # Given a timeout reported `stopped` at version 12, and a read that
        # shows the wake settled `paused` at version 13.
        fc = FakeConnector()
        hub = make_hub(fc)
        with respx.mock:
            ticket_mock("region-a")
            detail = respx.get(f"{_API_URL}/sandboxes/abc-region-a").mock(
                return_value=httpx.Response(
                    200,
                    json={
                        **_sandbox_detail_payload("abc-region-a", "paused"),
                        "start_pending": False,
                        "last_error": "QUEUE_TIMEOUT",
                        "version": 13,
                    },
                )
            )
            ws = fc.prepare()
            task = asyncio.create_task(hub.wait("abc-region-a", _wake_predicate(11), timeout=30))
            await drain()
            ws.inject({**_start_timed_out_frame(), "version": 12})
            # Then that one read decides: no lag can make the wake pending again.
            with pytest.raises(QueueTimeoutError) as raised:
                await asyncio.wait_for(task, timeout=1)
        assert raised.value.raw_state == "paused"
        assert detail.call_count == 1

    async def test_an_older_read_at_the_other_resting_state_is_still_lag(self) -> None:
        from daytona.v2._events import _lag_free

        report = WaitOutcome("stopped", "stopped", version=12, start_pending=False)

        def paused(version: int, *, pending: bool = False) -> WaitOutcome:
            return WaitOutcome("paused", "paused", version=version, start_pending=pending, last_error="QUEUE_TIMEOUT")

        assert _lag_free(paused(12), report, _wake_predicate(11))
        assert not _lag_free(paused(11), report, _wake_predicate(11))
        assert not _lag_free(paused(13, pending=True), report, _wake_predicate(11))
        assert not _lag_free(paused(13), report, _started_predicate())

    async def test_a_snapshot_from_before_the_start_is_ignored(self) -> None:
        # Given a start accepted at version 11 and a snapshot of the previous
        # attempt's timeout (version 8).
        fc = FakeConnector()
        hub = make_hub(fc)
        with respx.mock:
            ticket_mock("region-a")
            detail = _timed_out_detail(version=8)
            ws = fc.prepare()
            task = asyncio.create_task(hub.wait("abc-region-a", _wake_predicate(11), timeout=5))
            await drain()
            stale = {**_start_timed_out_frame(), "type": "snapshot", "version": 8}
            stale.pop("cause")
            ws.inject(stale)
            for _ in range(10):
                await drain()
            # Then it decides nothing and reads nothing; the start's own outcome does.
            assert not task.done()
            assert detail.call_count == 0
            ws.inject(
                {"type": "event", "id": "abc-region-a", "status": "running", "version": 13, "error": None}
            )
            result = await task
        assert result.state == "started"

    async def test_a_running_from_before_a_restart_is_ignored(self) -> None:
        # Given a restart accepted at version 20, the stream still holds the
        # running sandbox at version 19.
        fc = FakeConnector()
        hub = make_hub(fc)
        with respx.mock:
            ticket_mock("region-a")
            ws = fc.prepare()
            task = asyncio.create_task(hub.wait("abc-region-a", _wake_predicate(20), timeout=5))
            await drain()
            ws.inject(
                {"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 19, "error": None}
            )
            await drain()
            assert not task.done()
            # When the sandbox stops and starts again.
            for version, status in ((21, "stopping"), (22, "stopped"), (23, "running")):
                ws.inject(
                    {
                        "type": "event",
                        "id": "abc-region-a",
                        "status": status,
                        "version": version,
                        "error": None,
                        "start_pending": status != "running",
                    }
                )
            result = await task
        # Then only the restarted sandbox ends the wait.
        assert result.version == 23

    async def test_a_resting_sandbox_whose_start_is_pending_keeps_the_wait(self) -> None:
        # Given a macOS cold start that waits stopped with start_pending.
        fc = FakeConnector()
        hub = make_hub(fc)
        with respx.mock:
            ticket_mock("region-a")
            detail = detail_mock("stopped")
            ws = fc.prepare()
            task = asyncio.create_task(hub.wait("abc-region-a", _wake_predicate(5), timeout=5))
            await drain()
            ws.inject(
                {
                    "type": "snapshot",
                    "id": "abc-region-a",
                    "status": "stopped",
                    "version": 5,
                    "error": None,
                    "start_pending": True,
                }
            )
            for _ in range(10):
                await drain()
            assert not task.done()
            assert detail.call_count == 0
            ws.inject(
                {"type": "event", "id": "abc-region-a", "status": "running", "version": 6, "error": None}
            )
            result = await task
        assert result.state == "started"

    async def test_a_start_that_ended_without_a_queue_timeout_is_a_terminal_state(self) -> None:
        # Given a start that ended at rest for another reason.
        fc = FakeConnector()
        hub = make_hub(fc)
        with respx.mock:
            ticket_mock("region-a")
            respx.get(f"{_API_URL}/sandboxes/abc-region-a").mock(
                return_value=httpx.Response(
                    200,
                    json={
                        **_sandbox_detail_payload("abc-region-a", "stopped"),
                        "error": "the disk was not released",
                        "start_pending": False,
                        "version": 7,
                    },
                )
            )
            ws = fc.prepare()
            task = asyncio.create_task(hub.wait("abc-region-a", _wake_predicate(5), timeout=5))
            await drain()
            ws.inject(
                {
                    "type": "event",
                    "id": "abc-region-a",
                    "status": "stopped",
                    "version": 7,
                    "error": "the disk was not released",
                    "start_pending": False,
                }
            )
            with pytest.raises(SandboxTerminalStateError) as raised:
                await asyncio.wait_for(task, timeout=2)
        assert not isinstance(raised.value, QueueTimeoutError)
        assert raised.value.reason == "the disk was not released"


@pytest.mark.anyio
async def test_a_frame_whose_version_is_a_boolean_is_dropped() -> None:
    # ``True`` is no version 1 (TypeScript and Go drop such a frame too).
    fc = FakeConnector()
    hub = make_hub(fc)
    with respx.mock:
        ticket_mock("region-a")
        ws = fc.prepare()
        task = asyncio.create_task(
            hub.wait(
                "abc-region-a",
                _TargetPredicate(states=frozenset({"stopped"}), terminal_states=frozenset()),
                timeout=5,
            )
        )
        await drain()
        ws.inject({"type": "event", "id": "abc-region-a", "status": "stopped", "version": True})
        await drain()
        assert not task.done()
        ws.inject({"type": "event", "id": "abc-region-a", "status": "stopped", "version": 2})
        outcome = await asyncio.wait_for(task, timeout=1)
    assert outcome.version == 2


@pytest.mark.anyio
class TestWakeFenceSparseConfirmingReads:
    """A confirming read that omits the start's fields (the API's batched
    items carry the version but not ``start_pending``/``last_error``)
    confirms a fenced timeout report instead of refuting it."""

    async def test_timeouts_confirmed_together_without_wake_fields_are_read_plainly(self) -> None:
        # Given two fenced starts whose timeouts are reported in one confirm
        # window, rows that moved on to a newer version (13) by the read, and
        # an older server whose batch-wait items omit the wake fields.
        fc = FakeConnector()
        hub = make_hub(fc)
        ids = ["abc-region-a", "def-region-a"]
        sparse = {
            sandbox_id: {
                **_sandbox_detail_payload(sandbox_id, "stopped"),
                "version": 13,
                "error": "no runner",
            }
            for sandbox_id in ids
        }

        def batch(request: httpx.Request) -> httpx.Response:
            asked = request.url.params["ids"].split(",")
            return httpx.Response(200, json={"sandboxes": [sparse[i] for i in asked if i in sparse]})

        with respx.mock:
            ticket_mock("region-a")
            batched = respx.get(f"{_API_URL}/sandboxes/batch-wait").mock(side_effect=batch)
            plain = [_timed_out_detail(sandbox_id, version=13) for sandbox_id in ids]
            ws = fc.prepare()
            tasks = [asyncio.create_task(hub.wait(i, _wake_predicate(11), timeout=5)) for i in ids]
            await drain()
            for sandbox_id in ids:
                ws.inject({**_start_timed_out_frame(), "id": sandbox_id, "version": 12})
            # Then the batch-wait decides neither, each is confirmed by its own
            # plain read, which carries the start's fields, and raises the
            # queue timeout at once.
            for task in tasks:
                with pytest.raises(QueueTimeoutError):
                    await asyncio.wait_for(task, timeout=1)
            assert batched.call_count == 1
            assert [route.call_count for route in plain] == [1, 1]

    async def test_timeouts_confirmed_together_share_one_batch_wait_with_wake_fields(self) -> None:
        # Given two fenced starts whose timeouts are reported in one confirm
        # window, and batch-wait items that carry the wake fields.
        fc = FakeConnector()
        hub = make_hub(fc)
        ids = ["abc-region-a", "def-region-a"]

        def batch(request: httpx.Request) -> httpx.Response:
            asked = request.url.params["ids"].split(",")
            items = [
                {
                    **_sandbox_detail_payload(i, "stopped"),
                    "version": 13,
                    "start_pending": False,
                    "start_timeout_at": None,
                    "last_error": "QUEUE_TIMEOUT",
                }
                for i in asked
            ]
            return httpx.Response(200, json={"sandboxes": items})

        with respx.mock:
            ticket_mock("region-a")
            batched = respx.get(f"{_API_URL}/sandboxes/batch-wait").mock(side_effect=batch)
            plain = [_timed_out_detail(sandbox_id, version=13) for sandbox_id in ids]
            ws = fc.prepare()
            tasks = [asyncio.create_task(hub.wait(i, _wake_predicate(11), timeout=5)) for i in ids]
            await drain()
            for sandbox_id in ids:
                ws.inject({**_start_timed_out_frame(), "id": sandbox_id, "version": 12})
            # Then one unheld batch-wait confirms both from its items.
            for task in tasks:
                with pytest.raises(QueueTimeoutError):
                    await asyncio.wait_for(task, timeout=1)
            assert batched.call_count == 1
            assert "timeout_ms" not in batched.calls[0].request.url.params
            assert [route.call_count for route in plain] == [0, 0]

    async def test_a_fenced_and_an_unfenced_sandbox_due_together_share_a_batch_wait(self) -> None:
        # Given a fenced wait and an ordinary one whose reports fall due in
        # the same confirm window, and items that carry the wake fields.
        fc = FakeConnector()
        hub = make_hub(fc)
        with respx.mock:
            ticket_mock("region-a")
            items = [
                {
                    **_sandbox_detail_payload("abc-region-a", "stopped"),
                    "version": 13,
                    "start_pending": False,
                    "last_error": "QUEUE_TIMEOUT",
                },
                {**_sandbox_detail_payload("def-region-a", "failed"), "version": 4, "start_pending": False},
            ]
            batched = respx.get(f"{_API_URL}/sandboxes/batch-wait").mock(
                return_value=httpx.Response(200, json={"sandboxes": items})
            )
            fenced = _timed_out_detail("abc-region-a", version=13)
            other = respx.get(f"{_API_URL}/sandboxes/def-region-a").mock(
                return_value=httpx.Response(200, json=_sandbox_detail_payload("def-region-a", "failed"))
            )
            ws = fc.prepare()
            first = asyncio.create_task(hub.wait("abc-region-a", _wake_predicate(11), timeout=5))
            second = asyncio.create_task(hub.wait("def-region-a", _started_predicate(), timeout=5))
            await drain()
            ws.inject({**_start_timed_out_frame(), "id": "abc-region-a", "version": 12})
            ws.inject({"type": "event", "id": "def-region-a", "status": "failed", "version": 4, "error": "x"})
            with pytest.raises(QueueTimeoutError):
                await asyncio.wait_for(first, timeout=1)
            with pytest.raises(SandboxTerminalStateError):
                await asyncio.wait_for(second, timeout=1)
        assert batched.call_count == 1
        assert (fenced.call_count, other.call_count) == (0, 0)

    @staticmethod
    def _resume_predicate() -> _TargetPredicate:
        return _TargetPredicate(
            states=frozenset({"started"}),
            terminal_states=frozenset({"destroying", "destroyed", "error", "stopped"}),
        )

    async def _fenced_start_beside_a_batch(self, *, stored: bool) -> Tuple[respx.Route, respx.Route]:
        """Two ordinary resumes (sandboxes A and B) confirm their `stopped@7`
        timeout reports with one batch-wait, whose items come back `stopped@8`
        without the start's fields; a fenced start on A (fence 5, budget
        500 ms) gets the report while that batch is on the wire, or once it
        answered (``stored``). The start must raise the queue timeout."""
        fc = FakeConnector()
        hub = make_hub(fc)
        ids = ["abc-region-a", "def-region-a"]
        release = asyncio.Event()
        sent: List[str] = []

        async def batch(request: httpx.Request) -> httpx.Response:
            sent.append(request.url.params["ids"])
            await release.wait()
            asked = request.url.params["ids"].split(",")
            items = [{**_sandbox_detail_payload(i, "stopped"), "version": 8, "error": "no runner"} for i in asked]
            return httpx.Response(200, json={"sandboxes": items})

        ticket_mock("region-a")
        batched = respx.get(f"{_API_URL}/sandboxes/batch-wait").mock(side_effect=batch)
        plain = _timed_out_detail("abc-region-a", version=8)
        ws = fc.prepare()
        # Keeps A's subscription (and its stored read) after the resumes end;
        # a `stopped` report is no terminal state of it.
        keeper = asyncio.create_task(
            hub.wait(
                "abc-region-a",
                _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"destroyed"})),
                timeout=10,
            )
        )
        resumes = [asyncio.create_task(hub.wait(i, self._resume_predicate(), timeout=10)) for i in ids]
        await drain()
        for sandbox_id in ids:
            ws.inject({**_start_timed_out_frame(), "id": sandbox_id, "version": 7})
        await asyncio.wait_for(_wait_for(lambda: len(sent) == 1), timeout=2)
        if stored:
            release.set()
            for task in resumes:
                with pytest.raises(SandboxTerminalStateError):
                    await asyncio.wait_for(task, timeout=1)
        start = asyncio.create_task(hub.wait("abc-region-a", _wake_predicate(5), timeout=0.5))
        await drain()
        release.set()
        with pytest.raises(QueueTimeoutError):
            await asyncio.wait_for(start, timeout=1)
        if not stored:
            for task in resumes:
                with pytest.raises(SandboxTerminalStateError):
                    await asyncio.wait_for(task, timeout=1)
        keeper.cancel()
        with contextlib.suppress(asyncio.CancelledError):
            await keeper
        return batched, plain

    async def test_a_fenced_wait_joining_an_in_flight_batch_read_reads_itself(self) -> None:
        with respx.mock:
            batched, plain = await self._fenced_start_beside_a_batch(stored=False)
        assert batched.call_count == 1
        assert plain.call_count == 1

    async def test_a_fenced_wait_joining_a_stored_batch_read_reads_itself(self) -> None:
        with respx.mock:
            batched, plain = await self._fenced_start_beside_a_batch(stored=True)
        assert batched.call_count == 1
        assert plain.call_count == 1

    async def _fenced_start_beside_a_failed_batch(
        self, *, stored: bool, answer: Literal["503", "omit"]
    ) -> Tuple[respx.Route, respx.Route, WaitOutcome]:
        """The resumes' batch-wait of ``_fenced_start_beside_a_batch`` fails
        (503) or answers without A (``omit``), while a plain read shows A
        `started@8`; the fenced start on A joins while it is on the wire, or
        once it answered (``stored``), and returns the start's outcome."""
        fc = FakeConnector()
        hub = make_hub(fc)
        ids = ["abc-region-a", "def-region-a"]
        release = asyncio.Event()
        sent: List[str] = []

        async def batch(request: httpx.Request) -> httpx.Response:
            sent.append(request.url.params["ids"])
            await release.wait()
            if answer == "503":
                return httpx.Response(503, json={"error": "unavailable"})
            items = [{**_sandbox_detail_payload("def-region-a", "stopped"), "version": 8}]
            return httpx.Response(200, json={"sandboxes": items})

        ticket_mock("region-a")
        batched = respx.get(f"{_API_URL}/sandboxes/batch-wait").mock(side_effect=batch)
        plain = respx.get(f"{_API_URL}/sandboxes/abc-region-a").mock(
            return_value=httpx.Response(
                200, json={**_sandbox_detail_payload("abc-region-a", "running"), "version": 8, "start_pending": False}
            )
        )
        ws = fc.prepare()
        keeper = asyncio.create_task(
            hub.wait(
                "abc-region-a",
                _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"destroyed"})),
                timeout=10,
            )
        )
        resumes = [asyncio.create_task(hub.wait(i, self._resume_predicate(), timeout=10)) for i in ids]
        await drain()
        for sandbox_id in ids:
            ws.inject({**_start_timed_out_frame(), "id": sandbox_id, "version": 7})
        await asyncio.wait_for(_wait_for(lambda: len(sent) == 1), timeout=2)
        if stored:
            release.set()
            await asyncio.wait_for(asyncio.gather(*resumes, return_exceptions=True), timeout=1)
        start = asyncio.create_task(hub.wait("abc-region-a", _wake_predicate(5), timeout=2))
        await drain()
        release.set()
        outcome = await asyncio.wait_for(start, timeout=2)
        await asyncio.wait_for(asyncio.gather(*resumes, return_exceptions=True), timeout=1)
        keeper.cancel()
        await asyncio.gather(keeper, return_exceptions=True)
        return batched, plain, outcome

    @pytest.mark.parametrize("stored", [False, True], ids=["in-flight", "stored"])
    async def test_a_fenced_wait_takes_no_failed_batch_read(self, stored: bool) -> None:
        with respx.mock:
            batched, plain, outcome = await self._fenced_start_beside_a_failed_batch(stored=stored, answer="503")
        assert outcome.state == "started"
        assert (batched.call_count, plain.call_count) == (1, 1)

    async def test_a_fenced_wait_takes_no_batch_answer_that_omits_it(self) -> None:
        with respx.mock:
            batched, plain, outcome = await self._fenced_start_beside_a_failed_batch(stored=False, answer="omit")
        assert outcome.state == "started"
        assert (batched.call_count, plain.call_count) == (1, 1)

    async def test_a_sparse_read_of_another_status_still_refutes(self) -> None:
        from daytona.v2._events import _with_report_wake

        report = WaitOutcome(
            "stopped",
            "stopped",
            version=12,
            start_pending=False,
            last_error="QUEUE_TIMEOUT",
            cause="start_timed_out",
        )
        assert (
            _with_report_wake(WaitOutcome("starting", "assigned", version=13), report).start_pending is None
        )
        assert _with_report_wake(WaitOutcome("stopped", "stopped", version=11), report).start_pending is None
        assert _with_report_wake(WaitOutcome("stopped", "stopped"), report).start_pending is None
        # A later version may be another start: it keeps only what it carries.
        assert _with_report_wake(WaitOutcome("stopped", "stopped", version=13), report).start_pending is None
        merged = _with_report_wake(WaitOutcome("stopped", "stopped", version=12), report)
        assert (merged.start_pending, merged.last_error, merged.cause) == (
            False,
            "QUEUE_TIMEOUT",
            "start_timed_out",
        )

    async def test_a_same_version_read_keeps_the_last_error_it_sent(self) -> None:
        from daytona.v2._events import _read_outcome, _with_report_wake

        report = WaitOutcome(
            "stopped", "stopped", version=12, start_pending=False, last_error="QUEUE_TIMEOUT", cause="start_timed_out"
        )
        detail = {**_sandbox_detail_payload("abc-region-a", "stopped"), "version": 12}
        # An explicit `last_error: null` is the read's own: no error.
        merged = _with_report_wake(_read_outcome({**detail, "last_error": None}), report)
        assert (merged.start_pending, merged.last_error) == (False, None)
        # An omitted one is the report's; start_pending is merged on its own.
        merged = _with_report_wake(_read_outcome({**detail, "start_pending": True}), report)
        assert (merged.start_pending, merged.last_error) == (True, "QUEUE_TIMEOUT")

    @pytest.mark.parametrize(
        ("report_fields", "expected"),
        [
            ({}, (None, False)),
            ({"last_error_sent": True}, (None, True)),
            ({"last_error": "QUEUE_TIMEOUT", "last_error_sent": True}, ("QUEUE_TIMEOUT", True)),
        ],
        ids=["report-omitted", "report-null", "report-error"],
    )
    async def test_a_same_version_read_takes_the_last_error_only_when_the_report_sent_it(
        self, report_fields: Dict[str, object], expected: Tuple[Optional[str], bool]
    ) -> None:
        from daytona.v2._events import _read_outcome, _with_report_wake

        # Given a report frame that sent last_error, or omitted it, and a
        # confirming read at its version that omits it.
        report = WaitOutcome("stopped", "stopped", version=12, start_pending=False, **report_fields)  # type: ignore[arg-type]
        detail = {**_sandbox_detail_payload("abc-region-a", "stopped"), "version": 12}

        merged = _with_report_wake(_read_outcome(detail), report)

        # Then the merged read says last_error only when the report did.
        assert (merged.last_error, merged.last_error_sent) == expected


def _wake_item(sandbox_id: str, status: str, version: int, **fields: object) -> Dict[str, object]:
    """A batch-wait item as the API builds it now: with the wake fields."""
    return {
        **_sandbox_detail_payload(sandbox_id, status),
        "version": version,
        "start_pending": False,
        "start_timeout_at": None,
        "last_error": None,
        **fields,
    }


@pytest.mark.anyio
class TestWakeFenceBatchedReads:
    """Where the socket cannot decide, a fenced wake is read with the other
    waits' unheld batch-waits, whose items carry its wake fields; an item
    without ``start_pending`` (an older server) or at version 0 moves it to
    plain reads of its sandbox."""

    async def test_a_fenced_wake_is_read_in_unheld_batches_when_the_ticket_is_refused(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)
        with respx.mock:
            ticket_mock("region-a", status=404)
            batched = respx.get(f"{_API_URL}/sandboxes/batch-wait").mock(
                return_value=httpx.Response(
                    200,
                    json={"sandboxes": [_wake_item("abc-region-a", "stopped", 9, last_error="QUEUE_TIMEOUT")]},
                )
            )
            detail = _timed_out_detail(version=9)
            with pytest.raises(QueueTimeoutError):
                await asyncio.wait_for(
                    hub.wait(
                        "abc-region-a", _wake_predicate(5), timeout=5, read_query=lambda: ("wait", "running")
                    ),
                    timeout=4,
                )
        assert batched.call_count >= 1
        assert all(
            "wait" not in call.request.url.params and "timeout_ms" not in call.request.url.params
            for call in batched.calls
        )
        assert detail.call_count == 0

    @pytest.mark.parametrize(
        "item",
        [
            {**_sandbox_detail_payload("abc-region-a", "stopped"), "version": 9},
            _wake_item("abc-region-a", "stopped", 0, last_error="QUEUE_TIMEOUT"),
            _wake_item("abc-region-a", "stopped", 9, start_pending=None, last_error="QUEUE_TIMEOUT"),
        ],
        ids=["no-start-pending", "version-0", "null-start-pending"],
    )
    async def test_an_item_without_the_wake_fields_falls_back_to_unheld_plain_reads(
        self, item: Dict[str, object]
    ) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)
        with respx.mock:
            ticket_mock("region-a", status=404)
            batched = respx.get(f"{_API_URL}/sandboxes/batch-wait").mock(
                return_value=httpx.Response(200, json={"sandboxes": [item]})
            )
            detail = _timed_out_detail(version=9)
            with pytest.raises(QueueTimeoutError):
                await asyncio.wait_for(
                    hub.wait(
                        "abc-region-a", _wake_predicate(5), timeout=5, read_query=lambda: ("wait", "running")
                    ),
                    timeout=4,
                )
        assert batched.call_count == 1
        assert detail.call_count == 1
        assert all("wait" not in call.request.url.params for call in [*batched.calls, *detail.calls])

    @pytest.mark.parametrize(
        "answer",
        [
            httpx.Response(200, json={"sandboxes": []}),
            httpx.Response(200, json={"sandboxes": []}, headers={"X-Daytona-Cells-Failed": "cell-b"}),
            httpx.Response(501, json={"error": "not implemented"}),
            httpx.Response(503, json={"error": "unavailable"}),
            httpx.Response(400, json={"error": "bad request"}),
        ],
        ids=["omitted", "omitted-cells-failed", "501", "503", "400"],
    )
    async def test_a_failed_or_omitting_batch_falls_back_to_a_plain_read(self, answer: httpx.Response) -> None:
        fc = FakeConnector()
        hub = make_hub(fc, enabled=False)
        with respx.mock:
            batched = respx.get(f"{_API_URL}/sandboxes/batch-wait").mock(return_value=answer)
            detail = _timed_out_detail(version=11)
            with pytest.raises(QueueTimeoutError):
                await asyncio.wait_for(hub.wait("abc-region-a", _wake_predicate(10), timeout=5), timeout=4)
        assert batched.call_count == 1
        assert detail.call_count == 1
        assert "wait" not in detail.calls[0].request.url.params

    async def test_an_unfenced_wait_still_reads_in_batches(self) -> None:
        fc = FakeConnector()
        hub = make_hub(fc)
        with respx.mock:
            ticket_mock("region-a", status=404)
            batched = batch_mock(lambda _sandbox_id: "running")
            result = await asyncio.wait_for(
                hub.wait("abc-region-a", _started_predicate(), timeout=5), timeout=4
            )
        assert result.state == "started"
        assert batched.call_count >= 1


@pytest.mark.anyio
async def test_fenced_wakes_with_events_off_share_batch_wait_rounds() -> None:
    # Given five fenced starts with events off, still waiting for capacity
    # for two rounds, then timed out in the queue.
    fc = FakeConnector()
    hub = make_hub(fc, enabled=False)
    ids = [f"sbx{n}-region-a" for n in range(5)]
    rounds: List[List[str]] = []

    def batch(request: httpx.Request) -> httpx.Response:
        asked = request.url.params["ids"].split(",")
        rounds.append(asked)
        if len(rounds) < 3:
            items = [_wake_item(i, "stopped", 6, start_pending=True) for i in asked]
        else:
            items = [_wake_item(i, "stopped", 7, last_error="QUEUE_TIMEOUT") for i in asked]
        return httpx.Response(200, json={"sandboxes": items})

    with respx.mock:
        batched = respx.get(f"{_API_URL}/sandboxes/batch-wait").mock(side_effect=batch)
        plain = [_timed_out_detail(sandbox_id, version=7) for sandbox_id in ids]
        waits = [asyncio.create_task(hub.wait(i, _wake_predicate(5), timeout=10)) for i in ids]
        # Then each round is one unheld batch-wait of all five, and the last
        # one's items decide the queue timeout.
        for wait in waits:
            with pytest.raises(QueueTimeoutError):
                await asyncio.wait_for(wait, timeout=8)
    assert [sorted(r) for r in rounds] == [sorted(ids)] * 3
    assert all("timeout_ms" not in call.request.url.params for call in batched.calls)
    assert [route.call_count for route in plain] == [0] * 5
