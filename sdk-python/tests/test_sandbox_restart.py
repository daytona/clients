# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""``sandbox.restart()``: the request, its typed refusals and its wait.

A restart ends in ``started``, the state it begins in, so the wait counts
``started`` only after it has seen the sandbox leave it. The TypeScript SDK
holds the same rules in tests/sandbox-restart.test.ts, Go in
sandbox_restart_test.go.
"""

from __future__ import annotations

import asyncio
from typing import Callable

import httpx
import pytest
import respx
from _handles import lazy_sandbox
from test_core import RecordingTransport, _sandbox_detail_payload, bind_api
from test_events import FakeConnector, drain, ticket_mock

from daytona.v2 import (
    BadRequestError,
    ConflictError,
    ForbiddenError,
    NotFoundError,
    NotSupportedForClassError,
    OrgSuspendedError,
    ProjectBudgetExceededError,
    RequestTimeoutError,
    SandboxTerminalStateError,
)
from daytona.v2._core import RequestSpec
from daytona.v2._events import _TargetPredicate
from daytona.v2._sync import Daytona
from daytona.v2.daytona import AsyncDaytona
from daytona.v2.sandbox import _RESTART_START_TERMINAL_STATES, AsyncSandbox
from daytona.v2.types import DaytonaConfig

_API_URL = "https://api.test"
_ACCEPTED = {"id": "sbx", "status": "stopping"}


async def _until(condition: Callable[[], bool]) -> None:
    """Yield to the loop until ``condition`` holds (bound it with ``wait_for``)."""
    while not condition():
        await asyncio.sleep(0.005)


async def _hold_subscription(client: AsyncDaytona, sandbox_id: str) -> object:
    """Another wait on the sandbox, keeping its subscription so the hub holds
    the states the socket reports. It has no poll function, so it reads
    nothing of the test's scripted reads."""
    hub = client._acquire_hub()
    assert hub is not None
    return await hub.wait(
        sandbox_id, _TargetPredicate(states=frozenset({"destroyed"}), terminal_states=frozenset())
    )


def _client(responses: list[object]) -> tuple[AsyncDaytona, RecordingTransport]:
    client = AsyncDaytona(DaytonaConfig(api_key="key"))
    api = RecordingTransport(responses)
    bind_api(client, api)
    return client, api


@pytest.mark.anyio
async def test_restart_ignores_the_started_state_it_begins_in() -> None:
    # The first read still shows the sandbox running (the state before the
    # restart); a wait for `started` alone would return on it.
    client, api = _client(
        [
            _ACCEPTED,
            _sandbox_detail_payload("sbx", "running"),
            _sandbox_detail_payload("sbx", "stopping"),
            _sandbox_detail_payload("sbx", "stopped"),
            _sandbox_detail_payload("sbx", "booting"),
            _sandbox_detail_payload("sbx", "running"),
        ]
    )
    sandbox = lazy_sandbox(client, "sbx")

    await sandbox.restart(timeout=30)

    assert sandbox.state == "started"
    assert [(spec.method, spec.path) for spec in api.specs] == [
        ("POST", "/sandboxes/sbx/restart"),
        *[("GET", "/sandboxes/sbx")] * 5,
    ]
    # Until the start has begun the reads are plain: a long poll for running
    # could be answered by the state before the restart.
    assert [spec.params for spec in api.specs[1:5]] == [{}, {}, {}, {}]
    assert api.specs[5].params is not None
    assert api.specs[5].params["wait"] == "running"
    assert api.responses == []


@pytest.mark.anyio
async def test_restart_returns_when_the_start_is_seen_without_the_stop() -> None:
    client, api = _client(
        [
            _ACCEPTED,
            _sandbox_detail_payload("sbx", "assigned"),
            _sandbox_detail_payload("sbx", "running"),
        ]
    )
    sandbox = lazy_sandbox(client, "sbx")

    await sandbox.restart()

    assert sandbox.state == "started"
    assert len(api.specs) == 3
    assert api.responses == []


