# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Capacity retry overhead leaves accepted-request wait semantics intact."""

from __future__ import annotations

import json

import anyio
import httpx
import pytest
import respx
from test_core import _sandbox_detail_payload
from test_transition_retry import Clock

from daytona import AsyncDaytona, DaytonaConfig
from daytona.v2._capacity_retry import send_with_capacity_retry
from daytona.v2._core import RequestSpec
from daytona.v2._transport import AsyncTransport

pytest_plugins = ["test_transition_retry"]


@pytest.mark.anyio
@respx.mock
async def test_first_accepted_attempt_charges_no_retry_time(clock: Clock) -> None:
    # Given a first attempt that takes a significant part of the caller budget.
    def accept(request: httpx.Request) -> httpx.Response:
        clock.now += 8
        return httpx.Response(202, json={})

    respx.post("https://api.invalid/sandboxes").mock(side_effect=accept)
    api = AsyncTransport("https://api.invalid", "key")
    try:
        # When the first attempt is accepted.
        _, elapsed = await send_with_capacity_retry(api, RequestSpec("POST", "/sandboxes"), 10)
    finally:
        await api.close()
    # Then accepted request time is not retry overhead.
    assert elapsed == 0


@pytest.mark.anyio
@respx.mock
async def test_create_without_refusal_preserves_hold_and_remaining_wait(clock: Clock) -> None:
    # Given a short ordinary request timeout and a create with a server hold.
    async def accept(request: httpx.Request) -> httpx.Response:
        assert anyio.current_effective_deadline() - anyio.current_time() > 14
        clock.now += 8
        return httpx.Response(202, json={"id": "sbx", "status": "booting", "wait_cap_seconds": 3})

    route = respx.post("http://api.invalid/sandboxes").mock(side_effect=accept)
    read = respx.get("http://api.invalid/sandboxes/batch-wait").respond(
        200, json={"sandboxes": [_sandbox_detail_payload("sbx", "running")]}
    )
    async with AsyncDaytona(DaytonaConfig(api_key="key", request_timeout=0.01)) as root:
        # When create succeeds without a refusal.
        sandbox = await root.v2.create(wait_seconds=10)
    # Then the hold survives and only the reported server hold reduces readiness.
    assert sandbox.state == "started"
    assert json.loads(route.calls[0].request.content)["wait_seconds"] == 10
    assert read.calls[0].request.url.params["timeout_ms"] == "7000"


@pytest.mark.anyio
@respx.mock
@pytest.mark.parametrize("operation", ["start", "resume"])
@pytest.mark.parametrize("refused", [False, True])
async def test_lifecycle_excludes_accepted_request_time(
    clock: Clock, operation: str, refused: bool
) -> None:
    # Given a slow acceptance, optionally following a refusal and pause.
    def refuse(request: httpx.Request) -> httpx.Response:
        clock.now += 2
        return httpx.Response(503, json={"retry_after_seconds": 3})

    def accept(request: httpx.Request) -> httpx.Response:
        clock.now += 8
        return httpx.Response(202, json={})

    respx.post(f"http://api.invalid/sandboxes/sbx/{operation}").mock(
        side_effect=[refuse, accept] if refused else accept
    )
    read = respx.get("http://api.invalid/sandboxes/batch-wait").respond(
        200, json={"sandboxes": [_sandbox_detail_payload("sbx", "running")]}
    )
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        # When the lifecycle operation is accepted.
        await getattr(root.v2, operation)("sbx", timeout=10)
    # Then no-refusal readiness stays full; only refusal time and pause are charged.
    assert read.calls[0].request.url.params["timeout_ms"] == ("5000" if refused else "10000")
