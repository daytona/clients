# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Sandbox waits read sandboxes one by one only when nothing else can tell.

The client rules of ``contract/sandbox-events-protocol.json``: while the
events socket works, a wait costs no HTTP read of its sandbox (``liveness``,
``final_check``, ``confirm``); when it does not, the waits of a socket are
read together with ``GET /sandboxes/batch-wait`` (``fallback``,
``mint_refused``). Every test counts the requests it sees. The TypeScript and
Go twins carry the same cases.
"""

from __future__ import annotations

import asyncio
import collections
import contextlib
import dataclasses
import gc
import itertools
import json
import math
import re
import sys
import types
from typing import Any, Callable, Dict, List, Optional, Tuple
from urllib.parse import parse_qs, urlsplit

import httpx
import pytest
import respx
from _handles import lazy_sandbox
from _repo import _repo_file
from test_core import _sandbox_detail_payload
from test_events import FakeConnector, FakeWS

import daytona.v2._events as events_module
from daytona.v2._core import RequestSpec
from daytona.v2._events import (
    WaitHub,
    WaitOutcome,
    _learned_key,
    _region_key,
    _SocketKey,
    _TargetPredicate,
    region_of,
)
from daytona.v2.daytona import AsyncDaytona
from daytona.v2.errors import (
    AuthenticationError,
    BadRequestError,
    ClientClosedError,
    DaytonaError,
    ForbiddenError,
    NotFoundError,
    NotSupportedError,
    RequestTimeoutError,
    SandboxTerminalStateError,
    ServiceUnavailableError,
    create_error,
)
from daytona.v2.types import DaytonaConfig, SandboxEventsConfig

_API_URL = "https://api.test"
_API_KEY = "dtn_test_key"
_SINGLE_READ = re.compile(r"^/sandboxes/(?!batch-wait$)[^/]+$")


@pytest.fixture(autouse=True)
def _env(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("DAYTONA_V2_API_URL", _API_URL)
    monkeypatch.delenv("DAYTONA_SANDBOX_EVENTS", raising=False)


class _Api:
    """Counts what the waits ask the API for: single reads, batch reads, mints."""

    def __init__(self, status: Callable[[str], Optional[str]]) -> None:
        self.status = status
        # Response headers of each batch-wait answer (by request number).
        self.batch_headers: Callable[[int], Dict[str, str]] = lambda _n: {}
        # The `error` (reason) of each sandbox the API reports.
        self.reason: Callable[[str], Optional[str]] = lambda _sid: None
        # Extra fields of each sandbox the API reports.
        self.extra: Callable[[str], Dict[str, object]] = lambda _sid: {}
        # A status that fails every single read, when set.
        self.single_status: Optional[int] = None
        self.single_reads: List[str] = []
        # Each single read as "path?query" (the confirming read is plain).
        self.single_requests: List[str] = []
        self.batches: List[Dict[str, List[str]]] = []
        self.mints = 0

    def install(self, router: respx.MockRouter, mint: Callable[[], httpx.Response]) -> None:
        def on_mint(_request: httpx.Request) -> httpx.Response:
            self.mints += 1
            return mint()

        def on_batch(request: httpx.Request) -> httpx.Response:
            query = parse_qs(urlsplit(str(request.url)).query)
            self.batches.append(query)
            ids = query["ids"][0].split(",")
            found = []
            for sandbox_id in ids:
                status = self.status(sandbox_id)
                if status is not None:
                    found.append(
                        {
                            **_sandbox_detail_payload(sandbox_id, status),
                            "error": self.reason(sandbox_id),
                            **self.extra(sandbox_id),
                        }
                    )
            return httpx.Response(
                200, json={"sandboxes": found}, headers=self.batch_headers(len(self.batches))
            )

        def on_single(request: httpx.Request) -> httpx.Response:
            sandbox_id = request.url.path.rsplit("/", 1)[1]
            self.single_reads.append(sandbox_id)
            self.single_requests.append(f"{request.method} {request.url.path}?{request.url.query.decode()}")
            if self.single_status is not None:
                return httpx.Response(self.single_status, json={"code": "UNAVAILABLE", "message": "busy"})
            status = self.status(sandbox_id)
            if status is None:
                return httpx.Response(404, json={"code": "NOT_FOUND", "message": "not found"})
            return httpx.Response(
                200,
                json={
                    **_sandbox_detail_payload(sandbox_id, status),
                    "error": self.reason(sandbox_id),
                    **self.extra(sandbox_id),
                },
            )

        router.post(url__regex=r"/events/[^/]+/ticket$").mock(side_effect=on_mint)
        router.get(f"{_API_URL}/sandboxes/batch-wait").mock(side_effect=on_batch)
        router.get(url__regex=r"/sandboxes/[^/?]+(\?.*)?$").mock(side_effect=on_single)


def _ticket() -> httpx.Response:
    return httpx.Response(
        200, json={"ticket": "t", "expires_in_ms": 30000, "subprotocol": "daytona.events.v1"}
    )


def _subscribed(ws: FakeWS) -> List[List[str]]:
    return [[e["id"] for e in f["ids"]] for f in ws.sent_frames() if f.get("type") == "subscribe"]


async def _answer_subscribes(
    ws: FakeWS, status: Callable[[str], str], fixed_version: Optional[int] = None
) -> None:
    """Answer every subscribed id with a snapshot of ``status(id)`` (with
    ``fixed_version``, the unchanged state the server keeps reporting)."""
    answered = 0
    version = 0
    while True:
        frames = _subscribed(ws)
        for ids in frames[answered:]:
            version = fixed_version if fixed_version is not None else version + 1
            for sandbox_id in ids:
                ws.inject(
                    {"type": "snapshot", "id": sandbox_id, "status": status(sandbox_id), "version": version}
                )
        answered = len(frames)
        await asyncio.sleep(0.005)


def _answer_on_send(ws: FakeWS, status: Callable[[str], str], fixed_version: Optional[int] = None) -> None:
    """Answer every subscribe frame with snapshots as it is sent: the answers
    are queued before the frame's send time is even recorded (with
    ``fixed_version``, the unchanged state the server keeps reporting)."""
    plain_send = ws.send
    version = [0]

    async def send(data: str) -> None:
        await plain_send(data)
        frame = json.loads(data)
        if frame.get("type") != "subscribe":
            return
        version[0] = fixed_version if fixed_version is not None else version[0] + 1
        for entry in frame["ids"]:
            sandbox_id = entry["id"]
            ws.inject(
                {"type": "snapshot", "id": sandbox_id, "status": status(sandbox_id), "version": version[0]}
            )

    ws.send = send  # type: ignore[method-assign]


def _client(monkeypatch: pytest.MonkeyPatch, fc: FakeConnector) -> AsyncDaytona:
    monkeypatch.setattr(events_module, "_default_connector", fc)
    return AsyncDaytona(DaytonaConfig(api_key=_API_KEY))


@pytest.mark.anyio
async def test_a_thousand_waits_on_a_healthy_socket_read_nothing_over_http(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # Each wait reaches its final check with no transition: it re-subscribes,
    # and the snapshot decides. No sandbox is read over HTTP, and every
    # subscribe frame carries <= 1000 ids. The final check re-subscribes 1 s
    # into the 8 s budget, so the window for the 1,000 answers is 3.5 s (half
    # the budget left), room for a slow or loaded runner to handle them.
    monkeypatch.setattr(events_module, "final_check_schedule", lambda budget, *_args: (budget / 8, budget))
    fc = FakeConnector()
    client = _client(monkeypatch, fc)
    api = _Api(lambda _sid: "booting")
    ids = [f"sb{index}-region-a" for index in range(1000)]
    ws = fc.prepare()
    _answer_on_send(ws, lambda _sid: "booting")
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            handles = [lazy_sandbox(client, sandbox_id) for sandbox_id in ids]
            results = await asyncio.gather(
                # The socket answers each subscribe as it is sent.
                *(handle.wait(timeout=8.0) for handle in handles),
                return_exceptions=True,
            )
        assert all(isinstance(result, RequestTimeoutError) for result in results)
        assert api.single_reads == []
        assert api.batches == []
        assert api.mints == 1
        frames = _subscribed(ws)
        assert all(len(frame) <= 1000 for frame in frames)
        resubscribed = [sandbox_id for frame in frames for sandbox_id in frame]
        # The first subscribe and at least the final check's re-subscribe.
        assert all(resubscribed.count(sandbox_id) >= 2 for sandbox_id in ids)
    finally:
        await client.close()


@pytest.mark.anyio
async def test_the_final_check_snapshot_settles_a_transition_the_socket_missed(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # On virtual time, no jitter and no stale sweep: the final check
    # re-subscribes at 1.5 s of the 2 s budget, and its snapshot (running)
    # settles the wait then.
    clock = _VirtualTime(monkeypatch)
    monkeypatch.setattr(events_module, "_jittered", lambda value, fraction=0.0: value)
    for name in ("_STALE_AFTER_MIN_S", "_STALE_AFTER_S", "_STALE_AFTER_SLOW_S"):
        monkeypatch.setattr(events_module, name, 1000.0)
    fc = FakeConnector()
    client = _client(monkeypatch, fc)
    state = {"status": "booting"}
    api = _Api(lambda _sid: state["status"])
    ws = fc.prepare()
    _answer_on_send(ws, lambda _sid: state["status"])
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            sandbox = lazy_sandbox(client, "abc-region-a")
            began = clock.now
            task = asyncio.create_task(sandbox.wait(timeout=2.0))
            await clock.advance(0.3)
            # The transition happens, and its event is lost.
            state["status"] = "running"
            await _advance_until(clock, task.done, limit=2.0)
            task.result()
            settled = clock.now - began
        assert settled == pytest.approx(1.5 + events_module._SUBSCRIBE_FLUSH_S, abs=0.002)
        assert sandbox.state == "started"
        assert api.single_reads == []
        assert api.batches == []
    finally:
        await client.close()


@pytest.mark.anyio
@pytest.mark.parametrize(
    ("read", "outcome"), [("failed", "raises"), ("running", "resolves"), ("booting", "waits")]
)
async def test_a_live_terminal_event_is_confirmed_by_one_read(
    monkeypatch: pytest.MonkeyPatch, read: str, outcome: str
) -> None:
    # A terminal report may be provisional even when a fresh snapshot repeats
    # it: one read of the sandbox confirms it. A terminal
    # state the read shows raises, a target returns, any other state waits on
    # the socket (which then decides).
    fc = FakeConnector()
    client = _client(monkeypatch, fc)
    api = _Api(lambda _sid: read)
    ws = fc.prepare()
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            sandbox = lazy_sandbox(client, "abc-region-a")
            task = asyncio.create_task(sandbox.wait(timeout=10.0))
            await _until(lambda: len(_subscribed(ws)) == 1)
            ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "booting", "version": 1})
            ws.inject(
                {"type": "event", "id": "abc-region-a", "status": "failed", "version": 2, "error": "boom"}
            )
            if outcome == "raises":
                with pytest.raises(SandboxTerminalStateError) as raised:
                    await asyncio.wait_for(task, timeout=5)
                assert (raised.value.state, raised.value.raw_state) == ("error", "failed")
            elif outcome == "resolves":
                await asyncio.wait_for(task, timeout=5)
                assert sandbox.state == "started"
            else:
                await _until(lambda: len(api.single_reads) == 1)
                await asyncio.sleep(0.05)
                assert not task.done()
                ws.inject({"type": "event", "id": "abc-region-a", "status": "running", "version": 3})
                await asyncio.wait_for(task, timeout=5)
                assert sandbox.state == "started"
        assert api.single_reads == ["abc-region-a"]
        assert api.batches == []
    finally:
        await client.close()


async def _until(predicate: Callable[[], bool], timeout: float = 5.0) -> None:
    async def poll() -> None:
        while not predicate():
            await asyncio.sleep(0.005)

    await asyncio.wait_for(poll(), timeout)


class _VirtualTime:
    """The SDK clock, its sleeps and its timeouts (a wait's budget, the
    socket's read timeout: ``_VirtualDeadlines``) on virtual time: time moves
    only when the test advances it, so a test does not depend on how fast
    the event loop runs frames and tasks."""

    def __init__(self, monkeypatch: pytest.MonkeyPatch) -> None:
        self.now = 1000.0
        self._sleepers: List[Tuple[float, int, asyncio.Future[None]]] = []
        self._order = itertools.count()
        monkeypatch.setattr("daytona.v2._clock.monotonic", lambda: self.now)
        monkeypatch.setattr(events_module, "_sleep", self.sleep)
        monkeypatch.setattr(events_module, "asyncio", _VirtualDeadlines(self))

    async def sleep(self, delay: float) -> None:
        future: asyncio.Future[None] = asyncio.get_running_loop().create_future()
        self._sleepers.append((self.now + max(0.0, delay), next(self._order), future))
        await future

    @staticmethod
    async def _settle() -> None:
        # Let every task runnable now run to its next wait (a fixed number of
        # loop passes, whatever the wall clock reads).
        for _ in range(50):
            await asyncio.sleep(0)

    async def advance(self, seconds: float) -> None:
        """Move the clock forward by ``seconds``, waking each sleep at its
        own time, in order."""
        end = self.now + seconds
        while True:
            await self._settle()
            self._sleepers = [entry for entry in self._sleepers if not entry[2].done()]
            due = [entry for entry in self._sleepers if entry[0] <= end]
            if not due:
                break
            at = min(entry[0] for entry in due)
            self.now = max(self.now, at)
            for entry in due:
                if entry[0] <= at:
                    entry[2].set_result(None)
        self.now = end
        await self._settle()


async def _advance_until(clock: _VirtualTime, predicate: Callable[[], bool], limit: float = 5.0) -> None:
    """On virtual time: run what is due now, then advance in 1 ms steps until
    ``predicate`` holds (at most ``limit`` seconds)."""
    await clock.advance(0.0)
    for _ in range(round(limit * 1000)):
        if predicate():
            return
        await clock.advance(0.001)
    assert predicate(), "condition not met in time"


class _ClockedWS(FakeWS):
    """A socket that records when (on the SDK clock, exact under
    ``_VirtualTime``) each frame went out."""

    def __init__(self) -> None:
        super().__init__()
        self.at: List[Tuple[float, str]] = []

    async def send(self, data: str) -> None:
        self.at.append((events_module._clock.monotonic(), str(json.loads(data).get("type"))))
        await super().send(data)

    def first(self, kind: str) -> float:
        return next(at for at, sent in self.at if sent == kind)


@pytest.mark.anyio
@pytest.mark.parametrize("count", [1, 450])
async def test_a_refused_mint_reads_the_waits_in_batches_of_two_hundred(
    monkeypatch: pytest.MonkeyPatch, count: int
) -> None:
    # The mint answers 404: the socket's waits are read with batch-wait, one
    # request per 200 ids per round, and never one by one.
    fc = FakeConnector()
    client = _client(monkeypatch, fc)
    ids = [f"sb{index}-region-a" for index in range(count)]
    rounds = {"n": 0}

    def status(_sid: str) -> str:
        return "running" if rounds["n"] >= 2 else "booting"

    api = _Api(status)
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, lambda: httpx.Response(404, json={"code": "NOT_FOUND", "message": "no"}))

            async def count_rounds() -> None:
                while True:
                    rounds["n"] = len(api.batches) // math.ceil(count / 200)
                    await asyncio.sleep(0.005)

            counter = asyncio.create_task(count_rounds())
            handles = [lazy_sandbox(client, sandbox_id) for sandbox_id in ids]
            await asyncio.wait_for(
                asyncio.gather(*(handle.wait(timeout=30) for handle in handles)), timeout=20
            )
            counter.cancel()
        assert api.single_reads == []
        assert all(handle.state == "started" for handle in handles)
        assert all(len(batch["ids"][0].split(",")) <= 200 for batch in api.batches)
        # One target: each request is held for it.
        assert all(batch["wait"] == ["running"] for batch in api.batches)
        assert len(api.batches) <= 3 * math.ceil(count / 200)
        assert fc.connection_count() == 0
    finally:
        await client.close()


@pytest.mark.anyio
async def test_disabled_events_use_the_same_batched_reads(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "0")
    fc = FakeConnector()
    client = _client(monkeypatch, fc)
    api = _Api(lambda _sid: "running")
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            handles = [lazy_sandbox(client, f"sb{index}-region-a") for index in range(250)]
            await asyncio.wait_for(
                asyncio.gather(*(handle.wait(timeout=30) for handle in handles)), timeout=20
            )
        assert api.single_reads == []
        assert api.mints == 0
        assert len(api.batches) == 2
    finally:
        await client.close()


@pytest.mark.anyio
@pytest.mark.parametrize(("waits", "sandboxes", "requests"), [(1000, 1, 1), (1000, 250, 2)])
async def test_batched_reads_grow_with_sandboxes_not_waits(
    monkeypatch: pytest.MonkeyPatch, waits: int, sandboxes: int, requests: int
) -> None:
    # Many waits on few sandboxes: a batch counts (and charges id bytes for)
    # each sandbox once, however many waits it has.
    monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "0")
    fc = FakeConnector()
    client = _client(monkeypatch, fc)
    api = _Api(lambda _sid: "running")
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            handles = [lazy_sandbox(client, f"sb{index % sandboxes}-region-a") for index in range(waits)]
            await asyncio.wait_for(
                asyncio.gather(*(handle.wait(timeout=30) for handle in handles)), timeout=20
            )
        assert len(api.batches) == requests
        asked = [sandbox_id for batch in api.batches for sandbox_id in batch["ids"][0].split(",")]
        assert sorted(asked) == sorted(f"sb{index}-region-a" for index in range(sandboxes))
    finally:
        await client.close()


@pytest.mark.anyio
async def test_an_id_the_batch_omits_is_not_found_and_destroyed_for_a_delete(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "0")
    fc = FakeConnector()
    client = _client(monkeypatch, fc)
    api = _Api(lambda _sid: None)
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            router.delete(url__regex=r"/sandboxes/[^/]+$").mock(return_value=httpx.Response(202, json={}))
            gone = lazy_sandbox(client, "gone-region-a")
            await asyncio.wait_for(gone.delete(timeout=10), timeout=5)
            assert gone.state == "destroyed"
            missing = lazy_sandbox(client, "missing-region-a")
            with pytest.raises(NotFoundError):
                await asyncio.wait_for(missing.wait(timeout=10), timeout=5)
        assert api.single_reads == []
    finally:
        await client.close()


@pytest.mark.anyio
async def test_a_rate_limited_mint_is_not_a_failed_connect(monkeypatch: pytest.MonkeyPatch) -> None:
    # A 429 from the mint: the waits read through batch-wait meanwhile, and the
    # mint is tried again no sooner than its Retry-After. Three refused mints
    # in a row do not open the 60 s fallback window of failed connects. (The
    # batch minimum interval is scaled down so the 1 s hint counts as far
    # away: the waits read only while the next mint is more than that away.)
    # On virtual time, every jitter drawn at 0: each mint is retried exactly
    # 1 s after the one it follows.
    clock = _VirtualTime(monkeypatch)
    monkeypatch.setattr(events_module.random, "uniform", lambda low, _high: low)
    fc = FakeConnector()
    monkeypatch.setattr(events_module, "_backoff", lambda _attempt: 0.0)
    monkeypatch.setattr(events_module, "_BATCH_MIN_INTERVAL_S", 0.5)
    client = _client(monkeypatch, fc)
    status = {"value": "booting"}
    api = _Api(lambda _sid: status["value"])
    mint_times: List[float] = []

    def mint() -> httpx.Response:
        mint_times.append(clock.now)
        if len(mint_times) <= 3:
            return httpx.Response(
                429, headers={"Retry-After": "1"}, json={"code": "RATE_LIMITED", "message": "slow"}
            )
        return _ticket()

    ws = fc.prepare()
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, mint)
            sandbox = lazy_sandbox(client, "abc-region-a")
            task = asyncio.create_task(sandbox.wait(timeout=30))
            await _advance_until(clock, lambda: len(api.batches) >= 1)
            await _advance_until(clock, lambda: fc.connection_count() == 1)
            sock = next(iter(client._acquire_hub()._sockets.values()))  # type: ignore[union-attr]
            assert sock.consecutive_failures == 0
            # The socket is open: its waits are no longer read.
            batches = len(api.batches)
            await _advance_until(clock, lambda: len(_subscribed(ws)) >= 1)
            await clock.advance(1.5)
            assert len(api.batches) <= batches + 1
            ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 9})
            await _advance_until(clock, task.done, limit=1.0)
            task.result()
        assert api.single_reads == []
        assert [later - earlier for earlier, later in itertools.pairwise(mint_times)] == pytest.approx(
            [1.0, 1.0, 1.0], abs=1e-9
        )
    finally:
        await client.close()


@pytest.mark.anyio
async def test_a_wait_registering_on_a_held_state_does_not_reset_the_liveness_clock(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # The socket's last frame is the snapshot; a second wait registers on the
    # held state mid-silence. The ping still goes out one silence window after
    # that frame (exactly 0.3 s, on virtual time), not after the second wait
    # registered (0.5 s).
    clock = _VirtualTime(monkeypatch)
    fc = FakeConnector()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._client_ping_after_s = 0.3
    hub._pong_deadline_s = 10.0
    ws = _ClockedWS()
    fc.prepare(ws)
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    try:
        with respx.mock(assert_all_called=False) as router:
            _Api(lambda _sid: "booting").install(router, _ticket)
            first = asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=10))
            await _advance_until(clock, lambda: len(_subscribed(ws)) == 1)
            ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "booting", "version": 1})
            await clock.advance(0.0)
            framed_at = clock.now
            await clock.advance(0.2)
            second = asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=10))
            await _advance_until(clock, lambda: {"type": "ping"} in ws.sent_frames(), limit=2.0)
            assert ws.first("ping") - framed_at == pytest.approx(0.3)
            ws.inject({"type": "event", "id": "abc-region-a", "status": "running", "version": 2})
            await clock.advance(0.0)
            assert first.done() and first.result().state == "started"
            assert second.done() and second.result().state == "started"
    finally:
        await hub._close_hub()


@pytest.mark.anyio
async def test_a_silent_socket_is_pinged_and_replaced_without_reading_sandboxes(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # A ping after the silence window; no frame within the pong deadline: the
    # socket is closed and a new one resubscribes the waits. Nothing is read.
    monkeypatch.setattr(events_module, "_backoff", lambda _attempt: 0.0)
    fc = FakeConnector()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._client_ping_after_s = 0.05
    hub._pong_deadline_s = 0.1
    api = _Api(lambda _sid: "booting")
    first = fc.prepare()
    second = fc.prepare()
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            tasks = [
                asyncio.create_task(hub.wait(f"sb{index}-region-a", predicate, timeout=30))
                for index in range(50)
            ]
            await _until(lambda: fc.connection_count() == 2)
            assert {"type": "ping"} in first.sent_frames()
            assert first.closed
            await _until(lambda: sum(len(frame) for frame in _subscribed(second)) == 50)
            for index in range(50):
                second.inject(
                    {"type": "snapshot", "id": f"sb{index}-region-a", "status": "running", "version": 1}
                )
            await asyncio.wait_for(asyncio.gather(*tasks), timeout=5)
        assert api.single_reads == []
        assert api.batches == []
        assert api.mints == 2
    finally:
        await hub._close_hub()


def test_the_client_constants_follow_the_contract() -> None:
    contract = json.loads(_repo_file("contract/sandbox-events-protocol.json").read_text())
    rules = contract["client_rules"]
    limits = contract["limits"]
    assert "early_probe" not in rules
    assert events_module._CLIENT_PING_AFTER_S * 1000 == rules["liveness"]["client_ping_after_ms"]
    assert events_module._PONG_DEADLINE_S * 1000 == rules["liveness"]["client_pong_deadline_ms"]
    fallback = rules["fallback"]
    assert events_module._TRANSIENT_FAILURE_THRESHOLD == fallback["after_failed_connects"]
    assert events_module._FALLBACK_RETRY_S == fallback["socket_retry_s"]
    assert events_module._BATCH_MAX_IDS == fallback["batch_max_ids"]
    assert events_module._BATCH_HOLD_MS == fallback["held_timeout_ms"]
    assert events_module._BATCH_MIN_INTERVAL_S * 1000 == fallback["min_interval_ms"]
    assert events_module._BATCH_MAX_INTERVAL_S * 1000 == fallback["max_interval_ms"]
    assert f"{events_module._BATCH_MAX_QUERY_BYTES}-byte query-string limit" in fallback["rule"]
    # The mint's only permanent 501 is the code the hub keys on.
    assert (
        "or 501 with code WORKLOAD_PLANE_ELSEWHERE (this base URL serves no sandboxes), all permanent for that"
        in (fallback["rule"])
    )
    # The fallback is per socket; a permanent one is never tried again, and a
    # frame version_rule drops is no report.
    assert "the socket's waiters, and only that socket's" in fallback["rule"]
    assert "a socket whose mint answered a permanent 404 or 501 is not tried again" in fallback["rule"]
    assert (
        "A frame version_rule drops is no report: it triggers no read and leaves the back-off"
        in rules["confirm"]
    )
    assert "a 501 with another code included, counts as a failed connect" in fallback["rule"]
    assert "X-Daytona-Cells-Failed" in fallback["rule"]
    assert (
        f"min({int(events_module._FINAL_CHECK_RESERVE_S * 1000)} ms, budget/4)"
        in rules["final_check"]["rule"]
    )
    assert (
        "min(client_pong_deadline_ms, half the budget left at the re-subscribe)"
        in rules["final_check"]["rule"]
    )
    assert events_module._MAX_IDS_PER_FRAME == limits["max_ids_per_frame"]
    assert events_module._SUBSCRIBE_IDS_PER_S == limits["subscribe_ids_per_second_per_socket"]
    assert events_module._SUBSCRIBE_BURST == limits["subscribe_burst_per_socket"]
    backoff = rules["reconnect_backoff"]
    assert events_module._BACKOFF_BASE_S * 1000 == backoff["base_ms"]
    assert events_module._BACKOFF_CAP_S * 1000 == backoff["cap_ms"]
    # The confirm back-off and the two jitters.
    steps = ", ".join(f"{s:g} s" for s in events_module._CONFIRM_REREAD_S)
    pct = round(events_module._RECONCILE_JITTER * 100)
    spread = round(2 * events_module._RECONCILE_JITTER * 100)
    assert (
        f"a back-off of {steps}, then every {events_module._CONFIRM_REREAD_MAX_S:g} s, each step lengthened"
        f" by a random 0-{spread}%, never shortened"
    ) in rules["confirm"]
    assert (
        "The lengthening is drawn once per confirming request and shared by every id that request read"
        in (rules["confirm"])
    )
    assert fallback["jitter"] == f"+0-{round(2 * events_module._RECONCILE_JITTER * 100)}%"
    assert rules["final_check"]["jitter"] == f"+-{pct}%"
    # The confirming reads' collection window, and the two retry jitters.
    window_ms = round(events_module._CONFIRM_WINDOW_S * 1000)
    assert f"fall due within a {window_ms} ms collection window" in rules["confirm"]
    assert "at most fallback.batch_max_ids ids" in rules["confirm"]
    # A burst's cost is a lower bound: the confirming batches are cut at the
    # query-string limit too.
    assert (
        "costs at least ceil(N / batch_max_ids) requests per round per endpoint, not N, and more when the ids'"
        f" encoded length reaches the {events_module._BATCH_MAX_QUERY_BYTES:,}-byte query-string limit first"
    ) in rules["confirm"]
    spread = round(2 * events_module._RECONCILE_JITTER * 100)
    assert f"the Retry-After lengthened by a random 0-{spread}%" in rules["mint_refused"]
    assert "the backoff resets only when a socket opens" in rules["mint_refused"]
    assert fallback["socket_retry_jitter"] == f"+0-{spread}%"


@pytest.mark.anyio
async def test_a_wait_that_starts_while_a_batch_is_held_joins_it(monkeypatch: pytest.MonkeyPatch) -> None:
    # A held batch can stay on the wire for up to 30 s: a wait registered
    # meanwhile joins it, and the request is re-issued with both ids once the
    # minimum interval since it began has passed (the first one is cancelled).
    # On virtual time, so the interval is measured as the SDK times it.
    clock = _VirtualTime(monkeypatch)
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=False))
    hub._batch_min_interval_s = 0.2
    seen: List[str] = []
    issued: List[float] = []

    async def on_batch(request: httpx.Request) -> httpx.Response:
        ids = parse_qs(urlsplit(str(request.url)).query)["ids"][0]
        seen.append(ids)
        issued.append(clock.now)
        if ids == "held-region-a":
            await asyncio.sleep(30)
        return httpx.Response(
            200, json={"sandboxes": [_sandbox_detail_payload(i, "running") for i in ids.split(",")]}
        )

    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    try:
        with respx.mock(assert_all_called=False) as router:
            router.get(f"{_API_URL}/sandboxes/batch-wait").mock(side_effect=on_batch)
            held = asyncio.create_task(hub.wait("held-region-a", predicate, timeout=30))
            await _until(lambda: seen == ["held-region-a"])
            await clock.advance(0.05)
            late = asyncio.create_task(hub.wait("late-region-a", predicate, timeout=30))
            await clock.advance(0.1)
            # Not re-issued before the minimum interval since the first went out.
            assert len(seen) == 1
            await clock.advance(1)
            await asyncio.wait_for(asyncio.gather(late, held), timeout=2)
        assert [sorted(ids.split(",")) for ids in seen] == [
            ["held-region-a"],
            ["held-region-a", "late-region-a"],
        ]
        assert issued[1] - issued[0] >= 0.2
    finally:
        await hub._close_hub()


@pytest.mark.anyio
async def test_the_final_check_reads_once_and_does_not_retry_a_transient_failure() -> None:
    # A socket that stays open and silent: the final check re-subscribes, the
    # pong deadline passes, and the one batched read fails with a 503. It is
    # not retried; the wait runs out with that failure as its cause.
    fc = FakeConnector()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._pong_deadline_s = 0.05
    # Room for a retry before the deadline, were the read retried.
    hub._batch_min_interval_s = 0.05
    fc.prepare()
    batches: List[str] = []

    def on_batch(request: httpx.Request) -> httpx.Response:
        batches.append(str(request.url))
        return httpx.Response(503, json={"code": "SERVICE_UNAVAILABLE", "message": "busy"})

    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    try:
        with respx.mock(assert_all_called=False) as router:
            router.post(url__regex=r"/events/[^/]+/ticket$").mock(return_value=_ticket())
            router.get(f"{_API_URL}/sandboxes/batch-wait").mock(side_effect=on_batch)
            with pytest.raises(RequestTimeoutError) as raised:
                await hub.wait("abc-region-a", predicate, timeout=2.0)
        assert len(batches) == 1
        assert getattr(raised.value.__cause__, "status_code", None) == 503
    finally:
        await hub._close_hub()


@pytest.mark.parametrize(
    ("budget", "resubscribe_after", "read_after"),
    [(60.0, 45.0, 52.5), (10.0, 7.5, 8.75)],
)
def test_the_final_check_read_runs_inside_the_budget(
    budget: float, resubscribe_after: float, read_after: float
) -> None:
    resubscribe, silence = events_module.final_check_schedule(
        budget, events_module._FINAL_CHECK_RESERVE_S, events_module._PONG_DEADLINE_S
    )
    assert resubscribe == resubscribe_after
    assert resubscribe + silence == read_after
    assert read_after < budget


@pytest.mark.anyio
async def test_an_id_a_partial_batch_omits_keeps_waiting_and_is_read_again(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # The first answer could not read some endpoints and omits the sandbox:
    # it is unknown, not missing. The next round finds it. On virtual time.
    clock = _VirtualTime(monkeypatch)
    monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "0")
    monkeypatch.setattr(events_module, "_BATCH_MIN_INTERVAL_S", 0.01)
    fc = FakeConnector()
    client = _client(monkeypatch, fc)
    api = _Api(lambda _sid: None if len(api.batches) <= 1 else "running")
    api.batch_headers = lambda n: {"X-Daytona-Cells-Failed": "endpoint-b"} if n == 1 else {}
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            router.delete(url__regex=r"/sandboxes/[^/]+$").mock(return_value=httpx.Response(202, json={}))
            sandbox = lazy_sandbox(client, "abc-region-a")
            task = asyncio.create_task(sandbox.wait(timeout=10))
            await _advance_until(clock, task.done, limit=1.0)
            task.result()
            assert sandbox.state == "started"
            assert len(api.batches) == 2
            # A delete wait does not report destroyed for an unknown id either.
            api.status = lambda _sid: None
            api.batch_headers = lambda _n: {"X-Daytona-Cells-Failed": "endpoint-b"}
            deleting = asyncio.create_task(lazy_sandbox(client, "kept-region-a").delete(timeout=0.5))
            await _advance_until(clock, deleting.done, limit=1.0)
            with pytest.raises(RequestTimeoutError):
                deleting.result()
        assert api.single_reads == []
    finally:
        await client.close()


@pytest.mark.anyio
async def test_the_ids_of_two_endpoints_are_read_in_separate_requests(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "0")
    fc = FakeConnector()
    client = _client(monkeypatch, fc)
    api = _Api(lambda _sid: "running")
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            handles = [lazy_sandbox(client, sid) for sid in ("a1-region-a", "a2-region-a", "b1-region-b")]
            await asyncio.wait_for(asyncio.gather(*(h.wait(timeout=10) for h in handles)), timeout=5)
        groups = sorted(sorted(batch["ids"][0].split(",")) for batch in api.batches)
        assert groups == [["a1-region-a", "a2-region-a"], ["b1-region-b"]]
    finally:
        await client.close()


@pytest.mark.anyio
async def test_a_batch_whose_ids_pass_the_byte_limit_is_split(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "0")
    fc = FakeConnector()
    client = _client(monkeypatch, fc)
    api = _Api(lambda _sid: "running")
    ids = [f"{'x' * 140}{index:03d}-region-a" for index in range(100)]
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            handles = [lazy_sandbox(client, sid) for sid in ids]
            await asyncio.wait_for(asyncio.gather(*(h.wait(timeout=10) for h in handles)), timeout=5)
        assert len(api.batches) == 2
        assert sorted(sid for batch in api.batches for sid in batch["ids"][0].split(",")) == sorted(ids)
        for batch in api.batches:
            query = "&".join(f"{key}={value[0]}" for key, value in batch.items())
            assert len(query.encode()) < events_module._BATCH_MAX_QUERY_BYTES
    finally:
        await client.close()


@pytest.mark.anyio
@pytest.mark.parametrize("status", [400, 404])
async def test_a_failed_batch_request_is_never_a_not_found(
    monkeypatch: pytest.MonkeyPatch, status: int
) -> None:
    # The batch request itself fails: a delete must not report destroyed.
    monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "0")
    fc = FakeConnector()
    client = _client(monkeypatch, fc)
    try:
        with respx.mock(assert_all_called=False) as router:
            router.delete(url__regex=r"/sandboxes/[^/]+$").mock(return_value=httpx.Response(202, json={}))
            batch = router.get(f"{_API_URL}/sandboxes/batch-wait").mock(
                return_value=httpx.Response(
                    status, json={"code": "NOT_FOUND" if status == 404 else "BAD_REQUEST", "message": "no"}
                )
            )
            sandbox = lazy_sandbox(client, "abc-region-a")
            with pytest.raises(Exception) as raised:
                await asyncio.wait_for(sandbox.delete(timeout=10), timeout=5)
            if status == 404:
                # The API (or a proxy) serves no batched reads: that is no
                # missing sandbox, so it is not a NotFoundError.
                assert not isinstance(raised.value, NotFoundError)
                assert isinstance(raised.value, NotSupportedError)
                assert (raised.value.status_code, raised.value.code, raised.value.source) == (
                    501,
                    "NOT_IMPLEMENTED",
                    "SDK",
                )
                assert getattr(raised.value.__cause__, "status_code", None) == 404
            else:
                assert getattr(raised.value, "status_code", None) == status
            assert sandbox.state != "destroyed"
            assert batch.call_count == 1
            # A plain wait gets the same error, not a not-found.
            if status == 404:
                with pytest.raises(NotSupportedError):
                    await asyncio.wait_for(lazy_sandbox(client, "def-region-a").wait(timeout=10), timeout=5)
    finally:
        await client.close()


@pytest.mark.anyio
async def test_a_wait_that_leaves_with_a_re_subscribe_pending_still_unsubscribes() -> None:
    # The server holds the id from the first subscribe. A re-subscribe (a
    # confirmation, the final check, the stale sweep) is queued, and the last
    # wait leaves before it is flushed: the re-subscribe is dropped, and the
    # unsubscribe still goes out.
    fc = FakeConnector()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    ws = fc.prepare()
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    try:
        with respx.mock(assert_all_called=False) as router:
            router.post(url__regex=r"/events/[^/]+/ticket$").mock(return_value=_ticket())
            task = asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=30))
            await _until(lambda: _subscribed(ws) == [["abc-region-a"]])
            sock = next(iter(hub._sockets.values()))
            hub._enqueue_subscribe_ids(sock, ["abc-region-a"])
            task.cancel()
            with pytest.raises(asyncio.CancelledError):
                await task
            await _until(
                lambda: any(
                    f.get("type") == "unsubscribe" and "abc-region-a" in f["ids"] for f in ws.sent_frames()
                )
            )
            assert _subscribed(ws) == [["abc-region-a"]]
    finally:
        await hub._close_hub()


# ---------------------------------------------------------------------------
# Review round: staggered arrival, sparse items, id spellings, reconnects in
# the final check's window, the mint back-off, short-circuit ids.
# ---------------------------------------------------------------------------


def _base58(raw: bytes) -> str:
    alphabet = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"
    value = int.from_bytes(raw, "big")
    digits = ""
    while value:
        value, digit = divmod(value, 58)
        digits = alphabet[digit] + digits
    return "1" * (len(raw) - len(raw.lstrip(b"\0"))) + digits


@pytest.mark.anyio
async def test_waits_that_register_one_after_another_share_held_requests(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # 1,000 waits arrive one every millisecond, the sandboxes never ready and
    # every request held to its timeout: they join the batches on the wire, so
    # at most ceil(n/200) requests are held at once, re-issued no more often
    # than the minimum interval.
    monkeypatch.setattr(events_module, "_BATCH_HOLD_MS", 400)
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=False))
    hub._batch_min_interval_s = 0.05
    hub._batch_max_interval_s = 0.1
    stats = {"requests": 0, "inflight": 0, "max_inflight": 0}

    async def on_batch(request: httpx.Request) -> httpx.Response:
        query = parse_qs(urlsplit(str(request.url)).query)
        ids = query["ids"][0].split(",")
        assert len(ids) <= 200
        stats["requests"] += 1
        stats["inflight"] += 1
        stats["max_inflight"] = max(stats["max_inflight"], stats["inflight"])
        try:
            await asyncio.sleep(int(query["timeout_ms"][0]) / 1000)
            return httpx.Response(
                200, json={"sandboxes": [_sandbox_detail_payload(i, "booting") for i in ids]}
            )
        finally:
            stats["inflight"] -= 1

    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    try:
        with respx.mock(assert_all_called=False) as router:
            router.get(f"{_API_URL}/sandboxes/batch-wait").mock(side_effect=on_batch)
            tasks = []
            for index in range(1000):
                tasks.append(asyncio.create_task(hub.wait(f"sb{index}-region-a", predicate, timeout=1.5)))
                await asyncio.sleep(0.001)
            results = await asyncio.gather(*tasks, return_exceptions=True)
        assert all(isinstance(result, RequestTimeoutError) for result in results)
        assert stats["max_inflight"] <= 5
        # Arrival takes about a second: each of the 5 batches is re-issued at
        # most every 50 ms meanwhile, then held.
        assert stats["requests"] <= 5 * 40
    finally:
        await hub._close_hub()


@pytest.mark.anyio
async def test_a_batched_read_keeps_the_fields_its_sparse_item_lacks(monkeypatch: pytest.MonkeyPatch) -> None:
    # The API builds a batch-wait item without the detail extras: the handle
    # takes its state and error, and keeps the labels, the lifecycle policy,
    # spot, the run timestamps and the fork origin a full read gave it.
    monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "0")
    client = _client(monkeypatch, FakeConnector())
    extras = (
        "labels",
        "lifecycle_policy",
        "persistent",
        "spot",
        "spot_evicted_at",
        "started_at",
        "stopped_at",
        "updated_at",
        "last_activity_at",
        "forked_from",
        "mac_boot_mode",
        "image_build_id",
    )

    def full(status: str) -> Dict[str, object]:
        detail = _sandbox_detail_payload(
            "abc-region-a",
            status,
            persistent=True,
            lifecycle_policy={
                "idle_expiry_seconds": 900,
                "on_idle_timeout": "stop",
                "wake_on_request": False,
            },
        )
        detail.update(
            labels={"team": "a"}, started_at="2026-12-01T10:00:00Z", spot=True, forked_from="src-region-a"
        )
        return detail

    # As the API serves it: the extras it builds no value for are omitted,
    # the run timestamps sent as null; a field it does carry (here a changed
    # cpu) replaces the handle's.
    sparse = {key: value for key, value in full("running").items() if key not in extras}
    sparse.update(cpu=4, started_at=None, stopped_at=None, updated_at=None, last_activity_at=None)
    try:
        with respx.mock(assert_all_called=False) as router:
            router.get(f"{_API_URL}/sandboxes/batch-wait").mock(
                return_value=httpx.Response(200, json={"sandboxes": [sparse]})
            )
            router.get(f"{_API_URL}/sandboxes/abc-region-a").mock(
                return_value=httpx.Response(200, json=full("booting"))
            )
            sandbox = await client.get("abc-region-a")
            await asyncio.wait_for(sandbox.wait(timeout=10), timeout=5)
        assert sandbox.state == "started"
        assert sandbox.labels == {"team": "a"}
        assert sandbox.lifecycle_policy is not None and sandbox.lifecycle_policy.idle_expiry_seconds == 900
        assert sandbox.spot is True
        assert sandbox.persistent is True
        assert sandbox.forked_from == "src-region-a"
        assert sandbox.started_at is not None
        assert sandbox.cpu == 4
    finally:
        await client.close()


def test_every_handle_field_has_a_batch_item_rule() -> None:
    import dataclasses

    from daytona.v2.sandbox import _BATCH_ITEM_FIELDS
    from daytona.v2.types import _SandboxInfo

    always = {"id", "state", "raw_state", "error", "wire_timestamps"}
    assert {f.name for f in dataclasses.fields(_SandboxInfo)} == always | set(_BATCH_ITEM_FIELDS)


@pytest.mark.anyio
@pytest.mark.parametrize("spelling", ["uuid", "base58-tagged", "base58-bare"])
async def test_a_handle_id_in_another_spelling_matches_the_canonical_answer(
    monkeypatch: pytest.MonkeyPatch, spelling: str
) -> None:
    # The API accepts a sandbox id in several spellings and answers with the
    # canonical one: the answer still belongs to the handle.
    import uuid as uuid_module

    monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "0")
    client = _client(monkeypatch, FakeConnector())
    raw = uuid_module.UUID("3f2b8c4e-1a2b-4c3d-9e8f-0a1b2c3d4e5f")
    canonical = f"sbx_{_base58(raw.bytes)}-region-a"
    handle_id = {
        "uuid": str(raw),
        "base58-tagged": f"{_base58(raw.bytes)}-region-a",
        "base58-bare": _base58(raw.bytes),
    }[spelling]
    answers = ["deleting", None]

    def on_batch(_request: httpx.Request) -> httpx.Response:
        status = answers.pop(0) if answers else None
        items = [] if status is None else [_sandbox_detail_payload(canonical, status)]
        return httpx.Response(200, json={"sandboxes": items})

    try:
        with respx.mock(assert_all_called=False) as router:
            batch = router.get(f"{_API_URL}/sandboxes/batch-wait").mock(side_effect=on_batch)
            router.delete(url__regex=r"/sandboxes/[^/]+$").mock(return_value=httpx.Response(202, json={}))
            sandbox = lazy_sandbox(client, handle_id)
            await asyncio.wait_for(sandbox.delete(timeout=10), timeout=8)
            # Still deleting at the first answer: only the second (empty) one
            # finds it gone.
            assert batch.call_count == 2
            assert sandbox.state == "destroyed"
            answers[:] = ["running"]
            started = lazy_sandbox(client, handle_id)
            await asyncio.wait_for(started.wait(timeout=10), timeout=5)
            assert started.state == "started"
    finally:
        await client.close()


def test_sandbox_identity_matches_every_spelling() -> None:
    import uuid as uuid_module

    raw = uuid_module.UUID("00000000-1a2b-4c3d-9e8f-0a1b2c3d4e5f")
    body = _base58(raw.bytes)
    spellings = [str(raw), raw.hex, f"sbx_{body}-region-a", f"{body}-us-west-1", f"sbx_{body}", body]
    assert {events_module.sandbox_identity(spelling) for spelling in spellings} == {raw.hex}
    assert events_module.sandbox_identity("sb1-region-a") == "sb1-region-a"


# The UUID spellings of one sandbox the API decodes, and spellings it does not
# (each the same in all three SDKs).
_UUID = "0b8e4a8e-5d0c-4c8a-9f3e-2d1c0b9a8e70"
_DECODED_SPELLINGS = [
    _UUID,
    _UUID.upper(),
    _UUID.replace("-", ""),
    _UUID.replace("-", "").upper(),
    "{" + _UUID + "}",
    "{" + _UUID.upper() + "}",
    "urn:uuid:" + _UUID,
    "urn:uuid:" + _UUID.upper(),
]
_UNDECODED_SPELLINGS = [
    "URN:UUID:" + _UUID,
    "Urn:uuid:" + _UUID,
    "{" + _UUID.replace("-", "") + "}",
    "urn:uuid:" + _UUID.replace("-", ""),
    "urn:uuid:{" + _UUID + "}",
    "uuid:" + _UUID,
    "{" + _UUID,
    _UUID + "}",
    "0b8e4a8e5-d0c-4c8a-9f3e-2d1c0b9a8e70",
    "0b8e-4a8e-5d0c-4c8a-9f3e2d1c0b9a8e70",
]


def test_sandbox_identity_decodes_the_uuid_spellings_the_api_accepts() -> None:
    hex_text = _UUID.replace("-", "")
    for spelling in _DECODED_SPELLINGS:
        assert events_module.sandbox_identity(spelling) == hex_text, spelling
    for spelling in _UNDECODED_SPELLINGS:
        assert events_module.sandbox_identity(spelling) == spelling, spelling


@pytest.mark.anyio
@pytest.mark.parametrize("spelling", ["{" + _UUID + "}", "urn:uuid:" + _UUID])
async def test_a_delete_by_a_braced_or_urn_spelling_matches_the_canonical_answer(
    monkeypatch: pytest.MonkeyPatch, spelling: str
) -> None:
    # The API decodes the spelling and answers with the sandbox's canonical
    # id, still deleting: the delete is not done while the item is present.
    import uuid as uuid_module

    monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "0")
    canonical = f"sbx_{_base58(uuid_module.UUID(_UUID).bytes)}"
    client = _client(monkeypatch, FakeConnector())
    try:
        with respx.mock(assert_all_called=False) as router:
            router.delete(url__regex=r"/sandboxes/[^/]+$").respond(202, json={})
            batch = router.get(f"{_API_URL}/sandboxes/batch-wait").respond(
                200, json={"sandboxes": [_sandbox_detail_payload(canonical, "deleting")]}
            )
            sandbox = lazy_sandbox(client, spelling)
            with pytest.raises(RequestTimeoutError):
                await sandbox.delete(timeout=1.5)
        assert sandbox.state != "destroyed"
        assert batch.call_count >= 1
    finally:
        await client.close()


@pytest.mark.anyio
@pytest.mark.parametrize(("requested", "concluded_missing"), [("victim", False), (_UUID, True)])
async def test_an_unrequested_item_beside_an_id_the_sdk_cannot_decode_leaves_it_unknown(
    monkeypatch: pytest.MonkeyPatch, requested: str, concluded_missing: bool
) -> None:
    # The answer omits the requested id and carries a well-formed item no
    # request named. Beside a requested id the SDK cannot decode, the item may
    # be its answer, so the id is not concluded missing (a delete is not
    # done). When the requested id decodes, the item is another sandbox and the
    # omitted id is missing: the delete is done.
    monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "0")
    other = "11111111-2222-4333-8444-555555555555"
    client = _client(monkeypatch, FakeConnector())
    try:
        with respx.mock(assert_all_called=False) as router:
            router.delete(url__regex=r"/sandboxes/[^/]+$").respond(202, json={})
            router.get(f"{_API_URL}/sandboxes/batch-wait").respond(
                200, json={"sandboxes": [_sandbox_detail_payload(other, "deleting")]}
            )
            sandbox = lazy_sandbox(client, requested)
            if concluded_missing:
                await asyncio.wait_for(sandbox.delete(timeout=5), timeout=5)
                assert sandbox.state == "destroyed"
            else:
                with pytest.raises(RequestTimeoutError):
                    await sandbox.delete(timeout=1.5)
                assert sandbox.state != "destroyed"
    finally:
        await client.close()


@pytest.mark.anyio
async def test_a_reconnect_inside_the_final_checks_window_does_not_skip_its_read(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # The socket goes silent after its first snapshot; right after the final
    # check's re-subscribe it is replaced, and the new socket is silent too.
    # Opening it is no frame: the wait is read once. On virtual time, with
    # no jitter and no stale sweep, the second subscribe on the first socket
    # is the final check's (queued at 4.5 s of the 6 s budget, then flushed),
    # and the read comes the window (the 0.3 s pong deadline) after it went
    # out.
    clock = _VirtualTime(monkeypatch)
    monkeypatch.setattr(events_module, "_backoff", lambda _attempt: 0.0)
    monkeypatch.setattr(events_module, "_jittered", lambda value, fraction=0.0: value)
    fc = FakeConnector()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._client_ping_after_s = 60.0
    hub._pong_deadline_s = 0.3
    _quiet_sweep(hub)
    first = fc.prepare(_ClockedWS())
    second = fc.prepare(_ClockedWS())
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    api = _Api(lambda _sid: "running")
    read_at: List[float] = []

    def batch(request: httpx.Request) -> httpx.Response:
        read_at.append(clock.now)
        return httpx.Response(200, json={"sandboxes": [_sandbox_detail_payload("abc-region-a", "running")]})

    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            router.get(f"{_API_URL}/sandboxes/batch-wait").mock(side_effect=batch)
            began = clock.now
            task = asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=6.0))
            await _advance_until(clock, lambda: len(_subscribed(first)) == 1)
            first.inject({"type": "snapshot", "id": "abc-region-a", "status": "booting", "version": 1})
            # The final check's re-subscribe, then the socket drops.
            await _advance_until(clock, lambda: len(_subscribed(first)) == 2, limit=6.0)
            resubscribed = [at for at, kind in first.at if kind == "subscribe"][1]
            assert resubscribed - began == pytest.approx(4.5 + hub._subscribe_flush_s, abs=1e-6)
            first.inject_close()
            await _advance_until(clock, lambda: len(_subscribed(second)) == 1)
            await _advance_until(clock, task.done, limit=1.0)
            outcome = task.result()
        assert outcome.state == "started"
        assert len(read_at) == 1
        # The one read: the window after the re-subscribe went out, then the
        # final reads' gathering.
        assert read_at[0] - resubscribed == pytest.approx(0.3 + events_module._BATCH_GATHER_QUIET_S, abs=1e-6)
    finally:
        await hub._close_hub()


@pytest.mark.anyio
async def test_refused_mints_back_off_with_the_retry_hint_as_the_floor(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # Consecutive 429s on the mint back off (reconnect_backoff, here without
    # its jitter) with the retry hint as the floor, not hint + jitter. On
    # virtual time, with the hint's lengthening pinned (0.4 of its 20%), so
    # the gaps are exact.
    clock = _VirtualTime(monkeypatch)
    monkeypatch.setattr(events_module, "_backoff", lambda attempt: 0.05 * (2**attempt))
    monkeypatch.setattr(events_module, "retry_after_seconds", lambda _error: 0.1)
    monkeypatch.setattr(events_module.random, "uniform", lambda low, high: low + 0.4 * (high - low))
    fc = FakeConnector()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    mints: List[float] = []

    def mint(_request: httpx.Request) -> httpx.Response:
        mints.append(clock.now)
        if len(mints) <= 4:
            return httpx.Response(
                429, headers={"Retry-After": "0"}, json={"code": "RATE_LIMITED", "message": "x"}
            )
        return _ticket()

    ws = fc.prepare()
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    try:
        with respx.mock(assert_all_called=False) as router:
            router.post(url__regex=r"/events/[^/]+/ticket$").mock(side_effect=mint)
            router.get(f"{_API_URL}/sandboxes/batch-wait").mock(
                return_value=httpx.Response(
                    200, json={"sandboxes": [_sandbox_detail_payload("abc-region-a", "booting")]}
                )
            )
            task = asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=10))
            for _ in range(300):
                if _subscribed(ws):
                    break
                await clock.advance(0.01)
            assert len(_subscribed(ws)) == 1
            ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 1})
            await clock.advance(0.0)
            assert task.done()
            task.result()
        gaps = [later - earlier for earlier, later in itertools.pairwise(mints)]
        # max(hint 0.108, back-off 0.05 / 0.1 / 0.2 / 0.4), never their sum
        # (0.158 / 0.208 / 0.308 / 0.508).
        assert gaps == pytest.approx([0.108, 0.108, 0.2, 0.4], abs=1e-9)
        sock = next(iter(hub._sockets.values()))
        assert sock.mint_refusals == 0
    finally:
        await hub._close_hub()


def test_the_final_check_mark_has_its_jitter() -> None:
    resubscribe, silence = events_module.final_check_schedule(60.0, 15.0, 10.0, 1.1)
    assert resubscribe == pytest.approx(43.5)
    assert resubscribe + silence == pytest.approx(51.75)
    resubscribe, silence = events_module.final_check_schedule(60.0, 15.0, 10.0, 0.9)
    assert resubscribe == pytest.approx(46.5)


@pytest.mark.anyio
async def test_an_id_the_server_answers_at_once_leaves_the_held_batch(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # Waiting for `running`, one sandbox is `stopped`: a held `wait=running`
    # answers at once while it stays so. It moves to the unheld reads; the
    # other id's request stays held.
    monkeypatch.setattr(events_module, "_BATCH_HOLD_MS", 300)
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=False))
    hub._batch_min_interval_s = 0.02
    hub._batch_max_interval_s = 0.04
    requests: List[Dict[str, List[str]]] = []

    async def on_batch(request: httpx.Request) -> httpx.Response:
        query = parse_qs(urlsplit(str(request.url)).query)
        requests.append(query)
        ids = query["ids"][0].split(",")
        statuses = {"a-region-a": "stopped", "b-region-a": "booting"}
        if "wait" in query and "a-region-a" not in ids:
            await asyncio.sleep(int(query["timeout_ms"][0]) / 1000)
        return httpx.Response(200, json={"sandboxes": [_sandbox_detail_payload(i, statuses[i]) for i in ids]})

    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    try:
        with respx.mock(assert_all_called=False) as router:
            router.get(f"{_API_URL}/sandboxes/batch-wait").mock(side_effect=on_batch)
            waits = [
                asyncio.create_task(hub.wait(sid, predicate, timeout=1.0))
                for sid in ("a-region-a", "b-region-a")
            ]
            await asyncio.gather(*waits, return_exceptions=True)
        held_b = [q for q in requests if "b-region-a" in q["ids"][0] and "wait" in q]
        unheld_a = [q for q in requests if q["ids"] == ["a-region-a"] and "wait" not in q]
        assert unheld_a, requests
        # `b` keeps a held request: a handful, not one per unheld round of `a`.
        assert all("a-region-a" not in q["ids"][0] for q in held_b[1:])
        assert len(held_b) <= 6
    finally:
        await hub._close_hub()


@pytest.mark.anyio
async def test_a_malformed_item_fails_only_its_own_wait(monkeypatch: pytest.MonkeyPatch) -> None:
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=False))
    bad = {**_sandbox_detail_payload("bad-region-a", "running"), "labels": {"team": 7}}
    good = _sandbox_detail_payload("good-region-a", "running")
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    try:
        with respx.mock(assert_all_called=False) as router:
            router.get(f"{_API_URL}/sandboxes/batch-wait").mock(
                return_value=httpx.Response(200, json={"sandboxes": [bad, good]})
            )
            results = await asyncio.gather(
                hub.wait("bad-region-a", predicate, timeout=5),
                hub.wait("good-region-a", predicate, timeout=5),
                return_exceptions=True,
            )
        assert getattr(results[0], "status_code", None) == 400
        assert getattr(results[1], "state", None) == "started"
    finally:
        await hub._close_hub()


@pytest.mark.anyio
async def test_the_final_checks_read_stops_after_one_partial_answer() -> None:
    # The one read is answered without the id, with X-Daytona-Cells-Failed:
    # the id is unknown, but the read is not repeated.
    fc = FakeConnector()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._pong_deadline_s = 0.05
    hub._batch_min_interval_s = 0.02
    fc.prepare()
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    try:
        with respx.mock(assert_all_called=False) as router:
            router.post(url__regex=r"/events/[^/]+/ticket$").mock(return_value=_ticket())
            batch = router.get(f"{_API_URL}/sandboxes/batch-wait").mock(
                return_value=httpx.Response(
                    200, json={"sandboxes": []}, headers={"X-Daytona-Cells-Failed": "b"}
                )
            )
            with pytest.raises(RequestTimeoutError) as raised:
                await hub.wait("abc-region-a", predicate, timeout=1.0)
        assert batch.call_count == 1
        # The partial answer is the timeout's cause.
        cause = raised.value.__cause__
        assert getattr(cause, "code", None) == "SERVICE_UNAVAILABLE"
        assert "some endpoints went unread" in str(cause)
    finally:
        await hub._close_hub()


def test_subscribe_frames_stay_under_the_frame_byte_limit() -> None:
    entries: List[object] = [
        {"id": f"sbx_{'x' * 60}{index:04d}-region-a", "known": False} for index in range(1000)
    ]
    frames = events_module._frame_chunks(entries, "subscribe")
    assert len(frames) > 1
    assert sum(len(frame) for frame in frames) == 1000
    for frame in frames:
        assert len(events_module._frame_json({"type": "subscribe", "ids": frame}).encode()) <= 65_536


# ---------------------------------------------------------------------------
# Review round 2: `destroyed` is confirmed like any terminal state, a 501 mint,
# oversized ids, the final check's window and socket, a socket that has not
# proved itself, the per-socket subscribe budget.
# ---------------------------------------------------------------------------


@pytest.mark.anyio
@pytest.mark.parametrize(
    ("path", "call"),
    [
        ("confirming read", "wait"),
        ("confirming read", "delete"),
        ("batched read", "stop"),
        ("final check", "wait"),
        ("spent budget", "pause"),
        ("restart step", "restart"),
        ("refuted report re-read", "wait"),
    ],
)
async def test_a_terminal_state_error_names_the_operation_on_every_wait_path(
    monkeypatch: pytest.MonkeyPatch, path: str, call: str
) -> None:
    # Whichever path of the wait raises the terminal state (a confirming read
    # of a stream report, a batched read with no stream, the final check's
    # one read, a spent budget with the report unconfirmed, a restart step, a
    # re-read of a refuted report), the error names the call:
    # "<call> did not complete: sandbox <id> is <state>[: <reason>]".
    sid = "abc-region-a"
    if path == "batched read":
        monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "0")
    if path == "final check":
        # The final check re-subscribes at once and reads after 0.2 s of no
        # answer.
        monkeypatch.setattr(events_module, "final_check_schedule", lambda _budget, *_args: (0.0, 0.2))
    if path == "refuted report re-read":
        _scaled_rereads(monkeypatch, 0.01)
    fc = FakeConnector()
    client = _client(monkeypatch, fc)
    reads = [0]

    def status(_sid: str) -> str:
        reads[0] += 1
        return "booting" if path == "refuted report re-read" and reads[0] == 1 else "failed"

    api = _Api(status)
    api.reason = lambda _sid: "the host failed"
    ws = fc.prepare()
    timeout = 1.0 if path == "spent budget" else 10.0
    try:
        with respx.mock(assert_all_called=False) as router:
            if path == "spent budget":
                # The confirming read outlasts the budget: the report raises.
                async def slow(_request: httpx.Request) -> httpx.Response:
                    await asyncio.sleep(5)
                    return httpx.Response(200, json=_sandbox_detail_payload(sid, "booting"))

                router.get(url__regex=r"/sandboxes/abc-region-a$").mock(side_effect=slow)
            api.install(router, _ticket)
            router.post(url__regex=r"/sandboxes/[^/]+/(stop|pause|restart)$").mock(
                return_value=httpx.Response(202, json={})
            )
            router.delete(url__regex=r"/sandboxes/[^/]+$").mock(return_value=httpx.Response(202, json={}))
            sandbox = lazy_sandbox(client, sid)
            task = asyncio.create_task(getattr(sandbox, call)(timeout=timeout))
            if call == "restart":
                # The first step ends on stopping; the next step subscribes
                # again and is answered with the failure.
                await _until(lambda: len(_subscribed(ws)) == 1)
                ws.inject({"type": "snapshot", "id": sid, "status": "running", "version": 1})
                ws.inject({"type": "event", "id": sid, "status": "stopping", "version": 2})
                await _until(lambda: len(_subscribed(ws)) == 2)
                ws.inject(
                    {
                        "type": "snapshot",
                        "id": sid,
                        "status": "failed",
                        "version": 3,
                        "error": "the host failed",
                    }
                )
            elif path not in ("batched read", "final check"):
                await _until(lambda: len(_subscribed(ws)) == 1)
                ws.inject({"type": "snapshot", "id": sid, "status": "booting", "version": 1})
                ws.inject(
                    {"type": "event", "id": sid, "status": "failed", "version": 3, "error": "the host failed"}
                )
            with pytest.raises(SandboxTerminalStateError) as raised:
                await asyncio.wait_for(task, timeout=8)
        error = raised.value
        assert (error.operation, error.state, error.raw_state) == (call, "error", "failed")
        assert str(error) == f"{call} did not complete: sandbox {sid} is error: the host failed"
        assert (error.status_code, error.code, error.source) == (409, "CONFLICT", "SDK")
    finally:
        await client.close()


@pytest.mark.anyio
@pytest.mark.parametrize(
    ("read", "raised"), [("deleted", "destroyed"), (None, "destroyed"), ("running", None)]
)
async def test_a_live_destroyed_event_is_confirmed_by_one_read(
    monkeypatch: pytest.MonkeyPatch, read: Optional[str], raised: Optional[str]
) -> None:
    # A terminal report is provisional until the platform commits it,
    # `destroyed` included: one read decides (a 404 confirms it too).
    fc = FakeConnector()
    client = _client(monkeypatch, fc)
    api = _Api(lambda _sid: read)
    ws = fc.prepare()
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            sandbox = lazy_sandbox(client, "abc-region-a")
            task = asyncio.create_task(sandbox.wait(timeout=10.0))
            await _until(lambda: len(_subscribed(ws)) == 1)
            ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "booting", "version": 1})
            ws.inject({"type": "event", "id": "abc-region-a", "status": "deleted", "version": 2})
            if raised is None:
                await asyncio.wait_for(task, timeout=5)
                assert sandbox.state == "started"
            else:
                # A 404 of the confirming read confirms a reported
                # `destroyed`: the report raises, never a NotFoundError.
                with pytest.raises(SandboxTerminalStateError) as error:
                    await asyncio.wait_for(task, timeout=5)
                assert error.value.state == raised
                assert error.value.raw_state == "deleted"
        # Exactly one plain read of the sandbox, never a batched read.
        assert api.single_requests == ["GET /sandboxes/abc-region-a?"]
        assert api.batches == []
    finally:
        await client.close()


@pytest.mark.anyio
@pytest.mark.parametrize(("held", "read"), [("deleted", "running"), ("failed", "running")])
async def test_a_held_terminal_state_is_confirmed_by_one_read(held: str, read: str) -> None:
    # A held terminal state that is not the target, `destroyed` included, may
    # be provisional even when a fresh snapshot repeats it: one plain read
    # decides.
    fc = FakeConnector()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._final_check_reserve_s = 0
    ws = fc.prepare()
    keeper = _TargetPredicate(states=frozenset({"stopped"}), terminal_states=frozenset())
    started = _TargetPredicate(
        states=frozenset({"started"}), terminal_states=frozenset({"destroyed", "error"})
    )
    api = _Api(lambda _sid: read)
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            background = asyncio.create_task(hub.wait("abc-region-a", keeper, timeout=10))
            await _until(lambda: len(_subscribed(ws)) == 1)
            ws.inject({"type": "snapshot", "id": "abc-region-a", "status": held, "version": 1})
            await asyncio.sleep(0.05)
            outcome = await asyncio.wait_for(hub.wait("abc-region-a", started, timeout=10), timeout=5)
            assert outcome.state == "started"
            assert api.single_reads == ["abc-region-a"]
            assert len(_subscribed(ws)) == 1
            background.cancel()
            with contextlib.suppress(asyncio.CancelledError):
                await background
    finally:
        await hub._close_hub()


def _scaled_rereads(monkeypatch: pytest.MonkeyPatch, scale: float) -> None:
    """The refuted report's re-read back-off, shortened by ``scale``."""
    monkeypatch.setattr(events_module, "_CONFIRM_REREAD_S", tuple(d * scale for d in (2.0, 4.0, 8.0, 16.0)))
    monkeypatch.setattr(events_module, "_CONFIRM_REREAD_MAX_S", 30.0 * scale)


@pytest.mark.anyio
async def test_a_refuted_report_is_re_read_on_a_back_off_shared_by_its_waits(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # Every snapshot says `failed` (a provisional report the platform never
    # commits) and every read says `booting`. The report is read again on a
    # back-off (2 s, 4 s, 8 s, 16 s, then every 30 s, each lengthened by
    # 0-20%), each counted from the previous read's answer, not on every
    # snapshot, and the three waits share the reads. Time is scaled 1:25, on
    # virtual time with the lengthening pinned at its 20% maximum.
    scale = 0.04
    _scaled_rereads(monkeypatch, scale)
    clock = _VirtualTime(monkeypatch)
    monkeypatch.setattr(events_module.random, "uniform", lambda low, high: high)
    fc = FakeConnector()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._final_check_reserve_s = 0
    hub._stale_after_min_s = hub._stale_after_s = hub._stale_after_slow_s = 0.05
    hub._stale_sweep_tick_s = 0.02
    ws = fc.prepare()
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    api = _Api(lambda _sid: "booting")
    read_at: List[float] = []

    def status(_sandbox_id: str) -> str:
        read_at.append(clock.now)
        return "booting"

    api.status = status
    delays = [d * scale for d in (2.0, 4.0, 8.0, 16.0, 30.0, 30.0)]
    _answer_on_send(ws, lambda _sid: "failed", fixed_version=1)
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            tasks = [asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=0)) for _ in range(3)]
            await _advance_until(clock, lambda: len(read_at) > len(delays), limit=10.0)
            assert not any(task.done() for task in tasks)
            # Snapshots kept repeating the report meanwhile; none read.
            assert len(_subscribed(ws)) > 20
            gaps = [later - earlier for earlier, later in itertools.pairwise(read_at)]
            # One read for the three waits, each step lengthened by the pinned
            # 20%, then joining the confirming reads' 20 ms collection window.
            expected = [
                delay * (1 + 2 * events_module._RECONCILE_JITTER) + events_module._CONFIRM_WINDOW_S
                for delay in delays
            ]
            assert gaps[: len(delays)] == pytest.approx(expected)
            for task in tasks:
                task.cancel()
            await asyncio.gather(*tasks, return_exceptions=True)
    finally:
        await hub._close_hub()


