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
import itertools
import json
import math
import re
from typing import Callable, Dict, List, Optional
from urllib.parse import parse_qs, urlsplit

import httpx
import pytest
import respx
from _handles import lazy_sandbox
from _repo import _repo_file
from test_core import _sandbox_detail_payload
from test_events import FakeConnector, FakeWS

import daytona.v2._events as events_module
from daytona.v2._events import WaitHub, _TargetPredicate
from daytona.v2.daytona import AsyncDaytona
from daytona.v2.errors import NotFoundError, RequestTimeoutError, SandboxTerminalStateError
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
        self.single_reads: List[str] = []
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
                    found.append(_sandbox_detail_payload(sandbox_id, status))
            return httpx.Response(200, json={"sandboxes": found}, headers=self.batch_headers(len(self.batches)))

        def on_single(request: httpx.Request) -> httpx.Response:
            sandbox_id = request.url.path.rsplit("/", 1)[1]
            self.single_reads.append(sandbox_id)
            status = self.status(sandbox_id)
            if status is None:
                return httpx.Response(404, json={"code": "NOT_FOUND", "message": "not found"})
            return httpx.Response(200, json=_sandbox_detail_payload(sandbox_id, status))

        router.post(url__regex=r"/events/[^/]+/ticket$").mock(side_effect=on_mint)
        router.get(f"{_API_URL}/sandboxes/batch-wait").mock(side_effect=on_batch)
        router.get(url__regex=r"/sandboxes/[^/?]+(\?.*)?$").mock(side_effect=on_single)


def _ticket() -> httpx.Response:
    return httpx.Response(
        200, json={"ticket": "t", "expires_in_ms": 30000, "subprotocol": "daytona.events.v1"}
    )


def _subscribed(ws: FakeWS) -> List[List[str]]:
    return [[e["id"] for e in f["ids"]] for f in ws.sent_frames() if f.get("type") == "subscribe"]


async def _answer_subscribes(ws: FakeWS, status: Callable[[str], str]) -> None:
    """Answer every subscribed id with a snapshot of ``status(id)``."""
    answered = 0
    version = 0
    while True:
        frames = _subscribed(ws)
        for ids in frames[answered:]:
            version += 1
            for sandbox_id in ids:
                ws.inject(
                    {"type": "snapshot", "id": sandbox_id, "status": status(sandbox_id), "version": version}
                )
        answered = len(frames)
        await asyncio.sleep(0.005)


def _client(monkeypatch: pytest.MonkeyPatch, fc: FakeConnector) -> AsyncDaytona:
    monkeypatch.setattr(events_module, "_default_connector", fc)
    return AsyncDaytona(DaytonaConfig(api_key=_API_KEY))


@pytest.mark.anyio
async def test_a_thousand_waits_on_a_healthy_socket_read_nothing_over_http(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # Each wait reaches its final check (the last quarter of its budget here)
    # with no transition: it re-subscribes, and the snapshot decides. No
    # sandbox is read over HTTP, and every subscribe frame carries <= 1000 ids.
    fc = FakeConnector()
    client = _client(monkeypatch, fc)
    api = _Api(lambda _sid: "booting")
    ids = [f"sb{index}-region-a" for index in range(1000)]
    ws = fc.prepare()
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            answer = asyncio.create_task(_answer_subscribes(ws, lambda _sid: "booting"))
            handles = [lazy_sandbox(client, sandbox_id) for sandbox_id in ids]
            results = await asyncio.gather(
                *(handle.wait(timeout=1.2) for handle in handles), return_exceptions=True
            )
            answer.cancel()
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
    fc = FakeConnector()
    client = _client(monkeypatch, fc)
    state = {"status": "booting"}
    api = _Api(lambda _sid: state["status"])
    ws = fc.prepare()
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            answer = asyncio.create_task(_answer_subscribes(ws, lambda _sid: state["status"]))
            sandbox = lazy_sandbox(client, "abc-region-a")
            task = asyncio.create_task(sandbox.wait(timeout=2.0))
            await asyncio.sleep(0.3)
            # The transition happens, and its event is lost.
            state["status"] = "running"
            await asyncio.wait_for(task, timeout=5)
            answer.cancel()
        assert sandbox.state == "started"
        assert api.single_reads == []
        assert api.batches == []
    finally:
        await client.close()


@pytest.mark.anyio
async def test_a_terminal_event_is_confirmed_by_a_snapshot_not_a_read(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    fc = FakeConnector()
    client = _client(monkeypatch, fc)
    api = _Api(lambda _sid: "failed")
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
            # The report is confirmed by re-subscribing the id ...
            await _until(lambda: len(_subscribed(ws)) == 2)
            assert not task.done()
            ws.inject(
                {"type": "snapshot", "id": "abc-region-a", "status": "failed", "version": 2, "error": "boom"}
            )
            with pytest.raises(SandboxTerminalStateError) as raised:
                await asyncio.wait_for(task, timeout=5)
        assert raised.value.state == "error"
        assert raised.value.reason == "boom"
        assert api.single_reads == []
    finally:
        await client.close()


@pytest.mark.anyio
async def test_a_confirming_snapshot_that_shows_the_target_resolves(monkeypatch: pytest.MonkeyPatch) -> None:
    fc = FakeConnector()
    client = _client(monkeypatch, fc)
    api = _Api(lambda _sid: "running")
    ws = fc.prepare()
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            sandbox = lazy_sandbox(client, "abc-region-a")
            task = asyncio.create_task(sandbox.wait(timeout=10.0))
            await _until(lambda: len(_subscribed(ws)) == 1)
            ws.inject({"type": "event", "id": "abc-region-a", "status": "failed", "version": 2})
            await _until(lambda: len(_subscribed(ws)) == 2)
            ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 3})
            await asyncio.wait_for(task, timeout=5)
        assert sandbox.state == "started"
        assert api.single_reads == []
    finally:
        await client.close()


