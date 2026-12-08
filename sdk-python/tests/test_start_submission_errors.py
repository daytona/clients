# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""A refused start is the API's error, without a preflight or fallback."""

from typing import Literal

import pytest
import respx
from test_core import RecordingTransport, _sandbox_detail_payload

from daytona import AsyncDaytona, Daytona, DaytonaConfig
from daytona.v2 import ConflictError, SandboxTerminalStateError
from daytona.v2.sandbox import AsyncSandbox


@pytest.mark.anyio
@pytest.mark.parametrize("source_status", ["paused", "running", "booting", "stopping"])
@pytest.mark.parametrize("entrypoint", ["handle", "client_handle", "id"])
async def test_async_start_propagates_conflict_without_reading(
    source_status: str, entrypoint: Literal["handle", "client_handle", "id"]
) -> None:
    # Given an API refusal, even when the handle says the sandbox is running.
    with respx.mock(base_url="http://api.invalid") as router:
        router.get("/sandboxes/sbx").respond(200, json=_sandbox_detail_payload("sbx", source_status))
        router.post("/sandboxes/sbx/start").respond(
            409, json={"message": "start refused", "code": "CONFLICT", "source": "DAYTONA_API"}
        )
        async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
            sandbox = await root.v2.get("sbx")

            # When submission fails.
            with pytest.raises(ConflictError) as raised:
                if entrypoint == "handle":
                    await sandbox.start()
                else:
                    await root.v2.start("sbx" if entrypoint == "id" else sandbox)

            # Then no wait, resume, or retry can hide the refusal.
            assert (raised.value.code, raised.value.source, raised.value.message) == (
                "CONFLICT", "DAYTONA_API", "start refused"
            )
            assert [(call.request.method, call.request.url.path) for call in router.calls[1:]] == [
                ("POST", "/sandboxes/sbx/start")
            ]


@pytest.mark.parametrize("source_status", ["paused", "running", "booting", "stopping"])
@pytest.mark.parametrize("entrypoint", ["handle", "client_handle", "id"])
def test_sync_start_propagates_conflict_without_reading(
    source_status: str, entrypoint: Literal["handle", "client_handle", "id"]
) -> None:
    # Given the same API refusal through the synchronous bridge.
    with respx.mock(base_url="http://api.invalid") as router:
        router.get("/sandboxes/sbx").respond(200, json=_sandbox_detail_payload("sbx", source_status))
        router.post("/sandboxes/sbx/start").respond(
            409, json={"message": "start refused", "code": "CONFLICT", "source": "DAYTONA_API"}
        )
        with Daytona(DaytonaConfig(api_key="key")) as root:
            sandbox = root.v2.get("sbx")

            # When submission fails.
            with pytest.raises(ConflictError) as raised:
                if entrypoint == "handle":
                    sandbox.start()
                else:
                    root.v2.start("sbx" if entrypoint == "id" else sandbox)

            # Then the bridge preserves the error and does not begin observation.
            assert (raised.value.code, raised.value.source, raised.value.message) == (
                "CONFLICT", "DAYTONA_API", "start refused"
            )
            assert [(call.request.method, call.request.url.path) for call in router.calls[1:]] == [
                ("POST", "/sandboxes/sbx/start")
            ]


@pytest.mark.anyio
@pytest.mark.parametrize(
    "refusal",
    [
        ConflictError("start refused", code="CONFLICT", source="DAYTONA_API"),
        SandboxTerminalStateError("sbx", "error"),
        SandboxTerminalStateError("sbx", "error", operation="original"),
    ],
)
async def test_start_never_intercepts_a_submission_error(
    refusal: ConflictError | SandboxTerminalStateError,
) -> None:
    # Given a typed error at the transport seam, including one waits also raise.
    api = RecordingTransport([refusal])
    sandbox = AsyncSandbox._from_api(_sandbox_detail_payload("sbx", "paused"), api, None)

    # When the mutation raises.
    with pytest.raises(type(refusal)) as raised:
        await sandbox.start()

    # Then even operation-context enrichment must leave the original untouched.
    assert raised.value is refusal
    assert [(spec.method, spec.path) for spec in api.specs] == [("POST", "/sandboxes/sbx/start")]