@pytest.mark.anyio
async def test_an_unbounded_wait_ends_when_the_platform_commits_a_refuted_report(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # The first two reads show `booting`; the platform then commits `failed`,
    # which sends no frame (every snapshot keeps repeating the report). A wait
    # with no deadline, and so no final check, still learns it at the next
    # re-read (here 8 s after the first, scaled 1:100).
    _scaled_rereads(monkeypatch, 0.01)
    fc = FakeConnector()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._stale_after_min_s = hub._stale_after_s = hub._stale_after_slow_s = 0.05
    hub._stale_sweep_tick_s = 0.02
    ws = fc.prepare()
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    reads = iter(["booting", "booting"])
    api = _Api(lambda _sid: next(reads, "failed"))
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            answer = asyncio.create_task(_answer_subscribes(ws, lambda _sid: "failed", fixed_version=1))
            with pytest.raises(SandboxTerminalStateError):
                await asyncio.wait_for(hub.wait("abc-region-a", predicate, timeout=0), timeout=2)
            answer.cancel()
        assert len(api.single_reads) == 3
    finally:
        await hub._close_hub()


@pytest.mark.anyio
async def test_a_refuted_reports_re_reads_stop_when_the_report_changes(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    _scaled_rereads(monkeypatch, 0.05)
    fc = FakeConnector()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._final_check_reserve_s = 0
    ws = fc.prepare()
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    api = _Api(lambda _sid: "booting")
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            task = asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=0))
            await _until(lambda: len(_subscribed(ws)) == 1)
            ws.inject({"type": "event", "id": "abc-region-a", "status": "failed", "version": 2})
            await _until(lambda: len(api.single_reads) == 2)
            # A newer, non-terminal state: the failed report no longer stands.
            ws.inject({"type": "event", "id": "abc-region-a", "status": "booting", "version": 3})
            await asyncio.sleep(0.5)
            assert len(api.single_reads) == 2
            assert not task.done()
            task.cancel()
            with contextlib.suppress(asyncio.CancelledError):
                await task
    finally:
        await hub._close_hub()


@pytest.mark.anyio
async def test_a_refuted_report_the_re_read_finds_committed_raises(monkeypatch: pytest.MonkeyPatch) -> None:
    _scaled_rereads(monkeypatch, 0.05)
    fc = FakeConnector()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._final_check_reserve_s = 0
    ws = fc.prepare()
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    reads = iter(["booting", "failed"])
    api = _Api(lambda _sid: next(reads))
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            task = asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=10))
            await _until(lambda: len(_subscribed(ws)) == 1)
            ws.inject({"type": "event", "id": "abc-region-a", "status": "failed", "version": 2})
            with pytest.raises(SandboxTerminalStateError):
                await asyncio.wait_for(task, timeout=5)
        assert api.single_reads == ["abc-region-a", "abc-region-a"]
    finally:
        await hub._close_hub()


@pytest.mark.anyio
async def test_two_waits_on_one_sandbox_agree_on_a_refuted_report(monkeypatch: pytest.MonkeyPatch) -> None:
    # The first wait's read refuted `failed`; a wait that starts later, while
    # the hub still holds that report, waits on too, with no read of its own.
    _scaled_rereads(monkeypatch, 30.0)
    fc = FakeConnector()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._final_check_reserve_s = 0
    ws = fc.prepare()
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    api = _Api(lambda _sid: "booting")
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            first = asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=10))
            await _until(lambda: len(_subscribed(ws)) == 1)
            ws.inject({"type": "event", "id": "abc-region-a", "status": "failed", "version": 2})
            await _until(lambda: len(api.single_reads) == 1)
            await asyncio.sleep(0.05)
            second = asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=10))
            await asyncio.sleep(0.1)
            assert not first.done() and not second.done()
            assert api.single_reads == ["abc-region-a"]
            ws.inject({"type": "event", "id": "abc-region-a", "status": "running", "version": 3})
            results = await asyncio.wait_for(asyncio.gather(first, second), timeout=5)
            assert [result.state for result in results] == ["started", "started"]
    finally:
        await hub._close_hub()


@pytest.mark.anyio
async def test_the_final_check_reads_when_its_snapshot_repeats_a_refuted_report(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    _scaled_rereads(monkeypatch, 30.0)
    fc = FakeConnector()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._pong_deadline_s = 0.1
    ws = fc.prepare()
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    api = _Api(lambda _sid: "booting")
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            answer = asyncio.create_task(_answer_subscribes(ws, lambda _sid: "failed", fixed_version=1))
            with pytest.raises(RequestTimeoutError):
                await hub.wait("abc-region-a", predicate, timeout=2.0)
            answer.cancel()
        # The confirming read, then the final check's batched read.
        assert api.single_reads == ["abc-region-a"]
        assert len(api.batches) == 1
    finally:
        await hub._close_hub()


@pytest.mark.anyio
async def test_a_mint_501_workload_plane_elsewhere_selects_the_batched_reads(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    fc = FakeConnector()
    client = _client(monkeypatch, fc)
    api = _Api(lambda _sid: "running")
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(
                router,
                lambda: httpx.Response(
                    501, json={"code": "WORKLOAD_PLANE_ELSEWHERE", "message": "elsewhere"}
                ),
            )
            sandbox = lazy_sandbox(client, "abc-region-a")
            await asyncio.wait_for(sandbox.wait(timeout=10.0), timeout=5)
            await asyncio.sleep(0.2)
        assert sandbox.state == "started"
        assert api.mints == 1
        assert len(api.batches) == 1
        assert fc.connection_count() == 0
    finally:
        await client.close()


@pytest.mark.anyio
async def test_a_mint_501_with_another_code_is_a_failed_connect(monkeypatch: pytest.MonkeyPatch) -> None:
    # Only 501 WORKLOAD_PLANE_ELSEWHERE means this endpoint serves no socket:
    # any other 501 is retried like a failed connect.
    fc = FakeConnector()
    client = _client(monkeypatch, fc)
    api = _Api(lambda _sid: "booting")
    answers = iter([httpx.Response(501, json={"code": "NOT_IMPLEMENTED", "message": "later"})])
    ws = fc.prepare()
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, lambda: next(answers, _ticket()))
            sandbox = lazy_sandbox(client, "abc-region-a")
            task = asyncio.create_task(sandbox.wait(timeout=10.0))
            await _until(lambda: len(_subscribed(ws)) == 1)
            ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 1})
            await asyncio.wait_for(task, timeout=5)
        assert api.mints == 2
        assert fc.connection_count() == 1
    finally:
        await client.close()


@pytest.mark.anyio
async def test_an_id_too_long_for_any_batch_fails_its_wait_without_a_request() -> None:
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=False))
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    try:
        with respx.mock(assert_all_called=False) as router:
            batch = router.get(f"{_API_URL}/sandboxes/batch-wait").mock(
                return_value=httpx.Response(200, json={"sandboxes": []})
            )
            with pytest.raises(Exception) as raised:
                await asyncio.wait_for(hub.wait("x" * 11_000, predicate, timeout=5), timeout=2)
        assert getattr(raised.value, "status_code", None) == 400
        assert getattr(raised.value, "code", None) == "BAD_REQUEST"
        assert batch.call_count == 0
    finally:
        await hub._close_hub()


class _GatedWS(FakeWS):
    """Holds its sends while ``gate`` is clear."""

    def __init__(self) -> None:
        super().__init__()
        self.gate = asyncio.Event()
        self.gate.set()

    async def send(self, data: str) -> None:
        await self.gate.wait()
        await super().send(data)


@pytest.mark.anyio
async def test_the_final_checks_silence_window_starts_when_the_resubscribe_goes_out(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # The re-subscribe is held back (here by a slow send) for less than the
    # silence window counted from when it was queued: no read happens until
    # the frame has gone out and the socket then stayed silent for the window
    # (min of 2.5 s and half the budget left when it went out). On virtual
    # time.
    clock = _VirtualTime(monkeypatch)
    monkeypatch.setattr(events_module, "final_check_schedule", lambda _budget, *_args: (15.0, 2.5))
    fc = FakeConnector()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._client_ping_after_s = 1000.0
    ws = _GatedWS()
    fc.prepare(ws)
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    api = _Api(lambda _sid: "running")
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            task = asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=20.0))
            await clock.advance(0.1)
            assert len(_subscribed(ws)) == 1
            ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "booting", "version": 1})
            ws.gate.clear()
            # The mark queues the re-subscribe at 15 s; the send waits 1.5 s.
            await clock.advance(16.4)
            assert api.batches == []
            ws.gate.set()
            await clock.advance(0.1)
            assert len(_subscribed(ws)) >= 2
            # Sent at 16.5 s: the window is min(2.5, (20 - 16.5) / 2) = 1.75 s.
            await clock.advance(1.6)
            assert api.batches == []
            await clock.advance(0.2)
            assert task.done()
            assert task.result().state == "started"
        assert len(api.batches) == 1
    finally:
        task.cancel()
        await asyncio.gather(task, return_exceptions=True)
        await hub._close_hub()


