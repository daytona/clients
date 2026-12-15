# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Safe capacity refusals share submission and readiness budgets."""

from __future__ import annotations

import json

import anyio
import httpx
import pytest
import respx
from _handles import lazy_sandbox
from test_core import _sandbox_detail_payload
from test_transition_retry import Clock
from test_unbounded_waits import _image

from daytona import AsyncDaytona, Daytona, DaytonaConfig
from daytona.v2 import (
    ClientTimeoutError,
    ConnectionError,
    ImageBuilder,
    SandboxCreateConnectionError,
    SandboxCreateRequestTimeoutError,
)

pytest_plugins = ["test_transition_retry"]


@pytest.mark.anyio
@respx.mock
@pytest.mark.parametrize("family", ["linux", "snapshot", "macos", "gpu"])
async def test_create_retries_with_identical_key_and_body(clock: Clock, family: str) -> None:
    # Given a safe capacity refusal before the create is accepted.
    path = {
        "linux": "/sandboxes", "snapshot": "/sandboxes/from-snapshot",
        "macos": "/sandboxes/macos", "gpu": "/sandboxes/gpu",
    }[family]
    route = respx.post(f"http://api.invalid{path}").mock(
        side_effect=[
            httpx.Response(503, json={"code": "FUTURE_CAPACITY_CODE", "message": "busy"}),
            httpx.Response(202, json={"id": "sbx", "status": "running"}),
        ]
    )
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        # When creating through any sandbox create family.
        if family == "snapshot":
            sandbox = await root.v2.create_from_snapshot("snap_image", wait_seconds=10)
        elif family == "macos":
            sandbox = await root.v2.create_macos("img_image", wait_seconds=10)
        elif family == "gpu":
            sandbox = await root.v2.create_gpu("img_image", wait_seconds=10)
        else:
            sandbox = await root.v2.create("img_image", wait_seconds=10)
    # Then the accepted sandbox is returned without changing the request identity.
    assert sandbox.id == "sbx"
    assert clock.delays == [1]
    assert route.calls[0].request.content == route.calls[1].request.content
    assert route.calls[0].request.headers["Idempotency-Key"] == route.calls[1].request.headers["Idempotency-Key"]


@pytest.mark.anyio
@respx.mock
@pytest.mark.parametrize("operation", ["start", "resume"])
@pytest.mark.parametrize("entrypoint", ["handle", "client_handle", "id"])
async def test_lifecycle_retries_and_waits_only_remaining_budget(
    clock: Clock, operation: str, entrypoint: str
) -> None:
    # Given a refusal with a server hint and a readiness read after acceptance.
    route = respx.post(f"http://api.invalid/sandboxes/sbx/{operation}").mock(
        side_effect=[
            httpx.Response(429, json={"code": "RATE_LIMITED", "retry_after_seconds": 3}),
            httpx.Response(202, json={}),
        ]
    )
    read = respx.get("http://api.invalid/sandboxes/batch-wait").respond(
        200, json={"sandboxes": [_sandbox_detail_payload("sbx", "running")]}
    )
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        sandbox = lazy_sandbox(root.v2, "sbx")
        # When invoking the handle or a client delegate.
        if entrypoint == "handle":
            await getattr(sandbox, operation)(timeout=10)
        else:
            await getattr(root.v2, operation)("sbx" if entrypoint == "id" else sandbox, timeout=10)
    # Then the retry pause is paid once, before readiness observes the sandbox.
    assert route.call_count == 2
    assert clock.delays == [3]
    assert read.calls[0].request.url.params["timeout_ms"] == "7000"


@respx.mock
def test_generated_sync_create_retries(clock: Clock) -> None:
    # Given the generated synchronous client and a transient API refusal.
    route = respx.post("http://api.invalid/sandboxes").mock(
        side_effect=[httpx.Response(503), httpx.Response(202, json={"id": "sbx", "status": "running"})]
    )
    # When creating through the sync bridge.
    with Daytona(DaytonaConfig(api_key="key")) as root:
        sandbox = root.v2.create(wait_seconds=10)
    # Then the async implementation's retry is shared by the sync surface.
    assert sandbox.id == "sbx"
    assert route.call_count == 2


@pytest.mark.anyio
@respx.mock
async def test_build_submits_once_then_capacity_retries_only_sandbox_create(clock: Clock) -> None:
    # Given a completed build followed by a refused sandbox create.
    build = respx.post("http://api.invalid/images").respond(202, json={"id": "img", "status": "pending"})
    respx.get("http://api.invalid/images/img").respond(200, json=_image("ready"))
    route = respx.post("http://api.invalid/sandboxes").mock(side_effect=[
        httpx.Response(503), httpx.Response(202, json={"id": "sbx", "status": "running"}),
    ])
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        # When creating from the build.
        sandbox = await root.v2.create_from_build(ImageBuilder.from_registry("python:3.12"), wait_seconds=10)
    # Then capacity retry neither repeats nor changes the billed build.
    assert sandbox.id == "sbx"
    assert build.call_count == 1
    assert route.call_count == 2
    assert route.calls[0].request.content == route.calls[1].request.content
    assert route.calls[0].request.headers["Idempotency-Key"] == route.calls[1].request.headers["Idempotency-Key"]


