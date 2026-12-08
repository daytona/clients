# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""A sandbox wait asks the events socket once more before its budget ends.

The stream answers each subscribe with a snapshot and then sends no
transitions (its reconcile is minutes away). With min(15 s, budget / 4) of
its budget left (±10%), a pending wait re-subscribes its id (the final check),
so a sandbox that reaches the state mid-wait is seen within the budget with no
HTTP read, and one that never does still times out. Only when no frame then
arrives for min(the pong deadline, half the budget left), counted from when
the re-subscribe went out, is the sandbox read, once, with a batched read.
Timings are scaled down (the state is reached 0.4 s in). The TypeScript twin is
``tests/wait-final-read.test.ts``.
"""

from __future__ import annotations

import asyncio
import contextlib
import json
from collections.abc import AsyncIterator, Awaitable, Callable
from typing import Optional

import pytest
import respx
from _handles import lazy_sandbox
from test_core import _sandbox_detail_payload, bind_api
from test_events import _API_KEY, _API_URL, FakeConnector, FakeWS, ticket_mock
from test_events_socket_only import _advance_until, _VirtualTime

import daytona.v2._events as events_module
from daytona.v2._core import RequestSpec
from daytona.v2.daytona import AsyncDaytona
from daytona.v2.errors import AuthenticationError, RequestTimeoutError, ServiceUnavailableError, create_error
from daytona.v2.sandbox import AsyncSandbox
from daytona.v2.types import DaytonaConfig, SandboxEventsConfig

pytestmark = pytest.mark.anyio

_ID = "sbx-region-a"
_REACHED_AFTER_S = 0.4


class _Sandbox:
    """A server-side sandbox that moves from ``before`` to ``after`` at a set time."""

    def __init__(self, before: str, after: str, reached_after: Optional[float]) -> None:
        self.before = before
        self.after = after
        self.reached_after = reached_after
        self.moved_at: Optional[float] = None
        self.reads = 0

    def move(self) -> None:
        self.moved_at = events_module._clock.monotonic()

    def status(self) -> str:
        if self.moved_at is None or self.reached_after is None:
            return self.before
        reached = events_module._clock.monotonic() - self.moved_at >= self.reached_after
        return self.after if reached else self.before


class _SnapshotOnlyWS(FakeWS):
    """Answers every subscribe with a snapshot of the current state, and nothing else."""

    def __init__(self, sandbox: _Sandbox, *, answers: Optional[int] = None) -> None:
        super().__init__()
        self._sandbox = sandbox
        self._version = 0
        # How many subscribes it answers before it goes silent (None: all).
        self._answers = answers

    async def send(self, data: str) -> None:
        await super().send(data)
        frame = json.loads(data)
        if frame.get("type") != "subscribe":
            return
        if self._answers is not None:
            if self._answers <= 0:
                return
            self._answers -= 1
        for entry in frame["ids"]:
            self._version += 1
            self.inject(
                {
                    "type": "snapshot",
                    "id": entry["id"],
                    "status": self._sandbox.status(),
                    "version": self._version,
                    "error": None,
                }
            )


class _Api:
    request_timeout_seconds = 30.0
    max_response_bytes = 0

    def __init__(self, sandbox: _Sandbox) -> None:
        self.sandbox = sandbox
        self.specs: list[RequestSpec] = []

    async def send(self, spec: RequestSpec) -> object:
        self.specs.append(spec)
        if spec.method == "GET":
            self.sandbox.reads += 1
            detail = _sandbox_detail_payload(_ID, self.sandbox.status(), region="region-a")
            if spec.path == "/sandboxes/batch-wait":
                return {"sandboxes": [detail]}
            return detail
        if spec.method == "POST" and spec.path == "/sandboxes":
            self.sandbox.move()
            return {"id": _ID, "status": self.sandbox.status(), "wait_cap_seconds": 0}
        self.sandbox.move()
        return {}

    async def close(self) -> None:
        return None


@contextlib.asynccontextmanager
async def _client(
    monkeypatch: pytest.MonkeyPatch, sandbox: _Sandbox, *, answers: Optional[int] = None
) -> AsyncIterator[tuple[AsyncDaytona, _Api]]:
    monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "1")
    monkeypatch.setenv("DAYTONA_V2_API_URL", _API_URL)
    connector = FakeConnector()
    monkeypatch.setattr(events_module, "_default_connector", connector)
    for _ in range(4):
        connector.prepare(_SnapshotOnlyWS(sandbox, answers=answers))
    # The production reconcile (60 s) never fires within these budgets.
    client = AsyncDaytona(DaytonaConfig(api_key=_API_KEY, events=SandboxEventsConfig(reconcile_interval=60)))
    api = _Api(sandbox)
    bind_api(client, api)
    hub = client._acquire_hub()
    assert hub is not None
    # Scaled down with the budgets; no liveness ping within them.
    hub._pong_deadline_s = 0.2
    hub._client_ping_after_s = 60
    try:
        with respx.mock:
            ticket_mock("region-a")
            yield client, api
        # The waits ran on the socket, not on the hub's polling fallback.
        assert connector.connection_count() >= 1
    finally:
        await client.close()


def _handle(client: AsyncDaytona) -> AsyncSandbox:
    return lazy_sandbox(client, _ID)


Call = Callable[[AsyncDaytona], Awaitable[object]]

_LIFECYCLE: list[tuple[str, str, str, Call]] = [
    ("start", "stopped", "running", lambda c: _handle(c).start(timeout=1)),
    ("stop", "running", "stopped", lambda c: _handle(c).stop(timeout=1)),
    ("delete", "deleting", "deleted", lambda c: _handle(c).delete(timeout=1)),
]


async def _timed(call: Callable[[], Awaitable[object]]) -> tuple[object, float]:
    started = events_module._clock.monotonic()
    result = await asyncio.wait_for(call(), timeout=5)
    return result, events_module._clock.monotonic() - started


@pytest.mark.parametrize(("verb", "before", "after", "call"), _LIFECYCLE, ids=[v[0] for v in _LIFECYCLE])
async def test_a_lifecycle_wait_sees_a_state_the_stream_never_reports(
    monkeypatch: pytest.MonkeyPatch, verb: str, before: str, after: str, call: Call
) -> None:
    sandbox = _Sandbox(before, after, _REACHED_AFTER_S)
    async with _client(monkeypatch, sandbox) as (client, _):
        # On main this raises RequestTimeoutError at the deadline.
        await _timed(lambda: call(client))


@pytest.mark.parametrize(("verb", "before", "after", "call"), _LIFECYCLE, ids=[v[0] for v in _LIFECYCLE])
async def test_a_lifecycle_wait_whose_state_never_comes_still_times_out(
    monkeypatch: pytest.MonkeyPatch, verb: str, before: str, after: str, call: Call
) -> None:
    sandbox = _Sandbox(before, after, None)
    async with _client(monkeypatch, sandbox) as (client, _):
        started = events_module._clock.monotonic()
        with pytest.raises(RequestTimeoutError) as raised:
            await asyncio.wait_for(call(client), timeout=5)
        elapsed = events_module._clock.monotonic() - started
    assert raised.value.source == "SDK", verb
    assert elapsed >= 0.9, verb


async def test_create_returns_started_when_the_stream_never_reports_it(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    sandbox = _Sandbox("pending", "running", _REACHED_AFTER_S)
    async with _client(monkeypatch, sandbox) as (client, _):
        # On main the handle comes back `creating` when the budget runs out.
        created, _ = await _timed(lambda: client.create("img", wait_seconds=2))
    assert isinstance(created, AsyncSandbox)
    assert created.state == "started"


async def test_create_still_returns_the_handle_when_the_sandbox_never_starts(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    sandbox = _Sandbox("pending", "running", None)
    async with _client(monkeypatch, sandbox) as (client, _):
        created, elapsed = await _timed(lambda: client.create("img", wait_seconds=1))
    assert isinstance(created, AsyncSandbox)
    assert created.state == "creating"
    assert elapsed >= 0.9


async def test_the_final_check_is_a_resubscribe_not_a_read(monkeypatch: pytest.MonkeyPatch) -> None:
    sandbox = _Sandbox("stopped", "running", _REACHED_AFTER_S)
    async with _client(monkeypatch, sandbox) as (client, api):
        handle = _handle(client)
        await handle.start(timeout=1)
        # start() sends its request with no read before it; the final check
        # is a re-subscribe, so no read follows it either.
        assert [spec.method for spec in api.specs] == ["POST"]
        assert handle.state == "started"


async def test_a_silent_socket_after_the_final_check_reads_once_in_a_batch(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # The socket answers the first subscribe, then says nothing: the final
    # check's re-subscribe gets no frame within the pong deadline, so the
    # sandbox is read once, with a batched read. On virtual time, no jitter
    # and no stale sweep: the re-subscribe is queued at 1.5 s of the 2 s
    # budget and flushed, and the read follows the 0.2 s window.
    clock = _VirtualTime(monkeypatch)
    monkeypatch.setattr(events_module, "_jittered", lambda value, fraction=0.0: value)
    for name in ("_STALE_AFTER_MIN_S", "_STALE_AFTER_S", "_STALE_AFTER_SLOW_S"):
        monkeypatch.setattr(events_module, name, 1000.0)
    sandbox = _Sandbox("booting", "running", 0.3)
    async with _client(monkeypatch, sandbox, answers=1) as (client, api):
        sandbox.move()
        handle = _handle(client)
        began = clock.now
        task = asyncio.create_task(handle.wait(until="started", timeout=2))
        await _advance_until(clock, task.done, limit=2.0)
        task.result()
        settled = clock.now - began
    assert settled == pytest.approx(
        1.5 + events_module._SUBSCRIBE_FLUSH_S + 0.2 + events_module._BATCH_GATHER_QUIET_S, abs=0.002
    )
    assert handle.state == "started"
    assert [(spec.method, spec.path) for spec in api.specs] == [("GET", "/sandboxes/batch-wait")]
    # Unheld: the sandbox as it is now, with no target and no hold.
    assert not {"wait", "wait_exact", "timeout_ms"} & set(api.specs[0].params)


async def test_a_failed_final_read_keeps_the_wait_timeout(monkeypatch: pytest.MonkeyPatch) -> None:
    sandbox = _Sandbox("booting", "running", None)
    async with _client(monkeypatch, sandbox, answers=1) as (client, api):

        async def busy(spec: RequestSpec) -> object:
            api.specs.append(spec)
            raise create_error("busy", 503, "SERVICE_UNAVAILABLE", "DAYTONA_API")

        monkeypatch.setattr(api, "send", busy)
        with pytest.raises(RequestTimeoutError) as raised:
            await _handle(client).wait(until="started", timeout=2)
    assert raised.value.source == "SDK"
    assert isinstance(raised.value.__cause__, ServiceUnavailableError)
    assert {spec.path for spec in api.specs} == {"/sandboxes/batch-wait"}
    # The final check's one read is never retried.
    assert len(api.specs) == 1


async def test_a_refused_credential_in_the_final_read_is_raised(monkeypatch: pytest.MonkeyPatch) -> None:
    sandbox = _Sandbox("booting", "running", None)
    refused = create_error("unauthorized", 401, "UNAUTHORIZED", "DAYTONA_API")
    async with _client(monkeypatch, sandbox, answers=1) as (client, api):

        async def unauthorized(spec: RequestSpec) -> object:
            api.specs.append(spec)
            raise refused

        monkeypatch.setattr(api, "send", unauthorized)
        with pytest.raises(AuthenticationError) as raised:
            await _handle(client).wait(until="started", timeout=2)
    assert raised.value is refused


async def test_a_server_408_in_the_final_read_ends_the_wait_with_it(monkeypatch: pytest.MonkeyPatch) -> None:
    # A server's 408 is a 4xx other than 429: not transient, so it ends the
    # wait at once (only a client timeout is retried).
    sandbox = _Sandbox("booting", "running", None)
    server_408 = create_error("server timeout", 408, "REQUEST_TIMEOUT", "DAYTONA_API")
    async with _client(monkeypatch, sandbox, answers=1) as (client, api):

        async def timing_out(spec: RequestSpec) -> object:
            api.specs.append(spec)
            raise server_408

        monkeypatch.setattr(api, "send", timing_out)
        with pytest.raises(RequestTimeoutError) as raised:
            await _handle(client).wait(until="started", timeout=2)
    assert raised.value is server_408
    assert len(api.specs) == 1


class _MacosApi(_Api):
    """A macOS sandbox: every plain read carries its reservation (a batched
    read's item or a create answer would not)."""

    async def send(self, spec: RequestSpec) -> object:
        if spec.method == "POST" and spec.path == "/sandboxes/macos":
            # Recorded as sent: the test checks the macOS create route.
            self.specs.append(spec)
            self.sandbox.move()
            return {"id": _ID, "status": self.sandbox.status(), "wait_cap_seconds": 0}
        result = await super().send(spec)
        if isinstance(result, dict) and spec.method == "GET" and spec.path == f"/sandboxes/{_ID}":
            result = {**result, "class": "macos", "reservation_id": "reservation-1"}
        return result


async def test_a_macos_create_that_comes_up_started_reads_after_the_target(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # The create's wait sees started on the stream (the final check's
    # snapshot): a macOS sandbox is read once more, for its reservation.
    sandbox = _Sandbox("pending", "running", _REACHED_AFTER_S)
    async with _client(monkeypatch, sandbox) as (client, _api):
        macos = _MacosApi(sandbox)
        bind_api(client, macos)
        created, _ = await _timed(lambda: client.create_macos("img", wait_seconds=2))
    assert isinstance(created, AsyncSandbox)
    assert created.sandbox_class == "macos"
    assert created.state == "started"
    assert created.reservation_id == "reservation-1"
    assert [(spec.method, spec.path) for spec in macos.specs] == [
        ("POST", "/sandboxes/macos"),
        ("GET", f"/sandboxes/{_ID}"),
    ]
