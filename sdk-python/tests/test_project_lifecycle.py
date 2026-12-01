# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Project policy reads, replacement semantics and login authentication."""

from __future__ import annotations

import copy
import json

import pytest
import respx

from daytona import AsyncDaytona, Daytona, DaytonaConfig
from daytona.v2 import BadRequestError, ForbiddenError
from daytona.v2._project_lifecycle import expect_project_lifecycle_policy, project_lifecycle_block
from daytona.v2.types import JsonObject, JsonValue

_BASE = "http://api.invalid"
_EFFECTIVE: JsonObject = {
    "timeout_seconds": 300,
    "on_timeout": "pause",
    "timeout_source": "project",
    "timeout_capped": True,
    "idle_timeout_seconds": None,
    "on_idle_timeout": None,
    "wake_on_request": True,
}
_STORED: JsonObject = {"timeout_seconds": 600, "idle_timeout_seconds": None}
_POLICY: JsonObject = {
    "policy": {
        "ephemeral": _STORED,
        "persistent": {**_STORED, "on_timeout": "pause", "on_idle_timeout": None, "wake_on_request": True},
    },
    "effective": {
        "linux": {"ephemeral": _EFFECTIVE, "persistent": _EFFECTIVE},
        "macos": {"ephemeral": _EFFECTIVE, "persistent": _EFFECTIVE},
    },
}


@pytest.mark.anyio
@respx.mock
@pytest.mark.parametrize("override", [None, "", "other/project"])
async def test_get_uses_login_jwt_when_project_is_selected(override: str | None) -> None:
    # Given a login session with a configured project, and no token-exchange route.
    encoded = "other%2Fproject" if override == "other/project" else "configured"
    route = respx.get(f"{_BASE}/projects/{encoded}/lifecycle-policy").respond(200, json=_POLICY)
    async with AsyncDaytona(DaytonaConfig(jwt_token="login-token", project_id="configured")) as root:
        # When reading the configured or explicitly selected project.
        policy = await root.v2.get_project_lifecycle_policy(project_id=override)
    # Then the login JWT is used directly, without a project-token exchange.
    assert route.calls[0].request.headers["Authorization"] == "Bearer login-token"
    assert len(respx.calls) == 1
    assert policy.defaults.ephemeral.timeout_seconds == 600
    assert policy.defaults.persistent.wake_on_request is True
    assert policy.effective.linux.persistent.timeout_seconds == 300


@respx.mock
@pytest.mark.parametrize("project_id", [None, ""])
@pytest.mark.parametrize(
    ("options", "expected"),
    [
        ({}, {}),
        ({"ephemeral": None}, {"ephemeral": None}),
        ({"persistent": None}, {"persistent": None}),
        ({"ephemeral": {}}, {"ephemeral": {}}),
        ({"persistent": {}}, {"persistent": {}}),
        (
            {"ephemeral": {"timeout_seconds": None}, "persistent": {"on_timeout": "pause"}},
            {"ephemeral": {"timeout_seconds": None}, "persistent": {"on_timeout": "pause"}},
        ),
    ],
)
def test_update_preserves_block_tristate_when_using_sync(
    options: JsonObject, expected: JsonObject, project_id: str | None
) -> None:
    # Given a sync client with JWT auth and both stored blocks.
    route = respx.patch(f"{_BASE}/projects/configured/lifecycle-policy").respond(200, json=_POLICY)
    with Daytona(DaytonaConfig(jwt_token="login-token", project_id="configured")) as root:
        # When keeping, clearing, or replacing blocks.
        policy = root.v2.update_project_lifecycle_policy(project_id=project_id, **options)
    # Then only selected blocks are sent, with no hidden merge or extra read.
    assert json.loads(route.calls[0].request.content) == expected
    assert route.calls[0].request.headers["Authorization"] == "Bearer login-token"
    assert len(respx.calls) == 1
    assert policy.effective.macos.persistent.timeout_capped is True


@pytest.mark.anyio
@respx.mock
@pytest.mark.parametrize("update", [True, False])
@pytest.mark.parametrize("project_id", [None, ""])
async def test_project_id_is_required_before_a_request(
    update: bool, project_id: str | None, monkeypatch: pytest.MonkeyPatch
) -> None:
    # Given API-key auth with no configured project.
    monkeypatch.delenv("DAYTONA_PROJECT_ID", raising=False)
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        # When reading or updating without a project ID.
        with pytest.raises(BadRequestError, match="project_id"):
            if update:
                await root.v2.update_project_lifecycle_policy(persistent=None, project_id=project_id)
            else:
                await root.v2.get_project_lifecycle_policy(project_id=project_id)
    # Then no discovery request is attempted.
    assert len(respx.calls) == 0