async def _until(predicate: Callable[[], bool], timeout: float = 5.0) -> None:
    async def poll() -> None:
        while not predicate():
            await asyncio.sleep(0.005)

    await asyncio.wait_for(poll(), timeout)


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
    # in a row do not open the 60 s fallback window of failed connects.
    fc = FakeConnector()
    monkeypatch.setattr(events_module, "_backoff", lambda _attempt: 0.0)
    client = _client(monkeypatch, fc)
    status = {"value": "booting"}
    api = _Api(lambda _sid: status["value"])
    mint_times: List[float] = []
    loop = asyncio.get_running_loop()

    def mint() -> httpx.Response:
        mint_times.append(loop.time())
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
            await _until(lambda: len(api.batches) >= 1)
            await _until(lambda: fc.connection_count() == 1, timeout=10)
            sock = next(iter(client._acquire_hub()._sockets.values()))  # type: ignore[union-attr]
            assert sock.consecutive_failures == 0
            # The socket is open: its waits are no longer read.
            batches = len(api.batches)
            await _until(lambda: len(_subscribed(ws)) >= 1)
            await asyncio.sleep(1.5)
            assert len(api.batches) <= batches + 1
            ws.inject({"type": "snapshot", "id": "abc-region-a", "status": "running", "version": 9})
            await asyncio.wait_for(task, timeout=5)
        assert api.single_reads == []
        assert all(later - earlier >= 0.99 for earlier, later in itertools.pairwise(mint_times))
    finally:
        await client.close()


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
    assert "X-Daytona-Cells-Failed" in fallback["rule"]
    assert f"min({int(events_module._FINAL_CHECK_RESERVE_S * 1000)} ms, budget/4)" in rules["final_check"]["rule"]
    assert "min(client_pong_deadline_ms, half the budget left at the re-subscribe)" in rules["final_check"]["rule"]
    assert events_module._MAX_IDS_PER_FRAME == limits["max_ids_per_frame"]
    assert events_module._SUBSCRIBE_IDS_PER_S == limits["subscribe_ids_per_second_per_socket"]
    assert events_module._SUBSCRIBE_BURST == limits["subscribe_burst_per_socket"]
    backoff = rules["reconnect_backoff"]
    assert events_module._BACKOFF_BASE_S * 1000 == backoff["base_ms"]
    assert events_module._BACKOFF_CAP_S * 1000 == backoff["cap_ms"]


