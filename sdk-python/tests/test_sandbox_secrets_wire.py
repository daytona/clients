# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

from __future__ import annotations

from copy import deepcopy
from typing import Sequence

import pytest
from _handles import lazy_sandbox
from network_policy_test_server import FakeApi, PlannedResponse, json_body
from test_core import _config_at, _image_page_payload

from daytona.v2 import BadRequestError, ImageBuilder, PreconditionFailedError, SandboxSecretAttachment
from daytona.v2.daytona import AsyncDaytona

pytestmark = pytest.mark.anyio


async def test_get_sandbox_secrets_returns_etag_and_runtime_fields() -> None:
    with FakeApi(
        [
            PlannedResponse(
                200,
                {
                    "secrets": ["OPENAI_API_KEY", "GITHUB_TOKEN"],
                    "desired_revision": 7,
                    "applied_revision": 6,
                    "status": "pending",
                    "error": None,
                    "capture_status": None,
                    "capture_unresolved_count": None,
                },
                headers={"ETag": '"sv-7"'},
            )
        ]
    ) as api:
        client = AsyncDaytona(_config_at(api.url, api_key="key"))
        try:
            info = await lazy_sandbox(client, "sbx").get_secrets()
        finally:
            await client.close()

    assert api.requests[0].path == "/sandboxes/sbx/secrets"
    assert info.etag == '"sv-7"'
    assert info.secrets == ("OPENAI_API_KEY", "GITHUB_TOKEN")
    assert info.applied_revision == 6
    assert info.status == "pending"


async def test_replace_sandbox_secrets_uses_exact_path_headers_and_202_status() -> None:
    with FakeApi(
        [
            PlannedResponse(
                202,
                {
                    "secrets": ["OPENAI_API_KEY"],
                    "desired_revision": 2,
                    "applied_revision": None,
                    "status": "pending",
                    "error": None,
                    "capture_status": None,
                    "capture_unresolved_count": None,
                },
                headers={"ETag": '"sv-2"'},
            )
        ]
    ) as api:
        client = AsyncDaytona(_config_at(api.url, api_key="key"))
        try:
            updated = await lazy_sandbox(client, "sbx").replace_secrets(
                secrets=["OPENAI_API_KEY"],
                if_match='"sv-1"',
            )
        finally:
            await client.close()

    assert updated.etag == '"sv-2"'
    assert api.requests[0].path == "/sandboxes/sbx/secrets"
    assert api.requests[0].headers["If-Match"] == '"sv-1"'
    assert json_body(api.requests[0]) == {"secrets": ["OPENAI_API_KEY"]}


async def test_sandbox_secret_routes_percent_encode_lazy_sandbox_ids_and_preserve_trace_ids() -> None:
    with FakeApi(
        [
            PlannedResponse(
                200,
                {
                    "secrets": [],
                    "desired_revision": 1,
                    "applied_revision": None,
                    "status": None,
                    "error": None,
                    "capture_status": None,
                    "capture_unresolved_count": None,
                },
                headers={"ETag": '"sv-1"'},
            ),
            PlannedResponse(412, {"code": "STALE_SECRETS_REVISION", "trace_id": "trace-secret-stale"}),
        ]
    ) as api:
        client = AsyncDaytona(_config_at(api.url, api_key="key"))
        sandbox = lazy_sandbox(client, "seg/ment")
        try:
            await sandbox.get_secrets()
            with pytest.raises(PreconditionFailedError) as exc:
                await sandbox.replace_secrets(secrets=[], if_match='"sv-9"')
            assert exc.value.trace_id == "trace-secret-stale"
        finally:
            await client.close()

    assert [request.path for request in api.requests] == [
        "/sandboxes/seg%2Fment/secrets",
        "/sandboxes/seg%2Fment/secrets",
    ]


