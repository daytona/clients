# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Create failures retain a recoverable identity, without changing fork waits."""

from typing import Literal

import anyio
import httpx
import pytest
import respx
from test_core import _sandbox_detail_payload
from test_services_contract import _image
from typing_extensions import assert_never

from daytona import AsyncDaytona, Daytona, DaytonaConfig
from daytona.v2 import ImageBuilder, SandboxTerminalStateError
from daytona.v2.daytona import AsyncDaytona as AsyncClient
from daytona.v2.sandbox import AsyncSandbox

Family = Literal["image", "snapshot", "macos", "gpu", "build"]
_FAMILIES = ["image", "snapshot", "macos", "gpu", "build"]
_TERMINAL = [("failed", "error"), ("lost", "error"), ("deleting", "destroying"), ("deleted", "destroyed")]


async def _create(client: AsyncClient, family: Family, wait: int) -> AsyncSandbox:
    match family:
        case "image":
            return await client.create("py312", wait_seconds=wait)
        case "snapshot":
            return await client.create_from_snapshot("snap_saved", wait_seconds=wait)
        case "macos":
            return await client.create_macos("mac", wait_seconds=wait)
        case "gpu":
            return await client.create_gpu("gpu", wait_seconds=wait)
        case "build":
            return await client.create_from_build(
                ImageBuilder.from_registry("python:3.12"), wait_seconds=wait
            )
        case unreachable:
            assert_never(unreachable)


@pytest.mark.anyio
@pytest.mark.parametrize("family", _FAMILIES)
@pytest.mark.parametrize(("status", "state"), _TERMINAL)
@pytest.mark.parametrize("wait", [0, 5])
@pytest.mark.parametrize("reason", [None, "capacity unavailable"])
async def test_create_raises_when_response_is_terminal(
    family: Family, status: str, state: str, wait: int, reason: str | None
) -> None:
    # Given an accepted create that already reports its failure.
    with respx.mock(base_url="http://api.invalid", assert_all_called=False) as wire:
        wire.post("/images").respond(202, json={"id": "img_built", "status": "ready"})
        wire.get("/images/img_built").respond(200, json=_image("img_built", "ready"))
        wire.post(url__regex=r"http://api\.invalid/sandboxes(?:/.*)?$").respond(
            202, json={"id": "sbx", "status": status, "error": reason, "wait_cap_seconds": wait}
        )
        async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
            # When any create entrypoint receives it.
            with pytest.raises(SandboxTerminalStateError) as raised:
                await _create(root.v2, family, wait)

        # Then no wait or detail read can hide it, even with no wait budget.
        error = raised.value
        assert (error.sandbox_id, error.state, error.raw_state, error.reason, error.operation) == (
            "sbx",
            state,
            status,
            reason,
            "create",
        )
        assert (error.status_code, error.code, error.source) == (409, "CONFLICT", "SDK")
        assert not any(
            call.request.url.path.startswith("/sandboxes/") and call.request.method == "GET"
            for call in wire.calls
        )


@pytest.mark.anyio
@pytest.mark.parametrize(("status", "state"), _TERMINAL)
async def test_create_raises_when_wait_observes_terminal_state(status: str, state: str) -> None:
    # Given a queued create and a terminal state returned by the wait's real HTTP read.
    with respx.mock(base_url="http://api.invalid") as wire:
        wire.post("/sandboxes").respond(202, json={"id": "sbx", "status": "pending", "wait_cap_seconds": 0})
        wire.get("/sandboxes/batch-wait").respond(
            200, json={"sandboxes": [{**_sandbox_detail_payload("sbx", status), "error": "boot failed"}]}
        )
        async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
            # When the create waits for started.
            with pytest.raises(SandboxTerminalStateError) as raised:
                await root.v2.create("py312", wait_seconds=5)

        # Then the create error preserves the observed state and server explanation.
        error = raised.value
        assert (error.sandbox_id, error.operation, error.state, error.raw_state, error.reason) == (
            "sbx",
            "create",
            state,
            status,
            "boot failed",
        )


@pytest.mark.anyio
@pytest.mark.parametrize("reason", [None, "boot interrupted"])
async def test_create_raises_when_wait_no_longer_finds_sandbox(reason: str | None) -> None:
    # Given a create whose subsequent complete batch read omits the sandbox.
    reads: list[httpx.Response] = []
    if reason is not None:
        reads.append(
            httpx.Response(
                200, json={"sandboxes": [{**_sandbox_detail_payload("sbx", "booting"), "error": reason}]}
            )
        )
    reads.append(httpx.Response(200, json={"sandboxes": []}))
    with respx.mock(base_url="http://api.invalid") as wire:
        wire.post("/sandboxes").respond(202, json={"id": "sbx", "status": "pending"})
        wire.get("/sandboxes/batch-wait").mock(side_effect=reads)
        async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
            # When the wait finds the sandbox gone.
            with pytest.raises(SandboxTerminalStateError) as raised:
                await root.v2.create("py312", wait_seconds=5)

        # Then disappearance is a create failure, without inventing a wire status.
        error = raised.value
        assert (error.sandbox_id, error.operation, error.state, error.raw_state) == (
            "sbx",
            "create",
            "destroyed",
            None,
        )
        assert error.reason == reason