@pytest.mark.anyio
async def test_a_wait_that_starts_while_a_batch_is_held_is_read_at_once(monkeypatch: pytest.MonkeyPatch) -> None:
    # A held batch can stay on the wire for up to 30 s: a wait registered
    # meanwhile gets a request of its own instead of waiting for it.
    monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "0")
    fc = FakeConnector()
    client = _client(monkeypatch, fc)
    release = asyncio.Event()
    seen: List[str] = []

    async def on_batch(request: httpx.Request) -> httpx.Response:
        ids = parse_qs(urlsplit(str(request.url)).query)["ids"][0]
        seen.append(ids)
        if ids == "held-region-a":
            await release.wait()
            return httpx.Response(200, json={"sandboxes": [_sandbox_detail_payload(ids, "running")]})
        return httpx.Response(200, json={"sandboxes": [_sandbox_detail_payload(ids, "running")]})

    try:
        with respx.mock(assert_all_called=False) as router:
            router.get(f"{_API_URL}/sandboxes/batch-wait").mock(side_effect=on_batch)
            held = asyncio.create_task(lazy_sandbox(client, "held-region-a").wait(timeout=30))
            await _until(lambda: seen == ["held-region-a"])
            await asyncio.wait_for(lazy_sandbox(client, "late-region-a").wait(timeout=30), timeout=2)
            assert seen == ["held-region-a", "late-region-a"]
            assert not held.done()
            release.set()
            await asyncio.wait_for(held, timeout=5)
    finally:
        await client.close()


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
def test_the_final_check_read_runs_inside_the_budget(budget: float, resubscribe_after: float, read_after: float) -> None:
    resubscribe, silence = events_module.final_check_schedule(
        budget, events_module._FINAL_CHECK_RESERVE_S, events_module._PONG_DEADLINE_S
    )
    assert resubscribe == resubscribe_after
    assert resubscribe + silence == read_after
    assert read_after < budget


@pytest.mark.anyio
async def test_an_id_a_partial_batch_omits_keeps_waiting_and_is_read_again(monkeypatch: pytest.MonkeyPatch) -> None:
    # The first answer could not read some endpoints and omits the sandbox:
    # it is unknown, not missing. The next round finds it.
    monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "0")
    monkeypatch.setattr(events_module, "_BATCH_MIN_INTERVAL_S", 0.01)
    fc = FakeConnector()
    client = _client(monkeypatch, fc)
    api = _Api(lambda _sid: None if len(api.batches) <= 1 else "running")
    api.batch_headers = lambda n: {"X-Daytona-Cells-Failed": "cell-b"} if n == 1 else {}
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            router.delete(url__regex=r"/sandboxes/[^/]+$").mock(return_value=httpx.Response(202, json={}))
            sandbox = lazy_sandbox(client, "abc-region-a")
            await asyncio.wait_for(sandbox.wait(timeout=10), timeout=5)
            assert sandbox.state == "started"
            assert len(api.batches) == 2
            # A delete wait does not report destroyed for an unknown id either.
            api.status = lambda _sid: None
            api.batch_headers = lambda _n: {"X-Daytona-Cells-Failed": "cell-b"}
            with pytest.raises(RequestTimeoutError):
                await lazy_sandbox(client, "kept-region-a").delete(timeout=0.5)
        assert api.single_reads == []
    finally:
        await client.close()


@pytest.mark.anyio
async def test_the_ids_of_two_endpoints_are_read_in_separate_requests(monkeypatch: pytest.MonkeyPatch) -> None:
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
async def test_a_failed_batch_request_is_never_a_not_found(monkeypatch: pytest.MonkeyPatch, status: int) -> None:
    # The batch request itself fails: a delete must not report destroyed.
    monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "0")
    fc = FakeConnector()
    client = _client(monkeypatch, fc)
    try:
        with respx.mock(assert_all_called=False) as router:
            router.delete(url__regex=r"/sandboxes/[^/]+$").mock(return_value=httpx.Response(202, json={}))
            batch = router.get(f"{_API_URL}/sandboxes/batch-wait").mock(
                return_value=httpx.Response(status, json={"code": "NOT_FOUND" if status == 404 else "BAD_REQUEST", "message": "no"})
            )
            sandbox = lazy_sandbox(client, "abc-region-a")
            with pytest.raises(Exception) as raised:
                await asyncio.wait_for(sandbox.delete(timeout=10), timeout=5)
            assert getattr(raised.value, "status_code", None) == status
            assert sandbox.state != "destroyed"
            assert batch.call_count == 1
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
                lambda: any(f.get("type") == "unsubscribe" and "abc-region-a" in f["ids"] for f in ws.sent_frames())
            )
            assert _subscribed(ws) == [["abc-region-a"]]
    finally:
        await hub._close_hub()