@pytest.mark.anyio
async def test_restart_whose_start_fails_raises_the_terminal_state() -> None:
    client, _ = _client(
        [
            _ACCEPTED,
            _sandbox_detail_payload("sbx", "stopping"),
            _sandbox_detail_payload("sbx", "booting"),
            _sandbox_detail_payload("sbx", "stopped"),
        ]
    )
    sandbox = lazy_sandbox(client, "sbx")

    with pytest.raises(SandboxTerminalStateError) as exc:
        await sandbox.restart()

    assert exc.value.state == "stopped"


@pytest.mark.anyio
async def test_restart_raises_a_terminal_state_reached_during_the_stop() -> None:
    client, _ = _client([_ACCEPTED, _sandbox_detail_payload("sbx", "failed")])
    sandbox = lazy_sandbox(client, "sbx")

    with pytest.raises(SandboxTerminalStateError) as exc:
        await sandbox.restart()

    assert exc.value.state == "error"


@pytest.mark.anyio
async def test_restart_that_never_leaves_started_runs_its_budget_out() -> None:
    running = [_sandbox_detail_payload("sbx", "running") for _ in range(50)]
    client, api = _client([_ACCEPTED, *running])
    sandbox = lazy_sandbox(client, "sbx")

    with pytest.raises(RequestTimeoutError):
        await sandbox.restart(timeout=0.5)

    assert api.specs[0].path == "/sandboxes/sbx/restart"
    assert len(api.specs) > 2


@pytest.mark.anyio
async def test_restart_validates_its_timeout_before_any_request() -> None:
    client, api = _client([])
    sandbox = lazy_sandbox(client, "sbx")

    with pytest.raises(BadRequestError, match="timeout must be a non-negative finite number"):
        await sandbox.restart(timeout=-1)

    assert api.specs == []


@pytest.mark.anyio
@pytest.mark.parametrize(
    ("status", "code", "error_class"),
    [
        (409, "NOT_SUPPORTED_FOR_CLASS", NotSupportedForClassError),
        (409, "CONFLICT", ConflictError),
        (402, "ORG_SUSPENDED", OrgSuspendedError),
        (402, "PROJECT_BUDGET_EXCEEDED", ProjectBudgetExceededError),
    ],
)
async def test_restart_refusals_are_typed(
    monkeypatch: pytest.MonkeyPatch, status: int, code: str, error_class: type[Exception]
) -> None:
    monkeypatch.setenv("DAYTONA_V2_API_URL", _API_URL)
    client = AsyncDaytona(DaytonaConfig(api_key="key"))
    sandbox = lazy_sandbox(client, "sbx")
    try:
        with respx.mock:
            route = respx.post(f"{_API_URL}/sandboxes/sbx/restart").mock(
                return_value=httpx.Response(
                    status, json={"code": code, "source": "DAYTONA_API", "message": "refused"}
                )
            )
            with pytest.raises(error_class) as exc:
                await sandbox.restart()
        assert route.call_count == 1
        assert exc.value.code == code  # type: ignore[attr-defined]
        assert exc.value.status_code == status  # type: ignore[attr-defined]
    finally:
        await client.close()


def test_sync_restart_waits_like_the_async_one() -> None:
    client = Daytona(DaytonaConfig(api_key="key"))
    api = RecordingTransport(
        [
            _ACCEPTED,
            _sandbox_detail_payload("sbx", "running"),
            _sandbox_detail_payload("sbx", "stopped"),
            _sandbox_detail_payload("sbx", "running"),
        ]
    )
    bind_api(client._impl, api)
    sandbox = lazy_sandbox(client, "sbx")
    try:
        sandbox.restart(timeout=30)
        assert sandbox.state == "started"
        assert [spec.method for spec in api.specs] == ["POST", "GET", "GET", "GET"]
    finally:
        client.close()


