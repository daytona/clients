# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""A handle of a JWT client (``jwt_token`` + ``project_id``) mints its own
sandbox token, as one with an API key does: its toolbox calls send the minted
bearer, never the project token. A failed mint fails the toolbox call, and a
caller-supplied ``access_token`` is never minted over.
The TypeScript twin is ``tests/jwt-handle-mint.test.ts``."""

from __future__ import annotations

import pytest
from network_policy_test_server import FakeApi, PlannedResponse

from daytona import AsyncDaytona, DaytonaConfig, DaytonaError
from daytona.v2.types import JsonObject

pytestmark = pytest.mark.anyio

_EXCHANGE: JsonObject = {
    "access_token": "project-token",
    "expires_in": 300,
    "token_type": "Bearer",
    "issued_token_type": "urn:ietf:params:oauth:token-type:access_token",
}
_MINTED: JsonObject = {
    "access_token": "minted-bearer",
    "expires_at": "2040-01-01T00:00:00Z",
    "token_type": "Bearer",
    "operations": ["toolbox"],
}


def _detail(url: str) -> JsonObject:
    return {
        "id": "sbx",
        "class": "linux",
        "name": "sbx",
        "status": "running",
        "cpu": 1,
        "cores_max": 1,
        "memory_mib": 1024,
        "disk_mib": 1024,
        "port_map": [],
        "region_id": "region-a",
        "toolbox_proxy_url": f"{url}/toolbox",
    }


def _sent(fake: FakeApi) -> list[tuple[str, str, str | None]]:
    return [(r.method, r.path.split("?")[0], r.headers.get("Authorization")) for r in fake.requests]


async def _list_files(
    monkeypatch: pytest.MonkeyPatch, answers: list[PlannedResponse], access_token: str | None = None
) -> FakeApi:
    with FakeApi([]) as fake:
        fake._responses.extend(
            [PlannedResponse(200, _EXCHANGE), PlannedResponse(200, _detail(fake.url)), *answers]
        )
        monkeypatch.setenv("DAYTONA_V2_API_URL", fake.url)
        async with AsyncDaytona(DaytonaConfig(jwt_token="jwt", project_id="project-1")) as root:
            sandbox = await root.v2.get("sbx", access_token=access_token)
            await sandbox.fs.list("/")
    return fake


async def test_a_jwt_handle_mints_and_sends_the_minted_bearer(monkeypatch: pytest.MonkeyPatch) -> None:
    fake = await _list_files(
        monkeypatch, [PlannedResponse(200, _MINTED), PlannedResponse(200, {"items": []})]
    )
    assert _sent(fake)[1:] == [
        ("GET", "/sandboxes/sbx", "Bearer project-token"),
        ("POST", "/sandboxes/sbx/access-token", "Bearer project-token"),
        ("GET", "/toolbox/sbx/files", "Bearer minted-bearer"),
    ]


@pytest.mark.parametrize("status", [404, 405, 501])
async def test_a_jwt_handle_whose_mint_fails_never_sends_the_project_token_to_the_toolbox(
    monkeypatch: pytest.MonkeyPatch, status: int
) -> None:
    with FakeApi([]) as fake:
        fake._responses.extend(
            [
                PlannedResponse(200, _EXCHANGE),
                PlannedResponse(200, _detail(fake.url)),
                PlannedResponse(status, {"message": "no mint"}),
            ]
        )
        monkeypatch.setenv("DAYTONA_V2_API_URL", fake.url)
        async with AsyncDaytona(DaytonaConfig(jwt_token="jwt", project_id="project-1")) as root:
            sandbox = await root.v2.get("sbx")
            with pytest.raises(DaytonaError) as raised:
                await sandbox.fs.list("/")
    assert raised.value.status_code == status
    assert _sent(fake)[2:] == [("POST", "/sandboxes/sbx/access-token", "Bearer project-token")]


async def test_a_jwt_handle_sends_a_caller_token_unchanged_and_never_mints(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    fake = await _list_files(monkeypatch, [PlannedResponse(200, {"items": []})], access_token="caller-token")
    assert _sent(fake)[1:] == [
        ("GET", "/sandboxes/sbx", "Bearer project-token"),
        ("GET", "/toolbox/sbx/files", "Bearer caller-token"),
    ]


async def test_a_handle_mint_with_a_malformed_expiry_still_sends_the_minted_bearer(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # The handle's own mint reads an expiry that is not an RFC 3339 timestamp
    # as absent, as a create response's token expiry: the call that needed the
    # token still works, and a 401 re-mints (twin in jwt-handle-mint.test.ts).
    fake = await _list_files(
        monkeypatch,
        [PlannedResponse(200, {**_MINTED, "expires_at": "Jan 1 2030"}), PlannedResponse(200, {"items": []})],
    )
    assert _sent(fake)[-1] == ("GET", "/toolbox/sbx/files", "Bearer minted-bearer")
