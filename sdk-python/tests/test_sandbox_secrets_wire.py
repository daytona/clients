# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

from __future__ import annotations

from copy import deepcopy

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


@pytest.mark.parametrize("route", ["linux", "macos", "build", "replace"])
async def test_create_and_replace_preserve_secret_attachment_shapes_and_input(route: str) -> None:
    legacy = "" if route == "replace" else "LEGACY"
    secrets: tuple[str | SandboxSecretAttachment, ...] = (
        legacy,
        {"name": "tenant-token", "env": "TOKEN"},
        {"name": "name-only"},
        {"name": "null-env", "env": None},
        {"name": "empty-env", "env": ""},
        "unicode-\U0001f511",
        {"name": "unicode-\U0001f511", "env": "TOKEN_\U0001f511"},
        {"name": legacy},
        {"name": legacy, "env": "TOKEN"},
        legacy,
    )
    original = deepcopy(secrets)
    responses = []
    if route == "build":
        responses.extend(
            [
                PlannedResponse(200, {"id": "img-built", "status": "pending"}),
                PlannedResponse(200, _image_page_payload("img-built")),
            ]
        )
    responses.append(
        PlannedResponse(202, {"secrets": [], "desired_revision": 2}, headers={"ETag": '"sv-2"'})
        if route == "replace"
        else PlannedResponse(200, {"id": "sbx", "status": "running"})
    )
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
            elif route == "replace":
                await lazy_sandbox(client, "sbx").replace_secrets(secrets=secrets, if_match='"sv-1"')
            else:
                await client.create("alpine:3", secrets=secrets, wait_seconds=0)
        finally:
            await client.close()

    assert json_body(api.requests[-1])["secrets"] == [
        legacy,
        {"name": "tenant-token", "env": "TOKEN"},
        {"name": "name-only"},
        {"name": "null-env"},
        {"name": "empty-env"},
        "unicode-\U0001f511",
        {"name": "unicode-\U0001f511", "env": "TOKEN_\U0001f511"},
        {"name": legacy},
        {"name": legacy, "env": "TOKEN"},
        legacy,
    ]
    assert secrets == original


@pytest.mark.parametrize("route", ["linux", "macos", "build", "replace"])
@pytest.mark.parametrize(
    "secrets",
    [
        {"NAME": "do-not-echo"},
        [{"name": ["do-not-echo"]}],
        [{"name": "TOKEN", "env": {"value": "do-not-echo"}}],
        [{"name": "TOKEN", "value": "do-not-echo"}],
        ["high-do-not-echo\ud800"],
        ["low-do-not-echo\udfff"],
        [{"name": "high-do-not-echo\ud800"}],
        [{"name": "low-do-not-echo\udfff"}],
        [{"name": "TOKEN", "env": "high-do-not-echo\ud800"}],
        [{"name": "TOKEN", "env": "low-do-not-echo\udfff"}],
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
@pytest.mark.parametrize("attachment", [{"name": ""}, {"name": "", "env": "TOKEN"}])
async def test_empty_secret_attachment_names_are_refused_before_create_or_build(
    route: str, attachment: SandboxSecretAttachment
) -> None:
    secrets = (attachment,)
    original = deepcopy(secrets)
    with FakeApi([]) as api:
        client = AsyncDaytona(_config_at(api.url, api_key="key"))
        try:
            with pytest.raises(BadRequestError, match="sandbox secret names must not be empty") as exc:
                if route == "macos":
                    await client.create_macos("macos-image", secrets=secrets)
                elif route == "build":
                    await client.create_from_build(
                        ImageBuilder.from_dockerfile("FROM alpine:3\n"), secrets=secrets
                    )
                else:
                    await client.create("alpine:3", secrets=secrets)
        finally:
            await client.close()

    assert (exc.value.status_code, exc.value.code, exc.value.source) == (400, "BAD_REQUEST", "SDK")
    assert secrets == original
    assert api.requests == []
