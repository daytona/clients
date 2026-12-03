# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Sandbox MCP endpoints use narrow grants and short-lived credentials."""

import inspect
import json
from dataclasses import FrozenInstanceError
from datetime import datetime, timezone

import httpx
import pytest
import respx
from _handles import lazy_sandbox

from daytona import AsyncDaytona, Daytona, DaytonaConfig
from daytona.v2 import BadRequestError, McpEndpoint

_API = "http://api.invalid"
_TOKEN = "test-" + "mcp-bearer"
_EXPIRY = "2030-01-01T00:00:00Z"
_OPERATIONS = ["toolbox:exec", "toolbox:fs"]


def _mint_response() -> httpx.Response:
    return httpx.Response(
        200,
        json={
            "access_token": _TOKEN,
            "token_type": "Bearer",
            "expires_at": _EXPIRY,
            "operations": _OPERATIONS,
            "ports": [],
        },
    )


@respx.mock
@pytest.mark.anyio
@pytest.mark.parametrize(
    ("base", "expected"),
    [
        ("https://toolbox.example/toolbox/", "https://toolbox.example/toolbox/sbx/mcp"),
        ("https://toolbox.example/{sandbox_id}/", "https://toolbox.example/sbx/mcp"),
        ("https://toolbox.example/{sandboxId}/api", "https://toolbox.example/sbx/api/mcp"),
    ],
)
@pytest.mark.parametrize("ttl", [None, 900, 3600])
async def test_endpoint_uses_scoped_toolbox_url_when_created_with_regional_base(
    base: str, expected: str, ttl: int | None
) -> None:
    # Given
    respx.post(f"{_API}/sandboxes").respond(
        200,
        json={
            "id": "sbx",
            "status": "running",
            "access_token": "create-bearer",
            "toolbox_proxy_url": base,
            "wait_cap_seconds": 60,
        },
    )
    mint = respx.post(f"{_API}/sandboxes/sbx/access-token").mock(return_value=_mint_response())
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        sandbox = await root.v2.create(wait_seconds=0)

        # When
        endpoint = await sandbox.mcp.endpoint(ttl_seconds=ttl)

    # Then
    body = {"operations": _OPERATIONS, "ports": []}
    if ttl is not None:
        body["ttl_seconds"] = ttl
    assert mint.call_count == 1
    assert json.loads(mint.calls[0].request.content) == body
    assert endpoint.url == expected
    assert endpoint.headers == {"Authorization": f"Bearer {_TOKEN}"}
    assert endpoint.expires_at == datetime(2030, 1, 1, tzinfo=timezone.utc)
    assert endpoint.recommended_timeout_seconds == 660


@respx.mock
@pytest.mark.anyio
@pytest.mark.parametrize("ttl", [0, -1, 0.5, 3601, 3600.0, True, "900", float("inf")])
async def test_endpoint_refuses_invalid_lifetime_when_no_requests_have_been_sent(
    ttl: float | str,
) -> None:
    # Given: supply invalid runtime values through the public boundary.
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        sandbox = lazy_sandbox(root.v2, "sbx")

        # When
        with pytest.raises(BadRequestError) as caught:
            await sandbox.mcp.endpoint(ttl_seconds=ttl)

    # Then
    assert respx.calls.call_count == 0
    assert caught.value.status_code == 400
    assert caught.value.code == "BAD_REQUEST"
    assert caught.value.source == "SDK"
    assert "3600" in str(caught.value)
    assert "new endpoint" in str(caught.value)
    assert "longer run" in str(caught.value)


@respx.mock
@pytest.mark.parametrize("ttl", [None, 3600])
def test_sync_endpoint_mints_connection_when_called_through_generated_service(ttl: int | None) -> None:
    # Given
    mint = respx.post(f"{_API}/sandboxes/sbx/access-token").mock(return_value=_mint_response())
    with Daytona(DaytonaConfig(api_key="key")) as root:
        sandbox = lazy_sandbox(root.v2, "sbx", toolbox_url="https://toolbox.example/direct")

        # When
        endpoint = sandbox.mcp.endpoint(ttl_seconds=ttl)

    # Then
    expected = {"operations": _OPERATIONS, "ports": []}
    if ttl is not None:
        expected["ttl_seconds"] = ttl
    assert json.loads(mint.calls[0].request.content) == expected
    assert endpoint.url == "https://toolbox.example/direct/mcp"
    assert endpoint.headers == {"Authorization": f"Bearer {_TOKEN}"}
    assert endpoint.expires_at == datetime(2030, 1, 1, tzinfo=timezone.utc)
    assert endpoint.recommended_timeout_seconds == 660