@pytest.mark.anyio
async def test_refused_subscribes_leave_no_stale_answer_times_for_a_later_final_check(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # A wait holds the id; its subscribe is answered, then refused with a
    # per-id LIMIT three times as it is retried, then answered again. A later
    # bounded wait's final check re-subscribes and that re-subscribe is
    # answered: it reads nothing, because each refusal dropped one send time
    # and no stale one pairs with the answer. On virtual time (the wait's own
    # deadline runs on the loop's clock, so only the reads are checked).
    clock = _VirtualTime(monkeypatch)
    monkeypatch.setattr(events_module, "final_check_schedule", lambda _budget, *_args: (1.0, 1.0))
    fc = FakeConnector()
    ws = fc.prepare()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._final_check_reserve_s = 0
    hub._client_ping_after_s = 1000.0
    hub._stale_after_min_s = hub._stale_after_s = hub._stale_after_slow_s = 1000.0
    plain_send = ws.send
    subscribes = [0]

    async def send(data: str) -> None:
        await plain_send(data)
        frame = json.loads(data)
        if frame.get("type") != "subscribe":
            return
        subscribes[0] += 1
        for entry in frame["ids"]:
            if 2 <= subscribes[0] <= 4:
                ws.inject({"type": "error", "id": entry["id"], "code": "LIMIT", "message": "rate"})
            else:
                ws.inject({"type": "snapshot", "id": entry["id"], "status": "booting", "version": 1})

    ws.send = send  # type: ignore[method-assign]
    keeper = _TargetPredicate(states=frozenset({"stopped"}), terminal_states=frozenset())
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    api = _Api(lambda _sid: "booting")
    sid = "abc-region-a"
    tasks: List[asyncio.Task[WaitOutcome]] = []
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            tasks.append(asyncio.create_task(hub.wait(sid, keeper, timeout=0)))
            await clock.advance(0.2)
            sock = next(iter(hub._sockets.values()))
            # A re-subscribe (as a reconcile would send), refused, then its
            # retries every 2 s: refused twice more, then answered.
            hub._enqueue_subscribe_ids(sock, [sid])
            await clock.advance(10.0)
            assert subscribes[0] >= 5
            later = asyncio.create_task(hub.wait(sid, predicate, timeout=4.0))
            tasks.append(later)
            # Its final check re-subscribes at 1 s and would read at 2 s.
            await clock.advance(3.0)
            assert subscribes[0] >= 6
            assert api.batches == [] and api.single_reads == []
            assert not sock.sent_at.get(sid)
    finally:
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        await hub._close_hub()


@pytest.mark.anyio
async def test_a_credential_refusal_leaves_no_refutation_to_judge_a_later_wait(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # A wait sees failed@2 and its read shows booting, which refutes the
    # report. The socket drops and the next mint is refused with 401: the
    # socket's waits end. The platform then commits failed, and a new wait on
    # the sandbox gets a snapshot of failed@2 from the next socket: it is a
    # new report, confirmed by one read at once, not a repeat of the old
    # refutation waiting for a re-read on the back-off. On virtual time.
    clock = _VirtualTime(monkeypatch)
    monkeypatch.setattr(events_module, "_batch_spread", lambda: 1.0)
    monkeypatch.setattr(events_module, "_backoff", lambda _attempt: 0.0)
    fc = FakeConnector()
    first = fc.prepare()
    second = fc.prepare()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._final_check_reserve_s = 0
    hub._client_ping_after_s = 1000.0
    mints = [0]

    def mint() -> httpx.Response:
        mints[0] += 1
        if mints[0] == 2:
            return httpx.Response(401, json={"code": "UNAUTHORIZED", "message": "no"})
        return _ticket()

    state = ["booting"]
    api = _Api(lambda _sid: state[0])
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    sid = "abc-region-a"
    tasks: List[asyncio.Task[WaitOutcome]] = []
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, mint)
            tasks.append(asyncio.create_task(hub.wait(sid, predicate, timeout=0)))
            await clock.advance(0.1)
            assert len(_subscribed(first)) == 1
            first.inject({"type": "snapshot", "id": sid, "status": "booting", "version": 1})
            first.inject({"type": "event", "id": sid, "status": "failed", "version": 2})
            await clock.advance(0.1)
            assert api.single_reads == [sid]
            first.inject_close()
            await clock.advance(0.5)
            assert tasks[0].done()
            with pytest.raises(AuthenticationError):
                tasks[0].result()
            state[0] = "failed"
            later = asyncio.create_task(hub.wait(sid, predicate, timeout=0))
            tasks.append(later)
            await clock.advance(0.2)
            assert len(_subscribed(second)) == 1
            second.inject({"type": "snapshot", "id": sid, "status": "failed", "version": 2})
            await clock.advance(0.2)
            assert later.done()
            with pytest.raises(SandboxTerminalStateError):
                later.result()
            assert len(api.single_reads) == 2
    finally:
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        await hub._close_hub()


@pytest.mark.anyio
async def test_the_final_check_reads_when_its_re_subscribe_cannot_go_out(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # The socket drops just before the final check's mark, and the reconnect
    # hangs (its back-off is short, so the waits are not read in batches
    # meanwhile): the re-subscribe never goes out. Once the silence window
    # (here 2.5 s) has passed since it was queued, the one read runs anyway,
    # inside the budget, unheld. On virtual time.
    clock = _VirtualTime(monkeypatch)
    monkeypatch.setattr(events_module, "_backoff", lambda _attempt: 0.0)
    monkeypatch.setattr(events_module, "final_check_schedule", lambda _budget, *_args: (15.0, 2.5))
    fc = FakeConnector()
    ws = fc.prepare()  # no second socket: the reconnect hangs
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._client_ping_after_s = 1000.0
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    api = _Api(lambda _sid: "running")
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            task = asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=20.0))
            await clock.advance(0.1)
            assert len(_subscribed(ws)) == 1
            ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "booting", "version": 1})
            await clock.advance(14.8)
            ws.inject_close()
            # The mark at 15 s queues the re-subscribe; nothing reads before
            # the window has passed.
            await clock.advance(2.5)
            assert api.batches == []
            await clock.advance(0.2)
            assert task.done()
            assert task.result().state == "started"
            assert len(api.batches) == 1
            assert "wait" not in api.batches[0] and "wait_exact" not in api.batches[0]
            assert api.single_reads == []
    finally:
        task.cancel()
        await asyncio.gather(task, return_exceptions=True)
        await hub._close_hub()


class _AnsweringWS(FakeWS):
    """A socket that answers every subscribed id at once with a booting
    snapshot."""

    def __init__(self) -> None:
        super().__init__()
        self.version = 0

    async def send(self, data: str) -> None:
        await super().send(data)
        frame = json.loads(data)
        if frame.get("type") == "subscribe":
            self.version += 1
            for entry in frame["ids"]:
                self.inject(
                    {"type": "snapshot", "id": entry["id"], "status": "booting", "version": self.version}
                )


@pytest.mark.anyio
async def test_a_re_subscribe_that_went_out_at_the_deadline_starts_no_window(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # The budget is spent when the check looks, though the wait's own timeout
    # (on the loop's clock) has not run yet, and the re-subscribe went out
    # just then: no window starts, so nothing reads outside the budget.
    clock = _VirtualTime(monkeypatch)
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=FakeConnector())
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    loop = asyncio.get_running_loop()
    waiter = events_module._Waiter(
        sandbox_id="abc-region-a", predicate=predicate, future=loop.create_future()
    )
    waiter.deadline_at = clock.now
    sock = events_module._SocketState(key=_region_key("region-a"), region="region-a")
    sock.subscriptions.add("abc-region-a")
    sock.last_sent["abc-region-a"] = clock.now
    hub._sockets = {_region_key("region-a"): sock}
    hub._waiters["abc-region-a"] = [waiter]
    try:
        assert await hub._subscribe_sent(waiter, clock.now - 1.0, clock.now - 0.5) is None
    finally:
        waiter.future.cancel()
        hub._sockets = {}
        hub._waiters.clear()
        await hub._close_hub()


class _EventFirstWS(FakeWS):
    """A socket that answers every subscribed id with a newer event, then the
    older snapshot that answers the subscribe (the stream leaves their order
    open)."""

    def __init__(self, event: Callable[[int], Optional[str]]) -> None:
        super().__init__()
        self.version = 0
        self.subscribes = 0
        self.event = event

    async def send(self, data: str) -> None:
        await super().send(data)
        frame = json.loads(data)
        if frame.get("type") != "subscribe":
            return
        self.subscribes += 1
        status = self.event(self.subscribes)
        self.version += 2 if status else 1
        for entry in frame["ids"]:
            if status:
                self.inject({"type": "event", "id": entry["id"], "status": status, "version": self.version})
                self.inject(
                    {"type": "snapshot", "id": entry["id"], "status": "booting", "version": self.version - 1}
                )
            else:
                self.inject(
                    {"type": "snapshot", "id": entry["id"], "status": "booting", "version": self.version}
                )


@pytest.mark.anyio
@pytest.mark.parametrize(
    ("event", "budget", "reads"),
    [
        # The older snapshot still answers the final check's re-subscribe
        # (the socket replays the newer state it holds, as of that
        # subscribe): nothing is read.
        (lambda _n: "booting", 60.0, 0),
        # A newer terminal event before the older snapshot: the replayed
        # terminal state decides nothing by itself; one read refutes it.
        (lambda n: "failed" if n == 1 else None, 1.0, 1),
    ],
    ids=["final-check", "terminal"],
)
async def test_an_older_snapshot_after_a_newer_event_answers_with_the_newer_state(
    monkeypatch: pytest.MonkeyPatch, event: Callable[[int], Optional[str]], budget: float, reads: int
) -> None:
    clock = _VirtualTime(monkeypatch)
    fc = FakeConnector()
    fc.prepare(_EventFirstWS(event))
    hub = WaitHub(
        _API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True, reconcile_interval=0), connector=fc
    )
    hub._client_ping_after_s = 1000.0
    api = _Api(lambda _sid: "booting")
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            task = asyncio.create_task(hub.wait("abc-region-a", _SHORT_PREDICATE, timeout=budget))
            await clock.advance(budget + 1.0)
            assert isinstance(task.exception(), RequestTimeoutError)
            assert len(api.single_reads) + sum(len(b["ids"][0].split(",")) for b in api.batches) == reads
    finally:
        await hub._close_hub()


class _HeldWS(FakeWS):
    """A socket whose writes after the first subscribe never complete."""

    async def send(self, data: str) -> None:
        if self._sent:
            await asyncio.Event().wait()
        await super().send(data)


@pytest.mark.anyio
async def test_answers_to_a_resubscribe_still_waiting_for_budget_are_handled_as_they_arrive(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # A new socket resubscribes more ids than its subscribe burst (scaled
    # down: frames of 2 ids, burst 2, 1 id/s): its second frame waits 2 s for
    # budget. The answers to the first frame are handled meanwhile, not after
    # the last frame went out. On virtual time.
    clock = _VirtualTime(monkeypatch)
    monkeypatch.setattr(events_module, "_MAX_IDS_PER_FRAME", 2)
    monkeypatch.setattr(events_module, "_SUBSCRIBE_BURST", 2)
    monkeypatch.setattr(events_module, "_SUBSCRIBE_IDS_PER_S", 1)
    fc = FakeConnector()
    ws = fc.prepare(_AnsweringWS())
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._client_ping_after_s = 1000.0
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    api = _Api(lambda _sid: "booting")
    ids = [f"ab{index}-region-a" for index in range(4)]
    tasks: List[asyncio.Task[WaitOutcome]] = []
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            tasks = [asyncio.create_task(hub.wait(sandbox_id, predicate, timeout=30.0)) for sandbox_id in ids]
            await clock.advance(0.5)
            first = _subscribed(ws)
            assert len(first) == 1
            sock = hub._sockets[_region_key("region-a")]
            assert set(first[0]) <= set(sock.answered_at)
            await clock.advance(2.0)
            assert len(_subscribed(ws)) == 2
            assert set(ids) <= set(sock.answered_at)
    finally:
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        await hub._close_hub()


async def _settle_until_idle() -> None:
    """Run the loop until nothing else is ready: a thousand answers queued at
    one instant take as many loop passes to read (one frame a pass, more on
    Python 3.11)."""
    loop = asyncio.get_running_loop()
    for passes in range(100_000):
        await asyncio.sleep(0)
        if passes >= 50 and not loop._ready:  # type: ignore[attr-defined]
            return


class _CountedSet(set):  # type: ignore[type-arg]
    """A set that counts the times it is iterated."""

    iterations = 0

    def __iter__(self):  # type: ignore[no-untyped-def]
        type(self).iterations += 1
        return super().__iter__()


@pytest.mark.anyio
async def test_whether_a_socket_has_waiters_is_known_without_scanning_its_subscriptions(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # A socket with 1,000 waits whose answers resolve them all, frame by
    # frame: each frame and each release asks whether the socket still has a
    # waiter. That answer is a count, kept as waiters and subscriptions
    # change: it never walks the subscriptions (a set many waits just left
    # keeps their dead slots, which made the walk quadratic).
    clock = _VirtualTime(monkeypatch)
    clock._settle = _settle_until_idle  # type: ignore[method-assign]
    fc = FakeConnector()
    ws = fc.prepare()
    hub = WaitHub(
        _API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True, reconcile_interval=0), connector=fc
    )
    hub._client_ping_after_s = 1000.0
    hub._stale_after_min_s = hub._stale_after_s = hub._stale_after_slow_s = 1000.0
    api = _Api(lambda _sid: "booting")
    ids = [f"ab{index}-region-a" for index in range(1000)]
    tasks: List[asyncio.Task[WaitOutcome]] = []
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            tasks = [
                asyncio.create_task(hub.wait(sandbox_id, _SHORT_PREDICATE, timeout=0)) for sandbox_id in ids
            ]
            await clock.advance(0.1)
            sock = hub._sockets[_region_key("region-a")]
            assert hub._has_any_waiter_for(sock)
            sock.subscriptions = _CountedSet(sock.subscriptions)
            _CountedSet.iterations = 0
            for sandbox_id in ids:
                ws.inject({"type": "snapshot", "id": sandbox_id, "status": "running", "version": 1})
            await clock.advance(0.1)
            assert all(task.done() for task in tasks)
            assert not hub._has_any_waiter_for(sock)
            assert _CountedSet.iterations == 0
    finally:
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        await hub._close_hub()


class _ClockedAnsweringWS(_AnsweringWS):
    """An answering socket that records when (on the SDK clock) each frame
    went out."""

    def __init__(self) -> None:
        super().__init__()
        self.at: List[float] = []

    async def send(self, data: str) -> None:
        self.at.append(events_module._clock.monotonic())
        await super().send(data)


def _most_frames_in_a_second(at: List[float]) -> int:
    most, first = 0, 0
    for last, when in enumerate(at):
        while when - at[first] >= 1.0:
            first += 1
        most = max(most, last - first + 1)
    return most


class _VirtualDeadlines:
    """The events module's ``asyncio`` with ``wait_for`` on the virtual
    clock: a wait's budget then runs out on virtual time too, however long
    the test's real loop takes to run a thousand waits."""

    def __init__(self, clock: _VirtualTime) -> None:
        self._clock = clock

    def __getattr__(self, name: str) -> object:
        return getattr(asyncio, name)

    async def wait_for(self, awaitable: asyncio.Future[object], timeout: Optional[float]) -> object:
        future = asyncio.ensure_future(awaitable)
        if timeout is None:
            return await future
        if timeout <= 0:
            # As asyncio.wait_for: no time left times out at once.
            if future.done():
                return future.result()
            return await self._expire(future)
        timer = asyncio.ensure_future(self._clock.sleep(timeout))
        try:
            await asyncio.wait({future, timer}, return_when=asyncio.FIRST_COMPLETED)
        except asyncio.CancelledError:
            # As asyncio.wait_for: the caller's cancellation cancels the
            # awaited operation too, and is raised once it has ended.
            future.cancel()
            with contextlib.suppress(asyncio.CancelledError):
                await future
            raise
        finally:
            timer.cancel()
        if future.done():
            return future.result()
        return await self._expire(future)

    @staticmethod
    async def _expire(future: asyncio.Future[object]) -> object:
        """Cancel the awaited operation at the deadline. As asyncio.wait_for,
        one that swallows its cancellation returns its value (or raises its
        error) instead of the timeout."""
        future.cancel()
        with contextlib.suppress(asyncio.CancelledError):
            await future
        if future.cancelled():
            raise asyncio.TimeoutError
        return future.result()


@pytest.mark.anyio
@pytest.mark.parametrize("timeout", [0.0, -1.0])
async def test_a_virtual_wait_for_with_no_time_left_times_out_at_once(
    monkeypatch: pytest.MonkeyPatch, timeout: float
) -> None:
    # As asyncio.wait_for: no time left times out without waiting for the
    # clock to move, and cancels the pending operation.
    clock = _VirtualTime(monkeypatch)
    inner: asyncio.Future[object] = asyncio.get_running_loop().create_future()
    shim = asyncio.ensure_future(_VirtualDeadlines(clock).wait_for(inner, timeout=timeout))
    # Nothing advances the clock: the shim must end on its own.
    await asyncio.wait({shim}, timeout=5)
    assert shim.done()
    assert isinstance(shim.exception(), asyncio.TimeoutError)
    assert inner.cancelled()
    done: asyncio.Future[object] = asyncio.get_running_loop().create_future()
    done.set_result("value")
    assert await _VirtualDeadlines(clock).wait_for(done, timeout=timeout) == "value"


@pytest.mark.anyio
async def test_a_virtual_wait_for_returns_the_value_of_an_operation_that_swallows_its_cancellation(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # As asyncio.wait_for: an operation that catches its cancellation at the
    # deadline and returns a value gives that value, not a timeout.
    clock = _VirtualTime(monkeypatch)
    started = asyncio.Event()

    async def stubborn() -> str:
        started.set()
        try:
            await asyncio.get_running_loop().create_future()
        except asyncio.CancelledError:
            return "kept"
        return "unreachable"

    outer = asyncio.ensure_future(_VirtualDeadlines(clock).wait_for(stubborn(), timeout=1.0))
    await asyncio.wait_for(started.wait(), 5)
    await clock.advance(2.0)
    assert await asyncio.wait_for(outer, 5) == "kept"


@pytest.mark.anyio
async def test_a_virtual_wait_for_cancelled_by_its_caller_cancels_what_it_awaits(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # As asyncio.wait_for: cancelling the caller cancels the awaited
    # operation, and the cancellation is raised once it has ended.
    clock = _VirtualTime(monkeypatch)
    inner: asyncio.Future[object] = asyncio.get_running_loop().create_future()
    outer = asyncio.ensure_future(_VirtualDeadlines(clock).wait_for(inner, timeout=10.0))
    await clock.advance(1.0)
    outer.cancel()
    with pytest.raises(asyncio.CancelledError):
        await outer
    assert inner.cancelled()


async def _frame_rate_scene(
    monkeypatch: pytest.MonkeyPatch, run: Callable[[WaitHub, _VirtualTime], asyncio.Future[object]]
) -> Tuple[_ClockedAnsweringWS, _Api]:
    clock = _VirtualTime(monkeypatch)
    clock._settle = _settle_until_idle  # type: ignore[method-assign]
    fc = FakeConnector()
    ws = fc.prepare(_ClockedAnsweringWS())
    hub = WaitHub(
        _API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True, reconcile_interval=0), connector=fc
    )
    hub._client_ping_after_s = 1000.0
    api = _Api(lambda _sid: "booting")
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            await run(hub, clock)
    finally:
        await hub._close_hub()
    assert fc.connection_count() == 1
    return ws, api


_SHORT_PREDICATE = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))


@pytest.mark.anyio
async def test_short_final_check_windows_together_keep_the_flush_pace(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # 1,000 waits with a 300 ms budget start together on a healthy socket:
    # their final checks' windows (about 37 ms) are shorter than the flush
    # delay. The flushes they bring forward stay one flush delay apart: a
    # handful of frames, as before short windows flushed early, and none of
    # the server's frame limit. On virtual time.
    async def run(hub: WaitHub, clock: _VirtualTime) -> None:
        tasks = [
            asyncio.create_task(hub.wait(f"ab{index}-region-a", _SHORT_PREDICATE, timeout=0.3))
            for index in range(1000)
        ]
        await clock.advance(1.0)
        await asyncio.gather(*tasks, return_exceptions=True)

    ws, api = await _frame_rate_scene(monkeypatch, run)  # type: ignore[arg-type]
    assert api.batches == [] and api.single_reads == []
    subscribes = [at for at, frame in zip(ws.at, ws.sent_frames()) if frame["type"] == "subscribe"]
    assert len(subscribes) <= 3
    assert sum(len(frame) for frame in _subscribed(ws)) == 2000


@pytest.mark.anyio
async def test_staggered_short_final_check_windows_keep_the_flush_pace(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # 10,000 waits with a 300 ms budget, one a millisecond: the short windows'
    # flushes never come closer than the flush delay, so at most 20 subscribe
    # frames go out in any second (the server allows 100 frames a second).
    async def run(hub: WaitHub, clock: _VirtualTime) -> None:
        tasks = []
        for index in range(10_000):
            tasks.append(asyncio.create_task(hub.wait(f"ab{index}-region-a", _SHORT_PREDICATE, timeout=0.3)))
            await clock.advance(0.001)
        await clock.advance(1.0)
        await asyncio.gather(*tasks, return_exceptions=True)

    ws, api = await _frame_rate_scene(monkeypatch, run)  # type: ignore[arg-type]
    assert api.batches == [] and api.single_reads == []
    subscribes = [at for at, frame in zip(ws.at, ws.sent_frames()) if frame["type"] == "subscribe"]
    assert _most_frames_in_a_second(subscribes) <= 21
    assert _most_frames_in_a_second(ws.at) <= 100


@pytest.mark.anyio
async def test_waits_in_a_loop_with_short_budgets_keep_the_flush_pace(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # 50 tasks each call wait(timeout=0.2) back to back on their own sandbox
    # for 5 s: every final check has a short window. Subscribe frames stay at
    # one flush per flush delay at most.
    async def run(hub: WaitHub, clock: _VirtualTime) -> None:
        stop = [False]

        async def loop_one(sandbox_id: str) -> None:
            while not stop[0]:
                with contextlib.suppress(RequestTimeoutError):
                    await hub.wait(sandbox_id, _SHORT_PREDICATE, timeout=0.2)

        tasks = [asyncio.create_task(loop_one(f"ab{index}-region-a")) for index in range(50)]
        for _ in range(50):
            await clock.advance(0.1)
        stop[0] = True
        await clock.advance(1.0)
        await asyncio.gather(*tasks, return_exceptions=True)

    ws, api = await _frame_rate_scene(monkeypatch, run)  # type: ignore[arg-type]
    assert api.batches == [] and api.single_reads == []
    subscribes = [at for at, frame in zip(ws.at, ws.sent_frames()) if frame["type"] == "subscribe"]
    assert len(subscribes) >= 40
    assert _most_frames_in_a_second(subscribes) <= 21
    assert _most_frames_in_a_second(ws.at) <= 100


@pytest.mark.anyio
@pytest.mark.parametrize("budget", [0.05, 0.2, 0.39, 0.5])
async def test_short_budgets_on_a_healthy_socket_read_nothing(
    monkeypatch: pytest.MonkeyPatch, budget: float
) -> None:
    # The socket answers every subscribe at once; each final check's window
    # is shorter than the subscribe flush delay. Its re-subscribe goes out at
    # once and is answered: nothing is read over HTTP. On virtual time.
    clock = _VirtualTime(monkeypatch)
    fc = FakeConnector()
    fc.prepare(_AnsweringWS())
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    api = _Api(lambda _sid: "booting")
    tasks: List[asyncio.Task[WaitOutcome]] = []
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            tasks = [
                asyncio.create_task(hub.wait(f"ab{index}-region-a", predicate, timeout=budget))
                for index in range(10)
            ]
            await clock.advance(budget + 1.0)
            assert api.batches == []
            assert api.single_reads == []
    finally:
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        await hub._close_hub()


async def _busy_budget_scene(
    monkeypatch: pytest.MonkeyPatch, *, final_check: bool
) -> List[Tuple[float, int]]:
    """The busy-budget scene below; returns its subscribe frames before the
    deadline, as (seconds since the start, ids)."""
    # The socket answers every subscribe at once, but the subscribe budget
    # (scaled down: 150 ids/s, burst 320) and the stale sweep (15 ids a tick)
    # share it with 400 waits' final checks, whose one re-subscribe frame
    # then goes out after their windows. The connection is open: the checks
    # wait for the send, and nothing is read over HTTP. On virtual time,
    # budgets included, with the jitter pinned. With the default constants:
    # - 0 s: the 400 first subscribes take the budget to -80: the frame goes
    #   out at 80 / 150 = 0.533 s and is answered.
    # - 2 s: the sweep's tick re-subscribes 15 ids silent for at least half
    #   their wait's age (1 s): the budget, back at -80 + 300 = 220, is 205.
    # - 3 s: the final checks' marks (budget 4 s, min(15 s, 4 / 4) = 1 s
    #   left; windows of min(10 s, 1 / 2) = 0.5 s) queue all 400 ids, before
    #   the sweep's tick (its sleep was set later), which then skips them.
    # - 3.05 s: the flush takes 400 ids from the full 320: the frame goes out
    #   at 3.05 + 80 / 150 = 3.583 s, after the windows (3.5 s), before the
    #   4 s deadline, and is answered.
    # Without the final check only the sweep re-subscribes: 15 ids at 2 s and
    # 15 at 3 s. The tests assert what the scene is for, not these instants:
    # a harmless change of timing (the sweep's tick, the flush delay, which
    # of the marks and the sweep's tick at 3 s wakes first) moves them.
    # The scene needs the events stream (a caller from another module may
    # run under conftest's events-off default).
    monkeypatch.delenv("DAYTONA_SANDBOX_EVENTS", raising=False)
    clock = _VirtualTime(monkeypatch)
    clock._settle = _settle_until_idle  # type: ignore[method-assign]
    monkeypatch.setattr(events_module, "_jittered", lambda value, fraction=0.0: value)
    monkeypatch.setattr(events_module, "_SUBSCRIBE_IDS_PER_S", 150)
    monkeypatch.setattr(events_module, "_SUBSCRIBE_BURST", 320)
    monkeypatch.setattr(events_module, "_STALE_SWEEP_IDS_PER_S", 15)
    fc = FakeConnector()
    ws = fc.prepare(_ClockedAnsweringWS())
    hub = WaitHub(
        _API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True, reconcile_interval=0), connector=fc
    )
    hub._client_ping_after_s = 1000.0
    if not final_check:
        hub._final_check_reserve_s = 0.0
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    api = _Api(lambda _sid: "booting")
    tasks: List[asyncio.Task[WaitOutcome]] = []
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            tasks = [
                asyncio.create_task(hub.wait(f"ab{index}-region-a", predicate, timeout=4.0))
                for index in range(400)
            ]
            for _ in range(50):
                await clock.advance(0.1)
            assert all(isinstance(task.exception(), RequestTimeoutError) for task in tasks)
            assert api.batches == []
            assert api.single_reads == []
            return [
                (round(at - 1000.0, 3), len(frame["ids"]))
                for at, frame in zip(ws.at, ws.sent_frames())
                if frame["type"] == "subscribe" and at - 1000.0 < 4.0
            ]
    finally:
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        await hub._close_hub()


@pytest.mark.anyio
async def test_a_busy_subscribe_budget_on_a_healthy_socket_reads_nothing(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # Every final check re-subscribed, in one frame of all 400 ids sent after
    # the windows (3.5 s) and before the deadline (4 s); every other frame
    # after the first subscribes is the sweep's (at most 15 ids); nothing was
    # read (the scene asserts it).
    first, *later = await _busy_budget_scene(monkeypatch, final_check=True)
    assert first[1] == 400
    final = [(at, ids) for at, ids in later if ids == 400]
    assert len(final) == 1, later
    assert 3.5 <= final[0][0] < 4.0, later
    assert all(ids <= 15 for at, ids in later if ids != 400), later


@pytest.mark.anyio
async def test_the_busy_budget_scene_without_the_final_check_sends_only_the_sweep(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # The control for the test above: with the final check off, only the
    # sweep re-subscribes after the first subscribes, so the 400-id frame
    # there is the final checks'.
    first, *later = await _busy_budget_scene(monkeypatch, final_check=False)
    assert first[1] == 400
    assert later, "the sweep re-subscribed nothing"
    assert all(ids <= 15 for _at, ids in later), later


@pytest.mark.anyio
async def test_a_connection_that_closes_after_the_window_with_the_re_subscribe_unsent_reads_once(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # The final check queues its re-subscribe at 15 s, but its write is held
    # (back-pressure), so it is still unsent when its 2.5 s window ends: the
    # connection is open, so nothing reads then. At 18.5 s the connection
    # closes and the reconnect hangs: the re-subscribe can no longer go out,
    # and the one read runs then. On virtual time.
    clock = _VirtualTime(monkeypatch)
    monkeypatch.setattr(events_module, "_backoff", lambda _attempt: 0.0)
    monkeypatch.setattr(events_module, "final_check_schedule", lambda _budget, *_args: (15.0, 2.5))
    fc = FakeConnector()
    ws = fc.prepare(_HeldWS())  # no second socket: the reconnect hangs
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._client_ping_after_s = 1000.0
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    api = _Api(lambda _sid: "running")
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            task = asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=30.0))
            await clock.advance(0.1)
            assert len(_subscribed(ws)) == 1
            ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "booting", "version": 1})
            await clock.advance(14.8)
            # The window ends at 17.5 s with the re-subscribe still queued.
            await clock.advance(3.0)
            assert api.batches == []
            assert len(_subscribed(ws)) == 1
            ws.inject_close()
            await clock.advance(0.2)
            assert task.done()
            assert task.result().state == "started"
            assert len(api.batches) == 1
            assert api.single_reads == []
    finally:
        task.cancel()
        await asyncio.gather(task, return_exceptions=True)
        await hub._close_hub()


@pytest.mark.anyio
@pytest.mark.parametrize("answered_after_restart", [True, False])
async def test_a_final_check_whose_id_moves_starts_over_on_the_new_socket(
    answered_after_restart: bool,
) -> None:
    # The id moves to another socket during the silence window, where an
    # answer from before the move (that socket's own subscribe) is recorded.
    # It answers none of this wait's requests: the check re-subscribes on the
    # new socket, and only an answer to that re-subscribe skips the read.
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=FakeConnector())
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    loop = asyncio.get_running_loop()
    old = events_module._SocketState(key=_learned_key("old"), region="region-a")
    new = events_module._SocketState(key=_learned_key("new"), region="region-a")
    old.subscriptions.add("abc-region-a")
    waiter = events_module._Waiter(
        sandbox_id="abc-region-a", predicate=predicate, future=loop.create_future()
    )
    waiter.read_query = lambda: None
    hub._waiters["abc-region-a"] = [waiter]
    hub._sockets = {_learned_key("old"): old}
    reads: List[bool] = []
    sent_on: List[events_module._SocketKey] = []

    def sent_at_once(
        sock: events_module._SocketState, ids: List[str], *, within: Optional[float] = None
    ) -> None:
        sent_on.append(sock.key)
        for sandbox_id in ids:
            sock.last_sent[sandbox_id] = events_module._clock.monotonic()
        if sock is new and answered_after_restart:
            # The new socket answers the restarted re-subscribe.
            loop.call_later(
                0.01, lambda: new.answered_at.__setitem__("abc-region-a", sock.last_sent["abc-region-a"])
            )

    hub._enqueue_subscribe_ids = sent_at_once  # type: ignore[method-assign]
    hub._read_waiter = lambda _waiter, *, once=False: reads.append(once)  # type: ignore[method-assign]

    async def move() -> None:
        await asyncio.sleep(0.02)
        hub._sockets = {_learned_key("new"): new}
        new.subscriptions.add("abc-region-a")
        new.answered_at["abc-region-a"] = events_module._clock.monotonic()

    try:
        mover = asyncio.create_task(move())
        await asyncio.wait_for(hub._final_check(waiter, events_module._clock.monotonic(), 0.1), timeout=2)
        await mover
        assert sent_on == [_learned_key("old"), _learned_key("new")]
        assert reads == ([] if answered_after_restart else [True])
    finally:
        hub._waiters.clear()
        waiter.future.cancel()
        await hub._close_hub()


@pytest.mark.anyio
async def test_batched_reads_go_on_until_a_new_socket_sends_its_first_frame(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # A refused mint moved the wait to the batched reads; the next socket
    # opens but says nothing yet: the reads go on until its first frame.
    monkeypatch.setattr(events_module, "_backoff", lambda _attempt: 0.0)
    # The next mint is further away than the (scaled) batch minimum interval,
    # so the wait reads in batches meanwhile.
    monkeypatch.setattr(events_module, "retry_after_seconds", lambda _error: 0.2)
    fc = FakeConnector()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._batch_min_interval_s = 0.05
    hub._batch_max_interval_s = 0.05
    hub._final_check_reserve_s = 0
    mints = [0]

    def mint(_request: httpx.Request) -> httpx.Response:
        mints[0] += 1
        if mints[0] == 1:
            return httpx.Response(429, json={"code": "RATE_LIMITED", "message": "x"})
        return _ticket()

    ws = fc.prepare()
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    batches = [0]

    def on_batch(_request: httpx.Request) -> httpx.Response:
        batches[0] += 1
        return httpx.Response(200, json={"sandboxes": [_sandbox_detail_payload("abc-region-a", "booting")]})

    try:
        with respx.mock(assert_all_called=False) as router:
            router.post(url__regex=r"/events/[^/]+/ticket$").mock(side_effect=mint)
            router.get(f"{_API_URL}/sandboxes/batch-wait").mock(side_effect=on_batch)
            task = asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=10))
            await _until(lambda: len(_subscribed(ws)) == 1)
            seen = batches[0]
            await asyncio.sleep(0.3)
            assert batches[0] >= seen + 2, "the reads go on while the socket is silent"
            ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "booting", "version": 1})
            await asyncio.sleep(0.1)
            settled = batches[0]
            await asyncio.sleep(0.3)
            assert batches[0] <= settled + 1
            ws.inject({"type": "event", "id": "abc-region-a", "status": "running", "version": 2})
            await asyncio.wait_for(task, timeout=2)
    finally:
        await hub._close_hub()


@pytest.mark.anyio
async def test_each_new_socket_starts_with_the_full_subscribe_burst() -> None:
    fc = FakeConnector()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._final_check_reserve_s = 0
    first = fc.prepare()
    second = fc.prepare()
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    try:
        with respx.mock(assert_all_called=False) as router:
            router.post(url__regex=r"/events/[^/]+/ticket$").mock(return_value=_ticket())
            task = asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=10))
            await _until(lambda: len(_subscribed(first)) == 1)
            sock = next(iter(hub._sockets.values()))
            sock.subscribe_tokens = -5_000.0  # spent by an earlier burst
            first.inject_close()
            await _until(lambda: len(_subscribed(second)) == 1, timeout=2)
            assert sock.subscribe_tokens > 30_000
            second.inject({"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 1})
            await asyncio.wait_for(task, timeout=2)
    finally:
        await hub._close_hub()


@pytest.mark.anyio
async def test_an_unsubscribe_does_not_overtake_a_subscribe_waiting_for_budget() -> None:
    fc = FakeConnector()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    ws = FakeWS()
    sock = events_module._SocketState(key=_region_key("region-a"), region="region-a")
    sock.ws = ws  # type: ignore[assignment]
    sock.subscribe_tokens = -800.0  # about 100 ms of budget owed
    sock.subscribe_tokens_at = events_module._clock.monotonic()
    sock.subscriptions.add("abc-region-a")
    try:
        subscribe = asyncio.create_task(hub._send_subscribe_ids(sock, ["abc-region-a"]))
        await asyncio.sleep(0)
        await hub._send_unsubscribe_ids(sock, ["abc-region-a"])
        await subscribe
        assert [frame["type"] for frame in ws.sent_frames()] == ["subscribe", "unsubscribe"]
    finally:
        await hub._close_hub()


@pytest.mark.anyio
async def test_a_reconnect_waits_out_the_whole_retry_hint(monkeypatch: pytest.MonkeyPatch) -> None:
    # Only the backoff is capped: a server hint longer than the cap is kept.
    pauses: List[float] = []

    async def no_sleep(delay: float) -> None:
        pauses.append(delay)

    monkeypatch.setattr(events_module, "_sleep", no_sleep)
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=FakeConnector())
    sock = events_module._SocketState(key=_region_key("region-a"), region="region-a")
    try:
        await hub._after_failure(sock, retry_after=120.0)
        assert pauses == [120.0]
    finally:
        await hub._close_hub()


# ---------------------------------------------------------------------------
# Review round 3: the batch interval's floor, items naming no id, batched read
# failures, a closed client during the macOS read after the target.
# ---------------------------------------------------------------------------


@pytest.mark.anyio
async def test_no_two_rounds_of_a_batch_start_closer_than_the_minimum_interval(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # The draw that shortened the interval most under the old ±10%: the
    # minimum stays a floor. Measured where the SDK times its rounds: the
    # moment each request goes out (its ``on_send``), on the SDK's clock. A
    # stamp taken in the mock's handler would add the variable delay between
    # the send and the handler to each gap.
    monkeypatch.setattr(events_module.random, "uniform", lambda low, _high: low)
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=False))
    hub._batch_min_interval_s = hub._batch_max_interval_s = 0.2
    sends: List[float] = []

    class StampedSends:
        """The hub's own transport, stamping each request as it goes out."""

        async def send(self, spec: RequestSpec) -> object:
            sdk_on_send = spec.on_send

            def on_send() -> None:
                sends.append(events_module._clock.monotonic())
                if sdk_on_send is not None:
                    sdk_on_send()

            return await hub._api.send(dataclasses.replace(spec, on_send=on_send))

    def on_batch(request: httpx.Request) -> httpx.Response:
        ids = parse_qs(urlsplit(str(request.url)).query)["ids"][0].split(",")
        return httpx.Response(200, json={"sandboxes": [_sandbox_detail_payload(i, "booting") for i in ids]})

    predicate = _TargetPredicate(
        states=frozenset({"started", "stopped"}), terminal_states=frozenset({"error"})
    )
    try:
        with respx.mock(assert_all_called=False) as router:
            router.get(f"{_API_URL}/sandboxes/batch-wait").mock(side_effect=on_batch)
            with pytest.raises(RequestTimeoutError):
                await hub.wait("abc-region-a", predicate, timeout=1.2, reader=StampedSends())
        gaps = [later - earlier for earlier, later in itertools.pairwise(sends)]
        assert len(gaps) >= 3
        # Both instants are taken on the SDK's clock as the request goes out:
        # 2 ms covers the event loop's own timer granularity.
        assert min(gaps) >= 0.2 - 0.002
    finally:
        await hub._close_hub()


