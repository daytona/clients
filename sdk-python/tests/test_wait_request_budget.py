# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""How many requests a sandbox wait spends: the reads the server answers at
once are spaced out, a stop's long poll is held through ``stopping``, and a
fork waits for the state its source moves to. The TypeScript suite's
``tests/wait-request-budget.test.ts`` and the Go suite's
``wait_request_budget_test.go`` hold the same expectations."""

from __future__ import annotations

from urllib.parse import parse_qs, urlsplit

import pytest
from _handles import lazy_sandbox
from network_policy_test_server import FakeApi, PlannedResponse
from test_client_lifecycle_contract import _detail

from daytona import AsyncDaytona, DaytonaConfig
from daytona.v2 import SandboxEventsConfig
from daytona.v2._events import wait_query_key
from daytona.v2._wait import WAIT_FOR_STATE_MAX_INTERVAL_S, WAIT_FOR_STATE_MIN_INTERVAL_S, PollSpacing
from daytona.v2.sandbox import _fork_wait_targets


def _query(path: str) -> dict[str, list[str]]:
    return parse_qs(urlsplit(path).query)


def test_poll_spacing_doubles_while_the_state_stays_and_resets_on_a_change() -> None:
    spacing = PollSpacing(WAIT_FOR_STATE_MIN_INTERVAL_S, WAIT_FOR_STATE_MAX_INTERVAL_S)

    pauses = [spacing.observe("pending", 0.0) for _ in range(6)]

    assert pauses == pytest.approx([0.2, 0.4, 0.8, 1.6, 2.0, 2.0])
    assert spacing.observe("running", 0.0) == pytest.approx(0.2)


def test_a_read_that_took_longer_than_the_spacing_is_followed_at_once() -> None:
    spacing = PollSpacing(WAIT_FOR_STATE_MIN_INTERVAL_S, WAIT_FOR_STATE_MAX_INTERVAL_S)
    spacing.observe("pending", 0.0)
    spacing.observe("pending", 0.0)

    # A read the server held for 30 s: no pause before the next one.
    assert spacing.observe("pending", 30.0) == 0.0


def test_poll_spacing_doubles_for_reads_slower_than_its_floor() -> None:
    # A slow network (0.3 s a read) does not hold the spacing at its floor:
    # the next read starts the spacing after this one began.
    spacing = PollSpacing(WAIT_FOR_STATE_MIN_INTERVAL_S, WAIT_FOR_STATE_MAX_INTERVAL_S)

    pauses = [spacing.observe("pending", 0.3) for _ in range(5)]

    assert pauses == pytest.approx([0.0, 0.1, 0.5, 1.3, 1.7])


@pytest.mark.parametrize(
    ("observed", "key"),
    [(None, "wait"), ("running", "wait"), ("stopping", "wait_exact"), ("deleting", "wait")],
)
def test_a_stop_wait_holds_its_long_poll_exactly_once_the_sandbox_is_stopping(
    observed: str | None, key: str
) -> None:
    assert wait_query_key("stopped", ("destroying", "destroyed", "error"), observed) == key


@pytest.mark.parametrize(
    ("source", "sandbox_class", "memory", "targets"),
    [
        ("started", "linux", None, ["started"]),
        ("creating", "linux", None, ["started"]),
        ("queued", "linux", None, ["started"]),
        ("starting", "macos", None, ["started"]),
        ("paused", "linux", None, ["paused"]),
        ("pausing", "linux", None, ["paused"]),
        ("pausing", "linux", False, ["stopped"]),
        ("paused", "macos", None, ["stopped"]),
        ("paused", "unknown", None, ["paused", "stopped"]),
        ("pausing", "unknown", False, ["stopped"]),
        ("stopping", "linux", None, ["stopped"]),
        ("stopped", "linux", True, ["stopped"]),
        ("unknown", "linux", None, ["started", "paused", "stopped"]),
        ("error", "linux", None, ["started", "paused", "stopped"]),
    ],
)
def test_a_fork_waits_for_the_state_its_source_moves_to(
    source: str, sandbox_class: str, memory: bool | None, targets: list[str]
) -> None:
    assert _fork_wait_targets(source, sandbox_class, memory) == targets  # type: ignore[arg-type]


def _client() -> AsyncDaytona:
    return AsyncDaytona(DaytonaConfig(api_key="key", events=SandboxEventsConfig(enabled=False)))


@pytest.mark.anyio
async def test_a_stop_reads_stopping_once_then_holds_until_stopped(monkeypatch: pytest.MonkeyPatch) -> None:
    responses = [
        PlannedResponse(202, {"id": "sbx", "status": "stopping"}),
        PlannedResponse(200, _detail("sbx", "stopping")),
        PlannedResponse(200, _detail("sbx", "stopped")),
    ]
    with FakeApi(responses) as api:
        monkeypatch.setenv("DAYTONA_V2_API_URL", api.url)
        async with _client() as root:
            sandbox = lazy_sandbox(root.v2, "sbx")
            await sandbox.stop(timeout=60)
            assert sandbox.state == "stopped"

    reads = [_query(request.path) for request in api.requests[1:]]
    assert reads == [
        {"ids": ["sbx"], "wait": ["stopped"], "timeout_ms": ["30000"]},
        {"ids": ["sbx"], "wait_exact": ["stopped"], "timeout_ms": ["30000"]},
    ]


@pytest.mark.anyio
async def test_a_fork_of_a_source_read_while_it_starts_waits_for_started(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # The source read lags the start the API already saw: it is forked as a
    # running sandbox, so its fork comes up started, and the wait ends there
    # instead of waiting out its budget for `stopped`.
    responses = [
        PlannedResponse(200, _detail("src", "pending", persistent=True)),
        PlannedResponse(202, {"id": "fork", "status": "pending", "forked_from": "src"}),
        PlannedResponse(200, _detail("fork", "pending", persistent=True)),
        PlannedResponse(200, _detail("fork", "running", persistent=True)),
    ]
    with FakeApi(responses) as api:
        monkeypatch.setenv("DAYTONA_V2_API_URL", api.url)
        async with _client() as root:
            fork = await lazy_sandbox(root.v2, "src").fork(wait_seconds=60)
            assert (fork.id, fork.state) == ("fork", "started")

    assert [urlsplit(request.path).path for request in api.requests] == [
        "/sandboxes/src",
        "/sandboxes/src/fork",
        "/sandboxes/fork",
        "/sandboxes/batch-wait",
    ]
    # The batched read asks for the fork itself, held for `running` for at
    # most the remaining budget (the 30 s hold).
    assert _query(api.requests[-1].path) == {"ids": ["fork"], "wait": ["running"], "timeout_ms": ["30000"]}


@pytest.mark.anyio
async def test_a_wait_for_several_states_spaces_out_reads_of_an_unchanged_state(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    import asyncio

    import daytona.v2._events as events_module

    now = [1000.0]
    pauses: list[float] = []

    async def advancing_sleep(delay: float) -> None:
        pauses.append(delay)
        now[0] += delay
        await asyncio.sleep(0)

    monkeypatch.setattr(events_module, "_sleep", advancing_sleep)
    # No jitter: the batch spread lengthens an interval by 0-20%, never less.
    monkeypatch.setattr(events_module.random, "uniform", lambda low, _high: low)
    monkeypatch.setattr("daytona.v2._clock.monotonic", lambda: now[0])
    responses = [PlannedResponse(200, _detail("sbx", "pending")) for _ in range(4)]
    responses.append(PlannedResponse(200, _detail("sbx", "stopped")))
    with FakeApi(responses) as api:
        monkeypatch.setenv("DAYTONA_V2_API_URL", api.url)
        async with _client() as root:
            sandbox = lazy_sandbox(root.v2, "sbx")
            await sandbox.wait(until=["stopped", "paused"], timeout=0)

    # Unheld batched reads (a wait for several states holds no long poll): 1 s
    # after the first, doubling to 2 s while the sandbox stays `pending`.
    assert all(_query(request.path) == {"ids": ["sbx"]} for request in api.requests)
    assert pauses == pytest.approx([1.0, 2.0, 2.0, 2.0])


@pytest.mark.anyio
async def test_a_malformed_batch_answer_is_the_contract_error(monkeypatch: pytest.MonkeyPatch) -> None:
    # The fake server wraps only a planned sandbox detail into a batch: a
    # planned `{}` reaches the wait as it is, a batch without `sandboxes`.
    from daytona.v2 import BadRequestError

    with FakeApi([PlannedResponse(200, {})]) as api:
        monkeypatch.setenv("DAYTONA_V2_API_URL", api.url)
        async with _client() as root:
            sandbox = lazy_sandbox(root.v2, "sbx")
            with pytest.raises(BadRequestError) as raised:
                await sandbox.wait(until="started", timeout=10)
    assert "sandboxes" in str(raised.value)
    assert [urlsplit(request.path).path for request in api.requests] == ["/sandboxes/batch-wait"]


def test_the_fake_server_wraps_only_a_get_of_the_batch_endpoint_into_a_batch() -> None:
    from network_policy_test_server import _as_batch_answer

    detail = PlannedResponse(200, _detail("sbx", "running"))
    assert _as_batch_answer("GET", "/sandboxes/batch-wait?ids=sbx", detail).body == {
        "sandboxes": [detail.body]
    }
    assert _as_batch_answer("POST", "/sandboxes/batch-wait?ids=sbx", detail) is detail
    assert _as_batch_answer("GET", "/sandboxes/sbx", detail) is detail