@pytest.mark.anyio
async def test_restart_does_not_end_on_the_started_state_the_events_hub_holds(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    import daytona.v2._events as events_module

    monkeypatch.setenv("DAYTONA_V2_API_URL", _API_URL)
    monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "1")
    connector = FakeConnector()
    monkeypatch.setattr(events_module, "_default_connector", connector)
    sandbox_id = "abc-region-a"
    reads = [
        _sandbox_detail_payload(sandbox_id, "stopping"),
        _sandbox_detail_payload(sandbox_id, "running"),
    ]

    client = AsyncDaytona(DaytonaConfig(api_key="key"))
    background: asyncio.Task[object] | None = None
    try:
        with respx.mock:
            ticket_mock("region-a")
            restart_route = respx.post(f"{_API_URL}/sandboxes/{sandbox_id}/restart").mock(
                return_value=httpx.Response(202, json={"id": sandbox_id, "status": "stopping"})
            )
            get_route = respx.get(f"{_API_URL}/sandboxes/{sandbox_id}").mock(
                side_effect=lambda _request: httpx.Response(200, json=reads.pop(0))
            )
            ws = connector.prepare()
            # Another wait on the sandbox keeps its subscription, so the hub
            # holds the `running` it last reported.
            background = asyncio.create_task(_hold_subscription(client, sandbox_id))
            await drain()
            ws.inject(
                {"type": "snapshot", "id": sandbox_id, "status": "running", "version": 1, "error": None}
            )
            await drain()

            sandbox = lazy_sandbox(client, sandbox_id)
            restart = asyncio.create_task(sandbox.restart(timeout=10))
            await asyncio.wait_for(_until(lambda: restart_route.call_count == 1), timeout=5)
            await drain()
            assert not restart.done()

            ws.inject({"type": "event", "id": sandbox_id, "status": "stopping", "version": 2, "error": None})
            await drain()
            assert not restart.done()

            ws.inject({"type": "event", "id": sandbox_id, "status": "running", "version": 3, "error": None})
            await asyncio.wait_for(restart, timeout=2)
            assert sandbox.state == "started"
            # Each step ended at an event received during it, with no read.
            assert get_route.call_count == 0
    finally:
        if background is not None:
            background.cancel()
            with pytest.raises(asyncio.CancelledError):
                await background
        await client.close()


_FAILED_READS = {
    "503": (503, "SERVICE_UNAVAILABLE"),
    "403": (403, "FORBIDDEN"),
    "404": (404, "NOT_FOUND"),
}


async def _restart_with_a_held_running(
    monkeypatch: pytest.MonkeyPatch, answers: list[str]
) -> tuple[AsyncSandbox, list[str]]:
    """Restart while the events hub holds the ``running`` from before it.

    Another wait keeps the sandbox's subscription, the socket then stays
    quiet, so the hub's early probes (reads) decide; the hub's held state is
    never updated. Each GET answers the next of ``answers`` (``"503"``,
    ``"403"`` and ``"404"`` fail it; the last one repeats). Returns the
    handle and what the GETs answered.
    """
    import daytona.v2._events as events_module

    monkeypatch.setenv("DAYTONA_V2_API_URL", _API_URL)
    monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "1")
    connector = FakeConnector()
    monkeypatch.setattr(events_module, "_default_connector", connector)
    sandbox_id = "abc-region-a"
    queue = list(answers)
    seen: list[str] = []

    def answer(_request: httpx.Request) -> httpx.Response:
        status = queue.pop(0) if len(queue) > 1 else queue[0]
        seen.append(status)
        if status in _FAILED_READS:
            code, name = _FAILED_READS[status]
            return httpx.Response(code, json={"code": name, "source": "DAYTONA_API", "message": "refused"})
        return httpx.Response(200, json=_sandbox_detail_payload(sandbox_id, status))

    client = AsyncDaytona(DaytonaConfig(api_key="key"))
    hub = client._acquire_hub()
    assert hub is not None
    hub._early_probe_s = 0.05
    background: asyncio.Task[object] | None = None
    try:
        with respx.mock:
            ticket_mock("region-a")
            respx.post(f"{_API_URL}/sandboxes/{sandbox_id}/restart").mock(
                return_value=httpx.Response(202, json={"id": sandbox_id, "status": "stopping"})
            )
            respx.get(f"{_API_URL}/sandboxes/{sandbox_id}").mock(side_effect=answer)
            ws = connector.prepare()
            background = asyncio.create_task(_hold_subscription(client, sandbox_id))
            await drain()
            ws.inject(
                {"type": "snapshot", "id": sandbox_id, "status": "running", "version": 1, "error": None}
            )
            await drain()
            sandbox = lazy_sandbox(client, sandbox_id)
            await asyncio.wait_for(sandbox.restart(timeout=20), timeout=15)
            return sandbox, seen
    finally:
        if background is not None:
            background.cancel()
            with pytest.raises(asyncio.CancelledError):
                await background
        await client.close()