@pytest.mark.anyio
async def test_a_batch_round_is_timed_from_when_its_request_goes_out(monkeypatch: pytest.MonkeyPatch) -> None:
    # The first round's request leaves 80 ms after it was scheduled (resolving
    # its credential, say); later ones leave at once. Rounds are spaced from
    # when each request went out, so the second is still sent no sooner than
    # the minimum interval after the first.
    monkeypatch.setattr(events_module.random, "uniform", lambda low, _high: low)
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=False))
    hub._batch_min_interval_s = hub._batch_max_interval_s = 0.2
    loop = asyncio.get_running_loop()
    sends: List[float] = []

    class SlowFirstSend:
        async def send(self, spec: RequestSpec) -> object:
            if not sends:
                await asyncio.sleep(0.08)
            sends.append(loop.time())
            if spec.on_send is not None:
                spec.on_send()
            ids = str(spec.params["ids"]).split(",")
            return {"sandboxes": [_sandbox_detail_payload(i, "booting") for i in ids]}

    predicate = _TargetPredicate(
        states=frozenset({"started", "stopped"}), terminal_states=frozenset({"error"})
    )
    try:
        with pytest.raises(RequestTimeoutError):
            await hub.wait("abc-region-a", predicate, timeout=0.9, reader=SlowFirstSend())
        gaps = [later - earlier for earlier, later in itertools.pairwise(sends)]
        assert len(gaps) >= 2
        # Both instants are taken on the same clock as the request goes out:
        # 2 ms covers the event loop's own timer granularity.
        assert min(gaps) >= 0.2 - 0.002
    finally:
        await hub._close_hub()


@pytest.mark.anyio
async def test_an_item_naming_no_id_is_skipped_and_decides_nothing() -> None:
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=False))
    hub._batch_min_interval_s = hub._batch_max_interval_s = 0.05
    rounds = [0]

    def on_batch(_request: httpx.Request) -> httpx.Response:
        rounds[0] += 1
        if rounds[0] == 1:
            nameless = {k: v for k, v in _sandbox_detail_payload("x", "running").items() if k != "id"}
            return httpx.Response(
                200, json={"sandboxes": [nameless, _sandbox_detail_payload("good-region-a", "running")]}
            )
        return httpx.Response(200, json={"sandboxes": [_sandbox_detail_payload("other-region-a", "running")]})

    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    try:
        with respx.mock(assert_all_called=False) as router:
            router.get(f"{_API_URL}/sandboxes/batch-wait").mock(side_effect=on_batch)
            results = await asyncio.gather(
                hub.wait("good-region-a", predicate, timeout=5),
                hub.wait("other-region-a", predicate, timeout=5),
            )
        # The named item decided its wait; the other id was unknown (not
        # missing) in that round, and read again.
        assert [result.state for result in results] == ["started", "started"]
        assert rounds[0] == 2
    finally:
        await hub._close_hub()


@pytest.mark.anyio
@pytest.mark.parametrize(
    ("status", "code", "ends"),
    [
        (503, "SERVICE_UNAVAILABLE", False),
        # Every 429 from batch-wait is transient, whatever its code.
        (429, "LIMIT_EXCEEDED", False),
        (400, "BAD_REQUEST", True),
        (501, "WORKLOAD_PLANE_ELSEWHERE", True),
    ],
)
async def test_a_failed_batch_request_is_retried_only_when_transient(
    status: int, code: str, ends: bool
) -> None:
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=False))
    hub._batch_min_interval_s = hub._batch_max_interval_s = 0.02
    rounds = [0]

    def on_batch(request: httpx.Request) -> httpx.Response:
        rounds[0] += 1
        if rounds[0] == 1:
            return httpx.Response(status, json={"code": code, "message": "refused"})
        ids = parse_qs(urlsplit(str(request.url)).query)["ids"][0].split(",")
        return httpx.Response(200, json={"sandboxes": [_sandbox_detail_payload(i, "running") for i in ids]})

    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    try:
        with respx.mock(assert_all_called=False) as router:
            router.get(f"{_API_URL}/sandboxes/batch-wait").mock(side_effect=on_batch)
            if ends:
                with pytest.raises(Exception) as raised:
                    await hub.wait("abc-region-a", predicate, timeout=5)
                assert getattr(raised.value, "code", None) == code
                assert not isinstance(raised.value, NotFoundError)
                assert rounds[0] == 1
            else:
                outcome = await hub.wait("abc-region-a", predicate, timeout=5)
                assert outcome.state == "started"
                assert rounds[0] == 2
    finally:
        await hub._close_hub()


@pytest.mark.anyio
async def test_a_mint_501_then_a_batch_501_ends_the_wait_at_once(monkeypatch: pytest.MonkeyPatch) -> None:
    fc = FakeConnector()
    client = _client(monkeypatch, fc)
    elsewhere = {"code": "WORKLOAD_PLANE_ELSEWHERE", "message": "elsewhere"}
    batches = [0]

    def on_batch(_request: httpx.Request) -> httpx.Response:
        batches[0] += 1
        return httpx.Response(501, json=elsewhere)

    try:
        with respx.mock(assert_all_called=False) as router:
            router.post(url__regex=r"/events/[^/]+/ticket$").mock(
                return_value=httpx.Response(501, json=elsewhere)
            )
            router.get(f"{_API_URL}/sandboxes/batch-wait").mock(side_effect=on_batch)
            sandbox = lazy_sandbox(client, "abc-region-a")
            with pytest.raises(Exception) as raised:
                await asyncio.wait_for(sandbox.wait(timeout=10.0), timeout=5)
        assert getattr(raised.value, "code", None) == "WORKLOAD_PLANE_ELSEWHERE"
        assert batches[0] == 1
    finally:
        await client.close()


@pytest.mark.anyio
async def test_an_id_with_a_lone_surrogate_is_a_bad_request_before_any_request() -> None:
    # A surrogate code point has no UTF-8 form: no request can carry the id.
    # The wait refuses it with the SDK's BadRequestError, not an encoding
    # error.
    fc = FakeConnector()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    try:
        with pytest.raises(BadRequestError) as raised:
            await hub.wait("ab\ud800c", predicate, timeout=5)
        assert "surrogate" in str(raised.value)
        with pytest.raises(BadRequestError):
            events_module.refuse_unreadable_id("ab\udfffc")
        assert fc.connection_count() == 0
    finally:
        await hub._close_hub()


@pytest.mark.anyio
async def test_an_id_too_long_for_any_request_fails_before_a_subscribe() -> None:
    fc = FakeConnector()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    try:
        with pytest.raises(Exception) as raised:
            await hub.wait("x" * 70_000, predicate, timeout=5)
        assert getattr(raised.value, "code", None) == "BAD_REQUEST"
        assert fc.connection_count() == 0
        assert hub._sockets == {}
    finally:
        await hub._close_hub()


# ---------------------------------------------------------------------------
# Review round 4: a per-id LIMIT carries no order, waits read while the next
# connect is far away.
# ---------------------------------------------------------------------------


@pytest.mark.anyio
async def test_a_per_id_limit_does_not_let_an_older_snapshot_confirm_a_newer_subscribe() -> None:
    # Subscribe #1 goes out; an event makes the hub hold `running`. A restart
    # step's held target re-subscribes (#2). The server refuses #2 with a
    # LIMIT before #1's queued snapshot: that snapshot predates the step and
    # must not confirm it.
    fc = FakeConnector()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._final_check_reserve_s = 0
    ws = fc.prepare()
    keeper = _TargetPredicate(states=frozenset({"stopped"}), terminal_states=frozenset())
    started = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    try:
        with respx.mock(assert_all_called=False) as router:
            router.post(url__regex=r"/events/[^/]+/ticket$").mock(return_value=_ticket())
            background = asyncio.create_task(hub.wait("abc-region-a", keeper, timeout=10))
            await _until(lambda: len(_subscribed(ws)) == 1)
            ws.inject({"type": "event", "id": "abc-region-a", "status": "running", "version": 1})
            await asyncio.sleep(0.05)
            step = asyncio.create_task(hub.wait("abc-region-a", started, timeout=10, confirm_held=True))
            await _until(lambda: len(_subscribed(ws)) == 2)
            ws.inject({"type": "error", "id": "abc-region-a", "code": "LIMIT"})
            ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 1})
            await asyncio.sleep(0.2)
            assert not step.done()
            step.cancel()
            background.cancel()
            for task in (step, background):
                with contextlib.suppress(asyncio.CancelledError):
                    await task
    finally:
        await hub._close_hub()


@pytest.mark.anyio
async def test_a_restart_step_is_not_decided_by_a_snapshot_already_on_its_way(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # The hub holds `running`; another re-subscribe of the id is outstanding
    # (its snapshot hides the held state) when a restart step registers. That
    # subscribe's snapshot predates the step and must not confirm it: the
    # step re-subscribes, and only the answer to that decides. On virtual
    # time, so the send times are distinct whatever the runner's speed.
    clock = _VirtualTime(monkeypatch)
    fc = FakeConnector()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._final_check_reserve_s = 0
    ws = fc.prepare()
    keeper = _TargetPredicate(states=frozenset({"paused"}), terminal_states=frozenset())
    started = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    tasks: List[asyncio.Task[WaitOutcome]] = []
    try:
        with respx.mock(assert_all_called=False) as router:
            router.post(url__regex=r"/events/[^/]+/ticket$").mock(return_value=_ticket())
            tasks.append(asyncio.create_task(hub.wait("abc-region-a", keeper, timeout=0)))
            await clock.advance(0.1)
            assert len(_subscribed(ws)) == 1
            ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 1})
            await clock.advance(0.1)
            sock = next(iter(hub._sockets.values()))
            await hub._send_subscribe_ids(sock, ["abc-region-a"])
            assert "abc-region-a" in sock.snapshot_pending
            await clock.advance(0.1)
            step = asyncio.create_task(hub.wait("abc-region-a", started, timeout=0, confirm_held=True))
            tasks.append(step)
            await clock.advance(0.1)
            # The earlier subscribe's snapshot arrives after the step began.
            ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 1})
            await clock.advance(0.1)
            assert not step.done()
            # The step re-subscribed; the answer to that decides.
            assert len(_subscribed(ws)) == 3
            ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 1})
            await clock.advance(0.1)
            assert step.done() and step.result().state == "started"
    finally:
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        await hub._close_hub()


@pytest.mark.anyio
@pytest.mark.parametrize("retry_after", [30, 2])
async def test_waits_read_in_batches_while_the_next_connect_is_far_away(
    monkeypatch: pytest.MonkeyPatch, retry_after: int
) -> None:
    # The mint answers 503 with a retry hint: the next connect is more than
    # the batch minimum interval away, so the wait is read in batches at once
    # (on virtual time, with the hint's lengthening pinned to none). Once a
    # socket opens, its first frame stops the reads.
    clock = _VirtualTime(monkeypatch)
    monkeypatch.setattr(events_module.random, "uniform", lambda low, _high: low)
    fc = FakeConnector()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._final_check_reserve_s = 0
    ws = _ClockedWS()
    fc.prepare(ws)
    mints = [0]

    def mint() -> httpx.Response:
        mints[0] += 1
        if mints[0] == 1:
            return httpx.Response(
                503,
                json={"code": "SERVICE_UNAVAILABLE", "message": "busy"},
                headers={"Retry-After": str(retry_after)},
            )
        return _ticket()

    api = _Api(lambda _sid: "booting")
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    began = clock.now
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, mint)
            task = asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=60))
            await _advance_until(clock, lambda: len(api.batches) >= 1)
            # The first read goes out when the mint is refused, at once.
            assert clock.now == began
            assert not _subscribed(ws)
            if retry_after == 2:
                await _advance_until(clock, lambda: len(_subscribed(ws)) == 1)
                # The socket subscribes once the hint (2 s) has passed.
                assert ws.first("subscribe") - began == pytest.approx(2.0)
                ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "booting", "version": 1})
                await clock.advance(0.05)
                after_frame = len(api.batches)
                await clock.advance(2.5)
                assert len(api.batches) == after_frame
            task.cancel()
            with contextlib.suppress(asyncio.CancelledError):
                await task
    finally:
        await hub._close_hub()


@pytest.mark.anyio
async def test_a_sandbox_without_a_region_tag_learns_its_regions_endpoint() -> None:
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=FakeConnector())
    bare = "0b8e4a8e-5d0c-4c8a-9f3e-2d1c0b9a8e7f"
    try:
        hub.learn(bare, "endpoint-b", region_hint="region-a")
        # A wait on it, and on a tagged id of its region, rides that endpoint.
        assert hub._socket_key_for(bare, "region-a") == (_learned_key("endpoint-b"), "region-a")
        assert hub._socket_key_for("sbx-region-a") == (_learned_key("endpoint-b"), "region-a")
        # An id with no tag and no known region learns nothing.
        hub.learn("0b8e4a8e-5d0c-4c8a-9f3e-2d1c0b9a8e70", "endpoint-c")
        assert hub._socket_key_for("0b8e4a8e-5d0c-4c8a-9f3e-2d1c0b9a8e70") == (_region_key("_"), "_")
    finally:
        await hub._close_hub()


@pytest.mark.anyio
async def test_a_batch_answer_after_the_deadline_does_not_settle_the_wait(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # The answer is dispatched once the budget is spent (the SDK clock moved
    # past the deadline while the request was out): the timeout decides.
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=False))
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    real = events_module._clock.monotonic
    skew = [0.0]
    monkeypatch.setattr(events_module._clock, "monotonic", lambda: real() + skew[0])

    def on_batch(_request: httpx.Request) -> httpx.Response:
        skew[0] = 10.0
        return httpx.Response(200, json={"sandboxes": [_sandbox_detail_payload("abc-region-a", "running")]})

    try:
        with respx.mock(assert_all_called=False) as router:
            router.get(f"{_API_URL}/sandboxes/batch-wait").mock(side_effect=on_batch)
            with pytest.raises(RequestTimeoutError):
                await hub.wait("abc-region-a", predicate, timeout=0.5)
    finally:
        await hub._close_hub()


@pytest.mark.anyio
@pytest.mark.parametrize("kind", ["unsubscribe", "subscribe"])
async def test_a_send_queued_for_a_closed_connection_is_not_sent_on_its_replacement(kind: str) -> None:
    # A send waits for the socket's send lock while the connection drops and
    # a replacement opens: sent there, an old unsubscribe would remove the
    # replacement's own subscription. It is dropped instead.
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=FakeConnector())
    sock = hub._ensure_socket(_region_key("region-a"), "region-a")
    old, replacement = FakeWS(), FakeWS()
    sock.ws = old  # type: ignore[assignment]
    send = hub._send_unsubscribe_ids if kind == "unsubscribe" else hub._send_subscribe_ids
    try:
        async with sock.send_lock:
            task = asyncio.create_task(send(sock, ["abc-region-a"]))
            await asyncio.sleep(0)
            sock.ws = replacement  # type: ignore[assignment]
        await asyncio.wait_for(task, timeout=2)
        assert replacement.sent_frames() == []
        assert old.sent_frames() == []
    finally:
        sock.ws = None
        await hub._close_hub()


# ---------------------------------------------------------------------------
# Review round 5: ids of another kind, refuted reports the platform commits
# later, a confirming read through a closed client.
# ---------------------------------------------------------------------------


@pytest.mark.anyio
async def test_an_id_of_another_kind_fails_alone_and_never_poisons_a_batch() -> None:
    # The API refuses a whole batch-wait with 400 when one token is a
    # well-formed id of another kind: that wait fails up front instead, and
    # the 199 untagged sandbox ids it would have shared a batch with resolve.
    import uuid

    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=False))
    volume = "vol_" + _base58(uuid.uuid4().bytes)
    ids = [str(uuid.uuid4()) for _ in range(199)]
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))

    def on_batch(request: httpx.Request) -> httpx.Response:
        asked = parse_qs(urlsplit(str(request.url)).query)["ids"][0].split(",")
        if any(sandbox_id.startswith("vol_") for sandbox_id in asked):
            return httpx.Response(
                400, json={"code": "BAD_REQUEST", "message": "a volume id is not a sandbox id"}
            )
        return httpx.Response(200, json={"sandboxes": [_sandbox_detail_payload(i, "running") for i in asked]})

    try:
        with respx.mock(assert_all_called=False) as router:
            batch = router.get(f"{_API_URL}/sandboxes/batch-wait").mock(side_effect=on_batch)
            results = await asyncio.gather(
                *(hub.wait(sandbox_id, predicate, timeout=10) for sandbox_id in [*ids, volume]),
                return_exceptions=True,
            )
        assert all(not isinstance(result, BaseException) for result in results[:-1])
        error = results[-1]
        assert getattr(error, "code", None) == "BAD_REQUEST" and "volume" in str(error)
        assert all("vol_" not in str(call.request.url) for call in batch.calls)
    finally:
        await hub._close_hub()


@pytest.mark.anyio
async def test_every_lifecycle_call_refuses_an_unreadable_id_before_any_request(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    import uuid

    client = _client(monkeypatch, FakeConnector())
    try:
        for sandbox_id in ("vol_" + _base58(uuid.uuid4().bytes), "x" * 11000):
            with respx.mock(assert_all_called=False) as router:
                anything = router.route().mock(return_value=httpx.Response(500))
                for call in (
                    client.start,
                    client.stop,
                    client.pause,
                    client.resume,
                    client.restart,
                    client.delete,
                ):
                    with pytest.raises(BadRequestError):
                        await call(sandbox_id, timeout=5)
                # A fork too, before it reads its source (with and without a
                # wait, its class known or not).
                for sandbox_class in (None, "linux"):
                    handle = lazy_sandbox(client, sandbox_id)
                    if sandbox_class is not None:
                        handle._update(sandbox_class=sandbox_class)
                    for wait_seconds in (5, 0):
                        with pytest.raises(BadRequestError):
                            await handle.fork(wait_seconds=wait_seconds)
                assert anything.calls.call_count == 0
    finally:
        await client.close()


def test_only_well_formed_ids_of_another_kind_are_refused() -> None:
    import uuid

    body = _base58(uuid.uuid4().bytes)
    assert events_module.other_kind("vol_" + body) == "volume"
    assert events_module.other_kind(f"snap_{body}-region-a") == "snapshot"
    assert events_module.other_kind("img_" + body) == "image"
    assert events_module.other_kind("fn_" + body) == "function"
    # A separator with no region tag after it is no well-formed id.
    for sandbox_id in (
        f"sbx_{body}",
        body,
        "vol_short",
        "volume-region-a",
        str(uuid.uuid4()),
        f"vol_{body}-",
    ):
        assert events_module.other_kind(sandbox_id) is None


@pytest.mark.anyio
async def test_a_confirming_read_through_a_closed_client_fails_only_that_clients_waits() -> None:
    # Two clients share the hub. The confirming read goes through the first
    # wait's client, which is closed: only its wait fails; the other wait's
    # report is read through its own client.
    fc = FakeConnector()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._final_check_reserve_s = 0
    ws = fc.prepare()
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))

    class Closed:
        async def send(self, spec: RequestSpec) -> object:
            raise ClientClosedError()

    class Open:
        reads = 0

        async def send(self, spec: RequestSpec) -> object:
            Open.reads += 1
            assert spec.method == "GET" and spec.path == "/sandboxes/abc-region-a"
            return _sandbox_detail_payload("abc-region-a", "failed")

    try:
        with respx.mock(assert_all_called=False) as router:
            router.post(url__regex=r"/events/[^/]+/ticket$").mock(return_value=_ticket())
            closed = asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=10, reader=Closed()))
            await _until(lambda: len(_subscribed(ws)) == 1)
            other = asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=10, reader=Open()))
            await asyncio.sleep(0.05)
            ws.inject({"type": "event", "id": "abc-region-a", "status": "failed", "version": 2})
            with pytest.raises(ClientClosedError):
                await asyncio.wait_for(closed, timeout=2)
            with pytest.raises(SandboxTerminalStateError):
                await asyncio.wait_for(other, timeout=2)
        assert Open.reads == 1
    finally:
        await hub._close_hub()


@pytest.mark.anyio
async def test_the_confirming_read_rebinds_the_handle_to_a_new_toolbox_url(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # A plain read carries the toolbox URL (batch items do not): when the
    # confirming read reports a new one (a relocation), the handle adopts it.
    fc = FakeConnector()
    client = _client(monkeypatch, fc)
    ws = fc.prepare()
    try:
        with respx.mock(assert_all_called=False) as router:
            router.post(url__regex=r"/events/[^/]+/ticket$").mock(return_value=_ticket())
            router.get(f"{_API_URL}/sandboxes/abc-region-a").mock(
                return_value=httpx.Response(
                    200,
                    json=_sandbox_detail_payload(
                        "abc-region-a", "running", toolbox_proxy_url="https://toolbox-new.test"
                    ),
                )
            )
            sandbox = lazy_sandbox(client, "abc-region-a")
            sandbox._toolbox_proxy_url = "https://toolbox-old.test"
            task = asyncio.create_task(sandbox.wait(timeout=10.0))
            await _until(lambda: len(_subscribed(ws)) == 1)
            ws.inject({"type": "event", "id": "abc-region-a", "status": "failed", "version": 2})
            await asyncio.wait_for(task, timeout=5)
        assert sandbox.state == "started"
        adopted = urlsplit(sandbox._toolbox_proxy_url)
        assert (adopted.scheme, adopted.hostname) == ("https", "toolbox-new.test")
    finally:
        await client.close()


@pytest.mark.anyio
@pytest.mark.parametrize(
    ("sent", "expected"), [("absent", "an earlier failure"), (None, None), ("disk full", "disk full")]
)
async def test_a_batch_items_error_follows_presence(
    monkeypatch: pytest.MonkeyPatch, sent: object, expected: object
) -> None:
    # Carried (a string or null), `error` replaces the handle's, so a null
    # clears a stale one; omitted, it keeps the handle's.
    monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "0")
    client = _client(monkeypatch, FakeConnector())
    item = _sandbox_detail_payload("abc-region-a", "running")
    item.pop("error", None)
    if sent != "absent":
        item["error"] = sent
    try:
        with respx.mock(assert_all_called=False) as router:
            router.get(f"{_API_URL}/sandboxes/batch-wait").mock(
                return_value=httpx.Response(200, json={"sandboxes": [item]})
            )
            sandbox = lazy_sandbox(client, "abc-region-a")
            sandbox._update(error="an earlier failure")
            await asyncio.wait_for(sandbox.wait(timeout=10.0), timeout=5)
        assert sandbox.error == expected
    finally:
        await client.close()


@pytest.mark.anyio
async def test_a_subscribe_send_time_is_recorded_once_the_frame_is_written() -> None:
    # A write that waits (back-pressure) must not start a final check's
    # silence window before the re-subscribe went out.
    class SlowWS(FakeWS):
        async def send(self, data: str) -> None:
            await asyncio.sleep(0.2)
            await super().send(data)

    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=FakeConnector())
    sock = hub._ensure_socket(_region_key("region-a"), "region-a")
    sock.ws = SlowWS()  # type: ignore[assignment]
    sock.subscriptions.add("abc-region-a")
    try:
        began = events_module._clock.monotonic()
        task = asyncio.create_task(hub._send_subscribe_ids(sock, ["abc-region-a"]))
        await asyncio.sleep(0.1)
        assert "abc-region-a" not in sock.last_sent
        assert "abc-region-a" not in sock.sent_at
        await asyncio.wait_for(task, timeout=2)
        assert sock.last_sent["abc-region-a"] >= began + 0.2
    finally:
        sock.ws = None
        await hub._close_hub()


class _UpgradeRefused(Exception):
    """A handshake the server answered with 429, as the websockets client
    reports it (``exc.response.status_code`` and its headers)."""

    def __init__(self, retry_after: str) -> None:
        super().__init__("server rejected WebSocket connection: HTTP 429")
        self.response = types.SimpleNamespace(status_code=429, headers={"Retry-After": retry_after})


@pytest.mark.anyio
async def test_an_upgrade_refused_with_429_is_a_refused_mint_and_the_back_off_resets_only_on_open(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # Every mint succeeds; the first two upgrades answer 429 (the socket cap,
    # claimed at the upgrade). They count as refused mints, not failed
    # connects, so the count grows across the successful mints; it resets
    # only once a socket opens.
    pauses: List[float] = []

    def pause(retry_after: float, refusals: int) -> float:
        pauses.append(retry_after)
        return 0.001

    monkeypatch.setattr(events_module, "_mint_refused_pause", pause)
    seen: List[int] = []
    fc = FakeConnector()
    ws = fc.prepare()

    async def connector(uri: str, subprotocols: List[str]) -> FakeWS:
        sock = hub._sockets[_region_key("region-a")]
        seen.append(sock.mint_refusals)
        if len(seen) <= 2:
            raise _UpgradeRefused("7")
        return await fc(uri, subprotocols)

    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=connector)
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    api = _Api(lambda _sid: "booting")
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            task = asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=10))
            await _until(lambda: len(_subscribed(ws)) == 1)
            sock = hub._sockets[_region_key("region-a")]
            assert seen == [0, 1, 2]
            assert pauses == [7.0, 7.0]
            assert sock.mint_refusals == 0
            assert sock.consecutive_failures == 0
            ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 1})
            await asyncio.wait_for(task, timeout=5)
        assert api.mints == 3
    finally:
        await hub._close_hub()


def test_a_fleet_refused_together_retries_spread_over_a_fifth_of_the_retry_hint() -> None:
    # 400 waits refused together with Retry-After 10 s: each is the larger of
    # the hint lengthened by 0-20% and a full-jitter back-off draw, so they
    # spread over about 2 s instead of landing in one 100 ms window.
    for refusals in (0, 3, 6):
        pauses = [events_module._mint_refused_pause(10.0, refusals) for _ in range(400)]
        assert min(pauses) >= 10.0
        assert max(pauses) - min(pauses) >= 0.2 * 10.0 * 0.8
        windows = collections.Counter(int(p * 10) for p in pauses)
        assert max(windows.values()) < 100


def test_a_huge_retry_hint_never_becomes_an_early_mint(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setattr(events_module.random, "uniform", lambda _low, high: high)
    for hint in (sys.float_info.max, sys.float_info.max / 1.1, 1e300):
        pause = events_module._mint_refused_pause(hint, 0)
        assert math.isfinite(pause)
        assert pause >= hint


def test_the_socket_retry_after_failed_connects_is_lengthened_by_up_to_a_fifth() -> None:
    pauses = [events_module._fallback_retry_pause() for _ in range(400)]
    assert min(pauses) >= 60.0
    assert max(pauses) <= 72.0
    assert max(pauses) - min(pauses) >= 60.0 * 0.2 * 0.8


@pytest.mark.anyio
async def test_a_refused_mint_whose_next_mint_is_the_minimum_interval_away_reads_nothing(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # The waits read in batches only while the next connect is MORE than the
    # batch minimum interval away (contract fallback / liveness).
    monkeypatch.setattr(events_module, "_backoff", lambda _attempt: 0.0)
    monkeypatch.setattr(events_module, "retry_after_seconds", lambda _error: 0.3)
    # The smallest draw: the hint is not lengthened.
    monkeypatch.setattr(events_module.random, "uniform", lambda low, _high: low)
    fc = FakeConnector()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._batch_min_interval_s = 0.3
    hub._final_check_reserve_s = 0
    ws = fc.prepare()
    answers = iter([httpx.Response(429, json={"code": "RATE_LIMITED", "message": "slow"})])
    api = _Api(lambda _sid: "booting")
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, lambda: next(answers, _ticket()))
            task = asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=10))
            await _until(lambda: len(_subscribed(ws)) == 1)
            ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 1})
            await asyncio.wait_for(task, timeout=5)
        assert api.mints == 2
        assert api.batches == []
    finally:
        await hub._close_hub()


@pytest.mark.anyio
async def test_a_wait_joining_a_refuted_report_judges_the_shared_read_for_itself() -> None:
    # A wait for `stopped` sees `failed` (provisional); its read shows
    # `running`, which refutes the report for it. A wait for `started` that
    # registers while the socket holds that report takes the same read for
    # itself: `running` is its target, so it ends at once, with no new read.
    fc = FakeConnector()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._final_check_reserve_s = 0
    ws = fc.prepare()
    for_stopped = _TargetPredicate(states=frozenset({"stopped"}), terminal_states=frozenset({"error"}))
    for_started = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    api = _Api(lambda _sid: "running")
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            first = asyncio.create_task(hub.wait("abc-region-a", for_stopped, timeout=0))
            await _until(lambda: len(_subscribed(ws)) == 1)
            ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "failed", "version": 1})
            await _until(lambda: len(api.single_reads) == 1)
            await asyncio.sleep(0.05)
            second = await asyncio.wait_for(hub.wait("abc-region-a", for_started, timeout=0), timeout=0.5)
            assert second.state == "started"
            assert len(api.single_reads) == 1
            assert not first.done()
            first.cancel()
            await asyncio.gather(first, return_exceptions=True)
    finally:
        await hub._close_hub()


@pytest.mark.anyio
async def test_a_bounded_wait_joining_a_report_the_shared_read_refutes_for_it_times_out() -> None:
    # As above, but the read shows `booting`: it refutes the report for the
    # joining wait too, so that wait ends with its own timeout, never with the
    # report, and no new read is made.
    fc = FakeConnector()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._final_check_reserve_s = 0
    ws = fc.prepare()
    for_stopped = _TargetPredicate(states=frozenset({"stopped"}), terminal_states=frozenset({"error"}))
    for_started = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    api = _Api(lambda _sid: "booting")
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            first = asyncio.create_task(hub.wait("abc-region-a", for_stopped, timeout=0))
            await _until(lambda: len(_subscribed(ws)) == 1)
            ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "failed", "version": 1})
            await _until(lambda: len(api.single_reads) == 1)
            await asyncio.sleep(0.05)
            with pytest.raises(RequestTimeoutError):
                await asyncio.wait_for(hub.wait("abc-region-a", for_started, timeout=0.2), timeout=2)
            assert len(api.single_reads) == 1
            first.cancel()
            await asyncio.gather(first, return_exceptions=True)
    finally:
        await hub._close_hub()


@pytest.mark.anyio
async def test_a_subscribe_written_across_a_new_run_of_waits_is_not_that_runs_subscribe() -> None:
    # Wait A's subscribe frame is still being written when A leaves and wait B
    # subscribes the id again. The frame keeps its place in the snapshot
    # pairing, stamped when its write began (before B), and is not B's
    # subscribe: B's own subscribe, sent next, is.
    fc = FakeConnector()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    ws = fc.prepare()
    gate = asyncio.Event()
    writing = asyncio.Event()
    plain_send = ws.send

    async def slow_first_subscribe(data: str) -> None:
        if '"subscribe"' in data and not gate.is_set():
            writing.set()
            await gate.wait()
        await plain_send(data)

    ws.send = slow_first_subscribe  # type: ignore[method-assign]
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    api = _Api(lambda _sid: "booting")
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            first = asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=10))
            await asyncio.wait_for(writing.wait(), timeout=5)
            first.cancel()
            await asyncio.gather(first, return_exceptions=True)
            second = asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=10))
            await asyncio.sleep(0.01)
            sock = hub._sockets[_region_key("region-a")]
            registered = sock.waited_since["abc-region-a"]
            gate.set()
            await _until(lambda: len(_subscribed(ws)) == 2)
            await _until(lambda: "abc-region-a" in sock.last_sent)
            stamps = list(sock.sent_at["abc-region-a"])
            assert len(stamps) == 2
            assert stamps[0] < registered < stamps[1]
            assert sock.last_sent["abc-region-a"] == stamps[1]
            second.cancel()
            await asyncio.gather(second, return_exceptions=True)
    finally:
        await hub._close_hub()


@pytest.mark.anyio
async def test_a_limit_handled_while_its_subscribe_is_written_drops_that_writes_stamp() -> None:
    # The id's first subscribe went out unanswered. A re-subscribe of it is
    # being written when a per-id LIMIT arrives: the write is the newest send,
    # so it gets no stamp, and the first send's stamp stays for the answer to
    # pair with (popping it would let that answer pair with the newer send).
    fc = FakeConnector()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._stale_after_min_s = hub._stale_after_s = hub._stale_after_slow_s = 100.0
    ws = fc.prepare()
    gate = asyncio.Event()
    writing = asyncio.Event()
    plain_send = ws.send

    async def slow_second_subscribe(data: str) -> None:
        if '"subscribe"' in data and len(_subscribed(ws)) == 1 and not gate.is_set():
            writing.set()
            await gate.wait()
        await plain_send(data)

    ws.send = slow_second_subscribe  # type: ignore[method-assign]
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    api = _Api(lambda _sid: "booting")
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            task = asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=30))
            await _until(
                lambda: (
                    _region_key("region-a") in hub._sockets
                    and "abc-region-a" in hub._sockets[_region_key("region-a")].last_sent
                )
            )
            sock = hub._sockets[_region_key("region-a")]
            first = list(sock.sent_at["abc-region-a"])
            hub._enqueue_subscribe_ids(sock, ["abc-region-a"])
            await asyncio.wait_for(writing.wait(), timeout=5)
            ws.inject({"type": "error", "id": "abc-region-a", "code": "LIMIT"})
            await _until(lambda: sock.limited_at.get("abc-region-a") is not None)
            gate.set()
            await _until(lambda: len(_subscribed(ws)) == 2)
            await _until(lambda: sock.last_sent["abc-region-a"] > first[0])
            assert list(sock.sent_at["abc-region-a"]) == first
            # The refusal answers the refused write.
            assert sock.limited_at["abc-region-a"] >= sock.last_sent["abc-region-a"]
            task.cancel()
            await asyncio.gather(task, return_exceptions=True)
    finally:
        await hub._close_hub()


async def _final_check_scene(
    monkeypatch: pytest.MonkeyPatch,
    after_resubscribe: Callable[[FakeWS], None],
    *,
    timeout: float,
    pong_deadline: float,
) -> Tuple[_Api, float, float]:
    """A wait whose first subscribe is answered (`booting`); once its final
    check's re-subscribe goes out, ``after_resubscribe`` acts on the socket.
    Returns the API counters, when ``after_resubscribe`` acted (just after
    the re-subscribe went out) and when the first batched read was made, on
    virtual time with the mark's jitter pinned."""
    clock = _VirtualTime(monkeypatch)
    monkeypatch.setattr(events_module, "_jittered", lambda value, fraction=0.0: value)
    fc = FakeConnector()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._pong_deadline_s = pong_deadline
    # No stale-sweep re-subscribe: the second subscribe is the final check's.
    hub._stale_after_min_s = hub._stale_after_s = hub._stale_after_slow_s = 100.0
    ws = _ClockedWS()
    fc.prepare(ws)
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    api = _Api(lambda _sid: "booting")
    read_at: List[float] = []
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            original = api.status

            def status(sandbox_id: str) -> Optional[str]:
                read_at.append(clock.now)
                return original(sandbox_id)

            api.status = status
            task = asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=timeout))
            await _advance_until(clock, lambda: len(_subscribed(ws)) == 1)
            ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "booting", "version": 1})
            await _advance_until(clock, lambda: len(_subscribed(ws)) == 2, limit=timeout + 1)
            acted_at = clock.now
            after_resubscribe(ws)
            await clock.advance(timeout + 1)
            assert isinstance(task.exception(), RequestTimeoutError)
        return api, acted_at, (read_at[0] if read_at else float("inf"))
    finally:
        await hub._close_hub()


@pytest.mark.anyio
async def test_the_final_check_reads_unless_its_own_id_answers_the_re_subscribe(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # Another id's event and a pong arrive after the re-subscribe, but no
    # snapshot of this id: the one read still runs.
    def other_frames(ws: FakeWS) -> None:
        ws.inject({"type": "event", "id": "other-region-a", "status": "running", "version": 1})
        ws.inject({"type": "pong"})

    api, _acted, _read = await _final_check_scene(monkeypatch, other_frames, timeout=1.0, pong_deadline=0.05)
    # One read of the sandbox as it is now: no hold and no target.
    assert len(api.batches) == 1
    assert set(api.batches[0]) == {"ids"}


@pytest.mark.anyio
async def test_the_final_check_skips_its_read_when_its_own_id_answers(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    def answer(ws: FakeWS) -> None:
        ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "booting", "version": 2})

    api, _acted, _read = await _final_check_scene(monkeypatch, answer, timeout=1.0, pong_deadline=0.05)
    assert api.batches == []


