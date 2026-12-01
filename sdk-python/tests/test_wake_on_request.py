# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Wake-on-request through the public async and generated sync surfaces."""

from __future__ import annotations

from typing import Literal

import pytest
import respx
from _handles import lazy_sandbox
from test_client_lifecycle_contract import _detail
from typing_extensions import assert_never

from daytona import AsyncDaytona, Daytona, DaytonaConfig
from daytona.v2 import BadRequestError, SandboxStartFailedError, SandboxWakingError
from daytona.v2.types import JsonObject, JsonValue

_BASE = "http://api.invalid"


@pytest.mark.anyio
@respx.mock
@pytest.mark.parametrize("source", ["image", "snapshot", "macos"])
@pytest.mark.parametrize("wake", [True, False, None])
async def test_create_refuses_read_only_policy_field_when_supplied(
    source: Literal["image", "snapshot", "macos"], wake: bool | None
) -> None:
    # Given an unsupported field, regardless of its value or sandbox class.
    policy: JsonObject = {"wake_on_request": wake}
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        # When a caller tries to send the read-only field.
        with pytest.raises(BadRequestError, match="unknown fields: wake_on_request"):
            match source:
                case "image":
                    await root.v2.create(persistent=True, lifecycle_policy=policy)
                case "snapshot":
                    await root.v2.create_from_snapshot("snap", lifecycle_policy=policy)
                case "macos":
                    await root.v2.create_macos("mac", persistent=True, lifecycle_policy=policy)
                case unreachable:
                    assert_never(unreachable)
    # Then the unsupported setting never reaches the server.
    assert len(respx.calls) == 0


@respx.mock
@pytest.mark.parametrize("source", ["image", "snapshot"])
@pytest.mark.parametrize("wake", [True, False])
def test_create_reads_wake_when_returned(source: Literal["image", "snapshot"], wake: bool) -> None:
    # Given a server echo with a read-only wake policy.
    route = {"image": "/sandboxes", "snapshot": "/sandboxes/from-snapshot"}[source]
    respx.post(f"{_BASE}{route}").respond(
        201, json={"id": "sbx", "status": "running", "lifecycle_policy": {"wake_on_request": wake}}
    )
    with Daytona(DaytonaConfig(api_key="key")) as root:
        # When creating from either Linux source through the generated sync twin.
        match source:
            case "image":
                sandbox = root.v2.create(persistent=True)
            case "snapshot":
                sandbox = root.v2.create_from_snapshot("snap")
            case unreachable:
                assert_never(unreachable)
    # Then public snapshots retain false as well as true.
    assert sandbox.lifecycle_policy is not None
    assert sandbox.lifecycle_policy.wake_on_request is wake
    assert sandbox.to_json()["lifecyclePolicy"]["wakeOnRequest"] is wake


@pytest.mark.anyio
@respx.mock
@pytest.mark.parametrize("value", [None, 1, "true"])
@pytest.mark.parametrize("verb", ["get", "reset", "update"])
async def test_read_refuses_wake_when_malformed(
    value: JsonValue, verb: Literal["get", "reset", "update"]
) -> None:
    # Given a malformed required boolean in a detail or lifecycle echo.
    policy: JsonObject = {"wake_on_request": value}
    body = (
        _detail("sbx", "running", lifecycle_policy=policy)
        if verb == "get"
        else {
            "id": "sbx",
            "lifecycle_policy": policy,
        }
    )
    respx.route().respond(200, json=body)
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        sandbox = lazy_sandbox(root.v2, "sbx")
        sandbox._update(sandbox_class="linux", raw_sandbox_class="linux", persistent=True)
        # When reading any response with a lifecycle policy.
        with pytest.raises(BadRequestError, match="wake_on_request"):
            match verb:
                case "get":
                    await root.v2.get("sbx")
                case "reset":
                    await sandbox.reset_idle_timer()
                case "update":
                    await sandbox.update_lifecycle_policy(timeout_seconds=300)
                case unreachable:
                    assert_never(unreachable)
    # Then the malformed response is refused on its first request.
    assert len(respx.calls) == 1


@pytest.mark.anyio
@respx.mock
@pytest.mark.parametrize(
    ("code", "status", "error_type"),
    [("SANDBOX_WAKING", 503, SandboxWakingError), ("SANDBOX_START_FAILED", 409, SandboxStartFailedError)],
)
async def test_toolbox_surfaces_wake_errors_without_replaying(
    code: str, status: int, error_type: type[Exception]
) -> None:
    # Given a toolbox call answered with a proxy wake error.
    route = respx.get("https://toolbox.invalid/files").respond(
        status, json={"code": code, "source": "DAYTONA_PROXY", "message": "wake pending"}
    )
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        sandbox = lazy_sandbox(root.v2, "sbx", toolbox_url="https://toolbox.invalid", access_token="token")
        # When listing files, no generic status retry may replay the call.
        with pytest.raises(error_type):
            await sandbox.fs.list("/")
    # Then the code-specific class is raised after exactly one attempt.
    assert route.call_count == 1


@pytest.mark.anyio
@respx.mock
async def test_read_refuses_wake_when_required_field_is_missing() -> None:
    # Given a lifecycle echo with the newly required boolean absent.
    respx.post(f"{_BASE}/sandboxes/sbx/reset-idle-timer").respond(
        200, json={"id": "sbx", "lifecycle_policy": {"timeout_seconds": 300}}
    )
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        # When reading that echo.
        with pytest.raises(BadRequestError, match="wake_on_request"):
            await lazy_sandbox(root.v2, "sbx").reset_idle_timer()
    # Then the malformed response is not retried.
    assert len(respx.calls) == 1
