# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""A retried fork observes the source again before choosing its wait state."""

from __future__ import annotations

import json
from urllib.parse import parse_qs, urlsplit
from uuid import UUID

import anyio
import pytest
from _handles import lazy_sandbox
from network_policy_test_server import FakeApi, PlannedResponse
from test_client_lifecycle_contract import _detail
from test_transition_retry import Clock, patch_pause

from daytona import AsyncDaytona, Daytona, DaytonaConfig
from daytona.v2 import SandboxEventsConfig, _clock
from daytona.v2.errors import ConflictError, GoneError


@pytest.mark.anyio
@pytest.mark.parametrize("sync", [False, True], ids=["async", "generated-sync"])
@pytest.mark.parametrize(
    ("initial", "settled", "expected"),
    [("starting", "running", "started"), ("pausing", "paused", "paused"), ("stopping", "stopped", "stopped")],
)
async def test_fork_wait_follows_source_after_retry(
    monkeypatch: pytest.MonkeyPatch, sync: bool, initial: str, settled: str, expected: str
) -> None:
    # Given a source settling during submission backoff and a fork still pending.
    clock = Clock()
    monkeypatch.setattr(_clock, "monotonic", clock.monotonic)
    patch_pause(monkeypatch, clock.sleep)
    responses = [
        PlannedResponse(200, _detail("src", initial)),
        PlannedResponse(409, {"code": "SANDBOX_TRANSITION_IN_PROGRESS", "source": "DAYTONA_API"}),
        PlannedResponse(202, {"id": "fork", "status": "pending"}),
        PlannedResponse(200, _detail("src", settled)),
        PlannedResponse(200, _detail("fork", "pending")),
        PlannedResponse(200, _detail("fork", settled)),
    ]
    with FakeApi(responses) as api:
        monkeypatch.setenv("DAYTONA_V2_API_URL", api.url)
        # When the authored or generated client forks with a readiness wait.
        if sync:

            def run() -> tuple[str, str]:
                with Daytona(DaytonaConfig(api_key="key", events=SandboxEventsConfig(enabled=False))) as root:
                    fork = lazy_sandbox(root.v2, "src").fork(wait_seconds=10)
                    return fork.id, fork.state

            observed = await anyio.to_thread.run_sync(run)
        else:
            async with AsyncDaytona(
                DaytonaConfig(api_key="key", events=SandboxEventsConfig(enabled=False))
            ) as root:
                fork = await lazy_sandbox(root.v2, "src").fork(wait_seconds=10)
                observed = fork.id, fork.state
    # Then the accepted fork waits for the settled state, not the original transition.
    assert observed == ("fork", expected)
    assert [urlsplit(request.path).path for request in api.requests] == [
        "/sandboxes/src",
        "/sandboxes/src/fork",
        "/sandboxes/src/fork",
        "/sandboxes/src",
        "/sandboxes/fork",
        "/sandboxes/batch-wait",
    ]
    assert parse_qs(urlsplit(api.requests[-1].path).query)["wait"] == [settled]


@pytest.mark.anyio
@pytest.mark.parametrize("sync", [False, True], ids=["async", "generated-sync"])
@pytest.mark.parametrize("key", [None, "fork Key:123"], ids=["generated", "explicit"])
async def test_fork_sends_one_key_across_attempts(
    monkeypatch: pytest.MonkeyPatch, sync: bool, key: str | None
) -> None:
    clock = Clock()
    monkeypatch.setattr(_clock, "monotonic", clock.monotonic)
    patch_pause(monkeypatch, clock.sleep)
    with FakeApi(
        [
            PlannedResponse(409, {"code": "SANDBOX_TRANSITION_IN_PROGRESS", "source": "DAYTONA_API"}),
            PlannedResponse(202, {"id": "fork"}),
            PlannedResponse(202, {"id": "another-fork"}),
        ]
    ) as api:
        monkeypatch.setenv("DAYTONA_V2_API_URL", api.url)
        if sync:

            def run() -> tuple[str, str]:
                with Daytona(DaytonaConfig(api_key="key")) as root:
                    source = lazy_sandbox(root.v2, "src")
                    first = source.fork(name="copy", wait_seconds=0, idempotency_key=key)
                    second = source.fork(name="copy", wait_seconds=0)
                    return first.id, second.id

            ids = await anyio.to_thread.run_sync(run)
        else:
            async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
                source_async = lazy_sandbox(root.v2, "src")
                first_async = await source_async.fork(name="copy", wait_seconds=0, idempotency_key=key)
                second_async = await source_async.fork(name="copy", wait_seconds=0)
                ids = first_async.id, second_async.id

    assert ids == ("fork", "another-fork")
    assert [(request.method, request.path, json.loads(request.body)) for request in api.requests] == [
        ("POST", "/sandboxes/src/fork", {"name": "copy"}),
    ] * 3
    first_key, retried_key, next_key = [
        {name.lower(): value for name, value in request.headers.items()}["idempotency-key"]
        for request in api.requests
    ]
    assert retried_key == first_key
    if key is None:
        assert UUID(first_key).version == 4
    else:
        assert first_key == key
    assert UUID(next_key).version == 4
    assert next_key != first_key


@pytest.mark.anyio
@pytest.mark.parametrize(
    ("status", "code", "error_type"), [(409, "CONFLICT", ConflictError), (410, "GONE", GoneError)]
)
async def test_fork_replay_errors_keep_their_api_types(
    monkeypatch: pytest.MonkeyPatch, status: int, code: str, error_type: type[ConflictError | GoneError]
) -> None:
    with FakeApi([PlannedResponse(status, {"code": code, "source": "DAYTONA_API"})]) as api:
        monkeypatch.setenv("DAYTONA_V2_API_URL", api.url)
        async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
            with pytest.raises(error_type) as raised:
                await lazy_sandbox(root.v2, "src").fork(wait_seconds=0, idempotency_key="replay")
    assert raised.value.code == code
    assert raised.value.status_code == status
    assert len(api.requests) == 1
    assert api.requests[0].path == "/sandboxes/src/fork"