@pytest.mark.anyio
async def test_a_limit_for_the_re_subscribed_id_reads_at_once(monkeypatch: pytest.MonkeyPatch) -> None:
    # The window is half the 1 s left (0.5 s); the LIMIT reads well before it.
    def limit(ws: FakeWS) -> None:
        ws.inject({"type": "error", "id": "abc-region-a", "code": "LIMIT", "message": "retry"})

    api, limited, read = await _final_check_scene(monkeypatch, limit, timeout=4.0, pong_deadline=10.0)
    assert len(api.batches) == 1
    # At once: only the final reads' gathering (5 ms quiet) delays it.
    assert read - limited == pytest.approx(events_module._BATCH_GATHER_QUIET_S)


@pytest.mark.anyio
async def test_a_burst_of_terminal_reports_is_confirmed_in_batches(monkeypatch: pytest.MonkeyPatch) -> None:
    # 500 waits see `failed` at once (provisional; every read shows
    # `booting`). The confirming reads go out as unheld batch-wait requests of
    # at most 200 ids: 3 requests, no plain read. The refuted reports' re-reads
    # are batched too.
    _scaled_rereads(monkeypatch, 0.05)
    # A collection window that holds all 500 reports however slowly the test
    # socket delivers them (a slow or loaded runner), so the count is exact.
    monkeypatch.setattr(events_module, "_CONFIRM_WINDOW_S", 2.0)
    fc = FakeConnector()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._final_check_reserve_s = 0
    ws = fc.prepare()
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    api = _Api(lambda _sid: "booting")
    ids = [f"sb{index}-region-a" for index in range(500)]
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            tasks = [asyncio.create_task(hub.wait(sandbox_id, predicate, timeout=0)) for sandbox_id in ids]
            await _until(lambda: sum(len(frame) for frame in _subscribed(ws)) >= 500)
            for sandbox_id in ids:
                ws.inject({"type": "event", "id": sandbox_id, "status": "failed", "version": 1})
            await _until(lambda: sum(len(b["ids"][0].split(",")) for b in api.batches) >= 500, timeout=10)
            first_round = list(api.batches)
            assert len(first_round) == 3
            assert all(
                "wait" not in b and "wait_exact" not in b and "timeout_ms" not in b for b in first_round
            )
            assert all(len(b["ids"][0].split(",")) <= 200 for b in first_round)
            assert sorted(i for b in first_round for i in b["ids"][0].split(",")) == sorted(ids)
            # The re-reads, about 0.1 s later (2 s scaled), are batched too.
            await _until(lambda: sum(len(b["ids"][0].split(",")) for b in api.batches) >= 1000, timeout=10)
            assert api.single_reads == []
            assert len(api.batches) - 3 <= 500 // 10
            assert not any(task.done() for task in tasks)
            for sandbox_id in ids:
                ws.inject({"type": "event", "id": sandbox_id, "status": "running", "version": 2})
            results = await asyncio.wait_for(asyncio.gather(*tasks), timeout=5)
            assert all(result.state == "started" for result in results)
    finally:
        await hub._close_hub()


@pytest.mark.anyio
async def test_a_lone_terminal_report_keeps_its_plain_read() -> None:
    fc = FakeConnector()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    ws = fc.prepare()
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    api = _Api(lambda _sid: "failed")
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            task = asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=10))
            await _until(lambda: len(_subscribed(ws)) == 1)
            ws.inject({"type": "event", "id": "abc-region-a", "status": "failed", "version": 1})
            with pytest.raises(SandboxTerminalStateError):
                await asyncio.wait_for(task, timeout=5)
        assert api.single_reads == ["abc-region-a"]
        assert api.batches == []
    finally:
        await hub._close_hub()


@pytest.mark.anyio
async def test_a_batched_confirmation_decides_each_id_as_its_plain_read_would() -> None:
    # One window, three ids: one shows `failed` (the report stands), one is
    # omitted (not found), one shows `running` (the target).
    fc = FakeConnector()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    ws = fc.prepare()
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    statuses = {"a1-region-a": "failed", "a2-region-a": None, "a3-region-a": "running"}
    api = _Api(lambda sid: statuses[sid])
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            tasks = {sid: asyncio.create_task(hub.wait(sid, predicate, timeout=10)) for sid in statuses}
            await _until(lambda: sum(len(frame) for frame in _subscribed(ws)) >= 3)
            for sid in statuses:
                ws.inject({"type": "event", "id": sid, "status": "failed", "version": 1})
            done = await asyncio.wait_for(asyncio.gather(*tasks.values(), return_exceptions=True), timeout=5)
        outcome = dict(zip(tasks, done))
        assert isinstance(outcome["a1-region-a"], SandboxTerminalStateError)
        assert isinstance(outcome["a2-region-a"], NotFoundError)
        assert getattr(outcome["a3-region-a"], "state", None) == "started"
        assert len(api.batches) == 1 and api.single_reads == []
    finally:
        await hub._close_hub()


@pytest.mark.anyio
async def test_a_wait_adopts_a_confirming_read_once(monkeypatch: pytest.MonkeyPatch) -> None:
    # The socket reports `failed`; the plain confirming read shows `running`,
    # the target. The handle adopts that read once: each adoption builds a
    # handle with its own toolbox transport, and a second one would be left
    # open.
    from daytona.v2.sandbox import AsyncSandbox

    adopted: List[object] = []
    plain_adopt = AsyncSandbox._adopt_read

    def counting_adopt(self: AsyncSandbox, detail: Dict[str, object]) -> AsyncSandbox:
        fresh = plain_adopt(self, detail)  # type: ignore[arg-type]
        adopted.append(fresh)
        return fresh

    monkeypatch.setattr(AsyncSandbox, "_adopt_read", counting_adopt)
    fc = FakeConnector()
    client = _client(monkeypatch, fc)
    ws = fc.prepare()
    api = _Api(lambda _sid: "running")
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            sandbox = lazy_sandbox(client, "abc-region-a")
            task = asyncio.create_task(sandbox.wait(timeout=10))
            await _until(lambda: len(_subscribed(ws)) == 1)
            ws.inject({"type": "event", "id": "abc-region-a", "status": "failed", "version": 1})
            await asyncio.wait_for(task, timeout=5)
        assert sandbox.state == "started"
        assert api.single_reads == ["abc-region-a"]
        assert len(adopted) == 1
    finally:
        await client.close()


@pytest.mark.anyio
async def test_a_reconnect_during_a_limit_cooldown_resubscribes_at_once(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # The first socket refused the id with LIMIT (its retry is ~2 s away);
    # the socket then drops. The next one subscribes the id at once. On
    # virtual time, with no reconnect back-off.
    clock = _VirtualTime(monkeypatch)
    monkeypatch.setattr(events_module, "_backoff", lambda _attempt: 0.0)
    fc = FakeConnector()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    first = fc.prepare()
    second = _ClockedWS()
    fc.prepare(second)
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    api = _Api(lambda _sid: "booting")
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            task = asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=10))
            await _advance_until(clock, lambda: len(_subscribed(first)) == 1)
            first.inject({"type": "error", "id": "abc-region-a", "code": "LIMIT", "message": "retry"})
            await clock.advance(0.05)
            dropped = clock.now
            first.inject_close()
            await _advance_until(clock, lambda: len(_subscribed(second)) >= 1, limit=3.0)
            # At once: the new socket's first frame is the resubscribe, sent
            # when it opens, not after the old socket's ~2 s cooldown.
            assert second.first("subscribe") == dropped
            assert _subscribed(second)[0] == ["abc-region-a"]
            task.cancel()
            await asyncio.gather(task, return_exceptions=True)
    finally:
        await hub._close_hub()


@pytest.mark.anyio
async def test_a_confirming_batch_ends_once_every_wait_riding_it_has_left(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # Two waits' confirming reads share one batch request the server never
    # answers. The waits run out at 0.3 s (the reports raise): the request is
    # cancelled then, not left to the client's request timeout. On virtual
    # time.
    clock = _VirtualTime(monkeypatch)
    fc = FakeConnector()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._final_check_reserve_s = 0
    ws = fc.prepare()
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    sent: List[float] = []
    ended: List[float] = []

    class Hanging:
        async def send(self, spec: RequestSpec) -> object:
            assert spec.path == "/sandboxes/batch-wait"
            sent.append(clock.now)
            try:
                await clock.sleep(3600)
            finally:
                ended.append(clock.now)
            return {}

    reader = Hanging()
    ids = ["a1-region-a", "a2-region-a"]
    try:
        with respx.mock(assert_all_called=False) as router:
            router.post(url__regex=r"/events/[^/]+/ticket$").mock(return_value=_ticket())
            began = clock.now
            waits = [asyncio.create_task(hub.wait(sid, predicate, timeout=0.3, reader=reader)) for sid in ids]
            await _advance_until(clock, lambda: sum(len(frame) for frame in _subscribed(ws)) >= 2)
            for sid in ids:
                ws.inject({"type": "event", "id": sid, "status": "failed", "version": 1})
            await _advance_until(clock, lambda: len(ended) == 1, limit=1.0)
            for task in waits:
                assert isinstance(task.exception(), SandboxTerminalStateError)
        assert len(sent) == 1
        # Sent when the confirming reads' window closed; cancelled exactly
        # when the waits' 0.3 s budgets ran out.
        assert sent[0] - began == pytest.approx(events_module._CONFIRM_WINDOW_S)
        assert ended[0] - began == pytest.approx(0.3)
    finally:
        await hub._close_hub()


@pytest.mark.anyio
@pytest.mark.parametrize("ending", ["result", "terminal"])
async def test_a_close_that_began_wins_over_a_wait_that_ended_with_it(ending: str) -> None:
    # The client began closing as the hub wait finished: both are done when
    # the waiter looks. The wait raises ClientClosedError, not its result or
    # its own error. The transport's real close watcher raises
    # ClientClosedError once closing begins.
    from daytona.v2._transport import _StreamOwners
    from daytona.v2.sandbox import _until_client_closes

    owners = _StreamOwners()
    owners.begin_close()
    loop = asyncio.get_running_loop()
    finished: asyncio.Future[WaitOutcome] = loop.create_future()
    if ending == "result":
        finished.set_result(WaitOutcome("started", "running"))
    else:
        finished.set_exception(SandboxTerminalStateError("abc-region-a", "error", raw_state="failed"))
    with pytest.raises(ClientClosedError):
        await _until_client_closes(owners, finished)


def test_a_limit_refusal_survives_the_socket_closing() -> None:
    # A final check that has not handled a LIMIT yet must still read at once
    # after the socket that refused the id closes.
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=FakeConnector())
    sock = events_module._SocketState(key=_region_key("region-a"), region="region-a")
    sock.subscriptions.add("abc-region-a")
    hub._final_check_refused(sock, ["abc-region-a"])
    refused = sock.limited_at["abc-region-a"]
    hub._invalidate_socket_cache(sock)
    assert sock.limited_at.get("abc-region-a") == refused


@pytest.mark.anyio
async def test_a_final_check_read_stays_one_until_answered_then_the_batched_reads_hold() -> None:
    # The final check's one read is unheld; when the socket then stops
    # deciding, it stays that one read until it is answered, and the
    # waiter's batched reads that follow hold for its target.
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=FakeConnector())
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    loop = asyncio.get_running_loop()
    waiter = events_module._Waiter(
        sandbox_id="abc-region-a", predicate=predicate, future=loop.create_future()
    )
    waiter.read_query = lambda: ("wait", "running")
    hub._waiters["abc-region-a"] = [waiter]
    hub._place = lambda w, query: setattr(
        w, "read_slot", events_module._BatchSlot(key=(0, "e", query), reader=None, interval=1.0)
    )  # type: ignore[method-assign,assignment,arg-type]
    hub._stop_reading = lambda w: setattr(w, "read_slot", None)  # type: ignore[method-assign]
    hub._find_socket_for_sandbox = lambda _sid: types.SimpleNamespace(reading=True)  # type: ignore[method-assign,assignment,return-value]
    try:
        hub._read_waiter(waiter, once=True)
        assert waiter.read_slot is not None and waiter.read_slot.key[2] is None
        hub._read_waiter(waiter)
        assert waiter.read_slot is not None and waiter.read_slot.key[2] is None
        assert waiter.read_once
        # Its answer ends it; no socket decides, so the batched reads follow.
        hub._end_read_once(waiter)
        assert waiter.read_slot is not None and waiter.read_slot.key[2] == ("wait", "running")
        assert not waiter.read_once
    finally:
        hub._waiters.clear()
        waiter.future.cancel()
        await hub._close_hub()


@pytest.mark.anyio
@pytest.mark.parametrize("mode", ["fallback_answers", "socket_recovers", "no_fallback"])
async def test_the_final_checks_read_outlives_the_sockets_fallback(mode: str) -> None:
    # The final check's one read is on the wire (unheld). With
    # fallback_answers, no socket can decide any more before its answer
    # (booting): nothing else is sent while it is on the wire, and the held
    # batched reads follow it. With socket_recovers, the socket is back before
    # the answer (running): that answer still ends the wait. With no_fallback
    # the socket decides throughout: the one read is all that is sent.
    fc = FakeConnector()
    ws = fc.prepare()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._final_check_reserve_s = 0
    hub._batch_min_interval_s = 0.05
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    release = asyncio.Event()
    # Each request: whether it was held, and whether the first one was
    # answered when it went out.
    sent: List[Tuple[bool, bool]] = []

    class Reader:
        async def send(self, spec: RequestSpec) -> Dict[str, object]:
            if spec.on_send is not None:
                spec.on_send()
            params = spec.params or {}
            sent.append(("wait" in params or "wait_exact" in params, release.is_set()))
            ids = str(params["ids"]).split(",")
            status = "running"
            if len(sent) == 1:
                await release.wait()
                if mode != "socket_recovers":
                    status = "booting"
            return {"sandboxes": [_sandbox_detail_payload(sid, status) for sid in ids]}

    reader = Reader()
    task: Optional[asyncio.Task[WaitOutcome]] = None
    try:
        with respx.mock(assert_all_called=False) as router:
            router.post(url__regex=r"/events/[^/]+/ticket$").mock(side_effect=lambda _r: _ticket())
            task = asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=60, reader=reader))  # type: ignore[arg-type]
            await _until(lambda: sum(map(len, _subscribed(ws))) >= 1)
            ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "booting", "version": 1})
            sock = next(iter(hub._sockets.values()))
            await _until(lambda: not sock.reading)
            waiter = hub._waiters["abc-region-a"][0]
            # The final check reads once.
            hub._read_waiter(waiter, once=True)
            await _until(lambda: len(sent) == 1)
            if mode != "no_fallback":
                hub._start_socket_reads(sock)
            if mode == "socket_recovers":
                hub._stop_socket_reads(sock)
            await asyncio.sleep(0.2)
            assert len(sent) == 1
            release.set()
            if mode == "no_fallback":
                await asyncio.sleep(0.3)
                assert not task.done()
                assert sent == [(False, False)]
                return
            outcome = await asyncio.wait_for(asyncio.shield(task), timeout=5)
        assert outcome.state == "started"
        if mode == "socket_recovers":
            assert sent == [(False, False)]
        else:
            assert sent[0] == (False, False)
            assert sent[1:] == [(True, True)]
    finally:
        if task is not None:
            task.cancel()
            await asyncio.gather(task, return_exceptions=True)
        await hub._close_hub()


@pytest.mark.anyio
async def test_a_confirming_batch_whose_ids_pass_the_byte_limit_is_split(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # 100 long region-tagged ids report `failed` at once: fewer than 200, but
    # their encoded length passes the id budget, so the confirming reads take
    # two requests, each under the query-string limit.
    monkeypatch.setattr(events_module, "_CONFIRM_WINDOW_S", 2.0)
    fc = FakeConnector()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._final_check_reserve_s = 0
    ws = fc.prepare()
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    api = _Api(lambda _sid: "running")
    ids = [f"{'x' * 140}{index:03d}-region-a" for index in range(100)]
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            tasks = [asyncio.create_task(hub.wait(sandbox_id, predicate, timeout=0)) for sandbox_id in ids]
            await _until(lambda: sum(len(frame) for frame in _subscribed(ws)) >= 100)
            for sandbox_id in ids:
                ws.inject({"type": "event", "id": sandbox_id, "status": "failed", "version": 1})
            results = await asyncio.wait_for(asyncio.gather(*tasks), timeout=10)
        assert all(result.state == "started" for result in results)
        assert api.single_reads == []
        assert len(api.batches) == 2
        assert sorted(i for b in api.batches for i in b["ids"][0].split(",")) == sorted(ids)
        for batch in api.batches:
            query = "&".join(f"{key}={value[0]}" for key, value in batch.items())
            assert len(query.encode()) < events_module._BATCH_MAX_QUERY_BYTES
    finally:
        await hub._close_hub()


@pytest.mark.anyio
@pytest.mark.parametrize("failure", ["unavailable", "unexpected"])
async def test_a_wait_that_joins_a_confirming_read_that_then_fails_takes_that_failure(failure: str) -> None:
    # Wait A (no deadline) sees `failed`@1 and its confirming read goes out;
    # wait B (no deadline) registers while it is on the wire. The read fails:
    # both take the failed read, and so does wait C, which registers after it
    # while a wait the report is no terminal state of keeps the report alive.
    fc = FakeConnector()
    ws = fc.prepare()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._final_check_reserve_s = 0
    entered, release = asyncio.Event(), asyncio.Event()
    reads = 0

    async def fetch(*_args: object) -> Tuple[Dict[str, object], bool]:
        nonlocal reads
        reads += 1
        entered.set()
        await release.wait()
        if failure == "unavailable":
            raise ServiceUnavailableError(
                "busy", status_code=503, code="SERVICE_UNAVAILABLE", source="DAYTONA_API"
            )
        raise RuntimeError("boom")

    hub._confirm_fetch = fetch  # type: ignore[method-assign,assignment]
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    sandbox_id = "abc-region-a"
    frame = {"type": "snapshot", "id": sandbox_id, "status": "failed", "version": 1}
    expected = SandboxTerminalStateError if failure == "unavailable" else RuntimeError
    try:
        with respx.mock(assert_all_called=False) as router:
            _Api(lambda _sid: "booting").install(router, _ticket)
            keeper_predicate = _TargetPredicate(states=frozenset({"destroyed"}), terminal_states=frozenset())
            keeper = asyncio.create_task(hub.wait(sandbox_id, keeper_predicate, timeout=0))
            first = asyncio.create_task(hub.wait(sandbox_id, predicate, timeout=0))
            await _until(lambda: len(_subscribed(ws)) > 0)
            ws.inject(frame)
            await asyncio.wait_for(entered.wait(), timeout=2)
            late = asyncio.create_task(hub.wait(sandbox_id, predicate, timeout=0))
            await _until(lambda: len(hub._waiters.get(sandbox_id, [])) == 3)
            release.set()
            for task in (first, late):
                with pytest.raises(expected):
                    await asyncio.wait_for(task, timeout=2)
            if failure == "unexpected":
                # An unexpected error fails every wait on the id.
                with pytest.raises(RuntimeError):
                    await asyncio.wait_for(keeper, timeout=2)
                assert reads == 1
                return
            # The hub holds the report: C takes the failed read as it
            # registers, with no read of its own.
            with pytest.raises(expected):
                await asyncio.wait_for(hub.wait(sandbox_id, predicate, timeout=0), timeout=2)
            assert not keeper.done()
            keeper.cancel()
        assert reads == 1
    finally:
        await hub._close_hub()


@pytest.mark.anyio
@pytest.mark.parametrize("status", [401, 403])
async def test_a_report_whose_reads_all_were_refused_is_read_again_for_a_later_wait(status: int) -> None:
    # Wait A's confirming read is refused by its own client (401 or 403): A
    # fails and no wait is left. Wait B registers later and the stream repeats the
    # report: it is read again (through B's client), not left unread.
    fc = FakeConnector()
    ws = fc.prepare()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._final_check_reserve_s = 0
    reads = 0

    async def fetch(*_args: object) -> Tuple[Dict[str, object], bool]:
        nonlocal reads
        reads += 1
        if reads == 1:
            if status == 401:
                raise AuthenticationError("no", status_code=401, code="UNAUTHORIZED", source="DAYTONA_API")
            raise ForbiddenError("no", status_code=403, code="FORBIDDEN", source="DAYTONA_API")
        return {"status": "running"}, True

    hub._confirm_fetch = fetch  # type: ignore[method-assign,assignment]
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    sandbox_id = "abc-region-a"
    frame = {"type": "snapshot", "id": sandbox_id, "status": "failed", "version": 1}
    try:
        with respx.mock(assert_all_called=False) as router:
            _Api(lambda _sid: "booting").install(router, _ticket)
            first = asyncio.create_task(hub.wait(sandbox_id, predicate, timeout=0))
            await _until(lambda: len(_subscribed(ws)) > 0)
            ws.inject(frame)
            with pytest.raises(AuthenticationError if status == 401 else ForbiddenError):
                await asyncio.wait_for(first, timeout=2)
            later = asyncio.create_task(hub.wait(sandbox_id, predicate, timeout=0))
            await _until(lambda: len(hub._waiters.get(sandbox_id, [])) == 1)
            ws.inject(frame)
            outcome = await asyncio.wait_for(later, timeout=2)
        assert outcome.state == "started"
        assert reads == 2
    finally:
        await hub._close_hub()


_PENDING_ID = "abc-region-a"


@pytest.mark.anyio
@pytest.mark.parametrize("move", ["reconnect", "whole-socket", "not-found", "relearn-shared"])
async def test_a_report_superseded_after_a_reconnect_or_a_move_is_not_raised_at_the_deadline(
    monkeypatch: pytest.MonkeyPatch, move: str
) -> None:
    # `failed`@2 arrives and its confirming read is on the wire. Then the
    # socket reconnects, or the id moves to another socket: the whole socket
    # (a re-learn nothing else shares), or only this region's ids (a
    # learned-endpoint NOT_FOUND, or a re-learn while another region stays on
    # the shared endpoint). The new socket's snapshot shows `booting`. The
    # report is no longer pending: the wait times out. On virtual time.
    clock = _VirtualTime(monkeypatch)
    fc = FakeConnector()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    _quiet_sweep(hub)
    hub._client_ping_after_s = 60.0
    first, second = fc.prepare(), fc.prepare()
    _answer_on_send(second, lambda _: "booting", fixed_version=3)
    api = _Api(lambda _: "booting")
    reading = asyncio.Event()
    target = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    partial = move in ("not-found", "relearn-shared")
    if partial:
        hub.learn(_PENDING_ID, "shared")
        hub.learn("other-region-b", "shared")

    async def held_read(_: httpx.Request) -> httpx.Response:
        reading.set()
        await asyncio.Event().wait()
        raise AssertionError("unreachable")

    tasks: List[asyncio.Task[WaitOutcome]] = []
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            router.routes[-1].mock(side_effect=held_read)
            tasks.append(asyncio.create_task(hub.wait(_PENDING_ID, target, timeout=1.5)))
            if partial:
                tasks.append(asyncio.create_task(hub.wait("other-region-b", target, timeout=0)))
            await _advance_until(clock, lambda: sum(map(len, _subscribed(first))) == len(tasks))
            first.inject({"type": "snapshot", "id": _PENDING_ID, "status": "booting", "version": 1})
            first.inject({"type": "event", "id": _PENDING_ID, "status": "failed", "version": 2})
            await _advance_until(clock, reading.is_set)
            assert hub._waiters[_PENDING_ID][0].pending_report is not None
            if move == "reconnect":
                first.inject_close()
            elif move == "whole-socket":
                hub.learn(_PENDING_ID, "endpoint-one")
                hub.learn(_PENDING_ID, "endpoint-two")
            elif move == "not-found":
                first.inject({"type": "error", "id": _PENDING_ID, "code": "NOT_FOUND", "was_known": True})
            else:
                hub.learn(_PENDING_ID, "replacement")
            await _advance_until(clock, lambda: len(_subscribed(second)) >= 1)
            await _advance_until(
                clock, lambda: hub._find_socket_for_sandbox(_PENDING_ID).states.get(_PENDING_ID) == "starting"
            )
            assert hub._waiters[_PENDING_ID][0].pending_report is None
            if partial:
                # The other region's wait stayed on the shared socket.
                assert hub._find_socket_for_sandbox("other-region-b") is not hub._find_socket_for_sandbox(
                    _PENDING_ID
                )
            await _advance_until(clock, tasks[0].done, limit=2.0)
            with pytest.raises(RequestTimeoutError):
                tasks[0].result()
    finally:
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        await hub._close_hub()


@pytest.mark.anyio
@pytest.mark.parametrize("failures", [0, 2])
async def test_a_failed_connect_waits_out_the_servers_retry_hint(
    monkeypatch: pytest.MonkeyPatch, failures: int
) -> None:
    # A failure with `Retry-After: 120` waits at least 120 s, the third in a
    # row (which starts the fallback window of 60-72 s) included.
    slept: List[float] = []

    async def fake_sleep(seconds: float) -> None:
        slept.append(seconds)

    monkeypatch.setattr(events_module, "_sleep", fake_sleep)
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=FakeConnector())
    sock = events_module._SocketState(key=_region_key("region-a"), region="region-a")
    sock.consecutive_failures = sock.reconnect_attempt = failures
    hub._start_socket_reads = lambda _sock: None  # type: ignore[method-assign]
    try:
        await hub._after_failure(sock, 120.0)
        assert slept == [120.0]
    finally:
        await hub._close_hub()


@pytest.mark.anyio
@pytest.mark.parametrize("case", ["re-issue", "idle wake"])
async def test_a_newcomers_round_is_lengthened_by_the_rounds_spread(
    monkeypatch: pytest.MonkeyPatch, case: str
) -> None:
    # A wait that joins a batch is read 1 s, lengthened by the round's spread
    # (here 1.2), after the round went out: a re-issue of a held request on
    # the wire, and the next round of an idle batch, alike. Clients refused
    # together, each gaining a wait, then do not send in step. On virtual
    # time, with the spread fixed.
    clock = _VirtualTime(monkeypatch)
    monkeypatch.setattr(events_module, "_batch_spread", lambda: 1.2)
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=False), connector=FakeConnector())
    if case == "re-issue":
        predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    else:
        predicate = _TargetPredicate(
            states=frozenset({"started", "stopped"}), terminal_states=frozenset({"error"})
        )
    sent: List[Tuple[float, str]] = []

    class Reader:
        async def send(self, spec: RequestSpec) -> Dict[str, object]:
            if spec.on_send is not None:
                spec.on_send()
            ids = str((spec.params or {})["ids"])
            sent.append((clock.now - 1000.0, ids))
            if case == "re-issue":
                await clock.sleep(30)
            return {"sandboxes": [_sandbox_detail_payload(sid, "booting") for sid in ids.split(",")]}

    reader = Reader()
    tasks: List[asyncio.Task[WaitOutcome]] = []
    try:
        tasks.append(asyncio.create_task(hub.wait("a-region-a", predicate, timeout=0, reader=reader)))  # type: ignore[arg-type]
        # The re-issue case joins while the held request is on the wire; the
        # idle case after the rounds at 0, 1.2 and 3.6 s (the interval grew
        # to 2 s).
        await clock.advance(0.5 if case == "re-issue" else 3.7)
        tasks.append(asyncio.create_task(hub.wait("b-region-a", predicate, timeout=0, reader=reader)))  # type: ignore[arg-type]
        await clock.advance(2.0)
        joined = [at for at, ids in sent if "b-region-a" in ids]
        assert joined, sent
        expected = 1.2 if case == "re-issue" else 3.6 + 1.2
        assert joined[0] == pytest.approx(expected)
    finally:
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        await hub._close_hub()


@pytest.mark.anyio
async def test_a_newcomer_reissue_keeps_the_floor_from_when_the_read_was_sent() -> None:
    # The first batched read resolves its credential slowly (it goes out 0.16 s
    # after it was scheduled); a newcomer joins 0.01 s after scheduling. The
    # re-issue with it still goes out no sooner than the minimum interval
    # (0.2 s here) after the first read was sent.
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=False), connector=FakeConnector())
    hub._batch_min_interval_s = 0.2
    loop = asyncio.get_running_loop()
    sends: List[float] = []
    entered = asyncio.Event()

    class SlowCredential:
        async def send(self, spec: RequestSpec) -> Dict[str, object]:
            entered.set()
            if not sends:
                await asyncio.sleep(0.16)
            if spec.on_send is not None:
                spec.on_send()
            sends.append(loop.time())
            await asyncio.sleep(30)
            return {"sandboxes": []}

    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    reader = SlowCredential()
    first = asyncio.create_task(hub.wait("a-region-a", predicate, timeout=4, reader=reader))  # type: ignore[arg-type]
    await asyncio.wait_for(entered.wait(), timeout=2)
    await asyncio.sleep(0.01)
    second = asyncio.create_task(hub.wait("b-region-a", predicate, timeout=4, reader=reader))  # type: ignore[arg-type]
    try:
        await _until(lambda: len(sends) >= 2, timeout=3)
        assert sends[1] - sends[0] >= 0.2 - 0.005
    finally:
        first.cancel()
        second.cancel()
        await asyncio.gather(first, second, return_exceptions=True)
        await hub._close_hub()


@pytest.mark.anyio
@pytest.mark.parametrize("kind", ["same", "other", "confirm_held", "lagging_terminal"])
async def test_a_newcomer_on_a_sandbox_the_held_request_carries_rides_it(
    monkeypatch: pytest.MonkeyPatch, kind: str
) -> None:
    # A held request (2 s, the first wait's budget) is on the wire; a new wait
    # arrives every 0.1 s for 1.5 s. On the same sandbox each rides that
    # request (no re-issue) and takes its answer; on other sandboxes they are
    # re-issued with, no sooner than 1 s after it went out. A newcomer the
    # answer could mislead because it may predate the newcomer's operation
    # never rides: one confirming held states (restart), and one with a
    # terminal state a lagging read can show (stopped for a joined start).
    # On virtual time, with every 0-20% lengthening pinned at 5%: the
    # re-issue goes out at exactly 1.05 s.
    clock = _VirtualTime(monkeypatch)
    monkeypatch.setattr(events_module.random, "uniform", lambda low, high: low + 0.25 * (high - low))
    same_id = kind != "other"
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=False), connector=FakeConnector())
    release = asyncio.Event()
    sent: List[List[str]] = []
    sent_at: List[float] = []
    # When each newcomer was registered, by sandbox id.
    registered: Dict[str, float] = {}

    class Reader:
        async def send(self, spec: RequestSpec) -> Dict[str, object]:
            if spec.on_send is not None:
                spec.on_send()
            ids = str((spec.params or {})["ids"]).split(",")
            sent.append(ids)
            sent_at.append(clock.now)
            await release.wait()
            return {"sandboxes": [_sandbox_detail_payload(sid, "running") for sid in ids]}

    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    reader = Reader()
    tasks = [asyncio.create_task(hub.wait("same-region-a", predicate, timeout=2, reader=reader))]  # type: ignore[arg-type]
    try:
        await _advance_until(clock, lambda: len(sent) == 1)
        began = clock.now
        for index in range(15):
            await clock.advance(0.1)
            sandbox_id = "same-region-a" if same_id else f"sb{index}-region-a"
            newcomer = predicate
            if kind == "lagging_terminal":
                newcomer = _TargetPredicate(
                    states=frozenset({"started"}), terminal_states=frozenset({"error", "stopped"})
                )
            tasks.append(
                asyncio.create_task(
                    hub.wait(
                        sandbox_id,
                        newcomer,
                        timeout=10,
                        reader=reader,  # type: ignore[arg-type]
                        confirm_held=kind == "confirm_held",
                    )
                )
            )
            registered[sandbox_id] = clock.now
        await clock.advance(began + 1.6 - clock.now)
        while_held = len(sent)
        release.set()
        await _advance_until(clock, lambda: all(task.done() for task in tasks))
        outcomes = [task.result() for task in tasks]
        assert [outcome.state for outcome in outcomes] == ["started"] * 16
        if kind == "same":
            assert sent == [["same-region-a"]]
        else:
            # Newcomers on other sandboxes, and those that never ride,
            # re-issue it once while it is held, at exactly 1.05 s.
            assert while_held == 2
            assert sent_at[1] - began == pytest.approx(1.05)
        if kind == "other":
            # The re-issue carries the first sandbox and every newcomer
            # registered by then (0.1 s to 1.0 s), and none registered after.
            assert sorted(sent[1]) == sorted(
                ["same-region-a"] + [sid for sid, at in registered.items() if at < sent_at[1]]
            )
            assert sorted(sent[1]) == sorted(
                ["same-region-a"] + [f"sb{index}-region-a" for index in range(10)]
            )
    finally:
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        await hub._close_hub()


@pytest.mark.anyio
async def test_a_final_checks_read_is_not_answered_by_the_request_on_the_wire(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # An unheld request carrying the sandbox (a wait for several states) is
    # answered 0.5 s after it went out, before a re-issue could cancel it (1 s
    # after it went out). A plain wait for `started`, which could ride
    # otherwise, makes its final check's read while that request is on the
    # wire: that answer, from before it read, does not end it; it is read in a
    # request sent after.
    # On virtual time, every jitter drawn at 0: the request answers exactly
    # 0.5 s after it went out, and the next goes out 1 s after it.
    clock = _VirtualTime(monkeypatch)
    monkeypatch.setattr(events_module.random, "uniform", lambda low, _high: low)
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=False), connector=FakeConnector())
    sent_at: List[float] = []

    class Reader:
        async def send(self, spec: RequestSpec) -> Dict[str, object]:
            if spec.on_send is not None:
                spec.on_send()
            sent_at.append(clock.now)
            await clock.sleep(0.5)
            ids = str((spec.params or {})["ids"]).split(",")
            return {"sandboxes": [_sandbox_detail_payload(sid, "running") for sid in ids]}

    reader = Reader()
    several = _TargetPredicate(states=frozenset({"started", "stopped"}), terminal_states=frozenset({"error"}))
    final_check = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    # The second wait is read as a final check reads it: once, unheld.
    read_waiter = hub._read_waiter

    def read_once(waiter: events_module._Waiter, *, once: bool = False) -> None:
        read_waiter(waiter, once=once or waiter.predicate is final_check)

    hub._read_waiter = read_once  # type: ignore[method-assign]
    first = asyncio.create_task(hub.wait("same-region-a", several, timeout=10, reader=reader))  # type: ignore[arg-type]
    try:
        await _advance_until(clock, lambda: len(sent_at) == 1)
        await clock.advance(0.1)
        read_at = clock.now
        second = asyncio.create_task(hub.wait("same-region-a", final_check, timeout=10, reader=reader))  # type: ignore[arg-type]
        both = asyncio.gather(first, second)
        await _advance_until(clock, both.done, limit=3.0)
        outcomes = both.result()
        assert [outcome.state for outcome in outcomes] == ["started", "started"]
        assert len(sent_at) == 2
        assert sent_at[1] > read_at
        assert [at - sent_at[0] for at in sent_at] == pytest.approx([0.0, 1.0], abs=1e-9)
    finally:
        await hub._close_hub()


@pytest.mark.anyio
async def test_a_newcomer_that_must_not_ride_is_not_answered_by_the_request_on_the_wire(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # A held request carrying the sandbox is answered 0.5 s after it went out,
    # before a re-issue could cancel it (1 s after it went out). A newcomer
    # that must not ride (a joined start: `stopped` is a terminal state a
    # lagging read can show) joins while it is on the wire: that answer, from
    # before it joined, does not end it; it is read in a request sent after.
    # On virtual time, every jitter drawn at 0: the request answers exactly
    # 0.5 s after it went out, and the next goes out 1 s after it.
    clock = _VirtualTime(monkeypatch)
    monkeypatch.setattr(events_module.random, "uniform", lambda low, _high: low)
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=False), connector=FakeConnector())
    sent_at: List[float] = []

    class Reader:
        async def send(self, spec: RequestSpec) -> Dict[str, object]:
            if spec.on_send is not None:
                spec.on_send()
            sent_at.append(clock.now)
            await clock.sleep(0.5)
            ids = str((spec.params or {})["ids"]).split(",")
            return {"sandboxes": [_sandbox_detail_payload(sid, "running") for sid in ids]}

    reader = Reader()
    plain = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    joined_start = _TargetPredicate(
        states=frozenset({"started"}), terminal_states=frozenset({"error", "stopped"})
    )
    first = asyncio.create_task(hub.wait("same-region-a", plain, timeout=10, reader=reader))  # type: ignore[arg-type]
    try:
        await _advance_until(clock, lambda: len(sent_at) == 1)
        await clock.advance(0.1)
        joined_at = clock.now
        second = asyncio.create_task(hub.wait("same-region-a", joined_start, timeout=10, reader=reader))  # type: ignore[arg-type]
        both = asyncio.gather(first, second)
        await _advance_until(clock, both.done, limit=3.0)
        outcomes = both.result()
        assert [outcome.state for outcome in outcomes] == ["started", "started"]
        assert len(sent_at) == 2
        assert sent_at[1] > joined_at
        assert [at - sent_at[0] for at in sent_at] == pytest.approx([0.0, 1.0], abs=1e-9)
    finally:
        await hub._close_hub()


@pytest.mark.anyio
async def test_a_newcomer_pulls_an_idle_batchs_next_round_in_to_the_minimum_interval(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # The batch's interval has grown (rounds at 0, 0.12, 0.36 s with the
    # minimum 0.1 s, the maximum 0.2 s and every round lengthened by 20%); a
    # wait that joins right after a round is read at the minimum interval
    # after it (0.1 s), not after the grown one (0.24 s).
    clock = _VirtualTime(monkeypatch)
    monkeypatch.setattr(events_module.random, "uniform", lambda a, b: b)
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=False), connector=FakeConnector())
    hub._batch_min_interval_s, hub._batch_max_interval_s = 0.1, 0.2
    rounds: List[Tuple[float, str]] = []

    class Reader:
        async def send(self, spec: RequestSpec) -> Dict[str, object]:
            ids = str((spec.params or {})["ids"])
            rounds.append((clock.now, ids))
            return {"sandboxes": [_sandbox_detail_payload(sid, "booting") for sid in ids.split(",")]}

    predicate = _TargetPredicate(
        states=frozenset({"started", "stopped"}), terminal_states=frozenset({"error"})
    )
    reader = Reader()
    first = asyncio.create_task(hub.wait("a-region-a", predicate, timeout=10, reader=reader))  # type: ignore[arg-type]
    second: Optional[asyncio.Task[WaitOutcome]] = None
    try:
        await _advance_until(clock, lambda: len(rounds) >= 3, limit=3.0)
        await clock.advance(0.02)
        second = asyncio.create_task(hub.wait("b-region-a", predicate, timeout=10, reader=reader))  # type: ignore[arg-type]
        await _advance_until(clock, lambda: len(rounds) >= 4, limit=3.0)
        assert "b-region-a" in rounds[3][1]
        # Rounds at 0, 0.12 and 0.36 s; the newcomer's at the minimum 0.1 s
        # lengthened by the pinned 20%, not the grown 0.24 s.
        assert [at - rounds[0][0] for at, _ in rounds[:3]] == pytest.approx([0.0, 0.12, 0.36])
        assert rounds[3][0] - rounds[2][0] == pytest.approx(0.12)
    finally:
        tasks = [first] if second is None else [first, second]
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        await hub._close_hub()


