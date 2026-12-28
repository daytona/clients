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
import functools
from typing import Callable

import httpx
import pytest
import respx
from _handles import lazy_sandbox
from test_core import RecordingTransport, _sandbox_detail_payload, bind_api
from test_events import FakeConnector, drain, ticket_mock

from daytona.v2 import (
    BadRequestError,
    ClientClosedError,
    ConflictError,
    NotFoundError,
    NotSupportedForClassError,
    OrgSuspendedError,
    ProjectBudgetExceededError,
    RequestTimeoutError,
    SandboxNotRunningError,
    SandboxStartFailedError,
    SandboxTerminalStateError,
)
from daytona.v2._core import RequestSpec
from daytona.v2._events import _TargetPredicate
from daytona.v2._sync import Daytona
from daytona.v2.daytona import AsyncDaytona
from daytona.v2.sandbox import (
    _RESTART_LEFT_STARTED_STATES,
    _RESTART_START_STATES,
    _RESTART_START_TERMINAL_STATES,
    AsyncSandbox,
)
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
        *[("GET", "/sandboxes/batch-wait")] * 5,
    ]
    # Until the start has begun the reads are not held: a long poll for
    # running could be answered by the state before the restart.
    assert [spec.params for spec in api.specs[1:5]] == [{"ids": "sbx"}] * 4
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
        await sandbox.restart(timeout=1.5)

    assert api.specs[0].path == "/sandboxes/sbx/restart"
    # Batched reads at least 1 s apart: the budget is read out, not spun.
    assert 2 <= len(api.specs) <= 3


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


async def _confirm_a_held_state(
    monkeypatch: pytest.MonkeyPatch,
    held: str,
    states: list[str],
    terminal: tuple[str, ...],
    then: list[dict[str, object]],
    read: str | None = "500",
) -> tuple[AsyncSandbox, int]:
    """A restart step's wait while the events hub holds ``held`` from before
    it. A held target is confirmed by re-subscribing the id: the frames in
    ``then`` answer that subscribe and follow it. A held terminal state is
    confirmed by one plain read, which answers ``read`` (a wire status,
    ``None`` for a 404, ``"500"`` for a failure). Returns the handle and the
    number of subscribe frames the socket received."""
    import daytona.v2._events as events_module

    monkeypatch.setenv("DAYTONA_V2_API_URL", _API_URL)
    monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "1")
    connector = FakeConnector()
    monkeypatch.setattr(events_module, "_default_connector", connector)
    sandbox_id = "abc-region-a"
    client = AsyncDaytona(DaytonaConfig(api_key="key"))
    background: asyncio.Task[object] | None = None

    def subscribes() -> int:
        return sum(1 for frame in ws.sent_frames() if frame.get("type") == "subscribe")

    try:
        with respx.mock:
            ticket_mock("region-a")
            if read == "500":
                answer = httpx.Response(500)
            elif read is None:
                answer = httpx.Response(404, json={"code": "NOT_FOUND", "message": "gone"})
            else:
                answer = httpx.Response(200, json=_sandbox_detail_payload(sandbox_id, read))
            reads = respx.get(url__regex=rf"{_API_URL}/sandboxes/.*").mock(return_value=answer)
            ws = connector.prepare()
            background = asyncio.create_task(_hold_subscription(client, sandbox_id))
            await asyncio.wait_for(_until(lambda: subscribes() == 1), timeout=5)
            ws.inject({"type": "snapshot", "id": sandbox_id, "status": held, "version": 1, "error": None})
            await drain()
            sandbox = lazy_sandbox(client, sandbox_id)
            step = asyncio.create_task(
                sandbox._wait_for_state(states, terminal, timeout=20, confirm_held=True)  # type: ignore[arg-type]
            )
            # Classified from the held state itself: a held target is
            # confirmed by a fresh snapshot, a held terminal state by one
            # read, and any other held state needs neither.
            from daytona.v2._core import sandbox_state

            decoded = sandbox_state(held)
            held_target = decoded in states
            held_terminal = not held_target and decoded in terminal
            if held_target:
                await asyncio.wait_for(_until(lambda: subscribes() == 2), timeout=5)
            elif held_terminal:
                await asyncio.wait_for(_until(lambda: reads.call_count == 1), timeout=5)
            await drain()
            for version, frame in enumerate(then, start=2):
                assert not step.done()
                ws.inject({"id": sandbox_id, "version": version, "error": None, **frame})
                await drain()
            await asyncio.wait_for(step, timeout=5)
            assert reads.call_count == (1 if held_terminal else 0)
            return sandbox, subscribes()
    finally:
        if background is not None:
            background.cancel()
            with pytest.raises(asyncio.CancelledError):
                await background
        await client.close()