@pytest.mark.parametrize("route", ["linux", "macos", "build"])
@pytest.mark.parametrize(
    ("secrets", "expected"),
    [
        (None, None),
        ([], []),
        (["TOKEN"], ["TOKEN"]),
        (
            (
                "LEGACY",
                {"name": "tenant-token", "env": "TOKEN"},
                {"name": "name-only"},
                {"name": "null-env", "env": None},
                "LEGACY",
            ),
            [
                "LEGACY",
                {"name": "tenant-token", "env": "TOKEN"},
                {"name": "name-only"},
                {"name": "null-env"},
                "LEGACY",
            ],
        ),
    ],
)
async def test_create_preserves_secret_attachment_shapes_and_input(
    route: str, secrets: Sequence[str | SandboxSecretAttachment] | None, expected: object
) -> None:
    original = deepcopy(secrets)
    responses = []
    if route == "build":
        responses.extend(
            [
                PlannedResponse(200, {"id": "img-built", "status": "pending"}),
                PlannedResponse(200, _image_page_payload("img-built")),
            ]
        )
    responses.append(PlannedResponse(200, {"id": "sbx", "status": "running"}))
    with FakeApi(responses) as api:
        client = AsyncDaytona(_config_at(api.url, api_key="key"))
        try:
            if route == "macos":
                await client.create_macos("macos-image", secrets=secrets, wait_seconds=0)
            elif route == "build":
                await client.create_from_build(
                    ImageBuilder.from_dockerfile("FROM alpine:3\n"),
                    secrets=secrets,
                    wait_seconds=0,
                )
            else:
                await client.create("alpine:3", secrets=secrets, wait_seconds=0)
        finally:
            await client.close()

    request = api.requests[-1]
    assert request.path == ("/sandboxes/macos" if route == "macos" else "/sandboxes")
    body = json_body(request)
    if expected is None:
        assert "secrets" not in body
    else:
        assert body["secrets"] == expected
    assert secrets == original


async def test_replace_preserves_secret_alias_inheritance_order_and_input() -> None:
    secrets: list[str | SandboxSecretAttachment] = [
        "",
        {"name": "tenant-token", "env": "TOKEN"},
        {"name": "name-only"},
        {"name": "null-env", "env": None},
        "",
    ]
    original = deepcopy(secrets)
    with FakeApi(
        [PlannedResponse(202, {"secrets": [], "desired_revision": 2}, headers={"ETag": '"sv-2"'})]
    ) as api:
        client = AsyncDaytona(_config_at(api.url, api_key="key"))
        try:
            await lazy_sandbox(client, "sbx").replace_secrets(secrets=secrets, if_match='"sv-1"')
        finally:
            await client.close()

    assert json_body(api.requests[0]) == {
        "secrets": [
            "",
            {"name": "tenant-token", "env": "TOKEN"},
            {"name": "name-only"},
            {"name": "null-env"},
            "",
        ]
    }
    assert secrets == original


@pytest.mark.parametrize("route", ["linux", "macos", "build", "replace"])
@pytest.mark.parametrize(
    "secrets",
    [
        "TOKEN",
        {"NAME": "do-not-echo"},
        [True],
        [{}],
        [{"name": ["do-not-echo"]}],
        [{"name": "TOKEN", "env": {"value": "do-not-echo"}}],
        [{"name": "TOKEN", "value": "do-not-echo"}],
    ],
)
async def test_invalid_secret_attachments_are_refused_before_any_request(route: str, secrets: object) -> None:
    original = deepcopy(secrets)
    with FakeApi([]) as api:
        client = AsyncDaytona(_config_at(api.url, api_key="key"))
        try:
            with pytest.raises(BadRequestError) as exc:
                if route == "macos":
                    await client.create_macos("macos-image", secrets=secrets)  # type: ignore[arg-type]
                elif route == "build":
                    await client.create_from_build(
                        ImageBuilder.from_dockerfile("FROM alpine:3\n"), secrets=secrets  # type: ignore[arg-type]
                    )
                elif route == "replace":
                    await lazy_sandbox(client, "sbx").replace_secrets(
                        secrets=secrets, if_match='"sv-1"'  # type: ignore[arg-type]
                    )
                else:
                    await client.create("alpine:3", secrets=secrets)  # type: ignore[arg-type]
        finally:
            await client.close()

    assert (exc.value.status_code, exc.value.code, exc.value.source) == (400, "BAD_REQUEST", "SDK")
    assert "do-not-echo" not in str(exc.value)
    assert secrets == original
    assert api.requests == []


@pytest.mark.parametrize("route", ["linux", "macos", "build"])
async def test_create_refuses_empty_legacy_secret_names_before_any_request(route: str) -> None:
    with FakeApi([]) as api:
        client = AsyncDaytona(_config_at(api.url, api_key="key"))
        try:
            with pytest.raises(BadRequestError):
                if route == "macos":
                    await client.create_macos("macos-image", secrets=[""])
                elif route == "build":
                    await client.create_from_build(ImageBuilder.from_dockerfile("FROM alpine:3\n"), secrets=[""])
                else:
                    await client.create("alpine:3", secrets=[""])
        finally:
            await client.close()

    assert api.requests == []