@pytest.mark.anyio
@pytest.mark.parametrize(("status", "state"), [("deleting", "destroying"), ("deleted", "destroyed")])
async def test_a_failed_report_whose_confirming_read_shows_a_deletion_raises_the_read(
    status: str, state: str
) -> None:
    # The sandbox moved on between the frame and the read: the read decides,
    # so the error is the read's state with the read's reason.
    fc = FakeConnector()
    ws = fc.prepare()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._final_check_reserve_s = 0

    async def fetch(*_args: object) -> Tuple[Dict[str, object], bool]:
        return {"status": status, "error": "stale"}, True

    hub._confirm_fetch = fetch  # type: ignore[method-assign,assignment]
    # A started wait's default terminal states.
    predicate = _TargetPredicate(
        states=frozenset({"started"}), terminal_states=frozenset({"error", "destroying", "destroyed"})
    )
    try:
        with respx.mock(assert_all_called=False) as router:
            _Api(lambda _sid: "booting").install(router, _ticket)
            task = asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=10))
            await _until(lambda: len(_subscribed(ws)) > 0)
            ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "booting", "version": 1})
            ws.inject({"type": "event", "id": "abc-region-a", "status": "failed", "version": 2})
            with pytest.raises(SandboxTerminalStateError) as raised:
                await asyncio.wait_for(task, timeout=2)
        assert (raised.value.state, raised.value.raw_state, raised.value.reason) == (state, status, "stale")
    finally:
        await hub._close_hub()


@pytest.mark.anyio
@pytest.mark.parametrize("processing_ms", [0.0, 0.2])
async def test_a_refuted_burst_stays_batched_through_its_re_reads(
    monkeypatch: pytest.MonkeyPatch, processing_ms: float
) -> None:
    # 500 waits (no deadline) see `failed`@1 at once; every read shows
    # `booting`, so every report is refuted and re-read on the back-off. Each
    # re-read is counted from when the read's answer arrived, the same
    # instant for every sandbox one request read, so ids read together fall
    # due together whatever time judging the answer takes (here 0.2 ms per
    # sandbox, as on a loaded client): every back-off step is ceil(500 / 200)
    # batch requests, with no plain read. Five minutes on virtual time, the
    # spread fixed.
    clock = _VirtualTime(monkeypatch)
    monkeypatch.setattr(events_module, "_batch_spread", lambda: 1.0)
    fc = FakeConnector()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._final_check_reserve_s = 0
    hub._stale_sweep_tick_s = 0
    hub._client_ping_after_s = 1000.0
    apply_read = hub._apply_read

    def judged_slowly(confirm: events_module._Confirm, waiters: List[events_module._Waiter]) -> bool:
        clock.now += processing_ms / 1000
        return apply_read(confirm, waiters)

    hub._apply_read = judged_slowly  # type: ignore[method-assign]
    # When each batch request went out, and the re-read due times taken.
    sent: List[Tuple[float, int]] = []
    batch_request = hub._batch_request

    async def recorded(
        reader: events_module._Reader,
        ids: List[str],
        query: events_module.ReadQuery,
        *,
        timeout: Optional[float] = None,
    ) -> Tuple[Dict[str, events_module.JsonObject], bool, Dict[str, events_module.DaytonaError]]:
        sent.append((clock.now, len(ids)))
        return await batch_request(reader, ids, query, timeout=timeout)

    hub._batch_request = recorded  # type: ignore[method-assign]
    due: List[float] = []
    sleep = clock.sleep

    async def recording_sleep(delay: float) -> None:
        if 1.0 < delay <= 2.5:  # the first back-off step (2 s)
            due.append(clock.now + delay)
        await sleep(delay)

    monkeypatch.setattr(events_module, "_sleep", recording_sleep)
    ws = fc.prepare()
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    api = _Api(lambda _sid: "booting")
    ids = [f"sb{index}-region-a" for index in range(500)]
    tasks: List[asyncio.Task[WaitOutcome]] = []
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            tasks = [asyncio.create_task(hub.wait(sandbox_id, predicate, timeout=0)) for sandbox_id in ids]
            await clock.advance(0.1)
            assert sum(len(frame) for frame in _subscribed(ws)) >= 500
            for sandbox_id in ids:
                ws.inject({"type": "event", "id": sandbox_id, "status": "failed", "version": 1})
            # Every report reaches the first collection window before its
            # 20 ms pass (handling 500 frames takes no virtual time, but more
            # loop passes on some Python versions than one advance runs).
            await _until(lambda: sum(len(window.entries) for window in hub._confirm_windows.values()) == 500)
            await clock.advance(1.0)
            # The first read, answered: every sandbox's next read is due at
            # the same instant.
            assert len(due) == 500
            assert len(set(due)) == 1
            await clock.advance(300.0)
            assert api.single_reads == []
            steps: Dict[float, List[int]] = {}
            for at, count in sent:
                steps.setdefault(round(at, 6), []).append(count)
            # The first read and the steps at 2, 6, 14, 30 s, then every 30 s.
            assert len(steps) >= 12
            assert all(sorted(counts) == [100, 200, 200] for counts in steps.values()), steps
    finally:
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        await hub._close_hub()


@pytest.mark.anyio
@pytest.mark.parametrize("read_kind", ["plain", "batched"])
async def test_a_confirming_read_that_breaks_the_contract_fails_its_waits_with_it(read_kind: str) -> None:
    # The confirming read returns a booting sandbox whose label value is not a
    # string: the response breaks the contract, so the wait ends with that
    # BadRequestError rather than the terminal report.
    fc = FakeConnector()
    ws = fc.prepare()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._final_check_reserve_s = 0
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    ids = ["abc-region-a"] if read_kind == "plain" else ["abc-region-a", "def-region-a"]

    try:
        with respx.mock(assert_all_called=False) as router:
            api = _Api(lambda _sid: "booting")
            api.extra = lambda _sid: {"labels": {"broken": 123}}
            api.install(router, _ticket)
            tasks = [asyncio.create_task(hub.wait(i, predicate, timeout=0)) for i in ids]
            await _until(lambda: sum(len(frame) for frame in _subscribed(ws)) >= len(ids))
            for sandbox_id in ids:
                ws.inject({"type": "event", "id": sandbox_id, "status": "failed", "version": 1})
            for task in tasks:
                with pytest.raises(BadRequestError):
                    await asyncio.wait_for(task, timeout=2)
    finally:
        await hub._close_hub()


@pytest.mark.anyio
async def test_a_malformed_unrequested_item_does_not_make_an_omitted_id_missing(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # The batch answer omits the requested id and carries a malformed item no
    # request named, in a spelling that names no sandbox identity. The omitted
    # id may be its other spelling, so it is not concluded missing: a delete
    # does not report success.
    monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "0")
    client = _client(monkeypatch, FakeConnector())
    try:
        with respx.mock(assert_all_called=False) as router:
            router.delete(f"{_API_URL}/sandboxes/victim").respond(202, json={})
            batch = router.get(f"{_API_URL}/sandboxes/batch-wait").respond(
                200, json={"sandboxes": [{"id": "unexpected"}]}
            )
            sandbox = lazy_sandbox(client, "victim")
            with pytest.raises(RequestTimeoutError):
                await sandbox.delete(timeout=1.5)
        assert sandbox.state != "destroyed"
        assert batch.call_count >= 1
    finally:
        await client.close()


@pytest.mark.anyio
async def test_an_equal_version_correction_is_applied_while_a_snapshot_is_pending() -> None:
    # failed@7 is held and its confirming read refutes it (booting); a
    # re-subscribe is then pending when running@7 arrives: the correction is
    # applied at once, with no further read.
    fc = FakeConnector()
    ws = fc.prepare()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._final_check_reserve_s = 0
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    api = _Api(lambda _sid: "booting")
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            task = asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=0))
            await _until(lambda: len(_subscribed(ws)) == 1)
            ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "failed", "version": 7})
            await _until(lambda: len(api.single_reads) == 1)
            sock = next(iter(hub._sockets.values()))
            hub._enqueue_subscribe_ids(sock, ["abc-region-a"])
            await _until(lambda: len(_subscribed(ws)) == 2)
            assert "abc-region-a" in sock.snapshot_pending
            ws.inject({"type": "event", "id": "abc-region-a", "status": "running", "version": 7})
            outcome = await asyncio.wait_for(task, timeout=0.5)
        assert outcome.state == "started"
        assert len(api.single_reads) == 1
    finally:
        await hub._close_hub()


@pytest.mark.anyio
async def test_a_batch_items_toolbox_url_is_adopted_when_present(monkeypatch: pytest.MonkeyPatch) -> None:
    # Batch items carry no toolbox URL today; one that does is adopted as a
    # full read's is.
    monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "0")
    client = _client(monkeypatch, FakeConnector())
    item = {**_sandbox_detail_payload("victim", "running"), "toolbox_proxy_url": "https://toolbox-new.test"}
    try:
        with respx.mock(assert_all_called=False) as router:
            router.get(f"{_API_URL}/sandboxes/batch-wait").respond(200, json={"sandboxes": [item]})
            sandbox = lazy_sandbox(client, "victim")
            sandbox._toolbox_proxy_url = "https://toolbox-old.test"
            await sandbox.wait(timeout=5)
        assert sandbox.state == "started"
        adopted = urlsplit(sandbox._toolbox_proxy_url)
        assert (adopted.scheme, adopted.hostname) == ("https", "toolbox-new.test")
    finally:
        await client.close()


@pytest.mark.anyio
@pytest.mark.parametrize("spread", [1.0, 1.2])
async def test_a_held_read_is_renewed_after_its_rounds_lengthening(
    monkeypatch: pytest.MonkeyPatch, spread: float
) -> None:
    # A held batched read returns at its 30 s hold, past the next round's due
    # time: the next round waits the round's lengthening, (spread - 1) x the
    # interval, from when the answer arrived, the first renewal included (its
    # answer is the first status seen, a change), so clients refused together
    # do not renew their held reads in step. On virtual time, with the
    # round's spread fixed.
    clock = _VirtualTime(monkeypatch)
    monkeypatch.setattr(events_module, "_batch_spread", lambda: spread)
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=False), connector=FakeConnector())
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    sent: List[float] = []
    answered: List[float] = []

    class Reader:
        async def send(self, spec: RequestSpec) -> Dict[str, object]:
            if spec.on_send is not None:
                spec.on_send()
            sent.append(clock.now)
            await clock.sleep(30)
            answered.append(clock.now)
            ids = str((spec.params or {})["ids"]).split(",")
            return {"sandboxes": [_sandbox_detail_payload(sid, "booting") for sid in ids]}

    reader = Reader()
    task = asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=0, reader=reader))  # type: ignore[arg-type]
    try:
        await clock.advance(95)
        assert len(sent) >= 3
        # The first answer is a change (the first status seen): the interval is
        # the minimum 1 s, and the second round waits (spread - 1) x 1 s after
        # it. The second changed nothing: the interval has grown to 2 s, and
        # the third round waits (spread - 1) x 2 s after it.
        assert sent[1] - answered[0] == pytest.approx((spread - 1.0) * 1.0)
        assert sent[2] - answered[1] == pytest.approx((spread - 1.0) * 2.0)
    finally:
        task.cancel()
        await asyncio.gather(task, return_exceptions=True)
        await hub._close_hub()


@pytest.mark.anyio
@pytest.mark.parametrize("status", [500, 502, 504])
async def test_a_retry_hint_on_a_slow_transient_failure_counts_from_its_arrival(
    monkeypatch: pytest.MonkeyPatch, status: int
) -> None:
    # A batched read fails after 1.2 s with a transient status and a 1 s retry
    # hint: the next round goes out at least 1 s after that answer arrived,
    # not 1 s after the failed request was sent. On virtual time.
    clock = _VirtualTime(monkeypatch)
    monkeypatch.setattr(events_module, "_batch_spread", lambda: 1.0)
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=False), connector=FakeConnector())
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    sent: List[float] = []
    failed_at: List[float] = []

    class Reader:
        async def send(self, spec: RequestSpec) -> Dict[str, object]:
            if spec.on_send is not None:
                spec.on_send()
            sent.append(clock.now)
            if len(sent) == 1:
                await clock.sleep(1.2)
                failed_at.append(clock.now)
                raise create_error("gateway", status, None, "DAYTONA_API", retry_after_seconds=1)
            ids = str((spec.params or {})["ids"]).split(",")
            return {"sandboxes": [_sandbox_detail_payload(sid, "running") for sid in ids]}

    reader = Reader()
    task = asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=30, reader=reader))  # type: ignore[arg-type]
    try:
        await clock.advance(5)
        assert task.done() and task.result().state == "started"
        assert len(sent) == 2
        assert sent[1] - failed_at[0] >= 1.0
    finally:
        task.cancel()
        await asyncio.gather(task, return_exceptions=True)
        await hub._close_hub()


@pytest.mark.anyio
async def test_a_new_batch_gathers_its_first_read_but_not_past_its_earliest_budget(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # Final checks whose one reads fall due a few ms apart share a new batch's
    # first read; one with only a few ms left is read before its budget ends.
    # On virtual time, so a slow runner cannot spend the short budget.
    clock = _VirtualTime(monkeypatch)
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=False), connector=FakeConnector())
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    loop = asyncio.get_running_loop()
    sent: List[Tuple[float, List[str]]] = []

    class Reader:
        async def send(self, spec: RequestSpec) -> Dict[str, object]:
            ids = str(spec.params["ids"]).split(",")
            sent.append((clock.now, ids))
            return {"sandboxes": [_sandbox_detail_payload(i, "running") for i in ids]}

    reader = Reader()

    def final_check_read(sandbox_id: str, budget: float) -> asyncio.Future[WaitOutcome]:
        now = events_module._clock.monotonic()
        waiter = events_module._Waiter(
            sandbox_id=sandbox_id,
            predicate=predicate,
            future=loop.create_future(),
            deadline_at=now + budget,
            reader=reader,  # type: ignore[arg-type]
        )
        hub._waiters.setdefault(sandbox_id, []).append(waiter)
        hub._read_waiter(waiter, once=True)
        return waiter.future

    try:
        futures = []
        for index in range(5):
            futures.append(final_check_read(f"s{index}-region-a", 10))
            await clock.advance(0.002)
        await clock.advance(1)
        assert all(future.done() for future in futures)
        await asyncio.gather(*futures)
        assert len(sent) == 1 and len(sent[0][1]) == 5
        sent.clear()
        began = clock.now
        short = final_check_read("short-region-a", 0.006)
        await clock.advance(1)
        assert short.done()
        await short
        assert sent and sent[0][0] - began < 0.006
    finally:
        await hub._close_hub()


@pytest.mark.anyio
@pytest.mark.parametrize("read_kind", ["plain", "batched"])
async def test_a_wait_that_joins_after_the_shared_read_takes_its_metadata(
    monkeypatch: pytest.MonkeyPatch, read_kind: str
) -> None:
    # Wait A's confirming read of failed@1 refuted it (booting, with metadata
    # the handles do not have yet); wait B on another handle registers after
    # that read and the report repeats: B's handle takes the shared read.
    fc = FakeConnector()
    client = _client(monkeypatch, fc)
    ws = fc.prepare()
    ids = ["abc-region-a"] if read_kind == "plain" else ["abc-region-a", "def-region-a"]
    api = _Api(lambda _sid: "booting")
    api.extra = lambda _sid: {"name": "from read", "cpu": 4}
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            first = [asyncio.create_task(lazy_sandbox(client, i).wait(timeout=0)) for i in ids]
            await _until(lambda: sum(len(frame) for frame in _subscribed(ws)) >= len(ids))
            for sandbox_id in ids:
                ws.inject({"type": "event", "id": sandbox_id, "status": "failed", "version": 1})
            await _until(lambda: len(api.single_reads) + len(api.batches) == 1)
            await asyncio.sleep(0.05)
            other = lazy_sandbox(client, "abc-region-a")
            late = asyncio.create_task(other.wait(timeout=0))
            await asyncio.sleep(0.05)
            ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "failed", "version": 1})
            await _until(lambda: other.name == "from read", timeout=2)
            assert other.cpu == 4
            assert len(api.single_reads) + len(api.batches) == 1
            for sandbox_id in ids:
                ws.inject({"type": "event", "id": sandbox_id, "status": "running", "version": 2})
            await asyncio.wait_for(asyncio.gather(*first, late), timeout=2)
    finally:
        await client.close()


@pytest.mark.anyio
@pytest.mark.parametrize(("draw", "factor"), [("min", 1.0), ("max", 1.2)])
async def test_a_refuted_reports_back_off_is_only_ever_lengthened(
    monkeypatch: pytest.MonkeyPatch, draw: str, factor: float
) -> None:
    # The re-reads of a refuted report wait 2, 4, 8, 16 s, then every 30 s,
    # each lengthened by a random 0-20% and never shortened: with the draw at
    # its minimum the steps are exact, at its maximum 20% longer.
    monkeypatch.setattr(
        events_module.random, "uniform", (lambda a, b: a) if draw == "min" else (lambda a, b: b)
    )
    delays: List[float] = []
    # A clock that moves only in the sleeps, so each step is exact.
    now = [1000.0]
    monkeypatch.setattr("daytona.v2._clock.monotonic", lambda: now[0])

    async def record(seconds: float) -> None:
        if seconds != events_module._CONFIRM_WINDOW_S:
            delays.append(seconds)
        now[0] += seconds
        await asyncio.sleep(0)

    monkeypatch.setattr(events_module, "_sleep", record)
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=FakeConnector())

    async def booting(
        _reader: object, _sandbox_id: str, group: List[events_module._ConfirmEntry], _timeout: object
    ) -> None:
        for entry in group:
            entry.future.set_result(({"status": "booting"}, True))

    hub._confirm_single = booting  # type: ignore[method-assign,assignment]
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    loop = asyncio.get_running_loop()
    sock = events_module._SocketState(key=_region_key("region-a"), region="region-a")
    sock.subscriptions.add("abc-region-a")
    hub._sockets = {_region_key("region-a"): sock}
    waiter = events_module._Waiter(
        sandbox_id="abc-region-a", predicate=predicate, future=loop.create_future()
    )
    hub._waiters["abc-region-a"] = [waiter]
    confirm = events_module._Confirm(
        key=("failed", 1), report=WaitOutcome("error", "failed", None), ids=["abc-region-a"]
    )
    sock.confirms["abc-region-a"] = confirm
    task = asyncio.create_task(hub._confirm_reads(sock, "abc-region-a", confirm))
    try:
        await _until(lambda: len(delays) >= 6)
        expected = [2.0, 4.0, 8.0, 16.0, 30.0, 30.0]
        assert delays[:6] == pytest.approx([d * factor for d in expected])
        assert all(delay >= step for delay, step in zip(delays, expected))
    finally:
        task.cancel()
        await asyncio.gather(task, return_exceptions=True)
        hub._waiters.clear()
        waiter.future.cancel()
        await hub._close_hub()


@pytest.mark.anyio
async def test_a_frame_version_rule_drops_is_no_report(monkeypatch: pytest.MonkeyPatch) -> None:
    # failed@2 is refuted by its read (booting). Older frames with other
    # statuses (lost@1, booting@1) are dropped by version_rule: they trigger no
    # read and leave the back-off as it is (the next re-read is still due on
    # schedule).
    _scaled_rereads(monkeypatch, 0.05)
    monkeypatch.setattr(events_module.random, "uniform", lambda a, b: a)
    fc = FakeConnector()
    ws = fc.prepare()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._final_check_reserve_s = 0
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    api = _Api(lambda _sid: "booting")
    loop = asyncio.get_running_loop()
    read_at: List[float] = []
    original = api.status

    def status(sandbox_id: str) -> Optional[str]:
        read_at.append(loop.time())
        return original(sandbox_id)

    api.status = status
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            task = asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=0))
            await _until(lambda: len(_subscribed(ws)) == 1)
            ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "booting", "version": 1})
            ws.inject({"type": "event", "id": "abc-region-a", "status": "failed", "version": 2})
            await _until(lambda: len(read_at) == 1)
            ws.inject({"type": "event", "id": "abc-region-a", "status": "lost", "version": 1})
            ws.inject({"type": "event", "id": "abc-region-a", "status": "booting", "version": 1})
            await asyncio.sleep(0.05)
            assert len(read_at) == 1
            sock = next(iter(hub._sockets.values()))
            assert "abc-region-a" in sock.confirms
            await _until(lambda: len(read_at) == 2, timeout=2)
            assert read_at[1] - read_at[0] >= 0.1
            task.cancel()
            await asyncio.gather(task, return_exceptions=True)
    finally:
        await hub._close_hub()


@pytest.mark.anyio
async def test_a_permanent_mint_404_falls_back_for_that_socket_only_and_is_never_retried(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # The mint for region-a answers 404 (permanent): only region-a's waits are
    # read in batches, and that socket is never minted again, even past the
    # socket retry; a wait on region-b still rides its socket.
    monkeypatch.setattr(events_module, "_fallback_retry_pause", lambda: 0.05)
    fc = FakeConnector()
    ws_b = fc.prepare()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    api = _Api(lambda _sid: "running")
    mints: Dict[str, int] = collections.defaultdict(int)

    def mint(request: httpx.Request) -> httpx.Response:
        region = request.url.path.split("/")[-2]
        mints[region] += 1
        if region == "region-a":
            return httpx.Response(404, json={"code": "NOT_FOUND", "message": "no events"})
        return _ticket()

    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            router.post(url__regex=r"/events/[^/]+/ticket$").mock(side_effect=mint)
            outcome = await asyncio.wait_for(hub.wait("abc-region-a", predicate, timeout=10), timeout=5)
            assert outcome.state == "started"
            assert len(api.batches) == 1
            on_b = asyncio.create_task(hub.wait("def-region-b", predicate, timeout=10))
            await _until(lambda: _subscribed(ws_b) == [["def-region-b"]])
            ws_b.inject({"type": "snapshot", "id": "def-region-b", "status": "running", "version": 1})
            assert (await asyncio.wait_for(on_b, timeout=2)).state == "started"
            assert len(api.batches) == 1
            # Past the socket retry, region-a is still not minted again.
            await asyncio.wait_for(hub.wait("ghi-region-a", predicate, timeout=10), timeout=5)
            await asyncio.sleep(0.3)
            assert mints == {"region-a": 1, "region-b": 1}
    finally:
        await hub._close_hub()


@pytest.mark.anyio
@pytest.mark.parametrize("join_after", [0.005, 0.08])
async def test_a_long_wait_that_joins_a_short_waits_confirming_read_keeps_its_own_budget(
    join_after: float,
) -> None:
    # Wait A (0.3 s) starts the confirming read of failed@2; wait B (10 s)
    # joins it, inside the collection window (the request is bounded by B's
    # budget) or after the request went out with A's (a request cut short by
    # a bound B did not set is no read for B: B reads again). B never takes
    # the report from A's budget.
    fc = FakeConnector()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._final_check_reserve_s = 0
    ws = fc.prepare()
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    timeouts: List[Optional[str]] = []

    async def single(request: httpx.Request) -> httpx.Response:
        timeouts.append(str(request.extensions.get("timeout")))
        if len(timeouts) == 1:
            await asyncio.sleep(1.0)  # slow: still booting
        return httpx.Response(200, json=_sandbox_detail_payload("abc-region-a", "booting"))

    try:
        with respx.mock(assert_all_called=False) as router:
            router.post(url__regex=r"/events/[^/]+/ticket$").mock(side_effect=lambda _r: _ticket())
            router.get(url__regex=r"/sandboxes/abc-region-a$").mock(side_effect=single)
            first = asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=0.3))
            await _until(lambda: len(_subscribed(ws)) >= 1)
            ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "booting", "version": 1})
            await asyncio.sleep(0.01)
            ws.inject({"type": "event", "id": "abc-region-a", "status": "failed", "version": 2})
            await asyncio.sleep(join_after)
            second = asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=10))
            with pytest.raises(SandboxTerminalStateError):
                await first
            await _until(lambda: len(timeouts) >= (1 if join_after < 0.02 else 2), timeout=3)
            await asyncio.sleep(1.1)
            assert not second.done()
            ws.inject({"type": "event", "id": "abc-region-a", "status": "running", "version": 3})
            assert (await asyncio.wait_for(second, timeout=2)).state == "started"
    finally:
        await hub._close_hub()


@pytest.mark.anyio
@pytest.mark.parametrize("phase", ["window", "request"])
async def test_a_confirming_read_ends_when_the_hub_closes(phase: str) -> None:
    # A close while the read waits in its collection window, or while its
    # request is on the wire: the request is cancelled (or never sent) before
    # the close returns, and the wait ends with the closed-client error.
    fc = FakeConnector()
    ws = fc.prepare()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._final_check_reserve_s = 0
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    started_reads: List[str] = []
    cancelled: List[str] = []

    async def single(request: httpx.Request) -> httpx.Response:
        started_reads.append(request.url.path)
        try:
            await asyncio.sleep(30)
        except asyncio.CancelledError:
            cancelled.append(request.url.path)
            raise
        return httpx.Response(200, json=_sandbox_detail_payload("abc-region-a", "booting"))

    with respx.mock(assert_all_called=False) as router:
        router.post(url__regex=r"/events/[^/]+/ticket$").mock(side_effect=lambda _r: _ticket())
        router.get(url__regex=r"/sandboxes/abc-region-a$").mock(side_effect=single)
        waiting = asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=0))
        await _until(lambda: len(_subscribed(ws)) == 1)
        ws.inject({"type": "event", "id": "abc-region-a", "status": "failed", "version": 1})
        if phase == "request":
            await _until(lambda: len(started_reads) == 1)
        else:
            await asyncio.sleep(0.005)
        await hub._close_hub()
        assert cancelled == started_reads
        assert len(started_reads) == (1 if phase == "request" else 0)
        with pytest.raises(ClientClosedError):
            await asyncio.wait_for(waiting, timeout=1)
        await asyncio.sleep(0.05)
        assert len(started_reads) == (1 if phase == "request" else 0)


_BAD_TOOLBOX_URL = {"toolbox_proxy_url": "https://{sandbox_id}.invalid"}


@pytest.mark.anyio
@pytest.mark.parametrize("timeout", [0, 5])
async def test_a_batch_item_the_handle_cannot_take_fails_only_its_own_wait(
    monkeypatch: pytest.MonkeyPatch, timeout: float
) -> None:
    # One batch answers two waits: one item carries a field that breaks the
    # contract (the handle refuses it), the other is already running. The bad
    # one fails alone with that error; delivery goes on, so the good one
    # resolves, bounded or not.
    monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "0")
    client = _client(monkeypatch, FakeConnector())
    api = _Api(lambda _sid: "running")
    api.extra = lambda sid: dict(_BAD_TOOLBOX_URL) if sid == "bad-region-a" else {}
    tasks: List[asyncio.Task[None]] = []
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            tasks = [
                asyncio.create_task(lazy_sandbox(client, sid).wait(timeout=timeout))
                for sid in ("bad-region-a", "good-region-a")
            ]
            results = await asyncio.wait_for(asyncio.gather(*tasks, return_exceptions=True), timeout=4)
        assert isinstance(results[0], BadRequestError)
        assert not isinstance(results[1], BaseException)
        assert len(api.batches) == 1
    finally:
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        await client.close()


@pytest.mark.anyio
@pytest.mark.parametrize("ids", [["bad-region-a"], ["bad-region-a", "good-region-a"]])
async def test_a_confirming_read_the_handle_cannot_take_fails_only_its_own_wait(
    monkeypatch: pytest.MonkeyPatch, ids: List[str]
) -> None:
    # Unbounded waits see failed@1; the confirming read of the bad sandbox
    # carries a field that breaks the contract, the good one shows running.
    # The bad wait fails with that error (it does not hang), and the good one
    # resolves.
    monkeypatch.delenv("DAYTONA_SANDBOX_EVENTS", raising=False)
    connector = FakeConnector()
    ws = connector.prepare()
    client = _client(monkeypatch, connector)
    api = _Api(lambda _sid: "running")
    api.extra = lambda sid: dict(_BAD_TOOLBOX_URL) if sid == "bad-region-a" else {}
    tasks: List[asyncio.Task[None]] = []
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            hub = client._acquire_hub()
            assert hub is not None
            hub._final_check_reserve_s = 0
            tasks = [asyncio.create_task(lazy_sandbox(client, sid).wait(timeout=0)) for sid in ids]
            await _until(lambda: sum(map(len, _subscribed(ws))) >= len(ids))
            for sid in ids:
                ws.inject({"type": "event", "id": sid, "status": "failed", "version": 1})
            results = await asyncio.wait_for(asyncio.gather(*tasks, return_exceptions=True), timeout=4)
        assert isinstance(results[0], BadRequestError), results
        assert not any(isinstance(result, BaseException) for result in results[1:]), results
    finally:
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        await client.close()


@pytest.mark.anyio
async def test_a_learned_endpoints_not_found_for_an_untagged_id_routed_by_its_hint_is_retried_by_region() -> (
    None
):
    # An untagged id is routed by its region hint to the endpoint that region
    # learned; that endpoint answers NOT_FOUND (was_known=true): the client
    # forgets it and subscribes once more on the region's socket, instead of
    # concluding the sandbox is gone (a delete must not report done).
    sandbox_id = "0b8e4a8e5d0c4c8a9f3e2d1c0b9a8e70"
    fc = FakeConnector()
    learned_ws = fc.prepare()
    region_ws = fc.prepare()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._final_check_reserve_s = 0
    for_destroyed = _TargetPredicate(states=frozenset({"destroyed"}), terminal_states=frozenset({"error"}))
    api = _Api(lambda _sid: "running")
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            hub.learn(sandbox_id, "learned-endpoint", "region-a")
            waiting = asyncio.create_task(
                hub.wait(sandbox_id, for_destroyed, timeout=0, region_hint="region-a")
            )
            await _until(lambda: _subscribed(learned_ws) == [[sandbox_id]])
            learned_ws.inject({"type": "error", "id": sandbox_id, "code": "NOT_FOUND", "was_known": True})
            await _until(lambda: [sandbox_id] in _subscribed(region_ws))
            assert not waiting.done()
            # One socket per route: the learned one, then the region's.
            assert fc.connection_count() == 2
            region_ws.inject({"type": "snapshot", "id": sandbox_id, "status": "deleted", "version": 2})
            assert (await asyncio.wait_for(waiting, timeout=2)).state == "destroyed"
    finally:
        await hub._close_hub()


@pytest.mark.anyio
@pytest.mark.parametrize("spelling", ["braced", "urn"])
async def test_braced_and_urn_uuid_spellings_carry_no_region_tag(spelling: str) -> None:
    # A braced or URN UUID carries no region tag (its hyphens are the UUID's):
    # 500 such waits in one region share batches of up to 200, instead of
    # each reading alone under a bogus region taken from its hyphens.
    def spell(index: int) -> str:
        uuid_text = f"0b8e4a8e-{index + 1:04x}-4c8a-9f3e-2d1c0b9a8e70"
        return "{" + uuid_text + "}" if spelling == "braced" else f"urn:uuid:{uuid_text}"

    assert events_module.region_of(spell(0)) == "_"
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=False), connector=FakeConnector())
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    api = _Api(lambda _sid: "running")
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            await asyncio.wait_for(
                asyncio.gather(
                    *(
                        hub.wait(spell(index), predicate, timeout=30, region_hint="region-a")
                        for index in range(500)
                    )
                ),
                timeout=20,
            )
        assert len(api.batches) == 3
    finally:
        await hub._close_hub()


async def _loop_passes(count: int = 200) -> None:
    for _ in range(count):
        await asyncio.sleep(0)


@pytest.mark.anyio
@pytest.mark.parametrize("kind", ["hub", "wait", "delete"])
async def test_a_wait_registering_on_a_refuted_held_target_is_not_decided_by_it(
    monkeypatch: pytest.MonkeyPatch, kind: str
) -> None:
    # An unbounded wait for started sees deleted@9; its confirming read shows
    # booting, which refutes the report, and the socket keeps deleted@9
    # held. A later wait for destroyed (the hub's, a public wait() or
    # delete()) registers on that held state: a repeat of a refuted report
    # decides nothing, not even for a wait whose target it is. It judges the
    # stored read (booting) and keeps waiting, with no new read.
    fc = FakeConnector()
    client = _client(monkeypatch, fc)
    ws = fc.prepare()
    api = _Api(lambda _sid: "booting")
    sid = "abc-region-a"
    tasks: List[asyncio.Task[object]] = []
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            deleted = router.delete(url__regex=r"/sandboxes/[^/]+$").mock(
                return_value=httpx.Response(202, json={})
            )
            sandbox = lazy_sandbox(client, sid)
            tasks.append(asyncio.create_task(sandbox.wait(until="started", timeout=0)))
            await _until(lambda: len(_subscribed(ws)) == 1)
            ws.inject({"type": "snapshot", "id": sid, "status": "deleted", "version": 9})
            hub = client._hub
            assert hub is not None
            await _until(lambda: bool(next(iter(hub._sockets.values())).refuted))
            assert api.single_reads == [sid]
            other = lazy_sandbox(client, sid)
            if kind == "hub":
                predicate = _TargetPredicate(
                    states=frozenset({"destroyed"}), terminal_states=frozenset({"error"})
                )
                tasks.append(asyncio.create_task(hub.wait(sid, predicate, timeout=0)))
            elif kind == "wait":
                tasks.append(asyncio.create_task(other.wait(until="destroyed", timeout=0)))
            else:
                tasks.append(asyncio.create_task(other.delete(timeout=0)))
                await _until(lambda: deleted.called)
            await _loop_passes()
            assert not tasks[0].done() and not tasks[1].done()
            assert other.state != "destroyed"
            assert api.single_reads == [sid]
    finally:
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        await client.close()


@pytest.mark.anyio
@pytest.mark.parametrize("reread", ["refutes", "fails"])
async def test_a_wait_whose_target_is_a_refuted_report_keeps_its_re_reads_after_the_refuting_wait_leaves(
    monkeypatch: pytest.MonkeyPatch, reread: str
) -> None:
    # Wait A (for started) sees deleted@1, and its read shows booting, which
    # refutes the report. Wait B (for destroyed, no deadline) registers on
    # the held report and is not decided by it. A leaves. The next re-read
    # still shows booting (or fails); the platform then commits the report,
    # which sends no frame. B depends on the re-reads: the one after shows
    # deleted and ends it. On virtual time.
    clock = _VirtualTime(monkeypatch)
    monkeypatch.setattr(events_module, "_batch_spread", lambda: 1.0)
    fc = FakeConnector()
    ws = fc.prepare()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._final_check_reserve_s = 0
    hub._client_ping_after_s = 1000.0
    committed = [False]
    api = _Api(lambda _sid: "deleted" if committed[0] else "booting")
    started = _TargetPredicate(
        states=frozenset({"started"}), terminal_states=frozenset({"destroyed", "error"})
    )
    gone = _TargetPredicate(states=frozenset({"destroyed"}), terminal_states=frozenset({"error"}))
    sid = "abc-region-a"
    tasks: List[asyncio.Task[WaitOutcome]] = []
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            first = asyncio.create_task(hub.wait(sid, started, timeout=0))
            tasks.append(first)
            await clock.advance(0.1)
            assert len(_subscribed(ws)) == 1
            ws.inject({"type": "snapshot", "id": sid, "status": "deleted", "version": 1})
            await clock.advance(0.1)
            assert api.single_reads == [sid]
            later = asyncio.create_task(hub.wait(sid, gone, timeout=0))
            tasks.append(later)
            await clock.advance(0.1)
            assert not later.done()
            first.cancel()
            await asyncio.gather(first, return_exceptions=True)
            # The 2 s re-read: booting again, or a failure.
            if reread == "fails":
                api.single_status = 503
            await clock.advance(2.5)
            assert len(api.single_reads) == 2
            assert not later.done()
            api.single_status = None
            committed[0] = True
            # The 4 s re-read shows the committed report.
            await clock.advance(5.0)
            assert later.done()
            assert later.result().state == "destroyed"
            assert len(api.single_reads) == 3
    finally:
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        await hub._close_hub()


