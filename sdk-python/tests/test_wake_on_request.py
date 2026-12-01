# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Wake-on-request through the public async and generated sync surfaces."""

from __future__ import annotations

import json
from typing import Literal

import pytest
import respx
from _handles import lazy_sandbox
from test_client_lifecycle_contract import _detail
from typing_extensions import assert_never

from daytona import AsyncDaytona, Daytona, DaytonaConfig
from daytona.v2 import BadRequestError, SandboxStartFailedError, SandboxWakingError
from daytona.v2._core import lifecycle_body
from daytona.v2.types import JsonObject, JsonValue

_BASE = "http://api.invalid"
_ECHO: JsonObject = {"id": "sbx", "lifecycle_policy": {"wake_on_request": True}}


@respx.mock
@pytest.mark.parametrize("source", ["image", "snapshot"])
@pytest.mark.parametrize("wake", [True, False])
def test_create_sends_and_reads_wake_when_supplied(source: Literal["image", "snapshot"], wake: bool) -> None:
    # Given a server echo with the selected policy.
    route = {"image": "/sandboxes", "snapshot": "/sandboxes/from-snapshot"}[source]
    request = respx.post(f"{_BASE}{route}").respond(
        201, json={"id": "sbx", "status": "running", "lifecycle_policy": {"wake_on_request": wake}}
    )
    with Daytona(DaytonaConfig(api_key="key")) as root:
        # When creating from either Linux source through the generated sync twin.
        match source:
            case "image":
                sandbox = root.v2.create(persistent=True, lifecycle_policy={"wake_on_request": wake})
            case "snapshot":
                sandbox = root.v2.create_from_snapshot("snap", lifecycle_policy={"wake_on_request": wake})
            case unreachable:
                assert_never(unreachable)
    # Then both wire and public snapshots retain false as well as true.
    assert json.loads(request.calls[0].request.content)["lifecycle_policy"] == {"wake_on_request": wake}
    assert sandbox.lifecycle_policy is not None
    assert sandbox.lifecycle_policy.wake_on_request is wake
    assert sandbox.to_json()["lifecyclePolicy"]["wakeOnRequest"] is wake


@pytest.mark.anyio
@respx.mock
@pytest.mark.parametrize("macos", [True, False])
async def test_create_refuses_wake_when_not_persistent_linux(macos: bool) -> None:
    # Given a client with no requests expected.
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        # When enabling wake on an incompatible create.
        with pytest.raises(BadRequestError, match="wake_on_request") as raised:
            if macos:
                await root.v2.create_macos("mac", persistent=True, lifecycle_policy={"wake_on_request": True})
            else:
                await root.v2.create(lifecycle_policy={"wake_on_request": True})
    # Then validation is local and has the SDK error identity.
    assert (raised.value.code, raised.value.source) == ("BAD_REQUEST", "SDK")
    assert len(respx.calls) == 0


@pytest.mark.parametrize("value", [0, 1, "true", [], {}])
def test_policy_refuses_wake_when_not_boolean(value: JsonValue) -> None:
    # Given a value that must not be coerced.
    policy: JsonObject = {"wake_on_request": value}
    # When rendering the shared create/update policy.
    with pytest.raises(BadRequestError, match="wake_on_request"):
        lifecycle_body(policy)


@pytest.mark.anyio
@respx.mock
@pytest.mark.parametrize("persistent", [True, False])
async def test_update_refreshes_when_persistence_is_unknown(persistent: bool) -> None:
    # Given a Linux handle whose persistence needs a read.
    read = respx.get(f"{_BASE}/sandboxes/sbx").respond(
        200, json=_detail("sbx", "running", persistent=persistent)
    )
    patch = respx.patch(f"{_BASE}/sandboxes/sbx/lifecycle-policy").respond(200, json=_ECHO)
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        sandbox = lazy_sandbox(root.v2, "sbx")
        sandbox._update(sandbox_class="linux", raw_sandbox_class="linux")
        # When enabling wake, the read decides support.
        if persistent:
            policy = await sandbox.update_lifecycle_policy(wake_on_request=True)
            assert policy.wake_on_request is True
        else:
            with pytest.raises(BadRequestError, match="wake_on_request"):
                await sandbox.update_lifecycle_policy(wake_on_request=True)
    # Then only compatible policies are patched.
    assert read.call_count == 1
    assert patch.call_count == int(persistent)
    if persistent:
        assert json.loads(patch.calls[0].request.content) == {"wake_on_request": True}


@pytest.mark.anyio
@respx.mock
async def test_update_sends_false_when_disabling_on_macos() -> None:
    # Given a known macOS sandbox, where enabling wake is unavailable.
    patch = respx.patch(f"{_BASE}/sandboxes/sbx/lifecycle-policy").respond(
        200, json={"id": "sbx", "lifecycle_policy": {"wake_on_request": False}}
    )
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        sandbox = lazy_sandbox(root.v2, "sbx")
        sandbox._update(sandbox_class="macos", raw_sandbox_class="macos", persistent=False)
        # When disabling wake, unknown persistence need not be resolved.
        policy = await sandbox.update_lifecycle_policy(wake_on_request=False)
    # Then false is sent, not omitted.
    assert policy.wake_on_request is False
    assert json.loads(patch.calls[0].request.content) == {"wake_on_request": False}
    assert len(respx.calls) == 1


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
                    await sandbox.update_lifecycle_policy(wake_on_request=False)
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