@respx.mock
@pytest.mark.parametrize("ttl", [0, -1, 0.5, 3601, True, "900"])
def test_sync_endpoint_refuses_invalid_lifetime_when_called_through_generated_service(
    ttl: float | str,
) -> None:
    # Given
    with Daytona(DaytonaConfig(api_key="key")) as root:
        sandbox = lazy_sandbox(root.v2, "sbx", toolbox_url="https://toolbox.example/direct")

        # When
        with pytest.raises(BadRequestError):
            sandbox.mcp.endpoint(ttl_seconds=ttl)

    # Then
    assert respx.calls.call_count == 0


def test_endpoint_redacts_credentials_when_rendered_in_diagnostics() -> None:
    # Given
    endpoint = McpEndpoint(
        url="https://toolbox.example/mcp",
        headers={"Authorization": f"Bearer {_TOKEN}"},
        expires_at=datetime(2030, 1, 1, tzinfo=timezone.utc),
    )

    # When
    rendered = repr({"endpoint": endpoint})

    # Then
    assert _TOKEN not in rendered
    assert "Authorization" not in rendered
    assert endpoint.headers["Authorization"] == f"Bearer {_TOKEN}"


def test_endpoint_is_frozen_when_caller_attempts_to_replace_fields() -> None:
    # Given
    endpoint = McpEndpoint(
        url="https://toolbox.example/mcp",
        headers={},
        expires_at=datetime(2030, 1, 1, tzinfo=timezone.utc),
    )

    # When / Then
    with pytest.raises(FrozenInstanceError):
        endpoint.url = "https://other.example/mcp"


@respx.mock
@pytest.mark.anyio
@pytest.mark.parametrize(
    "base", ["https://toolbox.example/direct?region=a", "https://toolbox.example/direct#part"]
)
async def test_endpoint_refuses_toolbox_url_when_it_has_a_query_or_fragment(base: str) -> None:
    # Given
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        sandbox = lazy_sandbox(root.v2, "sbx", toolbox_url=base)

        # When
        with pytest.raises(BadRequestError) as caught:
            await sandbox.mcp.endpoint()

    # Then
    assert respx.calls.call_count == 0
    assert "query or fragment" in str(caught.value)


def test_async_sandbox_provides_what_the_mcp_service_uses() -> None:
    # Given: the protocol the MCP service's constructor takes, which names the
    # handle's members without importing .sandbox (it imports .mcp first).
    from daytona.v2.mcp import _McpSandbox
    from daytona.v2.sandbox import AsyncSandbox

    # Every member the protocol declares, methods and properties alike; the
    # names typing.Protocol adds itself are not members.
    members = sorted(
        name
        for name in {*vars(_McpSandbox), *_McpSandbox.__annotations__}
        if not name.startswith("__") and name not in {"_is_protocol", "_abc_impl"}
    )
    # Then: AsyncSandbox has each member, with the same parameters, kinds,
    # defaults and types, so the protocol cannot drift from the handle.
    assert members == ["_require_toolbox", "create_access_token"]
    for name in members:
        wanted, actual = (
            inspect.signature(getattr(_McpSandbox, name), eval_str=True),
            inspect.signature(getattr(AsyncSandbox, name), eval_str=True),
        )
        assert [(p.name, p.kind, p.default, p.annotation) for p in actual.parameters.values()] == [
            (p.name, p.kind, p.default, p.annotation) for p in wanted.parameters.values()
        ], name
        assert actual.return_annotation == wanted.return_annotation, name
        assert inspect.iscoroutinefunction(getattr(AsyncSandbox, name)) == inspect.iscoroutinefunction(
            getattr(_McpSandbox, name)
        ), name