@pytest.mark.anyio
@respx.mock
async def test_api_key_is_sent_when_the_server_refuses_it() -> None:
    # Given an API key and an explicit project.
    route = respx.get(f"{_BASE}/projects/project/lifecycle-policy").respond(
        403, json={"message": "login required", "code": "FORBIDDEN", "source": "DAYTONA_API"}
    )
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        # When calling the JWT-only route with an API key.
        with pytest.raises(ForbiddenError):
            await root.v2.get_project_lifecycle_policy(project_id="project")
    # Then refusal belongs to the server, not an SDK precheck.
    assert route.calls[0].request.headers["Authorization"] == "Bearer key"


@pytest.mark.parametrize("source", ["project", "platform", "none", "future"])
def test_timeout_source_keeps_raw_when_normalized(source: str) -> None:
    # Given effective policies whose source may be newer than this SDK.
    policy = {
        **_POLICY,
        "effective": {
            "linux": {"ephemeral": {**_EFFECTIVE, "timeout_source": source}, "persistent": _EFFECTIVE},
            "macos": {"ephemeral": _EFFECTIVE, "persistent": _EFFECTIVE},
        },
    }
    # When parsing at the boundary.
    parsed = expect_project_lifecycle_policy(policy).effective.linux.ephemeral
    # Then known sources remain closed and unknown sources are never discarded.
    assert parsed.timeout_source == ("unknown" if source == "future" else source)
    assert parsed.raw_timeout_source == source


@pytest.mark.parametrize("block", ["ephemeral", "persistent"])
@pytest.mark.parametrize("value", [True, "300", 1.5, [], {}])
def test_update_refuses_a_duration_when_not_an_integer(block: str, value: JsonValue) -> None:
    # Given an uncoercible duration at the request boundary.
    data = {"timeout_seconds": value}
    # When rendering a replacement block.
    with pytest.raises(BadRequestError, match="timeout_seconds"):
        project_lifecycle_block(data, persistent=block == "persistent")


@pytest.mark.parametrize(
    ("path", "value"),
    [
        (("policy", "persistent", "wake_on_request"), "true"),
        (("policy", "ephemeral", "timeout_seconds"), True),
        (("effective", "macos", "persistent", "timeout_capped"), 1),
        (("effective", "linux", "persistent", "on_timeout"), 1),
        (("effective", "linux", "ephemeral", "timeout_source"), 1),
    ],
)
def test_response_refuses_malformed_nested_fields(path: tuple[str, ...], value: JsonValue) -> None:
    # Given a wrong type at any exposed response depth.
    policy = copy.deepcopy(_POLICY)
    node = policy
    for part in path[:-1]:
        child = node[part]
        assert isinstance(child, dict)
        node = child
    node[path[-1]] = value
    # When parsing the response.
    with pytest.raises(BadRequestError, match=path[-1]):
        expect_project_lifecycle_policy(policy)


@pytest.mark.parametrize("field", ["wake_on_request", "timeout_source", "timeout_capped", "timeout_seconds"])
def test_response_refuses_missing_effective_fields(field: str) -> None:
    # Given a required field missing from one effective policy.
    effective = {key: value for key, value in _EFFECTIVE.items() if key != field}
    policy: JsonObject = {
        **_POLICY,
        "effective": {
            "linux": {"ephemeral": effective, "persistent": _EFFECTIVE},
            "macos": {"ephemeral": _EFFECTIVE, "persistent": _EFFECTIVE},
        },
    }
    # When parsing the response.
    with pytest.raises(BadRequestError, match=field):
        expect_project_lifecycle_policy(policy)


@pytest.mark.anyio
@respx.mock
@pytest.mark.parametrize(
    "block",
    [
        {"typo": True},
        {"timeout_seconds": "300"},
        {"wake_on_request": True},
        {"wake_on_request": False},
        {"wake_on_request": None},
    ],
)
async def test_update_refuses_invalid_persistent_blocks_before_request(block: JsonObject) -> None:
    # Given an invalid replacement block at the public boundary.
    async with AsyncDaytona(DaytonaConfig(api_key="key", project_id="project")) as root:
        # When attempting to update it.
        with pytest.raises(BadRequestError):
            await root.v2.update_project_lifecycle_policy(persistent=block)
    # Then no request reached the server.
    assert len(respx.calls) == 0