@pytest.mark.anyio
async def test_restart_does_not_end_on_a_held_started_whose_read_fails(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # Phase 1 is decided by a probe that reads `stopped`; the next phase
    # registers on the hub, which resolves at once on the `running` it held
    # from before the restart, and the read that would confirm it fails.
    # Reads: phase 1's probe, the failing confirming read, then the long polls.
    sandbox, seen = await _restart_with_a_held_running(
        monkeypatch, ["stopped", "503", "stopped", "booting", "running"]
    )

    assert sandbox.state == "started"
    # The restart returned only once a read showed the sandbox running again.
    assert seen == ["stopped", "503", "stopped", "booting", "running"]


@pytest.mark.anyio
async def test_restart_does_not_end_on_a_held_started_a_read_contradicts(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    sandbox, seen = await _restart_with_a_held_running(
        monkeypatch, ["stopped", "stopped", "booting", "running"]
    )

    assert sandbox.state == "started"
    # Phase 1's probe, the confirming read (`stopped`), then the long polls.
    assert seen == ["stopped", "stopped", "booting", "running"]


async def _confirm_a_held_stopped(
    monkeypatch: pytest.MonkeyPatch, answers: list[str]
) -> tuple[str, list[str]]:
    """The last restart phase's wait while the events hub holds ``stopped``.

    The hub holds it from a snapshot another wait received (as it can hold
    the stop of the restart itself when a read decided the phase before), so
    it rejects at once on it, and the wait's read decides. Each GET answers
    the next of ``answers`` (failures as above). Returns the handle's state
    and what the GETs answered.
    """
    import daytona.v2._events as events_module

    monkeypatch.setenv("DAYTONA_V2_API_URL", _API_URL)
    monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "1")
    connector = FakeConnector()
    monkeypatch.setattr(events_module, "_default_connector", connector)
    sandbox_id = "abc-region-a"
    queue = list(answers)
    seen: list[str] = []

    def answer(_request: httpx.Request) -> httpx.Response:
        status = queue.pop(0) if len(queue) > 1 else queue[0]
        seen.append(status)
        if status in _FAILED_READS:
            code, name = _FAILED_READS[status]
            return httpx.Response(code, json={"code": name, "source": "DAYTONA_API", "message": "refused"})
        return httpx.Response(200, json=_sandbox_detail_payload(sandbox_id, status))

    client = AsyncDaytona(DaytonaConfig(api_key="key"))
    background: asyncio.Task[object] | None = None
    try:
        with respx.mock:
            ticket_mock("region-a")
            respx.get(f"{_API_URL}/sandboxes/{sandbox_id}").mock(side_effect=answer)
            ws = connector.prepare()
            background = asyncio.create_task(_hold_subscription(client, sandbox_id))
            await drain()
            ws.inject(
                {"type": "snapshot", "id": sandbox_id, "status": "stopped", "version": 1, "error": None}
            )
            await drain()
            sandbox = lazy_sandbox(client, sandbox_id)
            await asyncio.wait_for(
                sandbox._wait_for_state(
                    ["started"], _RESTART_START_TERMINAL_STATES, timeout=20, confirm_held=True
                ),
                timeout=15,
            )
            return sandbox.state, seen
    finally:
        if background is not None:
            background.cancel()
            with pytest.raises(asyncio.CancelledError):
                await background
        await client.close()


@pytest.mark.anyio
@pytest.mark.parametrize(("refused", "error_class"), [("403", ForbiddenError), ("404", NotFoundError)])
async def test_restart_raises_a_refused_read_of_a_held_stopped_as_itself(
    monkeypatch: pytest.MonkeyPatch, refused: str, error_class: type[Exception]
) -> None:
    # The read that would confirm the held `stopped` is refused: that refusal
    # is the outcome, never the held `stopped` as the start's failure.
    with pytest.raises(error_class):
        await _confirm_a_held_stopped(monkeypatch, [refused])


@pytest.mark.anyio
async def test_restart_reads_past_a_held_stopped_whose_read_fails_transiently(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    state, seen = await _confirm_a_held_stopped(monkeypatch, ["503", "booting", "running"])

    assert state == "started"
    assert seen == ["503", "booting", "running"]


@pytest.mark.anyio
async def test_restart_raises_a_held_stopped_a_read_confirms(monkeypatch: pytest.MonkeyPatch) -> None:
    with pytest.raises(SandboxTerminalStateError) as exc:
        await _confirm_a_held_stopped(monkeypatch, ["booting", "stopped"])

    assert exc.value.state == "stopped"


class _SlowAcceptance(RecordingTransport):
    """Answers the restart POST after ``delay`` seconds."""

    def __init__(self, responses: list[object], delay: float) -> None:
        super().__init__(responses)
        self.delay = delay

    async def send(self, spec: RequestSpec):  # type: ignore[no-untyped-def]
        if spec.method == "POST":
            await asyncio.sleep(self.delay)
        return await super().send(spec)


@pytest.mark.anyio
async def test_restart_counts_its_budget_from_acceptance() -> None:
    # As for the other lifecycle verbs: a POST slower than the budget still
    # leaves the whole budget to the wait.
    client = AsyncDaytona(DaytonaConfig(api_key="key"))
    api = _SlowAcceptance(
        [
            _ACCEPTED,
            _sandbox_detail_payload("sbx", "stopping"),
            _sandbox_detail_payload("sbx", "booting"),
            _sandbox_detail_payload("sbx", "running"),
        ],
        delay=0.6,
    )
    bind_api(client, api)
    sandbox = lazy_sandbox(client, "sbx")

    await sandbox.restart(timeout=0.5)

    assert sandbox.state == "started"
    assert [spec.method for spec in api.specs] == ["POST", "GET", "GET", "GET"]


@pytest.mark.anyio
async def test_restart_raises_a_live_terminal_event_whose_read_fails(monkeypatch: pytest.MonkeyPatch) -> None:
    # Events received during each step (none held from before it): stopping,
    # booting, then stopped once the start began. The read that confirms
    # stopped fails (503): as for any wait, the event's state is the outcome,
    # and the wait does not poll on.
    import daytona.v2._events as events_module

    monkeypatch.setenv("DAYTONA_V2_API_URL", _API_URL)
    monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "1")
    connector = FakeConnector()
    monkeypatch.setattr(events_module, "_default_connector", connector)
    sandbox_id = "abc-region-a"
    answers = ["503", "running"]
    seen: list[str] = []

    def answer(_request: httpx.Request) -> httpx.Response:
        status = answers.pop(0) if len(answers) > 1 else answers[0]
        seen.append(status)
        if status in _FAILED_READS:
            code, name = _FAILED_READS[status]
            return httpx.Response(code, json={"code": name, "source": "DAYTONA_API", "message": "busy"})
        return httpx.Response(200, json=_sandbox_detail_payload(sandbox_id, status))

    client = AsyncDaytona(DaytonaConfig(api_key="key"))
    background: asyncio.Task[object] | None = None
    try:
        with respx.mock:
            ticket_mock("region-a")
            respx.post(f"{_API_URL}/sandboxes/{sandbox_id}/restart").mock(
                return_value=httpx.Response(202, json={"id": sandbox_id, "status": "stopping"})
            )
            respx.get(f"{_API_URL}/sandboxes/{sandbox_id}").mock(side_effect=answer)
            ws = connector.prepare()
            background = asyncio.create_task(_hold_subscription(client, sandbox_id))
            await drain()
            ws.inject(
                {"type": "snapshot", "id": sandbox_id, "status": "running", "version": 1, "error": None}
            )
            await drain()
            sandbox = lazy_sandbox(client, sandbox_id)
            restart = asyncio.create_task(sandbox.restart(timeout=20))
            for version, status in enumerate(("stopping", "booting", "stopped"), start=2):
                await drain()
                ws.inject(
                    {"type": "event", "id": sandbox_id, "status": status, "version": version, "error": None}
                )
            with pytest.raises(SandboxTerminalStateError) as exc:
                await asyncio.wait_for(restart, timeout=10)
            assert exc.value.state == "stopped"
            assert seen == ["503"]
    finally:
        if background is not None:
            background.cancel()
            with pytest.raises(asyncio.CancelledError):
                await background
        await client.close()