@pytest.mark.anyio
async def test_a_refuted_reports_re_reads_stop_when_only_waits_it_does_not_concern_remain(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # Wait A (for started) sees deleted@1, and its read shows booting, which
    # refutes the report. Wait B (for destroyed) registers on the held report
    # and keeps the re-reads going; a third wait, for stopped, is one the
    # report neither ends nor fails. A leaves, the 2 s re-read refutes the
    # report again, and B leaves during the 4 s back-off: the stream decides
    # the remaining wait, so no re-read is made for it. On virtual time.
    clock = _VirtualTime(monkeypatch)
    monkeypatch.setattr(events_module, "_batch_spread", lambda: 1.0)
    fc = FakeConnector()
    ws = fc.prepare()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._final_check_reserve_s = 0
    hub._client_ping_after_s = 1000.0
    api = _Api(lambda _sid: "booting")
    started = _TargetPredicate(
        states=frozenset({"started"}), terminal_states=frozenset({"destroyed", "error"})
    )
    gone = _TargetPredicate(states=frozenset({"destroyed"}), terminal_states=frozenset({"error"}))
    stopped = _TargetPredicate(states=frozenset({"stopped"}), terminal_states=frozenset({"error"}))
    sid = "abc-region-a"
    tasks: List[asyncio.Task[WaitOutcome]] = []
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            first = asyncio.create_task(hub.wait(sid, started, timeout=0))
            unconcerned = asyncio.create_task(hub.wait(sid, stopped, timeout=0))
            tasks += [first, unconcerned]
            await clock.advance(0.1)
            assert len(_subscribed(ws)) == 1
            ws.inject({"type": "snapshot", "id": sid, "status": "deleted", "version": 1})
            await clock.advance(0.1)
            assert api.single_reads == [sid]
            later = asyncio.create_task(hub.wait(sid, gone, timeout=0))
            tasks.append(later)
            await clock.advance(0.1)
            first.cancel()
            await asyncio.gather(first, return_exceptions=True)
            await clock.advance(2.5)
            assert len(api.single_reads) == 2
            later.cancel()
            await asyncio.gather(later, return_exceptions=True)
            await clock.advance(120.0)
            assert len(api.single_reads) == 2
            assert not unconcerned.done()
    finally:
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        await hub._close_hub()


@pytest.mark.anyio
async def test_a_late_wait_a_refuted_report_would_fail_restarts_its_stopped_re_reads(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # Wait A (for started) sees deleting@1, and its read shows booting, which
    # refutes the report. A delete's wait (for destroyed) holds the id: the
    # report is neither its target nor a terminal state of it. A leaves, and
    # the re-reads stop. A later unbounded wait for started joins on the held
    # repeat: the stored read refutes the report for it, and the report would
    # fail it, so the re-reads go on; the platform then commits deleting with
    # no new frame, and the next re-read raises it. On virtual time.
    clock = _VirtualTime(monkeypatch)
    monkeypatch.setattr(events_module, "_batch_spread", lambda: 1.0)
    fc = FakeConnector()
    ws = fc.prepare()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._final_check_reserve_s = 0
    hub._client_ping_after_s = 1000.0
    committed = [False]
    api = _Api(lambda _sid: "deleting" if committed[0] else "booting")
    started = _TargetPredicate(
        states=frozenset({"started"}), terminal_states=frozenset({"error", "destroying", "destroyed"})
    )
    gone = _TargetPredicate(states=frozenset({"destroyed"}), terminal_states=frozenset({"error"}))
    sid = "abc-region-a"
    tasks: List[asyncio.Task[WaitOutcome]] = []
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            # The server keeps reporting deleting@1 (every re-subscribe).
            _answer_on_send(ws, lambda _sid: "deleting", fixed_version=1)
            first = asyncio.create_task(hub.wait(sid, started, timeout=0))
            deleting = asyncio.create_task(hub.wait(sid, gone, timeout=0))
            tasks += [first, deleting]
            await clock.advance(0.2)
            assert api.single_reads == [sid]
            first.cancel()
            await asyncio.gather(first, return_exceptions=True)
            # The 2 s back-off ends with no wait the report concerns: no read.
            await clock.advance(30.0)
            assert api.single_reads == [sid]
            late = asyncio.create_task(hub.wait(sid, started, timeout=0))
            tasks.append(late)
            await clock.advance(0.1)
            assert not late.done()
            committed[0] = True
            # The re-reads go on for it: the next one shows the commit.
            await clock.advance(5.0)
            assert late.done()
            with pytest.raises(SandboxTerminalStateError) as raised:
                late.result()
            assert (raised.value.state, raised.value.raw_state) == ("destroying", "deleting")
            assert len(api.single_reads) == 2
            assert not deleting.done()
    finally:
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        await hub._close_hub()


@pytest.mark.anyio
async def test_a_late_wait_a_stored_read_refutes_a_report_for_starts_its_re_reads(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # Wait A (for started; stopped fails it) sees stopped@1, and its read
    # shows running, which ends A: no wait found the report refuted, so no
    # re-read follows. A wait that stopped does not concern holds the id. A
    # later unbounded wait for paused (started and stopped fail it) joins on
    # the held stopped@1: the stored read (running) refutes the report for
    # it, so the report is now refuted and its re-reads start; the platform
    # then commits stopped with no new frame, and the next re-read raises it.
    # On virtual time.
    clock = _VirtualTime(monkeypatch)
    monkeypatch.setattr(events_module, "_batch_spread", lambda: 1.0)
    fc = FakeConnector()
    ws = fc.prepare()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._final_check_reserve_s = 0
    hub._client_ping_after_s = 1000.0
    committed = [False]
    api = _Api(lambda _sid: "stopped" if committed[0] else "running")
    started = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"stopped", "error"}))
    gone = _TargetPredicate(states=frozenset({"destroyed"}), terminal_states=frozenset({"error"}))
    paused = _TargetPredicate(
        states=frozenset({"paused"}), terminal_states=frozenset({"started", "stopped", "error"})
    )
    sid = "abc-region-a"
    tasks: List[asyncio.Task[WaitOutcome]] = []
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            # The server keeps reporting stopped@1 (every re-subscribe).
            _answer_on_send(ws, lambda _sid: "stopped", fixed_version=1)
            first = asyncio.create_task(hub.wait(sid, started, timeout=0))
            holding = asyncio.create_task(hub.wait(sid, gone, timeout=0))
            tasks += [first, holding]
            await clock.advance(0.2)
            assert api.single_reads == [sid]
            assert first.done() and first.result().state == "started"
            late = asyncio.create_task(hub.wait(sid, paused, timeout=0))
            tasks.append(late)
            await clock.advance(0.1)
            assert not late.done()
            committed[0] = True
            await clock.advance(5.0)
            assert late.done()
            with pytest.raises(SandboxTerminalStateError) as raised:
                late.result()
            assert (raised.value.state, raised.value.raw_state) == ("stopped", "stopped")
            assert len(api.single_reads) == 2
    finally:
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        await hub._close_hub()


@pytest.mark.anyio
async def test_a_refuted_held_target_moved_by_a_rekey_does_not_decide_a_new_wait() -> None:
    # As above, but before the later wait registers its region learns an
    # endpoint whose socket already exists (another region's): the region's
    # socket merges into it, keeping its held states. The move drops the
    # refutation (confirmations are per socket), so it must not carry the
    # refuted deleted@9 either: the later wait for destroyed is not decided
    # by it, and no read is made for it before the new socket's own snapshot.
    fc = FakeConnector()
    ws_a = fc.prepare()
    ws_e = fc.prepare()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._final_check_reserve_s = 0
    api = _Api(lambda _sid: "booting")
    started = _TargetPredicate(
        states=frozenset({"started"}), terminal_states=frozenset({"destroyed", "error"})
    )
    gone = _TargetPredicate(states=frozenset({"destroyed"}), terminal_states=frozenset({"error"}))
    sid = "abc-region-a"
    tasks: List[asyncio.Task[WaitOutcome]] = []
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            tasks.append(asyncio.create_task(hub.wait(sid, started, timeout=0)))
            await _until(lambda: bool(_subscribed(ws_a)))
            ws_a.inject({"type": "snapshot", "id": sid, "status": "deleted", "version": 9})
            await _until(lambda: bool(hub._sockets[hub._socket_key_for(sid, None)[0]].refuted))
            assert api.single_reads == [sid]
            # Another region's sandbox learns endpoint E: its socket exists.
            hub.learn("x-region-b", "E")
            tasks.append(asyncio.create_task(hub.wait("x-region-b", started, timeout=0)))
            await _until(lambda: bool(_subscribed(ws_e)))
            # Region a learns the same endpoint: its socket merges into E,
            # and the later wait registers in the same step, before E's
            # re-subscribe of the moved id goes out (its snapshot is not yet
            # on its way, so the held state is visible).

            async def learn_then_wait() -> WaitOutcome:
                hub.learn(sid, "E")
                return await hub.wait(sid, gone, timeout=0)

            later = asyncio.create_task(learn_then_wait())
            tasks.append(later)
            await _loop_passes()
            assert not later.done()
            assert not tasks[0].done()
            assert api.single_reads == [sid]
    finally:
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        await hub._close_hub()


@pytest.mark.anyio
async def test_an_older_frame_under_another_spelling_keeps_the_confirmation() -> None:
    # Waits on two spellings of one sandbox. failed@2 under the first starts
    # a confirming read; while it is on the wire, booting@1 arrives under the
    # second spelling, whose own version is older. Versions are kept per
    # spelling, but the report belongs to the sandbox: that older frame
    # neither stops the read nor starts another, and the read decides.
    lower = f"{'abcdef' * 5}a0"
    upper = "A" + lower[1:]
    fc = FakeConnector()
    ws = fc.prepare()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._final_check_reserve_s = 0
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    release = asyncio.Event()
    reads: List[str] = []

    async def read(request: httpx.Request) -> httpx.Response:
        reads.append(str(request.url))
        await release.wait()
        return httpx.Response(200, json=_sandbox_detail_payload(lower, "failed"))

    tasks: List[asyncio.Task[WaitOutcome]] = []
    try:
        with respx.mock(assert_all_called=False) as router:
            router.post(url__regex=r"/events/[^/]+/ticket$").mock(side_effect=lambda _r: _ticket())
            router.get(url__regex=r"/sandboxes/[^/]+$").mock(side_effect=read)
            tasks = [asyncio.create_task(hub.wait(sid, predicate, timeout=0)) for sid in (lower, upper)]
            await _until(lambda: sum(map(len, _subscribed(ws))) >= 2)
            ws.inject({"type": "event", "id": lower, "status": "failed", "version": 2})
            await _until(lambda: len(reads) == 1)
            ws.inject({"type": "event", "id": upper, "status": "booting", "version": 1})
            await asyncio.sleep(0)
            release.set()
            with pytest.raises(SandboxTerminalStateError):
                await asyncio.wait_for(asyncio.shield(tasks[0]), timeout=2)
        assert len(reads) == 1
    finally:
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        await hub._close_hub()


@pytest.mark.anyio
@pytest.mark.parametrize(("sandboxes", "spellings", "gap"), [(1, 256, 0.0), (2, 3, 0.0), (1, 8, 0.03)])
async def test_confirming_reads_count_sandboxes_not_spellings(
    monkeypatch: pytest.MonkeyPatch, sandboxes: int, spellings: int, gap: float
) -> None:
    # Waits on several case spellings of each sandbox see one terminal report
    # per spelling: the confirming read carries each sandbox once (a lone one
    # as a plain read), and its answer reaches every spelling. The reports
    # after the first arrive after its collection window (and its read)
    # ended: they share the stored read of the sandbox's report, whatever the
    # spelling, instead of starting reads of their own. With a gap, each
    # report arrives longer than a collection window after the one before
    # (frames handled slowly): still one read in all. The back-off re-read
    # (2 s after the read) is out of the test's reach, so a slow runner's
    # delivery cannot turn it into a second read.
    monkeypatch.setattr(events_module, "_CONFIRM_REREAD_S", (3600.0,))
    monkeypatch.setattr(events_module, "_CONFIRM_REREAD_MAX_S", 3600.0)

    def spell(sandbox: int, index: int) -> str:
        hex_text = f"{'abcdef' * 5}a{sandbox}"
        return "".join(c.upper() if i < 8 and index & (1 << i) else c for i, c in enumerate(hex_text))

    ids = [spell(sandbox, index) for sandbox in range(sandboxes) for index in range(spellings)]
    assert len(set(ids)) == len(ids)
    assert len({events_module.sandbox_identity(sid) for sid in ids}) == sandboxes
    fc = FakeConnector()
    ws = fc.prepare()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._final_check_reserve_s = 0
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    asked: List[List[str]] = []

    def read(request: httpx.Request) -> httpx.Response:
        query = parse_qs(urlsplit(str(request.url)).query)
        names = query["ids"][0].split(",") if query else [request.url.path.rsplit("/", 1)[1]]
        asked.append(names)
        items = [_sandbox_detail_payload(sid, "booting") for sid in names]
        return httpx.Response(200, json={"sandboxes": items} if query else items[0])

    tasks: List[asyncio.Task[WaitOutcome]] = []
    try:
        with respx.mock(assert_all_called=False) as router:
            router.post(url__regex=r"/events/[^/]+/ticket$").mock(side_effect=lambda _r: _ticket())
            router.get(url__regex=r"/sandboxes/[^/]+$").mock(side_effect=read)
            tasks = [asyncio.create_task(hub.wait(sid, predicate, timeout=0)) for sid in ids]
            await _until(lambda: sum(map(len, _subscribed(ws))) >= len(ids))
            ws.inject({"type": "event", "id": ids[0], "status": "failed", "version": 1})
            sock = next(iter(hub._sockets.values()))
            await _until(lambda: len(sock.refuted) == 1)
            for sid in ids[1:]:
                await asyncio.sleep(gap)
                ws.inject({"type": "event", "id": sid, "status": "failed", "version": 1})
            await _until(lambda: len(sock.refuted) == sandboxes)
            await _until(lambda: sum(len(confirm.judged) for confirm in sock.confirms.values()) == len(ids))
        # One read for the first report; one batch for the other sandboxes'
        # first reports (none for a sandbox whose report was already read).
        assert sum(len(names) for names in asked) == sandboxes
        assert all(len({events_module.sandbox_identity(n) for n in names}) == len(names) for names in asked)
        assert [confirm.reads for confirm in sock.confirms.values()] == [1] * sandboxes
    finally:
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        await hub._close_hub()


@pytest.mark.anyio
async def test_a_subscribe_queued_behind_the_budget_skips_ids_whose_waits_left() -> None:
    # A re-subscribe of 400 ids waits for subscribe budget; meanwhile every
    # wait ends. When the budget allows, nothing is sent for them and no send
    # time is kept: the per-id maps stay empty.
    fc = FakeConnector()
    ws = fc.prepare()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    ids = [f"queued{index}-region-a" for index in range(400)]
    try:
        with respx.mock(assert_all_called=False) as router:
            _Api(lambda _sid: "booting").install(router, _ticket)
            waits = [asyncio.create_task(hub.wait(sid, predicate, timeout=0)) for sid in ids]
            await _until(lambda: sum(map(len, _subscribed(ws))) == len(ids))
            sock = next(iter(hub._sockets.values()))
            sock.subscribe_tokens, sock.subscribe_tokens_at = 0.0, events_module._clock.monotonic()
            resend = asyncio.create_task(hub._send_subscribe_ids(sock, ids))
            await asyncio.sleep(0)
            for sid in ids:
                ws.inject({"type": "event", "id": sid, "status": "running", "version": 2})
            await asyncio.wait_for(asyncio.gather(*waits), timeout=5)
            frames_before = len(_subscribed(ws))
            await asyncio.wait_for(resend, timeout=5)
        assert len(_subscribed(ws)) == frames_before
        assert not sock.sent_at
        assert not sock.last_sent
    finally:
        await hub._close_hub()


@pytest.mark.anyio
@pytest.mark.parametrize("answer", [200, 401, 404, 503])
async def test_a_newer_target_delivered_during_a_confirming_read_wins_over_its_answer(
    monkeypatch: pytest.MonkeyPatch, answer: int
) -> None:
    # The wait's confirming read of failed@1 is on the wire; two repeats of
    # the report, then running@2, arrive meanwhile. The read then answers
    # (the report's state, a refusal, a not-found or a failure): the newer
    # target already delivered wins, and nothing else is read.
    clock = _VirtualTime(monkeypatch)
    fc = FakeConnector()
    ws = fc.prepare()
    hub = WaitHub(
        _API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True, reconcile_interval=0), connector=fc
    )
    hub._final_check_reserve_s = 0
    release = asyncio.Event()
    reads: List[str] = []

    async def single(request: httpx.Request) -> httpx.Response:
        reads.append(request.url.path)
        await release.wait()
        if answer != 200:
            return httpx.Response(answer, json={"code": "REFUSED", "message": "refused", "source": "API"})
        return httpx.Response(200, json=_sandbox_detail_payload("abc-region-a", "failed"))

    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    try:
        with respx.mock(assert_all_called=False) as router:
            router.post(url__regex=r"/events/[^/]+/ticket$").mock(return_value=_ticket())
            router.get(url__regex=r"/sandboxes/abc-region-a$").mock(side_effect=single)
            task = asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=60))
            await _advance_until(clock, lambda: len(_subscribed(ws)) == 1)
            ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "failed", "version": 1})
            await _advance_until(clock, lambda: len(reads) == 1)
            ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "failed", "version": 1})
            ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "failed", "version": 1})
            ws.inject({"type": "event", "id": "abc-region-a", "status": "running", "version": 2})
            await clock.advance(0.001)
            release.set()
            await _advance_until(clock, task.done)
            assert task.result().state == "started"
            assert len(reads) == 1
    finally:
        await hub._close_hub()


@pytest.mark.anyio
@pytest.mark.parametrize("order", ["together", "second_after_the_move"])
async def test_every_not_found_from_a_stale_learned_endpoint_asks_the_region(
    monkeypatch: pytest.MonkeyPatch, order: str
) -> None:
    # Two accepted deletes of region a and a wait of region b ride one
    # learned socket; the a sandboxes were seen (deleting). The learned
    # socket answers NOT_FOUND (was_known=false) for both a ids, the second
    # with the first or after the move, followed there by a deleted
    # snapshot. Both a ids re-subscribe on the region's socket in one frame;
    # neither delete completes, nothing is read, and the region's own
    # snapshots decide them. The b wait stays on the learned socket.
    clock = _VirtualTime(monkeypatch)
    monkeypatch.setenv("DAYTONA_V2_API_URL", _API_URL)
    monkeypatch.delenv("DAYTONA_SANDBOX_EVENTS", raising=False)
    fc = FakeConnector()
    learned = fc.prepare()
    regional = fc.prepare()
    client = _client(monkeypatch, fc)
    ids = ["abc-region-a", "def-region-a"]
    api = _Api(lambda _sid: "deleting")
    tasks: List[asyncio.Task[object]] = []
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            router.delete(url__regex=r"/sandboxes/[^/]+$").respond(202, json={})
            handles = [lazy_sandbox(client, sid) for sid in ids]
            other = lazy_sandbox(client, "ghi-region-b")
            hub = handles[0]._events_hub()
            hub.learn(ids[0], "shared")
            hub.learn("ghi-region-b", "shared")
            tasks = [asyncio.create_task(handle.delete(timeout=0)) for handle in handles]
            tasks.append(asyncio.create_task(other.wait(timeout=0)))
            await _advance_until(clock, lambda: sum(map(len, _subscribed(learned))) == 3)
            for sid in ids:
                learned.inject({"type": "snapshot", "id": sid, "status": "deleting", "version": 1})
            learned.inject({"type": "snapshot", "id": "ghi-region-b", "status": "booting", "version": 1})
            await clock.advance(0.0)
            learned.inject({"type": "error", "id": ids[0], "code": "NOT_FOUND", "was_known": False})
            if order == "together":
                learned.inject({"type": "error", "id": ids[1], "code": "NOT_FOUND", "was_known": False})
            await _advance_until(clock, lambda: bool(_subscribed(regional)))
            if order != "together":
                learned.inject({"type": "error", "id": ids[1], "code": "NOT_FOUND", "was_known": False})
                learned.inject({"type": "snapshot", "id": ids[1], "status": "deleted", "version": 9})
            await clock.advance(1.0)
            assert [sorted(frame) for frame in _subscribed(regional)] == [sorted(ids)]
            assert not any(task.done() for task in tasks)
            assert api.batches == [] and api.single_reads == []
            assert "region-a" not in hub._learned and hub._learned.get("region-b") == "shared"
            # The region's own snapshots decide them.
            for sid in ids:
                regional.inject({"type": "snapshot", "id": sid, "status": "deleted", "version": 2})
            await _advance_until(clock, lambda: all(task.done() for task in tasks[:2]))
            assert [task.exception() for task in tasks[:2]] == [None, None]
            assert [handle.state for handle in handles] == ["destroyed", "destroyed"]
            # And the learned socket still decides the b wait.
            learned.inject({"type": "event", "id": "ghi-region-b", "status": "running", "version": 2})
            await _advance_until(clock, tasks[2].done)
            assert tasks[2].exception() is None
    finally:
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        await client.close()


@pytest.mark.anyio
async def test_an_older_snapshot_answering_a_restart_steps_subscribe_replays_the_held_target(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # The socket holds running@8. A restart-style step (confirm_held) waits
    # for started: the held target confirms nothing, so it re-subscribes.
    # The snapshot answering that subscribe is older (booting@7): the socket
    # replays the newer state it holds as of that subscribe, which decides
    # the step with no read.
    clock = _VirtualTime(monkeypatch)
    fc = FakeConnector()
    ws = fc.prepare()
    hub = WaitHub(
        _API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True, reconcile_interval=0), connector=fc
    )
    hub._final_check_reserve_s = 0
    api = _Api(lambda _sid: "booting")
    keeper = _TargetPredicate(states=frozenset({"stopped"}), terminal_states=frozenset())
    started = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    tasks: List[asyncio.Task[WaitOutcome]] = []
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            tasks.append(asyncio.create_task(hub.wait("abc-region-a", keeper, timeout=60)))
            await _advance_until(clock, lambda: len(_subscribed(ws)) == 1)
            ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 8})
            await clock.advance(1.0)
            step = asyncio.create_task(hub.wait("abc-region-a", started, timeout=60, confirm_held=True))
            tasks.append(step)
            await _advance_until(clock, lambda: len(_subscribed(ws)) == 2)
            assert not step.done()
            ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "booting", "version": 7})
            await clock.advance(0.0)
            assert step.done() and step.result().state == "started"
            assert api.batches == [] and api.single_reads == []
    finally:
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        await hub._close_hub()


class _CappedWS(FakeWS):
    """A socket that holds at most ``cap`` subscriptions, as the server does
    per socket: an id over the cap is refused with a per-id LIMIT; the others
    are answered with a booting snapshot."""

    def __init__(self, cap: int) -> None:
        super().__init__()
        self.cap = cap
        self.live: set[str] = set()
        self.refused: List[str] = []

    async def send(self, data: str) -> None:
        await super().send(data)
        frame = json.loads(data)
        if frame.get("type") == "unsubscribe":
            self.live.difference_update(frame["ids"])
        elif frame.get("type") == "subscribe":
            for entry in frame["ids"]:
                sandbox_id = entry["id"]
                if sandbox_id not in self.live and len(self.live) >= self.cap:
                    self.refused.append(sandbox_id)
                    self.inject(
                        {"type": "error", "id": sandbox_id, "code": "LIMIT", "message": "subscriptions"}
                    )
                    continue
                self.live.add(sandbox_id)
                self.inject({"type": "snapshot", "id": sandbox_id, "status": "booting", "version": 1})


@pytest.mark.anyio
async def test_a_flush_frees_the_subscriptions_it_drops_before_it_subscribes(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # A socket at its subscription cap (scaled down to 200): every waited-on
    # sandbox starts, and 200 new waits register before the next flush, so
    # one flush carries 200 unsubscribes and 200 subscribes. The unsubscribes
    # go first: no subscribe meets the cap, and every new id is subscribed.
    clock = _VirtualTime(monkeypatch)
    fc = FakeConnector()
    ws = _CappedWS(cap=200)
    fc.prepare(ws)
    hub = WaitHub(
        _API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True, reconcile_interval=0), connector=fc
    )
    hub._final_check_reserve_s = 0
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    old_ids = [f"old{index}-region-a" for index in range(200)]
    new_ids = [f"new{index}-region-a" for index in range(200)]
    api = _Api(lambda _sid: "booting")
    tasks: List[asyncio.Task[WaitOutcome]] = []
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            tasks = [asyncio.create_task(hub.wait(sid, predicate, timeout=0)) for sid in old_ids]
            await _advance_until(clock, lambda: ws.live == set(old_ids))
            await clock.advance(1.0)
            for sid in old_ids:
                ws.inject({"type": "event", "id": sid, "status": "running", "version": 2})
            # Every frame is dispatched within the instant (their releases
            # queue the unsubscribes for the next flush).
            for _ in range(500):
                if all(task.done() for task in tasks):
                    break
                await clock._settle()
            assert all(task.done() for task in tasks)
            tasks += [asyncio.create_task(hub.wait(sid, predicate, timeout=0)) for sid in new_ids]
            await clock.advance(1.0)
            assert ws.refused == []
            assert ws.live == set(new_ids)
            assert api.batches == [] and api.single_reads == []
    finally:
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        await hub._close_hub()


class _NotFoundWS(FakeWS):
    """A socket that answers every subscribe of ``sandbox_id`` with a
    NOT_FOUND it did not know (was_known=false), and the other ids with a
    booting snapshot."""

    def __init__(self, sandbox_id: str) -> None:
        super().__init__()
        self.sandbox_id = sandbox_id

    async def send(self, data: str) -> None:
        await super().send(data)
        frame = json.loads(data)
        if frame.get("type") != "subscribe":
            return
        for entry in frame["ids"]:
            if entry["id"] == self.sandbox_id:
                self.inject({"type": "error", "id": entry["id"], "code": "NOT_FOUND", "was_known": False})
            else:
                self.inject({"type": "snapshot", "id": entry["id"], "status": "booting", "version": 1})


def _dialled(fc: FakeConnector) -> List[Tuple[str, FakeWS]]:
    """Each connection's region (the last segment of its URL) and socket."""
    return [(uri.rsplit("/", 1)[-1], ws) for uri, _, ws in fc._connections]


def _socket_of(hub: WaitHub, ws: FakeWS) -> events_module._SocketState:
    return next(sock for sock in hub._sockets.values() if sock.ws is ws)


def _quiet_sweep(hub: WaitHub) -> None:
    # No stale-sweep re-subscribes: every subscribe frame is one the test names.
    hub._stale_after_min_s = hub._stale_after_s = hub._stale_after_slow_s = 1000.0


@pytest.mark.anyio
@pytest.mark.parametrize("learned", ["before_the_socket", "after_the_socket"])
async def test_a_learned_value_equal_to_its_own_region_tag_retries_once(
    monkeypatch: pytest.MonkeyPatch, learned: str
) -> None:
    # The learned value for region-a is "region-a" itself. Learned values and
    # region tags key sockets apart, so the id rides the learned socket, not
    # the region's. Both answer every subscribe of the id with NOT_FOUND
    # (was_known=false): the learned socket's is no answer and the id is
    # subscribed again on the region's socket, once; the region's is decided
    # by was_known (the batched reads take the wait). Over a minute, one
    # subscribe of the id on each, never a loop. Learned after the region's
    # socket exists, that socket becomes the learned one (renamed), and the
    # retry moves the region's other sandbox with the id, in one frame.
    clock = _VirtualTime(monkeypatch)
    fc = FakeConnector()
    first = fc.prepare(_NotFoundWS("abc-region-a"))
    second = fc.prepare(_NotFoundWS("abc-region-a"))
    hub = WaitHub(
        _API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True, reconcile_interval=0), connector=fc
    )
    hub._final_check_reserve_s = 0
    _quiet_sweep(hub)
    if learned == "before_the_socket":
        hub.learn("abc-region-a", "region-a")
    api = _Api(lambda _sid: "booting")
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    task: Optional[asyncio.Task[WaitOutcome]] = None
    keeper: Optional[asyncio.Task[WaitOutcome]] = None
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            if learned == "after_the_socket":
                # Another sandbox of the region opens its socket first.
                keeper = asyncio.create_task(hub.wait("def-region-a", predicate, timeout=0))
                await _advance_until(clock, lambda: bool(_subscribed(first)))
                hub.learn("abc-region-a", "region-a")
            task = asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=0))
            await clock.advance(60.0)
            assert [region for region, _ in _dialled(fc)] == ["region-a", "region-a"]
            assert [frame for frame in _subscribed(first) if "abc-region-a" in frame] == [["abc-region-a"]]
            if keeper is None:
                assert _subscribed(second) == [["abc-region-a"]]
            else:
                assert [sorted(frame) for frame in _subscribed(second)] == [["abc-region-a", "def-region-a"]]
                assert not keeper.done()
            assert not task.done()
            assert api.batches, "the region socket's NOT_FOUND hands the wait to the batched reads"
            assert hub._learned == {}
            assert {key: sorted(sock.subscriptions) for key, sock in hub._sockets.items()} == {
                _learned_key("region-a"): [],
                # The id the region's socket did not know is read in batches now.
                _region_key("region-a"): ["def-region-a"] if keeper else [],
            }
    finally:
        for pending in (task, keeper):
            if pending is not None:
                pending.cancel()
                await asyncio.gather(pending, return_exceptions=True)
        await hub._close_hub()


@pytest.mark.anyio
async def test_a_learned_value_equal_to_another_regions_tag_retries_by_region(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # Region b's learned value is "region-a", region a's own tag. The b id
    # rides a learned socket of its own (dialling region b), never region
    # a's. A NOT_FOUND for it there (was_known=false) is no answer: it is
    # subscribed again on region b's socket, once, and nothing is read.
    # Region a's socket never sees the b id, and its own id stays on it.
    clock = _VirtualTime(monkeypatch)
    fc = FakeConnector()
    own = fc.prepare()
    learned = fc.prepare(_NotFoundWS("ghi-region-b"))
    regional = fc.prepare()
    hub = WaitHub(
        _API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True, reconcile_interval=0), connector=fc
    )
    hub._final_check_reserve_s = 0
    _quiet_sweep(hub)
    api = _Api(lambda _sid: "booting")
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    tasks: List[asyncio.Task[WaitOutcome]] = []
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            tasks.append(asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=0)))
            await _advance_until(clock, lambda: bool(_subscribed(own)))
            hub.learn("ghi-region-b", "region-a")
            tasks.append(asyncio.create_task(hub.wait("ghi-region-b", predicate, timeout=0)))
            await _advance_until(clock, lambda: bool(_subscribed(regional)))
            await clock.advance(1.0)
            assert [(region, ws) for region, ws in _dialled(fc)] == [
                ("region-a", own),
                ("region-b", learned),
                ("region-b", regional),
            ]
            assert _subscribed(own) == [["abc-region-a"]]
            assert _subscribed(learned) == [["ghi-region-b"]]
            assert _subscribed(regional) == [["ghi-region-b"]]
            assert not any(frame.get("type") == "unsubscribe" for frame in own.sent_frames())
            assert _socket_of(hub, own).key == _region_key("region-a")
            assert _socket_of(hub, regional).key == _region_key("region-b")
            assert api.batches == [] and api.single_reads == []
            assert not any(task.done() for task in tasks)
            # Each region's socket decides its own wait.
            regional.inject({"type": "event", "id": "ghi-region-b", "status": "running", "version": 2})
            own.inject({"type": "event", "id": "abc-region-a", "status": "running", "version": 2})
            await _advance_until(clock, lambda: all(task.done() for task in tasks))
            assert [task.result().state for task in tasks] == ["started", "started"]
    finally:
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        await hub._close_hub()


@pytest.mark.anyio
async def test_relearning_from_a_value_equal_to_another_regions_tag_moves_only_that_regions_ids(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # Region b learned "region-a" (region a's own tag), then learns "endpoint-x".
    # Only b's id moves, to the "endpoint-x" socket (dialling region b); region
    # a's socket keeps its tag key and its own id, and is never unsubscribed.
    clock = _VirtualTime(monkeypatch)
    fc = FakeConnector()
    own = fc.prepare()
    first_learned = fc.prepare()
    second_learned = fc.prepare()
    hub = WaitHub(
        _API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True, reconcile_interval=0), connector=fc
    )
    hub._final_check_reserve_s = 0
    _quiet_sweep(hub)
    api = _Api(lambda _sid: "booting")
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    tasks: List[asyncio.Task[WaitOutcome]] = []
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            tasks.append(asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=0)))
            await _advance_until(clock, lambda: bool(_subscribed(own)))
            hub.learn("ghi-region-b", "region-a")
            tasks.append(asyncio.create_task(hub.wait("ghi-region-b", predicate, timeout=0)))
            await clock.advance(1.0)
            hub.learn("ghi-region-b", "endpoint-x")
            await clock.advance(1.0)
            assert {key: (sock.region, sorted(sock.subscriptions)) for key, sock in hub._sockets.items()} == {
                _region_key("region-a"): ("region-a", ["abc-region-a"]),
                _learned_key("endpoint-x"): ("region-b", ["ghi-region-b"]),
            }
            assert _socket_of(hub, own).key == _region_key("region-a")
            assert _socket_of(hub, second_learned).key == _learned_key("endpoint-x")
            assert _dialled(fc) == [
                ("region-a", own),
                ("region-b", first_learned),
                ("region-b", second_learned),
            ]
            assert _subscribed(own) == [["abc-region-a"]]
            assert _subscribed(first_learned) == [["ghi-region-b"]]
            assert _subscribed(second_learned) == [["ghi-region-b"]]
            assert not any(frame.get("type") == "unsubscribe" for frame in own.sent_frames())
            assert api.batches == [] and api.single_reads == []
            own.inject({"type": "event", "id": "abc-region-a", "status": "running", "version": 2})
            second_learned.inject({"type": "event", "id": "ghi-region-b", "status": "running", "version": 2})
            await _advance_until(clock, lambda: all(task.done() for task in tasks))
            assert [task.result().state for task in tasks] == ["started", "started"]
    finally:
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        await hub._close_hub()


@pytest.mark.anyio
async def test_a_region_retry_lands_on_a_socket_that_dials_the_region(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # Region c learned "region-b" (region b's own tag); region b then learns
    # "endpoint-x" (its socket becomes that learned socket). A NOT_FOUND for c's
    # id on its learned socket re-places it on region c's socket and forgets
    # c's value; a new c wait joins it there. A NOT_FOUND for b's id on
    # "endpoint-x" re-places it on region b's own socket. Every id ends on a
    # socket that dials its own region.
    clock = _VirtualTime(monkeypatch)
    fc = FakeConnector()
    b_socket = fc.prepare()
    c_learned = fc.prepare()
    c_regional = fc.prepare()
    b_regional = fc.prepare()
    hub = WaitHub(
        _API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True, reconcile_interval=0), connector=fc
    )
    hub._final_check_reserve_s = 0
    _quiet_sweep(hub)
    api = _Api(lambda _sid: "booting")
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    tasks: List[asyncio.Task[WaitOutcome]] = []
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            tasks.append(asyncio.create_task(hub.wait("abc-region-b", predicate, timeout=0)))
            await _advance_until(clock, lambda: bool(_subscribed(b_socket)))
            hub.learn("def-region-c", "region-b")
            tasks.append(asyncio.create_task(hub.wait("def-region-c", predicate, timeout=0)))
            await _advance_until(clock, lambda: bool(_subscribed(c_learned)))
            hub.learn("abc-region-b", "endpoint-x")
            await clock.advance(1.0)
            c_learned.inject({"type": "error", "id": "def-region-c", "code": "NOT_FOUND", "was_known": False})
            await clock.advance(1.0)
            tasks.append(asyncio.create_task(hub.wait("ghi-region-c", predicate, timeout=0)))
            await clock.advance(1.0)
            b_socket.inject({"type": "error", "id": "abc-region-b", "code": "NOT_FOUND", "was_known": False})
            await clock.advance(1.0)
            assert hub._learned == {}
            assert _dialled(fc) == [
                ("region-b", b_socket),
                ("region-c", c_learned),
                ("region-c", c_regional),
                ("region-b", b_regional),
            ]
            for sock in hub._sockets.values():
                assert all(region_of(sandbox_id) == sock.region for sandbox_id in sock.subscriptions)
            assert {
                key: sorted(sock.subscriptions) for key, sock in hub._sockets.items() if sock.subscriptions
            } == {
                _region_key("region-c"): ["def-region-c", "ghi-region-c"],
                _region_key("region-b"): ["abc-region-b"],
            }
            assert _socket_of(hub, b_socket).key == _learned_key("endpoint-x")
            assert _subscribed(b_socket) == [["abc-region-b"]]
            assert _subscribed(c_learned) == [["def-region-c"]]
            assert _subscribed(c_regional) == [["def-region-c"], ["ghi-region-c"]]
            assert _subscribed(b_regional) == [["abc-region-b"]]
            assert api.batches == [] and api.single_reads == []
            assert not any(task.done() for task in tasks)
    finally:
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        await hub._close_hub()


@pytest.mark.anyio
async def test_relearning_from_a_shared_learned_value_moves_only_that_regions_ids(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # Regions a and b both learned "shared": their ids ride one learned
    # socket. Region a then learns "endpoint-y": only a's id moves, to a socket
    # dialling region a; b's stays on "shared", which is never unsubscribed.
    clock = _VirtualTime(monkeypatch)
    fc = FakeConnector()
    shared = fc.prepare()
    moved = fc.prepare()
    hub = WaitHub(
        _API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True, reconcile_interval=0), connector=fc
    )
    hub._final_check_reserve_s = 0
    _quiet_sweep(hub)
    api = _Api(lambda _sid: "booting")
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    tasks: List[asyncio.Task[WaitOutcome]] = []
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            hub.learn("abc-region-a", "shared")
            hub.learn("ghi-region-b", "shared")
            tasks.append(asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=0)))
            tasks.append(asyncio.create_task(hub.wait("ghi-region-b", predicate, timeout=0)))
            await _advance_until(clock, lambda: sum(map(len, _subscribed(shared))) == 2)
            hub.learn("abc-region-a", "endpoint-y")
            await clock.advance(1.0)
            assert {key: (sock.region, sorted(sock.subscriptions)) for key, sock in hub._sockets.items()} == {
                _learned_key("shared"): ("region-a", ["ghi-region-b"]),
                _learned_key("endpoint-y"): ("region-a", ["abc-region-a"]),
            }
            assert [region for region, _ in _dialled(fc)] == ["region-a", "region-a"]
            assert _subscribed(moved) == [["abc-region-a"]]
            assert [frame["ids"] for frame in shared.sent_frames() if frame.get("type") == "unsubscribe"] == [
                ["abc-region-a"]
            ]
            assert hub._learned == {"region-a": "endpoint-y", "region-b": "shared"}
            shared.inject({"type": "event", "id": "ghi-region-b", "status": "running", "version": 2})
            moved.inject({"type": "event", "id": "abc-region-a", "status": "running", "version": 2})
            await _advance_until(clock, lambda: all(task.done() for task in tasks))
            assert [task.result().state for task in tasks] == ["started", "started"]
    finally:
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        await hub._close_hub()