@pytest.mark.anyio
@pytest.mark.parametrize("observed_reason", [None, "newer diagnostic"])
async def test_create_preserves_response_reason_when_sandbox_disappears(
    observed_reason: str | None,
) -> None:
    # Given a create diagnostic and a wait read with an optional newer reason.
    with respx.mock(base_url="http://api.invalid") as wire:
        wire.post("/sandboxes").respond(
            202, json={"id": "sbx", "status": "pending", "error": "placement interrupted"}
        )
        wire.get("/sandboxes/batch-wait").mock(
            side_effect=[
                httpx.Response(
                    200,
                    json={
                        "sandboxes": [{**_sandbox_detail_payload("sbx", "booting"), "error": observed_reason}]
                    },
                ),
                httpx.Response(200, json={"sandboxes": []}),
            ]
        )
        async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
            # When the sandbox disappears during the accepted create wait.
            with pytest.raises(SandboxTerminalStateError) as raised:
                await root.v2.create("py312", wait_seconds=5)
        # Then the latest known reason wins, falling back to the create response.
        assert raised.value.reason == (observed_reason or "placement interrupted")


@pytest.mark.anyio
@pytest.mark.parametrize("wait", [0, 1])
async def test_create_returns_queued_handle_when_budget_is_spent(wait: int) -> None:
    # Given a queued sandbox whose server hold consumed the whole budget.
    with respx.mock(base_url="http://api.invalid") as wire:
        wire.post("/sandboxes").respond(202, json={"id": "sbx", "status": "queued", "wait_cap_seconds": wait})
        async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
            # When there is no remaining wait.
            sandbox = await root.v2.create("py312", wait_seconds=wait)
            # Then acceptance still returns the recoverable handle, not a timeout.
            assert (sandbox.id, sandbox.state) == ("sbx", "queued")
        assert len(wire.calls) == 1


@pytest.mark.anyio
@pytest.mark.parametrize("status", [401, 403, 404, 408, 501])
async def test_create_keeps_handle_when_wait_read_fails(status: int) -> None:
    # Given acceptance followed by an SDK error reading the sandbox.
    with respx.mock(base_url="http://api.invalid") as wire:
        wire.post("/sandboxes").respond(202, json={"id": "sbx", "status": "pending"})
        wire.get("/sandboxes/batch-wait").respond(status, json={"message": "read refused"})
        async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
            # When the wait cannot read a terminal state.
            sandbox = await root.v2.create("py312", wait_seconds=5)
            # Then losing a read does not lose the sandbox identity.
            assert (sandbox.id, sandbox.state) == ("sbx", "creating")


@pytest.mark.anyio
async def test_create_propagates_cancellation_during_wait() -> None:
    # Given a create whose wait is cancelled while its HTTP request is pending.
    read_started = anyio.Event()

    async def cancel_read(_request: httpx.Request) -> httpx.Response:
        read_started.set()
        scope.cancel()
        await anyio.lowlevel.checkpoint()
        raise AssertionError("cancelled request returned")

    with respx.mock(base_url="http://api.invalid", assert_all_called=False) as wire:
        wire.post("/sandboxes").respond(202, json={"id": "sbx", "status": "pending"})
        wire.get("/sandboxes/batch-wait").mock(side_effect=cancel_read)
        async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
            # When the caller cancels.
            with anyio.CancelScope() as scope:
                await root.v2.create("py312", wait_seconds=5)
                pytest.fail("create swallowed cancellation")
            # Then cancellation reaches the caller's scope.
            assert read_started.is_set() and scope.cancelled_caught


def test_sync_create_preserves_terminal_error_identity() -> None:
    # Given an immediately failed create through the generated sync surface.
    with respx.mock(base_url="http://api.invalid") as wire:
        wire.post("/sandboxes").respond(202, json={"id": "sbx", "status": "failed", "error": "boot failed"})
        # When sync create receives the terminal response.
        with (
            Daytona(DaytonaConfig(api_key="key")) as root,
            pytest.raises(SandboxTerminalStateError) as raised,
        ):
            root.v2.create("py312", wait_seconds=0)
        # Then the bridge preserves recovery metadata.
        assert (raised.value.sandbox_id, raised.value.operation, raised.value.reason) == (
            "sbx",
            "create",
            "boot failed",
        )


@pytest.mark.anyio
@pytest.mark.parametrize("operation", ["start", "wait"])
async def test_existing_lifecycle_terminal_error_exposes_sandbox_id(
    operation: Literal["start", "wait"],
) -> None:
    # Given a real sandbox handle whose lifecycle wait observes failure.
    with respx.mock(base_url="http://api.invalid", assert_all_called=False) as wire:
        wire.get("/sandboxes/sbx").respond(200, json=_sandbox_detail_payload("sbx", "stopped"))
        wire.post("/sandboxes/sbx/start").respond(202, json={})
        wire.get("/sandboxes/batch-wait").respond(
            200, json={"sandboxes": [{**_sandbox_detail_payload("sbx", "failed"), "error": "boot failed"}]}
        )
        async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
            sandbox = await root.v2.get("sbx")
            # When an existing lifecycle operation fails.
            with pytest.raises(SandboxTerminalStateError) as raised:
                await getattr(sandbox, operation)(timeout=5)
        # Then the shared error exposes the same identity for every operation.
        assert (raised.value.sandbox_id, raised.value.operation) == ("sbx", operation)