@pytest.mark.anyio
async def test_restart_does_not_end_on_a_held_started_a_snapshot_contradicts(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # The hub holds the `running` from before the restart: a held target is
    # confirmed too, and the snapshot shows the stop.
    sandbox, _ = await _confirm_a_held_state(
        monkeypatch,
        "running",
        list(_RESTART_START_STATES),
        ("destroying", "destroyed", "error"),
        [{"type": "snapshot", "status": "stopped"}, {"type": "event", "status": "booting"}],
    )
    assert sandbox.state == "starting"


@pytest.mark.anyio
async def test_restart_ends_on_a_held_started_a_snapshot_confirms(monkeypatch: pytest.MonkeyPatch) -> None:
    sandbox, _ = await _confirm_a_held_state(
        monkeypatch,
        "booting",
        ["started"],
        _RESTART_START_TERMINAL_STATES,
        [{"type": "snapshot", "status": "running"}],
    )
    assert sandbox.state == "started"


@pytest.mark.anyio
async def test_restart_waits_past_a_held_stopped_a_read_contradicts(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    sandbox, _ = await _confirm_a_held_state(
        monkeypatch,
        "stopped",
        ["started"],
        _RESTART_START_TERMINAL_STATES,
        [{"type": "event", "status": "running"}],
        read="booting",
    )
    assert sandbox.state == "started"


@pytest.mark.anyio
async def test_restart_raises_a_held_stopped_a_read_confirms(monkeypatch: pytest.MonkeyPatch) -> None:
    with pytest.raises(SandboxTerminalStateError) as exc:
        await _confirm_a_held_state(
            monkeypatch, "stopped", ["started"], _RESTART_START_TERMINAL_STATES, [], read="stopped"
        )
    assert exc.value.state == "stopped"


@pytest.mark.anyio
async def test_restart_raises_a_held_stopped_the_server_no_longer_finds(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    with pytest.raises(NotFoundError):
        await _confirm_a_held_state(
            monkeypatch, "stopped", ["started"], _RESTART_START_TERMINAL_STATES, [], read=None
        )


@pytest.mark.anyio
async def test_restart_raises_a_stopped_its_last_step_finds_once_a_read_confirms_it(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # Through restart() itself: the hub holds the `running` from before it,
    # the stop and the start begin, and `stopped` follows the start's
    # `booting` at once, so the last step meets it held when it registers
    # (or live just after). Either way one read of the sandbox confirms it
    # and the restart raises it.
    import daytona.v2._events as events_module

    monkeypatch.setenv("DAYTONA_V2_API_URL", _API_URL)
    monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "1")
    connector = FakeConnector()
    monkeypatch.setattr(events_module, "_default_connector", connector)
    sandbox_id = "abc-region-a"
    client = AsyncDaytona(DaytonaConfig(api_key="key"))
    background: asyncio.Task[object] | None = None
    try:
        with respx.mock:
            ticket_mock("region-a")
            restart_route = respx.post(f"{_API_URL}/sandboxes/{sandbox_id}/restart").mock(
                return_value=httpx.Response(202, json={"id": sandbox_id, "status": "stopping"})
            )
            get_route = respx.get(url__regex=rf"{_API_URL}/sandboxes/{sandbox_id}(\?.*)?$").mock(
                return_value=httpx.Response(200, json=_sandbox_detail_payload(sandbox_id, "stopped"))
            )
            ws = connector.prepare()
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
            ws.inject({"type": "event", "id": sandbox_id, "status": "stopping", "version": 2, "error": None})
            await drain()
            ws.inject({"type": "event", "id": sandbox_id, "status": "booting", "version": 3, "error": None})
            ws.inject({"type": "event", "id": sandbox_id, "status": "stopped", "version": 4, "error": None})
            with pytest.raises(SandboxTerminalStateError) as raised:
                await asyncio.wait_for(restart, timeout=5)
            assert (raised.value.state, raised.value.operation) == ("stopped", "restart")
            assert get_route.call_count == 1
    finally:
        if background is not None:
            background.cancel()
            with pytest.raises(asyncio.CancelledError):
                await background
        await client.close()


@pytest.mark.anyio
async def test_restart_confirms_held_targets_in_every_step(monkeypatch: pytest.MonkeyPatch) -> None:
    # The wiring the tests above rely on: every step of restart() waits with
    # confirm_held, so a held target is confirmed by a fresh snapshot.
    client = AsyncDaytona(DaytonaConfig(api_key="key"))
    bind_api(client, RecordingTransport([_ACCEPTED]))
    sandbox = lazy_sandbox(client, "sbx")
    steps: list[tuple[tuple[str, ...], bool]] = []

    async def record(states, terminal=None, *, timeout=None, confirm_held=False, **_kwargs):  # type: ignore[no-untyped-def]
        steps.append((tuple(states), confirm_held))
        # Left started, then start begun, then started: all three steps run.
        sandbox._update(state={1: "stopping", 2: "starting"}.get(len(steps), "started"))

    monkeypatch.setattr(sandbox, "_wait_for_state", record)
    await sandbox.restart(timeout=20)
    assert [states for states, _ in steps] == [
        _RESTART_LEFT_STARTED_STATES,
        _RESTART_START_STATES,
        ("started",),
    ]
    assert all(confirm for _, confirm in steps)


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
@pytest.mark.parametrize("read_status", [200, 500])
async def test_restart_confirms_a_live_terminal_event_with_one_read(
    monkeypatch: pytest.MonkeyPatch, read_status: int
) -> None:
    # Events received during each step: stopping, booting, then stopped once
    # the start began. `stopped` is confirmed by one read of the sandbox,
    # which shows it too: the restart raises it. A read that fails (500)
    # decides nothing either: the reported state itself is raised, after that
    # one read.
    import daytona.v2._events as events_module

    monkeypatch.setenv("DAYTONA_V2_API_URL", _API_URL)
    monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "1")
    connector = FakeConnector()
    monkeypatch.setattr(events_module, "_default_connector", connector)
    sandbox_id = "abc-region-a"
    client = AsyncDaytona(DaytonaConfig(api_key="key"))
    background: asyncio.Task[object] | None = None

    def subscribes() -> int:
        return sum(1 for frame in ws.sent_frames() if frame.get("type") == "subscribe")

    try:
        with respx.mock:
            ticket_mock("region-a")
            respx.post(f"{_API_URL}/sandboxes/{sandbox_id}/restart").mock(
                return_value=httpx.Response(202, json={"id": sandbox_id, "status": "stopping"})
            )
            read = respx.get(url__regex=rf"{_API_URL}/sandboxes/{sandbox_id}$").mock(
                return_value=httpx.Response(200, json=_sandbox_detail_payload(sandbox_id, "stopped"))
                if read_status == 200
                else httpx.Response(500, json={"code": "INTERNAL_ERROR", "message": "busy"})
            )
            ws = connector.prepare()
            background = asyncio.create_task(_hold_subscription(client, sandbox_id))
            await asyncio.wait_for(_until(lambda: subscribes() == 1), timeout=5)
            ws.inject(
                {"type": "snapshot", "id": sandbox_id, "status": "running", "version": 1, "error": None}
            )
            await drain()
            sandbox = lazy_sandbox(client, sandbox_id)
            restart = asyncio.create_task(sandbox.restart(timeout=20))
            hub = client._acquire_hub()
            assert hub is not None

            def step_waiting(states: frozenset[str]) -> bool:
                # The restart's step waiting for exactly `states` is registered
                # (the background wait targets `destroyed` only).
                return any(
                    w.predicate.states == states and not w.future.done()
                    for w in hub._waiters.get(sandbox_id, [])
                )

            # Each event goes out once the step it belongs to is waiting, so it
            # is received live (a step that registers after an event finds it
            # held, which a restart step only takes from a fresh snapshot).
            steps = (
                (frozenset(_RESTART_LEFT_STARTED_STATES), "stopping"),
                (frozenset(_RESTART_START_STATES), "booting"),
                (frozenset({"started"}), "stopped"),
            )
            for version, (step, status) in enumerate(steps, start=2):
                await asyncio.wait_for(_until(functools.partial(step_waiting, step)), timeout=5)
                ws.inject(
                    {"type": "event", "id": sandbox_id, "status": status, "version": version, "error": None}
                )
            with pytest.raises(SandboxTerminalStateError) as exc:
                await asyncio.wait_for(restart, timeout=10)
            assert exc.value.state == "stopped"
            assert read.call_count == 1
    finally:
        if background is not None:
            background.cancel()
            with pytest.raises(asyncio.CancelledError):
                await background
        await client.close()


# A GPU sandbox that runs in a virtual machine reboots in place: the API
# answers the restart with `running` once the old guest went down, the
# sandbox stays `running` throughout, and the wait ends once its toolbox
# answers again.
_TOOLBOX_URL = "https://proxy.test/toolbox/sbx"
_IN_PLACE = {"id": "sbx", "status": "running"}


def _proxy_error(status: int, code: str) -> httpx.Response:
    return httpx.Response(status, json={"code": code, "source": "DAYTONA_PROXY", "message": "proxy says no"})


@pytest.fixture
def api_url(monkeypatch: pytest.MonkeyPatch) -> str:
    monkeypatch.setenv("DAYTONA_V2_API_URL", _API_URL)
    monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "0")
    return _API_URL


@pytest.mark.anyio
async def test_an_in_place_restart_waits_until_the_toolbox_answers(api_url: str) -> None:
    client = AsyncDaytona(DaytonaConfig(api_key="key"))
    sandbox = lazy_sandbox(client, "sbx", toolbox_url=_TOOLBOX_URL, access_token="tok")
    try:
        with respx.mock:
            respx.post(f"{api_url}/sandboxes/sbx/restart").mock(
                return_value=httpx.Response(202, json=_IN_PLACE)
            )
            reads = respx.get(url__regex=rf"{api_url}/sandboxes/.*").mock(
                return_value=httpx.Response(
                    500, json={"code": "INTERNAL_SERVER_ERROR", "message": "unexpected"}
                )
            )
            version = respx.get(f"{_TOOLBOX_URL}/version").mock(
                side_effect=[
                    _proxy_error(502, "BAD_GATEWAY"),
                    httpx.ConnectError("guest down"),
                    _proxy_error(503, "SERVICE_UNAVAILABLE"),
                    httpx.Response(200, json={"version": "1.2.3"}),
                ]
            )

            await sandbox.restart(timeout=30)

        assert version.call_count == 4
        # The sandbox's state never changes: nothing waits for one.
        assert reads.call_count == 0
    finally:
        await client.close()


@pytest.mark.anyio
async def test_an_in_place_restart_honours_its_timeout_while_the_toolbox_is_down(api_url: str) -> None:
    client = AsyncDaytona(DaytonaConfig(api_key="key"))
    sandbox = lazy_sandbox(client, "sbx", toolbox_url=_TOOLBOX_URL, access_token="tok")
    try:
        with respx.mock:
            respx.post(f"{api_url}/sandboxes/sbx/restart").mock(
                return_value=httpx.Response(202, json=_IN_PLACE)
            )
            respx.get(f"{_TOOLBOX_URL}/version").mock(return_value=_proxy_error(502, "BAD_GATEWAY"))

            loop = asyncio.get_running_loop()
            began = loop.time()
            with pytest.raises(RequestTimeoutError) as exc:
                await sandbox.restart(timeout=1.0)
            elapsed = loop.time() - began

        assert exc.value.source == "SDK"
        assert getattr(exc.value.__cause__, "status_code", None) == 502
        assert 0.9 <= elapsed < 2.0
    finally:
        await client.close()


@pytest.mark.anyio
async def test_an_in_place_restart_cuts_a_stalled_probe_at_its_deadline(api_url: str) -> None:
    client = AsyncDaytona(DaytonaConfig(api_key="key"))
    sandbox = lazy_sandbox(client, "sbx", toolbox_url=_TOOLBOX_URL, access_token="tok")

    async def never_answers(_request: httpx.Request) -> httpx.Response:
        await asyncio.sleep(30)
        return httpx.Response(200, json={"version": "1.2.3"})

    try:
        with respx.mock:
            respx.post(f"{api_url}/sandboxes/sbx/restart").mock(
                return_value=httpx.Response(202, json=_IN_PLACE)
            )
            respx.get(f"{_TOOLBOX_URL}/version").mock(side_effect=never_answers)

            loop = asyncio.get_running_loop()
            began = loop.time()
            with pytest.raises(RequestTimeoutError) as exc:
                await sandbox.restart(timeout=0.5)
            elapsed = loop.time() - began

        assert exc.value.source == "SDK"
        assert elapsed < 2.0
    finally:
        await client.close()


# A reboot that failed leaves the sandbox failed, and the toolbox proxy then
# answers SANDBOX_START_FAILED; SANDBOX_NOT_RUNNING is the answer for a
# sandbox that is not running.
@pytest.mark.anyio
@pytest.mark.parametrize("code", ["SANDBOX_START_FAILED", "SANDBOX_NOT_RUNNING"])
async def test_an_in_place_restart_whose_reboot_failed_raises_the_sandbox_state(
    api_url: str, code: str
) -> None:
    client = AsyncDaytona(DaytonaConfig(api_key="key"))
    sandbox = lazy_sandbox(client, "sbx", toolbox_url=_TOOLBOX_URL, access_token="tok")
    failed = {**_sandbox_detail_payload("sbx", "failed"), "error": "the guest did not boot"}
    try:
        with respx.mock:
            respx.post(f"{api_url}/sandboxes/sbx/restart").mock(
                return_value=httpx.Response(202, json=_IN_PLACE)
            )
            read = respx.get(f"{api_url}/sandboxes/sbx").mock(return_value=httpx.Response(200, json=failed))
            respx.get(f"{_TOOLBOX_URL}/version").mock(
                side_effect=[_proxy_error(502, "BAD_GATEWAY"), _proxy_error(409, code)]
            )

            with pytest.raises(SandboxTerminalStateError) as exc:
                await sandbox.restart(timeout=30)

        assert read.call_count == 1
        assert (exc.value.state, exc.value.raw_state, exc.value.operation) == ("error", "failed", "restart")
        assert exc.value.reason == "the guest did not boot"
        assert str(exc.value) == "restart did not complete: sandbox sbx is error: the guest did not boot"
    finally:
        await client.close()


@pytest.mark.anyio
@pytest.mark.parametrize(
    ("code", "error_class"),
    [("SANDBOX_NOT_RUNNING", SandboxNotRunningError), ("SANDBOX_START_FAILED", SandboxStartFailedError)],
)
async def test_an_in_place_restart_raises_a_toolbox_refusal_the_api_still_runs(
    api_url: str, code: str, error_class: type[Exception]
) -> None:
    client = AsyncDaytona(DaytonaConfig(api_key="key"))
    sandbox = lazy_sandbox(client, "sbx", toolbox_url=_TOOLBOX_URL, access_token="tok")
    try:
        with respx.mock:
            respx.post(f"{api_url}/sandboxes/sbx/restart").mock(
                return_value=httpx.Response(202, json=_IN_PLACE)
            )
            respx.get(f"{api_url}/sandboxes/sbx").mock(
                return_value=httpx.Response(200, json=_sandbox_detail_payload("sbx", "running"))
            )
            respx.get(f"{_TOOLBOX_URL}/version").mock(return_value=_proxy_error(409, code))

            with pytest.raises(error_class):
                await sandbox.restart(timeout=30)
    finally:
        await client.close()


@pytest.mark.anyio
async def test_an_in_place_restart_raises_other_toolbox_refusals_at_once(api_url: str) -> None:
    client = AsyncDaytona(DaytonaConfig(api_key="key"))
    sandbox = lazy_sandbox(client, "sbx", toolbox_url=_TOOLBOX_URL, access_token="tok")
    try:
        with respx.mock:
            respx.post(f"{api_url}/sandboxes/sbx/restart").mock(
                return_value=httpx.Response(202, json=_IN_PLACE)
            )
            version = respx.get(f"{_TOOLBOX_URL}/version").mock(return_value=_proxy_error(404, "NOT_FOUND"))

            with pytest.raises(NotFoundError):
                await sandbox.restart(timeout=30)

        assert version.call_count == 1
    finally:
        await client.close()


@pytest.mark.anyio
async def test_an_in_place_restart_adopts_its_answer_so_an_older_read_keeps_its_fields(api_url: str) -> None:
    # Given a handle whose last start timed out in the queue, restarted in
    # place at version 20.
    client = AsyncDaytona(DaytonaConfig(api_key="key"))
    sandbox = lazy_sandbox(client, "sbx", toolbox_url=_TOOLBOX_URL, access_token="tok")
    sandbox._update(start_pending=False, raw_last_error="QUEUE_TIMEOUT")
    lagging = {
        **_sandbox_detail_payload("sbx", "stopped"),
        "version": 18,
        "start_pending": False,
        "last_error": "QUEUE_TIMEOUT",
    }
    try:
        with respx.mock:
            respx.post(f"{api_url}/sandboxes/sbx/restart").mock(
                return_value=httpx.Response(202, json={**_IN_PLACE, "version": 20})
            )
            respx.get(f"{_TOOLBOX_URL}/version").mock(return_value=httpx.Response(200, json={"version": "1"}))
            respx.get(f"{api_url}/sandboxes/sbx").mock(return_value=httpx.Response(200, json=lagging))

            await sandbox.restart(timeout=30)
            assert (sandbox._wake_version, sandbox.start_pending, sandbox.raw_last_error) == (20, False, None)

            # When a read from before the restart lands.
            await sandbox.refresh_data()

        # Then the restart's outcome stands.
        assert (sandbox.start_pending, sandbox.raw_last_error) == (False, None)
    finally:
        await client.close()


@pytest.mark.anyio
async def test_an_in_place_restart_takes_no_read_from_before_it(api_url: str) -> None:
    # Given a restart in place accepted at version 4, a toolbox that answers
    # SANDBOX_NOT_RUNNING once, and a read from before the restart (version 2).
    client = AsyncDaytona(DaytonaConfig(api_key="key"))
    sandbox = lazy_sandbox(client, "sbx", toolbox_url=_TOOLBOX_URL, access_token="tok")
    try:
        with respx.mock:
            respx.post(f"{api_url}/sandboxes/sbx/restart").mock(
                return_value=httpx.Response(202, json={**_IN_PLACE, "version": 4})
            )
            read = respx.get(f"{api_url}/sandboxes/sbx").mock(
                return_value=httpx.Response(200, json={**_sandbox_detail_payload("sbx", "booting"), "version": 2})
            )
            version = respx.get(f"{_TOOLBOX_URL}/version").mock(
                side_effect=[_proxy_error(409, "SANDBOX_NOT_RUNNING"), httpx.Response(200, json={"version": "1"})]
            )

            # Then the stale read answers nothing: the probe runs again and
            # the restart completes.
            await sandbox.restart(timeout=30)

        assert (read.call_count, version.call_count) == (1, 2)
        assert sandbox.raw_state != "booting"
    finally:
        await client.close()


@pytest.mark.anyio
async def test_an_in_place_restart_takes_no_read_older_than_one_the_handle_took(api_url: str) -> None:
    # Given a handle that took version 10, an unversioned restart in place,
    # a toolbox that answers SANDBOX_NOT_RUNNING once, and a lagging read at 8.
    client = AsyncDaytona(DaytonaConfig(api_key="key"))
    sandbox = lazy_sandbox(client, "sbx", toolbox_url=_TOOLBOX_URL, access_token="tok")
    sandbox._seen_version = 10
    try:
        with respx.mock:
            respx.post(f"{api_url}/sandboxes/sbx/restart").mock(return_value=httpx.Response(202, json=_IN_PLACE))
            read = respx.get(f"{api_url}/sandboxes/sbx").mock(
                return_value=httpx.Response(200, json={**_sandbox_detail_payload("sbx", "booting"), "version": 8})
            )
            version = respx.get(f"{_TOOLBOX_URL}/version").mock(
                side_effect=[_proxy_error(409, "SANDBOX_NOT_RUNNING"), httpx.Response(200, json={"version": "1"})]
            )

            # Then the lagging read answers nothing: the probe runs again.
            await sandbox.restart(timeout=30)

        assert (read.call_count, version.call_count) == (1, 2)
        assert sandbox.raw_state != "booting"
    finally:
        await client.close()


@pytest.mark.anyio
async def test_closing_the_client_ends_an_in_place_restarts_pause_after_a_stale_read(api_url: str) -> None:
    # Given a restart in place whose toolbox refuses and whose read is from
    # before the restart, so it pauses before the next probe.
    client = AsyncDaytona(DaytonaConfig(api_key="key"))
    sandbox = lazy_sandbox(client, "sbx", toolbox_url=_TOOLBOX_URL, access_token="tok")
    with respx.mock:
        respx.post(f"{api_url}/sandboxes/sbx/restart").mock(
            return_value=httpx.Response(202, json={**_IN_PLACE, "version": 4})
        )
        read = respx.get(f"{api_url}/sandboxes/sbx").mock(
            return_value=httpx.Response(200, json={**_sandbox_detail_payload("sbx", "booting"), "version": 2})
        )
        respx.get(f"{_TOOLBOX_URL}/version").mock(return_value=_proxy_error(409, "SANDBOX_NOT_RUNNING"))
        restart = asyncio.create_task(sandbox.restart(timeout=30))
        await asyncio.wait_for(_until(lambda: read.call_count == 1), timeout=5)
        await asyncio.sleep(0.02)

        # When the client closes during that pause.
        loop = asyncio.get_running_loop()
        closed_at = loop.time()
        await client.close()

        # Then the restart ends at once with ClientClosedError.
        with pytest.raises(ClientClosedError):
            await asyncio.wait_for(restart, timeout=2)
        assert loop.time() - closed_at < 0.2


@pytest.mark.anyio
async def test_an_in_place_restart_runs_out_with_its_latest_probe_failure(api_url: str) -> None:
    # Given a probe that fails in transit, then probes the toolbox refuses
    # while the reads stay from before the restart.
    client = AsyncDaytona(DaytonaConfig(api_key="key"))
    sandbox = lazy_sandbox(client, "sbx", toolbox_url=_TOOLBOX_URL, access_token="tok")
    probes = [_proxy_error(502, "BAD_GATEWAY")]

    def probe(_request: httpx.Request) -> httpx.Response:
        return probes.pop(0) if probes else _proxy_error(409, "SANDBOX_NOT_RUNNING")

    try:
        with respx.mock:
            respx.post(f"{api_url}/sandboxes/sbx/restart").mock(
                return_value=httpx.Response(202, json={**_IN_PLACE, "version": 4})
            )
            respx.get(f"{api_url}/sandboxes/sbx").mock(
                return_value=httpx.Response(200, json={**_sandbox_detail_payload("sbx", "booting"), "version": 2})
            )
            respx.get(f"{_TOOLBOX_URL}/version").mock(side_effect=probe)

            with pytest.raises(RequestTimeoutError) as exc:
                await sandbox.restart(timeout=1.5)

        # Then the timeout's cause is the latest failure, not the older one.
        assert isinstance(exc.value.__cause__, SandboxNotRunningError)
    finally:
        await client.close()


@pytest.mark.anyio
async def test_an_in_place_restart_whose_reads_stay_stale_runs_out_with_the_probes_error(api_url: str) -> None:
    client = AsyncDaytona(DaytonaConfig(api_key="key"))
    sandbox = lazy_sandbox(client, "sbx", toolbox_url=_TOOLBOX_URL, access_token="tok")
    try:
        with respx.mock:
            respx.post(f"{api_url}/sandboxes/sbx/restart").mock(
                return_value=httpx.Response(202, json={**_IN_PLACE, "version": 4})
            )
            respx.get(f"{api_url}/sandboxes/sbx").mock(
                return_value=httpx.Response(200, json={**_sandbox_detail_payload("sbx", "booting"), "version": 2})
            )
            respx.get(f"{_TOOLBOX_URL}/version").mock(return_value=_proxy_error(409, "SANDBOX_NOT_RUNNING"))

            with pytest.raises(RequestTimeoutError) as exc:
                await sandbox.restart(timeout=1.2)

        assert isinstance(exc.value.__cause__, SandboxNotRunningError)
        assert sandbox.raw_state != "booting"
    finally:
        await client.close()


@pytest.mark.anyio
async def test_an_in_place_restart_by_id_reads_the_toolbox_url_first(api_url: str) -> None:
    client = AsyncDaytona(DaytonaConfig(api_key="key"))
    detail = _sandbox_detail_payload("sbx", "running", toolbox_proxy_url="https://proxy.test/toolbox")
    try:
        with respx.mock:
            respx.post(f"{api_url}/sandboxes/sbx/restart").mock(
                return_value=httpx.Response(202, json=_IN_PLACE)
            )
            read = respx.get(f"{api_url}/sandboxes/sbx").mock(return_value=httpx.Response(200, json=detail))
            respx.post(f"{api_url}/sandboxes/sbx/access-token").mock(
                return_value=httpx.Response(
                    200,
                    json={
                        "access_token": "tok",
                        "token_type": "Bearer",
                        "expires_at": "2099-01-01T00:00:00Z",
                        "operations": ["toolbox"],
                    },
                )
            )
            version = respx.get("https://proxy.test/toolbox/sbx/version").mock(
                side_effect=[_proxy_error(502, "BAD_GATEWAY"), httpx.Response(200, json={"version": "1.2.3"})]
            )

            await client.restart("sbx", timeout=30)

        assert read.call_count == 1
        assert version.call_count == 2
    finally:
        await client.close()


@pytest.mark.anyio
@pytest.mark.parametrize(
    "answer", [{"id": "sbx"}, {"id": "sbx", "status": None}, {"id": "sbx", "status": 3}, None]
)
async def test_a_restart_answer_without_a_status_is_refused(answer: object) -> None:
    client, api = _client([answer])
    sandbox = lazy_sandbox(client, "sbx")

    with pytest.raises(BadRequestError, match="restart response is missing its status") as exc:
        await sandbox.restart()

    assert exc.value.source == "SDK"
    assert [spec.method for spec in api.specs] == ["POST"]


def test_sync_in_place_restart_waits_like_the_async_one(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("DAYTONA_V2_API_URL", _API_URL)
    monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "0")
    client = Daytona(DaytonaConfig(api_key="key"))
    sandbox = lazy_sandbox(client, "sbx", toolbox_url=_TOOLBOX_URL, access_token="tok")
    try:
        with respx.mock:
            respx.post(f"{_API_URL}/sandboxes/sbx/restart").mock(
                return_value=httpx.Response(202, json=_IN_PLACE)
            )
            version = respx.get(f"{_TOOLBOX_URL}/version").mock(
                side_effect=[_proxy_error(502, "BAD_GATEWAY"), httpx.Response(200, json={"version": "1.2.3"})]
            )
            sandbox.restart(timeout=30)
        assert version.call_count == 2
        assert sandbox.state == "unknown"
    finally:
        client.close()


def test_sync_in_place_restart_raises_a_failed_reboot(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("DAYTONA_V2_API_URL", _API_URL)
    monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "0")
    client = Daytona(DaytonaConfig(api_key="key"))
    sandbox = lazy_sandbox(client, "sbx", toolbox_url=_TOOLBOX_URL, access_token="tok")
    failed = {**_sandbox_detail_payload("sbx", "failed"), "error": "the guest did not boot"}
    try:
        with respx.mock:
            respx.post(f"{_API_URL}/sandboxes/sbx/restart").mock(
                return_value=httpx.Response(202, json=_IN_PLACE)
            )
            respx.get(f"{_API_URL}/sandboxes/sbx").mock(return_value=httpx.Response(200, json=failed))
            respx.get(f"{_TOOLBOX_URL}/version").mock(return_value=_proxy_error(409, "SANDBOX_START_FAILED"))
            with pytest.raises(SandboxTerminalStateError) as exc:
                sandbox.restart(timeout=30)
        assert (exc.value.state, exc.value.operation, exc.value.reason) == (
            "error",
            "restart",
            "the guest did not boot",
        )
    finally:
        client.close()