@pytest.mark.anyio
@pytest.mark.parametrize("move", ["whole-socket", "partial", "rename"])
async def test_batched_reads_regroup_by_endpoint_after_a_routing_move(
    monkeypatch: pytest.MonkeyPatch, move: str
) -> None:
    # Every socket reads in batches (the mints answer 404). A routing move
    # changes the endpoint some waits ride: their next round reads them with
    # the waits of their new endpoint, in one held request, and no request
    # holds sandboxes of two endpoints.
    #   whole-socket: a's endpoint "old" (a alone) moves to "new", where c is.
    #   partial: a and b share "old"; a moves to "new", b stays.
    #   rename: a reads on its region's socket; its region learns "new" (the
    #   socket is renamed), and a new wait of the region joins a there.
    clock = _VirtualTime(monkeypatch)
    monkeypatch.setattr(events_module, "_batch_spread", lambda: 1.0)
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=FakeConnector())
    a, b, c, d = "moving-region-a", "staying-region-b", "destination-region-c", "joining-region-a"
    if move != "rename":
        hub.learn(a, "old")
        hub.learn(c, "new")
    if move == "partial":
        hub.learn(b, "old")
    ids = {"whole-socket": [a, c], "partial": [a, b, c], "rename": [a]}[move]
    api = _Api(lambda _sid: "booting")
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    requests: List[Tuple[float, List[str], List[_SocketKey]]] = []

    def batch(request: httpx.Request) -> httpx.Response:
        named = request.url.params["ids"].split(",")
        endpoints = sorted({hub._socket_key_for(sid)[0] for sid in named})
        requests.append((clock.now, sorted(named), endpoints))
        return httpx.Response(
            200, json={"sandboxes": [_sandbox_detail_payload(sid, "booting") for sid in named]}
        )

    tasks: List[asyncio.Task[WaitOutcome]] = []
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, lambda: httpx.Response(404, json={"code": "NOT_FOUND"}))
            router.get(f"{_API_URL}/sandboxes/batch-wait").mock(side_effect=batch)
            tasks = [asyncio.create_task(hub.wait(sid, predicate, timeout=0)) for sid in ids]
            await clock.advance(0.1)
            assert all(sock.reading for sock in hub._sockets.values())
            assert len(requests) == (1 if move == "rename" else 2)
            hub.learn(a, "new")
            if move == "rename":
                tasks.append(asyncio.create_task(hub.wait(d, predicate, timeout=0)))
            moved_at = clock.now
            await clock.advance(2.3)
            later = [(named, endpoints) for at, named, endpoints in requests if at > moved_at]
            assert later
            # One endpoint per request.
            assert all(len(endpoints) == 1 for _, endpoints in later)
            new_reads = [named for named, endpoints in later if endpoints == [_learned_key("new")]]
            expected = {"whole-socket": [a, c], "partial": [a, c], "rename": [d, a]}[move]
            assert new_reads and all(named == sorted(expected) for named in new_reads)
            # The rounds of the new endpoint are one request each.
            rounds = sorted(
                {
                    round(at, 6)
                    for at, _, endpoints in requests
                    if at > moved_at and endpoints == [_learned_key("new")]
                }
            )
            assert len(new_reads) == len(rounds)
            if move == "partial":
                assert all(named == [b] for named, endpoints in later if endpoints == [_learned_key("old")])
            assert api.single_reads == []
    finally:
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        await hub._close_hub()


@pytest.mark.anyio
@pytest.mark.parametrize("ticks", range(13))
@pytest.mark.parametrize("ending", ["target", "malformed"])
async def test_a_close_that_began_before_the_wait_returns_wins(
    monkeypatch: pytest.MonkeyPatch, ticks: int, ending: str
) -> None:
    # A frame ends a public wait (its target, or a malformed id), and the
    # client's real close() begins `ticks` loop turns later. Whenever the
    # close began before the wait returned, the wait raises ClientClosedError.
    monkeypatch.setenv("DAYTONA_V2_API_URL", _API_URL)
    monkeypatch.delenv("DAYTONA_SANDBOX_EVENTS", raising=False)
    fc = FakeConnector()
    ws = fc.prepare()
    client = _client(monkeypatch, fc)
    sandbox = lazy_sandbox(client, "abc-region-a")
    order: List[str] = []
    outcome: List[str] = []

    async def waiting() -> None:
        try:
            await sandbox.wait(timeout=0)
        except DaytonaError as error:
            outcome.append(type(error).__name__)
        else:
            outcome.append("success")
        order.append("returned")

    async def closing() -> None:
        for _ in range(ticks):
            await asyncio.sleep(0)
        order.append("close_started")
        await client.close()

    tasks: List[asyncio.Task[None]] = []
    try:
        with respx.mock(assert_all_called=False) as router:
            _Api(lambda _sid: "booting").install(router, _ticket)
            tasks.append(asyncio.create_task(waiting()))
            await _until(lambda: len(_subscribed(ws)) == 1)
            if ending == "target":
                ws.inject({"type": "event", "id": sandbox.id, "status": "running", "version": 1})
            else:
                ws.inject({"type": "error", "id": sandbox.id, "code": "MALFORMED"})
            tasks.append(asyncio.create_task(closing()))
            await asyncio.wait_for(asyncio.gather(*tasks), 3)
        if order[0] == "close_started":
            assert outcome == ["ClientClosedError"]
        else:
            assert outcome == (["success"] if ending == "target" else ["BadRequestError"])
    finally:
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        await client.close()


@pytest.mark.anyio
@pytest.mark.parametrize("ending", ["close", "cancel"])
@pytest.mark.parametrize("answer", ["running", "booting", "deleted", "503"])
async def test_a_close_during_the_macos_read_after_the_target_wins(
    monkeypatch: pytest.MonkeyPatch, answer: str, ending: str
) -> None:
    # A macOS resume saw its target and makes its read after it. The client
    # closes (or the caller cancels) while that read is on the wire; the read
    # then answers (a target, a state that would poll on, a terminal state,
    # or a 503): the resume raises ClientClosedError (or is cancelled),
    # whatever the answer.
    monkeypatch.setenv("DAYTONA_V2_API_URL", _API_URL)
    monkeypatch.delenv("DAYTONA_SANDBOX_EVENTS", raising=False)
    fc = FakeConnector()
    ws = fc.prepare()
    client = _client(monkeypatch, fc)
    sid = "abc-region-a"
    sandbox = lazy_sandbox(client, sid)
    sandbox._update(sandbox_class="macos", raw_sandbox_class="macos", state="paused", raw_state="paused")
    entered, release = asyncio.Event(), asyncio.Event()
    reads = [0]

    async def read(_request: httpx.Request) -> httpx.Response:
        reads[0] += 1
        entered.set()
        await release.wait()
        if answer == "503":
            return httpx.Response(503, json={"message": "unavailable"})
        return httpx.Response(200, json={**_sandbox_detail_payload(sid, answer), "class": "macos"})

    task: Optional[asyncio.Task[None]] = None
    try:
        with respx.mock(assert_all_called=False) as router:
            _Api(lambda _sid: "booting").install(router, _ticket)
            router.post(url__regex=r"/sandboxes/[^/]+/resume$").respond(202, json={})
            router.get(url__regex=r"/sandboxes/[^/?]+(\?.*)?$").mock(side_effect=read)
            task = asyncio.create_task(sandbox.resume(timeout=30))
            await _until(lambda: len(_subscribed(ws)) == 1)
            ws.inject({"type": "snapshot", "id": sid, "status": "running", "version": 1})
            await asyncio.wait_for(entered.wait(), 3)
            if ending == "close":
                await client.close()
                release.set()
                with pytest.raises(ClientClosedError):
                    await asyncio.wait_for(task, 3)
            else:
                task.cancel()
                release.set()
                with pytest.raises(asyncio.CancelledError):
                    await asyncio.wait_for(task, 3)
        assert reads[0] == 1
    finally:
        release.set()
        if task is not None:
            task.cancel()
            await asyncio.gather(task, return_exceptions=True)
        await client.close()


@pytest.mark.anyio
async def test_no_unsubscribe_is_sent_for_an_id_whose_first_subscribe_never_went_out(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # A second wait's first subscribe waits for subscribe budget (scaled to a
    # one-id burst and one id a second); the wait leaves before it goes out.
    # Nothing was sent for its id, so nothing is undone: no subscribe and no
    # unsubscribe of it.
    clock = _VirtualTime(monkeypatch)
    monkeypatch.setattr(events_module, "_SUBSCRIBE_BURST", 1)
    monkeypatch.setattr(events_module, "_SUBSCRIBE_IDS_PER_S", 1.0)
    fc = FakeConnector()
    ws = fc.prepare()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    _quiet_sweep(hub)
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    tasks: List[asyncio.Task[WaitOutcome]] = []
    try:
        with respx.mock(assert_all_called=False) as router:
            _Api(lambda _sid: "booting").install(router, _ticket)
            tasks.append(asyncio.create_task(hub.wait("anchor-region-a", predicate, timeout=0)))
            await _advance_until(clock, lambda: _subscribed(ws) == [["anchor-region-a"]])
            tasks.append(asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=0)))
            await clock.advance(0.06)
            assert _subscribed(ws) == [["anchor-region-a"]]
            tasks[-1].cancel()
            await asyncio.gather(tasks[-1], return_exceptions=True)
            await clock.advance(1.1)
            assert [frame for frame in ws.sent_frames() if frame["type"] == "unsubscribe"] == []
            assert _subscribed(ws) == [["anchor-region-a"]]
    finally:
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        await hub._close_hub()


@pytest.mark.anyio
@pytest.mark.parametrize("answer", [200, 401, 503])
async def test_a_target_delivered_while_the_final_checks_read_is_on_the_wire_wins(
    monkeypatch: pytest.MonkeyPatch, answer: int
) -> None:
    # The final check's re-subscribe goes unanswered, so its one read goes
    # out and is held. The socket then delivers booting and running; the
    # read answers afterwards (an older failed view, a refusal or a
    # failure): the target delivered first decides, and the answer nothing.
    clock = _VirtualTime(monkeypatch)
    monkeypatch.setattr(events_module, "_jittered", lambda value, fraction=0.0: value)
    fc = FakeConnector()
    ws = fc.prepare()
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=fc)
    hub._client_ping_after_s = 60.0
    hub._pong_deadline_s = 0.3
    _quiet_sweep(hub)
    release = asyncio.Event()
    reads: List[float] = []

    async def batch(_request: httpx.Request) -> httpx.Response:
        reads.append(clock.now)
        await release.wait()
        if answer != 200:
            return httpx.Response(answer, json={"code": "REFUSED", "message": "refused", "source": "API"})
        return httpx.Response(200, json={"sandboxes": [_sandbox_detail_payload("abc-region-a", "failed")]})

    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    try:
        with respx.mock(assert_all_called=False) as router:
            _Api(lambda _sid: "booting").install(router, _ticket)
            router.get(f"{_API_URL}/sandboxes/batch-wait").mock(side_effect=batch)
            task = asyncio.create_task(hub.wait("abc-region-a", predicate, timeout=4.0))
            await _advance_until(clock, lambda: len(_subscribed(ws)) == 1)
            ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "booting", "version": 1})
            await _advance_until(clock, lambda: len(reads) == 1, limit=4.0)
            ws.inject({"type": "event", "id": "abc-region-a", "status": "booting", "version": 2})
            ws.inject({"type": "event", "id": "abc-region-a", "status": "running", "version": 3})
            await clock.advance(0.0)
            release.set()
            await _advance_until(clock, task.done, limit=1.0)
            assert task.result().state == "started"
            assert len(reads) == 1
    finally:
        release.set()
        await hub._close_hub()


@pytest.mark.anyio
async def test_a_routing_move_sends_no_held_request_for_a_batched_wait(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # Every socket reads in batches (the mints answer 404). Both waits' last
    # read showed stopped, which a loose held read for running would answer at
    # once, so they read unheld. A routing move regroups a with c: it keeps
    # the unheld query, and the move itself sends nothing.
    clock = _VirtualTime(monkeypatch)
    monkeypatch.setattr(events_module, "_batch_spread", lambda: 1.0)
    hub = WaitHub(_API_URL, _API_KEY, config=SandboxEventsConfig(enabled=True), connector=FakeConnector())
    a, c = "moving-region-a", "destination-region-c"
    hub.learn(a, "old")
    hub.learn(c, "new")
    predicate = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"error"}))
    requests: List[Dict[str, str]] = []

    def batch(request: httpx.Request) -> httpx.Response:
        requests.append(dict(request.url.params))
        named = request.url.params["ids"].split(",")
        return httpx.Response(
            200, json={"sandboxes": [_sandbox_detail_payload(sid, "stopped") for sid in named]}
        )

    tasks: List[asyncio.Task[WaitOutcome]] = []
    try:
        with respx.mock(assert_all_called=False) as router:
            _Api(lambda _sid: "stopped").install(
                router, lambda: httpx.Response(404, json={"code": "NOT_FOUND"})
            )
            router.get(f"{_API_URL}/sandboxes/batch-wait").mock(side_effect=batch)
            tasks = [
                asyncio.create_task(
                    hub.wait(sid, predicate, timeout=0, read_query=lambda: ("wait", "running"))
                )
                for sid in (a, c)
            ]
            await clock.advance(1.5)
            before = len(requests)
            assert all("wait" not in params for params in requests[-2:])
            hub.learn(a, "new")
            await clock.advance(0.001)
            assert len(requests) == before
            await clock.advance(2.0)
            later = requests[before:]
            assert later
            for params in later:
                assert "wait" not in params
                assert sorted(params["ids"].split(",")) == sorted([a, c])
    finally:
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        await hub._close_hub()


@pytest.mark.anyio
@pytest.mark.parametrize("bad", [".", ".."])
@pytest.mark.parametrize("via", ["get", "list"])
async def test_a_sandbox_response_whose_id_no_request_path_can_carry_is_refused(
    monkeypatch: pytest.MonkeyPatch, via: str, bad: str
) -> None:
    # A get or list answer naming the sandbox `.` or `..`: a handle with it
    # would send its lifecycle requests to another path (`POST /stop`). The
    # answer is refused, and nothing follows it.
    monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "0")
    client = _client(monkeypatch, FakeConnector())
    paths: List[str] = []
    detail = {**_sandbox_detail_payload("abc-region-a", "running"), "id": bad}

    def route(request: httpx.Request) -> httpx.Response:
        paths.append(f"{request.method} {request.url.raw_path.decode()}")
        if request.url.path == "/sandboxes/abc-region-a":
            return httpx.Response(200, json=detail)
        return httpx.Response(200, json={"items": [detail], "sandboxes": [detail], "next_cursor": None})

    try:
        with respx.mock(assert_all_called=False) as router:
            router.route().mock(side_effect=route)
            with pytest.raises(BadRequestError, match="sandbox detail response has an unusable id"):
                if via == "get":
                    await client.get("abc-region-a")
                else:
                    await client.list()
        assert paths == (["GET /sandboxes/abc-region-a"] if via == "get" else ["GET /sandboxes/search"])
    finally:
        await client.close()


@pytest.mark.anyio
@pytest.mark.parametrize("bad", [".", "..", "", "  "])
async def test_a_handle_whose_id_no_request_path_can_carry_is_refused_before_any_request(
    monkeypatch: pytest.MonkeyPatch, bad: str
) -> None:
    # The lifecycle and wait preflight applies the path-id rule: a blank,
    # `.` or `..` id is refused before any request.
    monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "0")
    client = _client(monkeypatch, FakeConnector())
    try:
        with respx.mock(assert_all_called=False) as router:
            anything = router.route().mock(return_value=httpx.Response(500))
            handle = lazy_sandbox(client, bad)
            for call in (
                handle.start,
                handle.stop,
                handle.pause,
                handle.resume,
                handle.restart,
                handle.delete,
            ):
                with pytest.raises(BadRequestError, match="sandbox id must"):
                    await call(timeout=5)
            with pytest.raises(BadRequestError, match="sandbox id must"):
                await handle.wait(timeout=5)
            # A fork too, before it reads its source (with and without a wait).
            for wait_seconds in (5, 0):
                with pytest.raises(BadRequestError, match="sandbox id must"):
                    await handle.fork(wait_seconds=wait_seconds)
            assert anything.calls.call_count == 0
    finally:
        await client.close()


@pytest.mark.anyio
@pytest.mark.parametrize("via", ["frame", "batched read"])
@pytest.mark.parametrize("initial", ["stopping", "pausing"])
async def test_a_macos_start_that_settles_started_reads_after_the_target(
    monkeypatch: pytest.MonkeyPatch, initial: str, via: str
) -> None:
    # A macOS start() finds the sandbox stopping or pausing, so it first waits
    # for that to settle; another caller starts it, and the settling wait sees
    # running (a frame, or a batched read's item, which carries no
    # reservation). start() ends there, after one read for the reservation.
    clock = _VirtualTime(monkeypatch)
    if via == "batched read":
        monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "0")
    fc = FakeConnector()
    ws = fc.prepare()
    client = _client(monkeypatch, fc)
    handle = lazy_sandbox(client, "abc-region-a")
    state = {"status": initial}
    api = _Api(lambda _sid: state["status"])
    # A batched read's item carries the class, not the reservation.
    api.extra = lambda _sid: {"class": "macos"}
    reads: List[str] = []

    def single(request: httpx.Request) -> httpx.Response:
        reads.append(state["status"])
        return httpx.Response(
            200,
            json={
                **_sandbox_detail_payload(handle.id, state["status"]),
                "class": "macos",
                "reservation_id": "after" if len(reads) > 1 else "before",
            },
        )

    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            router.get(url__regex=r"/sandboxes/[^/?]+(\?.*)?$").mock(side_effect=single)
            task = asyncio.create_task(handle.start(timeout=30))
            await _advance_until(clock, lambda: len(reads) == 1)
            assert handle.reservation_id == "before"
            state["status"] = "running"
            if via == "frame":
                await _advance_until(clock, lambda: bool(_subscribed(ws)))
                ws.inject({"type": "event", "id": handle.id, "status": "running", "version": 1})
            await _advance_until(clock, task.done, limit=5.0)
            assert task.exception() is None
        assert reads == [initial, "running"]
        assert handle.state == "started"
        assert handle.reservation_id == "after"
    finally:
        await client.close()


@pytest.mark.anyio
@pytest.mark.parametrize("settled", ["paused", "stopped"])
async def test_a_macos_start_that_settles_paused_or_stopped_makes_no_read_before_its_request(
    monkeypatch: pytest.MonkeyPatch, settled: str
) -> None:
    # The settling wait ends paused or stopped: no read follows it; the
    # resume or start request goes out next.
    clock = _VirtualTime(monkeypatch)
    fc = FakeConnector()
    ws = fc.prepare()
    client = _client(monkeypatch, fc)
    handle = lazy_sandbox(client, "abc-region-a")
    reads: List[str] = []
    posts: List[str] = []

    def single(request: httpx.Request) -> httpx.Response:
        reads.append(request.url.path)
        return httpx.Response(
            200,
            json={
                **_sandbox_detail_payload(handle.id, "stopping" if len(reads) == 1 else "running"),
                "class": "macos",
            },
        )

    try:
        with respx.mock(assert_all_called=False) as router:
            _Api(lambda _sid: "booting").install(router, _ticket)
            router.get(url__regex=r"/sandboxes/[^/?]+(\?.*)?$").mock(side_effect=single)
            router.post(url__regex=r"/sandboxes/[^/]+/(start|resume)$").mock(
                side_effect=lambda request: (posts.append(request.url.path), httpx.Response(200, json={}))[1]
            )
            task = asyncio.create_task(handle.start(timeout=30))
            await _advance_until(clock, lambda: bool(_subscribed(ws)))
            ws.inject({"type": "event", "id": handle.id, "status": settled, "version": 1})
            await _advance_until(clock, lambda: bool(posts))
            assert len(reads) == 1
            task.cancel()
            await asyncio.gather(task, return_exceptions=True)
        assert posts == [f"/sandboxes/{handle.id}/{'resume' if settled == 'paused' else 'start'}"]
    finally:
        await client.close()


@pytest.mark.anyio
async def test_a_start_that_finds_the_sandbox_already_started_still_ends_with_a_close_during_its_read(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # start()'s first read shows the sandbox started, so start needs nothing
    # more; the client began closing while that read was on the wire. The
    # close wins over the no-op success (the read's answer is refused once the
    # client is closed: adopting it needs the client's events hub).
    monkeypatch.setenv("DAYTONA_V2_API_URL", _API_URL)
    client = _client(monkeypatch, FakeConnector())
    sid = "abc-region-a"
    sandbox = lazy_sandbox(client, sid)
    entered, release = asyncio.Event(), asyncio.Event()

    async def read(_request: httpx.Request) -> httpx.Response:
        entered.set()
        await release.wait()
        return httpx.Response(200, json={**_sandbox_detail_payload(sid, "running"), "class": "macos"})

    task: Optional[asyncio.Task[None]] = None
    try:
        with respx.mock(assert_all_called=False) as router:
            posts = router.post(url__regex=r"/sandboxes/[^/]+/(start|resume)$").respond(202, json={})
            router.get(url__regex=r"/sandboxes/[^/?]+(\?.*)?$").mock(side_effect=read)
            task = asyncio.create_task(sandbox.start(timeout=30))
            await asyncio.wait_for(entered.wait(), 3)
            closing = asyncio.create_task(client.close())
            await asyncio.sleep(0)
            release.set()
            with pytest.raises(ClientClosedError):
                await asyncio.wait_for(task, 3)
            await closing
            assert posts.call_count == 0
    finally:
        release.set()
        if task is not None:
            task.cancel()
            await asyncio.gather(task, return_exceptions=True)
        await client.close()


@pytest.mark.anyio
@pytest.mark.parametrize("entry", ["reconnect", "final check"])
async def test_a_wait_that_reenters_the_batched_reads_keeps_its_unheld_query(
    monkeypatch: pytest.MonkeyPatch, entry: str
) -> None:
    # A wait for started read its sandbox stopped, which a read held for
    # started answers at once: it moved to the unheld reads. When its socket
    # stops and starts reading again (a reconnect that fails once more), or
    # its final check's one read hands it back to the batched reads, it
    # starts there again: no held request is sent for it.
    clock = _VirtualTime(monkeypatch)
    monkeypatch.setattr(events_module, "_batch_spread", lambda: 1.0)
    fc = FakeConnector()
    fc.prepare()
    client = _client(monkeypatch, fc)
    handle = lazy_sandbox(client, "abc-region-a")
    hub = handle._events_hub()
    assert hub is not None
    _quiet_sweep(hub)
    hub._final_check_reserve_s = 0
    api = _Api(lambda _sid: "stopped")
    task: Optional[asyncio.Task[object]] = None
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            task = asyncio.create_task(handle.wait(timeout=0))
            await clock._settle()
            sock = hub._find_socket_for_sandbox(handle.id)
            assert sock is not None
            hub._start_socket_reads(sock)
            await clock.advance(0.06)
            waiter = hub._waiters[handle.id][0]
            assert waiter.read_slot is not None and waiter.read_slot.key[2] is None
            assert [("wait" in query) for query in api.batches] == [True, False]
            before = len(api.batches)
            if entry == "reconnect":
                hub._stop_socket_reads(sock)
                hub._start_socket_reads(sock)
            else:
                hub._stop_socket_reads(sock)
                hub._read_waiter(waiter, once=True)
                sock.reading = True
            await clock.advance(3.0)
            after = api.batches[before:]
            assert after
            assert [query for query in after if "wait" in query or "wait_exact" in query] == []
    finally:
        if task is not None:
            task.cancel()
            await asyncio.gather(task, return_exceptions=True)
        await client.close()


@pytest.mark.anyio
@pytest.mark.parametrize("read", ["answers", "fails"])
async def test_a_macos_start_whose_settling_read_after_started_spends_the_budget_still_succeeds(
    monkeypatch: pytest.MonkeyPatch, read: str
) -> None:
    # The settling wait of a macOS start() sees started; its read after the
    # target is still on the wire when the budget runs out, then answers or
    # fails. The target was observed: start() succeeds, as a start's own wait
    # does after its read (a failed read after the target keeps the success).
    clock = _VirtualTime(monkeypatch)
    fc = FakeConnector()
    ws = fc.prepare()
    client = _client(monkeypatch, fc)
    handle = lazy_sandbox(client, "abc-region-a")
    reads: List[str] = []
    posts: List[str] = []

    def single(request: httpx.Request) -> httpx.Response:
        reads.append(request.url.path)
        if len(reads) == 1:
            return httpx.Response(
                200, json={**_sandbox_detail_payload(handle.id, "stopping"), "class": "macos"}
            )
        # The read after the target: the budget runs out while it is on the wire.
        clock.now += 60.0
        if read == "fails":
            return httpx.Response(503, json={"message": "unavailable"})
        return httpx.Response(
            200,
            json={
                **_sandbox_detail_payload(handle.id, "running"),
                "class": "macos",
                "reservation_id": "after",
            },
        )

    try:
        with respx.mock(assert_all_called=False) as router:
            _Api(lambda _sid: "stopping").install(router, _ticket)
            router.get(url__regex=r"/sandboxes/[^/?]+(\?.*)?$").mock(side_effect=single)
            router.post(url__regex=r"/sandboxes/[^/]+/(start|resume)$").mock(
                side_effect=lambda request: (posts.append(request.url.path), httpx.Response(200, json={}))[1]
            )
            task = asyncio.create_task(handle.start(timeout=30))
            await _advance_until(clock, lambda: bool(_subscribed(ws)))
            ws.inject({"type": "event", "id": handle.id, "status": "running", "version": 1})
            await _advance_until(clock, task.done, limit=5.0)
            assert task.exception() is None
        assert len(reads) == 2
        assert posts == []
        assert handle.state == "started"
        assert handle.reservation_id == ("after" if read == "answers" else None)
    finally:
        await client.close()


@pytest.mark.anyio
@pytest.mark.parametrize("confirming", ["plain read", "batched read"])
async def test_a_terminal_report_whose_confirming_read_fails_names_no_earlier_reason(
    monkeypatch: pytest.MonkeyPatch, confirming: str
) -> None:
    # The handle holds an explanation from an earlier read ("an earlier start
    # failure"). The stream reports failed with no message; the confirming
    # read (a plain read for one sandbox, a batched read for two reported
    # together) fails, so the report itself raises: with no reason, since
    # the wait read none, and the frame's missing message clears the
    # handle's.
    clock = _VirtualTime(monkeypatch)
    fc = FakeConnector()
    ws = fc.prepare()
    client = _client(monkeypatch, fc)
    ids = ["abc-region-a"] if confirming == "plain read" else ["abc-region-a", "def-region-a"]
    handles = [lazy_sandbox(client, sid) for sid in ids]
    api = _Api(lambda _sid: "failed")
    api.reason = lambda _sid: "an earlier start failure"
    batches: List[str] = []

    def batch(request: httpx.Request) -> httpx.Response:
        batches.append(request.url.params["ids"])
        return httpx.Response(503, json={"message": "unavailable"})

    tasks: List[asyncio.Task[object]] = []
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            # Replaces the fake API's batched reads: every one fails.
            router.get(f"{_API_URL}/sandboxes/batch-wait").mock(side_effect=batch)
            for handle in handles:
                await handle.refresh_data()
                assert handle.error == "an earlier start failure"
            api.single_reads.clear()
            api.single_status = 503
            tasks = [asyncio.create_task(handle.wait(until="destroyed", timeout=30)) for handle in handles]
            await _advance_until(clock, lambda: sum(len(sent) for sent in _subscribed(ws)) == len(ids))
            for sid in ids:
                ws.inject({"type": "event", "id": sid, "status": "failed", "version": 1})
            await _advance_until(clock, lambda: all(task.done() for task in tasks), limit=5.0)
        if confirming == "plain read":
            assert (api.single_reads, batches) == (ids, [])
        else:
            assert (api.single_reads, batches) == ([], [",".join(ids)])
        for handle, task in zip(handles, tasks):
            error = task.exception()
            assert isinstance(error, SandboxTerminalStateError)
            assert (error.state, error.raw_state, error.reason) == ("error", "failed", None)
            assert str(error) == f"wait did not complete: sandbox {handle.id} is error"
            assert handle.error is None
    finally:
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        await client.close()


@pytest.mark.anyio
@pytest.mark.parametrize("path", ["joined", "stored"])
@pytest.mark.parametrize("call", ["delete", "wait"])
async def test_a_wait_whose_target_is_a_refuted_report_takes_a_lag_free_terminal_read(
    monkeypatch: pytest.MonkeyPatch, call: str, path: str
) -> None:
    # A wait for started sees deleted@1; its confirming read shows booting,
    # which refutes the report. A delete (or a wait for destroyed) whose
    # target is that report then registers on it. The next read shows failed:
    # error is one of the later wait's terminal states, and no lag can show
    # it, so that read decides it (with the read's reason), whether the wait
    # joined the read or took it stored. Python's twin of TypeScript's
    # test in tests/events-socket-only.test.ts; Go decides from the read too.
    clock = _VirtualTime(monkeypatch)
    monkeypatch.setattr(events_module, "_batch_spread", lambda: 1.0)
    fc = FakeConnector()
    ws = fc.prepare()
    client = _client(monkeypatch, fc)
    sid = "abc-region-a"
    handle = lazy_sandbox(client, sid)
    hub = handle._events_hub()
    assert hub is not None
    hub._final_check_reserve_s = 0
    _quiet_sweep(hub)
    failed = [False]
    api = _Api(lambda _sid: "failed" if failed[0] else "booting")
    api.reason = lambda _sid: "deletion failed" if failed[0] else None
    started = _TargetPredicate(
        states=frozenset({"started"}), terminal_states=frozenset({"destroyed", "error"})
    )
    # Holds the subscription once the first wait has ended (stored path).
    queued = _TargetPredicate(states=frozenset({"queued"}), terminal_states=frozenset())
    tasks: List[asyncio.Task[object]] = []
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            router.delete(url__regex=r"/sandboxes/[^/]+$").respond(200, json={})
            first = asyncio.create_task(hub.wait(sid, started, timeout=0))
            tasks.append(first)
            await clock.advance(0.1)
            ws.inject({"type": "event", "id": sid, "status": "deleted", "version": 1})
            await clock.advance(0.1)
            assert api.single_reads == [sid]
            failed[0] = True
            if path == "stored":
                tasks.append(asyncio.create_task(hub.wait(sid, queued, timeout=0)))
                # The 2 s re-read shows failed: the first wait ends with it.
                await clock.advance(2.5)
                assert isinstance(first.exception(), SandboxTerminalStateError)
                assert len(api.single_reads) == 2
            later = asyncio.create_task(
                handle.delete(timeout=0) if call == "delete" else handle.wait(until="destroyed", timeout=0)
            )
            tasks.append(later)
            await clock.advance(2.5)
            assert later.done()
            error = later.exception()
            assert isinstance(error, SandboxTerminalStateError)
            assert (error.state, error.raw_state, error.reason, error.operation) == (
                "error",
                "failed",
                "deletion failed",
                call,
            )
            assert (handle.state, handle.error) == ("error", "deletion failed")
            # No more reads after the one that decided.
            await clock.advance(65.0)
            assert len(api.single_reads) == 2
    finally:
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        await client.close()


@pytest.mark.anyio
@pytest.mark.parametrize("ending", ["close", "cancel"])
async def test_a_close_or_cancellation_during_a_settling_macos_read_after_started_wins(
    monkeypatch: pytest.MonkeyPatch, ending: str
) -> None:
    # The settling wait of a macOS start() sees started and makes its read
    # after the target. The client closes (or the caller cancels) while that
    # read is on the wire; the read then answers running: start() raises
    # ClientClosedError (or is cancelled), not success.
    monkeypatch.setenv("DAYTONA_V2_API_URL", _API_URL)
    monkeypatch.delenv("DAYTONA_SANDBOX_EVENTS", raising=False)
    fc = FakeConnector()
    ws = fc.prepare()
    client = _client(monkeypatch, fc)
    sid = "abc-region-a"
    sandbox = lazy_sandbox(client, sid)
    entered, release = asyncio.Event(), asyncio.Event()
    reads = [0]

    async def read(_request: httpx.Request) -> httpx.Response:
        reads[0] += 1
        if reads[0] == 1:
            return httpx.Response(200, json={**_sandbox_detail_payload(sid, "stopping"), "class": "macos"})
        entered.set()
        await release.wait()
        return httpx.Response(200, json={**_sandbox_detail_payload(sid, "running"), "class": "macos"})

    task: Optional[asyncio.Task[None]] = None
    try:
        with respx.mock(assert_all_called=False) as router:
            _Api(lambda _sid: "stopping").install(router, _ticket)
            posts = router.post(url__regex=r"/sandboxes/[^/]+/(start|resume)$").respond(202, json={})
            router.get(url__regex=r"/sandboxes/[^/?]+(\?.*)?$").mock(side_effect=read)
            task = asyncio.create_task(sandbox.start(timeout=30))
            await _until(lambda: len(_subscribed(ws)) == 1)
            ws.inject({"type": "event", "id": sid, "status": "running", "version": 1})
            await asyncio.wait_for(entered.wait(), 3)
            if ending == "close":
                await client.close()
                release.set()
                with pytest.raises(ClientClosedError):
                    await asyncio.wait_for(task, 3)
            else:
                task.cancel()
                release.set()
                with pytest.raises(asyncio.CancelledError):
                    await asyncio.wait_for(task, 3)
            assert posts.call_count == 0
        assert reads[0] == 2
    finally:
        release.set()
        if task is not None:
            task.cancel()
            await asyncio.gather(task, return_exceptions=True)
        await client.close()


class _QuiescentTime(_VirtualTime):
    """``_VirtualTime`` whose settle runs every ready task to rest."""

    @staticmethod
    async def _settle() -> None:
        loop = asyncio.get_running_loop()
        for _ in range(20000):
            await asyncio.sleep(0)
            if not loop._ready:  # type: ignore[attr-defined]
                return
        pytest.fail("the event loop never came to rest")


@pytest.mark.anyio
@pytest.mark.parametrize("ticks", range(7))
@pytest.mark.parametrize("ending", ["close", "cancel"])
@pytest.mark.parametrize("answer", [403, 503])
@pytest.mark.parametrize("path", ["fallback", "final", "confirm", "shared_batch"])
async def test_a_close_or_cancellation_that_wins_leaves_no_task_error_unretrieved(
    monkeypatch: pytest.MonkeyPatch, path: str, answer: int, ending: str, ticks: int
) -> None:
    # A wait's read (a batched read, the final check's read, a confirming
    # read, or one batched confirming read for two waits) fails with 403 or
    # 503 while the client closes (or the caller cancels the wait), ``ticks``
    # loop passes apart. A close or cancellation that came first wins, and no
    # task the SDK started is left with an error asyncio would report as
    # never retrieved.
    monkeypatch.setenv("DAYTONA_V2_API_URL", _API_URL)
    clock = _QuiescentTime(monkeypatch)
    fc = FakeConnector()
    ws = fc.prepare()
    client = _client(monkeypatch, fc)
    handle = lazy_sandbox(client, "abc-region-a")
    second = lazy_sandbox(client, "def-region-a")
    hub = handle._events_hub()
    assert hub is not None
    _quiet_sweep(hub)
    hub._final_check_reserve_s = 0
    release, entered = asyncio.Event(), asyncio.Event()
    ended_first = [False]
    tasks: List[asyncio.Task[object]] = []
    loop = asyncio.get_running_loop()
    previous_handler = loop.get_exception_handler()
    lost: List[Dict[str, Any]] = []
    gc.collect()
    loop.set_exception_handler(lambda _loop, context: lost.append(context))

    async def reply(_request: httpx.Request) -> httpx.Response:
        entered.set()
        await release.wait()
        return httpx.Response(answer, json={"message": "refused"})

    async def end() -> None:
        for _ in range(ticks):
            await asyncio.sleep(0)
        ended_first[0] = not tasks[0].done()
        if ending == "close":
            await client.close()
        else:
            tasks[0].cancel()

    try:
        with respx.mock(assert_all_called=False) as router:
            _Api(lambda _sid: "booting").install(router, _ticket)
            router.get(url__regex=r"/sandboxes/[^/?]+(\?.*)?$").mock(side_effect=reply)
            router.get(f"{_API_URL}/sandboxes/batch-wait").mock(side_effect=reply)
            ids = [handle.id, *([second.id] if path == "shared_batch" else [])]
            tasks.append(asyncio.create_task(handle.wait(timeout=0)))
            if path == "shared_batch":
                tasks.append(asyncio.create_task(second.wait(timeout=0)))
            await clock._settle()
            for sid in ids:
                ws.inject({"type": "snapshot", "id": sid, "status": "booting", "version": 1})
            await clock._settle()
            if path in ("confirm", "shared_batch"):
                for sid in ids:
                    ws.inject({"type": "event", "id": sid, "status": "failed", "version": 2})
            elif path == "fallback":
                hub._start_socket_reads(_socket_of(hub, ws))
            else:
                hub._read_waiter(hub._waiters[handle.id][0], once=True)
            await clock.advance(0.06)
            assert entered.is_set() and not tasks[0].done()
            release.set()
            ending_task = asyncio.create_task(end())
            await clock._settle()
            await ending_task
            assert tasks[0].done()
            result = (await asyncio.gather(tasks[0], return_exceptions=True))[0]
            if ended_first[0]:
                assert isinstance(result, ClientClosedError if ending == "close" else asyncio.CancelledError)
            for task in tasks:
                task.cancel()
            await asyncio.gather(*tasks, return_exceptions=True)
            # The tasks and the result's traceback keep the SDK's frames (and
            # the tasks they started) alive: dropped, so a task left with an
            # unretrieved error is collected and reported below.
            tasks.clear()
            del result, ending_task
        for _ in range(10):
            await asyncio.sleep(0)
            gc.collect()
        assert [context.get("message") for context in lost] == []
    finally:
        loop.set_exception_handler(previous_handler)
        release.set()
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        await client.close()
