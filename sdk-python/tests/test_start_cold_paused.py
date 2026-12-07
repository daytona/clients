# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Start cold-boots paused sandboxes; only resume restores their memory."""

from collections.abc import Iterator
from typing import Literal

import httpx
import pytest
import respx
from test_core import _sandbox_detail_payload

from daytona import AsyncDaytona, Daytona, DaytonaConfig


@pytest.fixture
def lifecycle_api(
    source_status: str, operation: Literal["start", "resume"], sandbox_class: str
) -> Iterator[respx.Router]:
    # Given cached metadata; only the API decides whether submission is valid.
    paused = _sandbox_detail_payload("sbx", source_status, sandbox_class=sandbox_class, persistent=True)
    running = {
        **paused,
        "status": "running",
        "mac_boot_mode": "cold" if operation == "start" else "restored",
    }
    reads = [
        httpx.Response(200, json=paused),  # get() builds the handle.
        httpx.Response(200, json=running),
    ]
    with respx.mock(base_url="http://api.invalid") as router:
        router.get("/sandboxes/sbx").mock(side_effect=reads)
        router.post(f"/sandboxes/sbx/{operation}").respond(202, json={"id": "sbx", "status": "booting"})
        yield router


@pytest.mark.anyio
@pytest.mark.parametrize("source_status", ["paused", "stopped", "running", "booting", "pausing", "stopping"])
@pytest.mark.parametrize("operation", ["start", "resume"])
@pytest.mark.parametrize("sandbox_class", ["linux", "macos"])
@pytest.mark.parametrize("entrypoint", ["handle", "client_handle", "id"])
async def test_async_lifecycle_uses_the_requested_boot_when_paused(
    lifecycle_api: respx.Router,
    operation: Literal["start", "resume"],
    sandbox_class: str,
    entrypoint: Literal["handle", "client_handle", "id"],
) -> None:
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        sandbox = await root.v2.get("sbx")

        # When the caller chooses cold start or memory-preserving resume.
        if entrypoint == "handle":
            await {"start": sandbox.start, "resume": sandbox.resume}[operation]()
        else:
            await {"start": root.v2.start, "resume": root.v2.resume}[operation](
                "sbx" if entrypoint == "id" else sandbox
            )

        # Then completion follows the chosen boot, without substituting the other.
        assert lifecycle_api.calls[-1].request.url.params["wait"] == "running"
        assert [(call.request.method, call.request.url.path) for call in lifecycle_api.calls[1:]] == [
            ("POST", f"/sandboxes/sbx/{operation}"),
            ("GET", "/sandboxes/sbx"),
        ]
        if entrypoint != "id":
            assert sandbox.state == "started"
            if sandbox_class == "macos":
                assert sandbox.mac_boot_mode == ("cold" if operation == "start" else "restored")


@pytest.mark.parametrize("source_status", ["paused", "stopped", "running", "booting", "pausing", "stopping"])
@pytest.mark.parametrize("operation", ["start", "resume"])
@pytest.mark.parametrize("sandbox_class", ["linux", "macos"])
@pytest.mark.parametrize("entrypoint", ["handle", "client_handle", "id"])
def test_sync_lifecycle_uses_the_requested_boot_when_paused(
    lifecycle_api: respx.Router,
    operation: Literal["start", "resume"],
    sandbox_class: str,
    entrypoint: Literal["handle", "client_handle", "id"],
) -> None:
    with Daytona(DaytonaConfig(api_key="key")) as root:
        sandbox = root.v2.get("sbx")

        # When the caller chooses cold start or memory-preserving resume.
        if entrypoint == "handle":
            {"start": sandbox.start, "resume": sandbox.resume}[operation]()
        else:
            {"start": root.v2.start, "resume": root.v2.resume}[operation](
                "sbx" if entrypoint == "id" else sandbox
            )

        # Then the synchronous bridge preserves the requested operation and wait.
        assert lifecycle_api.calls[-1].request.url.params["wait"] == "running"
        assert [(call.request.method, call.request.url.path) for call in lifecycle_api.calls[1:]] == [
            ("POST", f"/sandboxes/sbx/{operation}"),
            ("GET", "/sandboxes/sbx"),
        ]
        if entrypoint != "id":
            assert sandbox.state == "started"
            if sandbox_class == "macos":
                assert sandbox.mac_boot_mode == ("cold" if operation == "start" else "restored")