@pytest.mark.anyio
@respx.mock
async def test_create_deducts_refusals_and_server_hold_not_accepted_request(clock: Clock) -> None:
    # Given a two-second refusal, a three-second pause and a slow accepted hold.
    def refuse(request: httpx.Request) -> httpx.Response:
        clock.now += 2
        return httpx.Response(503, json={"retry_after_seconds": 3})

    def accept(request: httpx.Request) -> httpx.Response:
        clock.now += 12
        return httpx.Response(202, json={"id": "sbx", "status": "booting", "wait_cap_seconds": 4})

    route = respx.post("http://api.invalid/sandboxes").mock(side_effect=[
        refuse, accept,
    ])
    read = respx.get("http://api.invalid/sandboxes/batch-wait").respond(
        200, json={"sandboxes": [_sandbox_detail_payload("sbx", "running")]}
    )
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        # When capacity becomes available.
        sandbox = await root.v2.create(wait_seconds=10)
    # Then only refused attempts, pauses and the reported hold reduce readiness.
    assert sandbox.state == "started"
    assert all(json.loads(call.request.content)["wait_seconds"] == 10 for call in route.calls)
    assert route.calls[0].request.content == route.calls[1].request.content
    assert route.calls[0].request.headers["Idempotency-Key"] == route.calls[1].request.headers["Idempotency-Key"]
    assert read.calls[0].request.url.params["timeout_ms"] == "1000"


@pytest.mark.anyio
@respx.mock
@pytest.mark.parametrize(
    ("error", "wrapper"),
    [(ClientTimeoutError(), SandboxCreateRequestTimeoutError),
     (ConnectionError("lost", source="SDK"), SandboxCreateConnectionError)],
)
async def test_create_uncertain_failures_keep_recovery_key(
    clock: Clock, error: ClientTimeoutError | ConnectionError,
    wrapper: type[SandboxCreateRequestTimeoutError | SandboxCreateConnectionError],
) -> None:
    # Given capacity refusal, followed by an uncertain transport outcome.
    route = respx.post("http://api.invalid/sandboxes").mock(side_effect=[httpx.Response(503), error])
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        # When the accepted retry might have created a sandbox.
        with pytest.raises(wrapper) as raised:
            await root.v2.create(idempotency_key="recover", wait_seconds=10)
    # Then the usual wrapper retains the same recovery key and original cause.
    assert raised.value.idempotency_key == "recover"
    assert raised.value.__cause__ is error
    assert route.call_count == 2


@respx.mock
@pytest.mark.parametrize("operation", ["start", "resume"])
def test_generated_sync_lifecycle_by_id_retries(clock: Clock, operation: str) -> None:
    # Given capacity returns before the generated sync delegate's budget is spent.
    route = respx.post(f"http://api.invalid/sandboxes/sbx/{operation}").mock(side_effect=[
        httpx.Response(503), httpx.Response(202, json={}),
    ])
    read = respx.get("http://api.invalid/sandboxes/batch-wait").respond(
        200, json={"sandboxes": [_sandbox_detail_payload("sbx", "running")]}
    )
    # When invoking the sync client by sandbox id.
    with Daytona(DaytonaConfig(api_key="key")) as root:
        getattr(root.v2, operation)("sbx", timeout=10)
    # Then the bridge uses the same retry and remaining readiness budget.
    assert route.call_count == 2
    assert read.calls[0].request.url.params["timeout_ms"] == "9000"


@pytest.mark.anyio
@respx.mock
@pytest.mark.parametrize("operation", ["start", "resume"])
@pytest.mark.parametrize("timeout", [0, 3_000_000])
async def test_unbounded_lifecycle_retries_beyond_sixty_seconds(
    clock: Clock, operation: str, timeout: int
) -> None:
    # Given an unbounded budget and capacity unavailable for over a minute.
    route = respx.post(f"http://api.invalid/sandboxes/sbx/{operation}").mock(side_effect=[
        httpx.Response(503, json={"retry_after_seconds": 70}),
        httpx.Response(503), httpx.Response(202, json={}),
    ])
    read = respx.get("http://api.invalid/sandboxes/batch-wait").respond(
        200, json={"sandboxes": [_sandbox_detail_payload("sbx", "running")]}
    )
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        # When submitting until capacity returns.
        await getattr(root.v2, operation)("sbx", timeout=timeout)
    # Then capacity retries and readiness both remain unbounded.
    assert route.call_count == 3
    assert clock.delays == [70, 2]
    assert read.calls[0].request.url.params["timeout_ms"] == "30000"


@pytest.mark.anyio
@respx.mock
async def test_unbounded_create_keeps_its_server_hold_and_unbounded_post(clock: Clock) -> None:
    # Given an unbounded caller wait, even with a short ordinary request deadline.
    async def accept(request: httpx.Request) -> httpx.Response:
        assert anyio.current_effective_deadline() == float("inf")
        return httpx.Response(202, json={"id": "sbx", "status": "running"})

    route = respx.post("http://api.invalid/sandboxes").mock(side_effect=accept)
    async with AsyncDaytona(DaytonaConfig(api_key="key", request_timeout=0.01)) as root:
        # When submitting the unbounded create.
        sandbox = await root.v2.create(wait_seconds=3_000_000)
    # Then its retained server hold is safe because readiness has no deadline.
    assert sandbox.id == "sbx"
    assert json.loads(route.calls[0].request.content)["wait_seconds"] == 2147483


@pytest.mark.anyio
@respx.mock
async def test_late_accepted_create_returns_handle_without_waiting(clock: Clock) -> None:
    # Given the response's hold exhausts readiness despite late acceptance.
    def accept(request: httpx.Request) -> httpx.Response:
        clock.now += 12
        return httpx.Response(202, json={"id": "sbx", "status": "booting", "wait_cap_seconds": 10})

    route = respx.post("http://api.invalid/sandboxes").mock(side_effect=[
        httpx.Response(503), accept,
    ])
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        # When acceptance arrives late.
        sandbox = await root.v2.create(wait_seconds=10)
    # Then the accepted handle, not an older refusal, is returned with no new wait.
    assert (sandbox.id, sandbox.state) == ("sbx", "starting")
    assert route.call_count == 2
