# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

from __future__ import annotations

import os

import pytest
from _handles import lazy_sandbox
from network_policy_test_server import FakeApi, PlannedResponse, json_body
from test_core import _sandbox_detail_payload

import daytona
from daytona.v2 import BadRequestError, ConflictError, OutboundProxy, ServiceUnavailableError
from daytona.v2._sync import Daytona
from daytona.v2.daytona import AsyncDaytona
from daytona.v2.network_policy import serialize_network_policy_input
from daytona.v2.types import DaytonaConfig

pytestmark = pytest.mark.anyio


def _config_at(api_url: str, **kwargs: object) -> DaytonaConfig:
    os.environ["DAYTONA_V2_API_URL"] = api_url
    return DaytonaConfig(**kwargs)


def _policy_response(desired: object, *, status: int = 202) -> PlannedResponse:
    return PlannedResponse(
        status,
        {
            "desired": desired,
            "desired_revision": 2,
            "applied": None,
            "applied_revision": None,
            "applied_start_id": None,
            "status": "pending",
            "error": None,
        },
        headers={"ETag": '"np-2"'},
    )


async def test_create_sends_outbound_proxy_and_leaves_the_body_unchanged_without_it() -> None:
    responses = [
        PlannedResponse(200, {"id": "sbx-a", "status": "pending"}),
        PlannedResponse(200, _sandbox_detail_payload("sbx-a", "running")),
        PlannedResponse(200, {"id": "sbx-b", "status": "pending"}),
        PlannedResponse(200, _sandbox_detail_payload("sbx-b", "running")),
        PlannedResponse(200, {"id": "sbx-c", "status": "pending"}),
        PlannedResponse(200, _sandbox_detail_payload("sbx-c", "running")),
    ]
    with FakeApi(responses) as api:
        client = AsyncDaytona(_config_at(api.url, api_key="key"))
        try:
            await client.create(
                "python:3.12",
                network_policy={
                    "allow_domains": ["pypi.org"],
                    "outbound_proxy": {
                        "url": "https://proxy.example.com:8443",
                        "credentials_secret": "proxy-creds",
                    },
                },
            )
            await client.create("python:3.12", network_policy={"allow_domains": ["pypi.org"]})
            await client.create(
                "python:3.12", network_policy={"outbound_proxy": {"url": "http://proxy.example.com"}}
            )
        finally:
            await client.close()

    posts = [request for request in api.requests if request.method == "POST"]
    assert json_body(posts[0])["network_policy"] == {
        "allow_domains": ["pypi.org"],
        "outbound_proxy": {"url": "https://proxy.example.com:8443", "credentials_secret": "proxy-creds"},
    }
    # Unset: the exact bytes of a policy without the option.
    assert b"outbound_proxy" not in posts[1].body
    assert json_body(posts[1])["network_policy"] == {"allow_domains": ["pypi.org"]}
    assert json_body(posts[2])["network_policy"] == {"outbound_proxy": {"url": "http://proxy.example.com"}}


async def test_macos_transparent_tcp_create_and_update(monkeypatch: pytest.MonkeyPatch) -> None:
    url = "https://proxy.example.com:443"
    proxy = {"url": url, "transparent_tcp": True}
    desired = {"version": 8, "block_all": True, "allow_cidrs": [], "outbound_proxy": proxy}
    with FakeApi(
        [
            PlannedResponse(200, {"id": "sbx", "status": "pending"}),
            _policy_response(desired),
            PlannedResponse(
                200,
                {
                    "desired": desired,
                    "desired_revision": 2,
                    "applied": {**desired, "version": 3, "outbound_proxy": {"url": url}},
                    "applied_revision": 1,
                },
                headers={"ETag": '"np-2"'},
            ),
        ]
    ) as api:
        monkeypatch.delenv("DAYTONA_API_URL", raising=False)
        monkeypatch.setenv("DAYTONA_V2_API_URL", api.url)
        async with daytona.AsyncDaytona(daytona.DaytonaConfig(api_key="key")) as root:
            sandbox = await root.v2.create_macos(
                "base-macos",
                network_policy={"outbound_proxy": {"url": url, "transparent_tcp": True}},
                wait_seconds=0,
            )
            updated = await sandbox.update_network_policy(
                network_policy={"block_all": True, "outbound_proxy": {"url": url, "transparent_tcp": True}},
                if_match='"np-1"',
            )

            current = await sandbox.get_network_policy()

    create, update, _ = api.requests
    assert json_body(create)["network_policy"] == {"outbound_proxy": proxy}
    assert json_body(update) == {"block_all": True, "outbound_proxy": proxy}
    assert updated.desired is not None
    assert updated.desired.version == 8
    assert updated.desired.outbound_proxy == OutboundProxy(url=url, transparent_tcp=True)
    assert current.desired == updated.desired
    assert current.applied is not None and current.applied.version == 3
    assert current.applied.outbound_proxy == OutboundProxy(url=url)


def test_sync_macos_transparent_tcp_read_and_opt_out(monkeypatch: pytest.MonkeyPatch) -> None:
    url = "https://proxy.example.com:443"
    proxy = {"url": url, "transparent_tcp": True}
    policy = {"version": 8, "block_all": True, "allow_cidrs": [], "outbound_proxy": proxy}
    with FakeApi(
        [
            PlannedResponse(200, {"id": "sbx", "status": "pending"}),
            PlannedResponse(
                200,
                {"desired": policy, "desired_revision": 1, "applied": policy, "applied_revision": 1},
                headers={"ETag": '"np-1"'},
            ),
            _policy_response({**policy, "version": 3, "outbound_proxy": {"url": url}}),
        ]
    ) as api:
        monkeypatch.delenv("DAYTONA_API_URL", raising=False)
        monkeypatch.setenv("DAYTONA_V2_API_URL", api.url)
        with daytona.Daytona(daytona.DaytonaConfig(api_key="key")) as root:
            sandbox = root.v2.create_macos(
                "base-macos",
                network_policy={"outbound_proxy": {"url": url, "transparent_tcp": True}},
                wait_seconds=0,
            )
            current = sandbox.get_network_policy()
            assert current.applied is not None and current.applied.outbound_proxy is not None
            assert current.applied.outbound_proxy.transparent_tcp is True
            assert current.applied.version == 8
            assert current.desired is not None
            updated = sandbox.update_network_policy(
                network_policy={
                    "block_all": current.desired.block_all,
                    "outbound_proxy": {"url": url, "transparent_tcp": False},
                },
                if_match=current.etag,
            )

    create, _, update = api.requests
    assert json_body(create)["network_policy"] == {"outbound_proxy": proxy}
    assert json_body(update) == {"block_all": True, "outbound_proxy": {"url": url}}
    assert updated.desired is not None and updated.desired.outbound_proxy is not None
    assert updated.desired.outbound_proxy.transparent_tcp is False
    assert updated.desired.version == 3


async def test_update_sends_outbound_proxy_and_an_explicit_null() -> None:
    proxy = {"url": "https://proxy.example.com:443", "credentials_secret": "proxy-creds"}
    with FakeApi(
        [
            _policy_response({"version": 3, "block_all": False, "allow_cidrs": [], "outbound_proxy": proxy}),
            _policy_response({"version": 2, "block_all": True, "allow_cidrs": [], "allow_domains": None}),
        ]
    ) as api:
        client = AsyncDaytona(_config_at(api.url, api_key="key"))
        sandbox = lazy_sandbox(client, "sbx")
        try:
            updated = await sandbox.update_network_policy(
                network_policy={
                    "outbound_proxy": {
                        "url": "https://proxy.example.com",
                        "credentials_secret": "proxy-creds",
                    }
                },
                if_match='"np-1"',
            )
            cleared = await sandbox.update_network_policy(
                network_policy={"block_all": True, "outbound_proxy": None},
                if_match='"np-2"',
            )
        finally:
            await client.close()

    assert json_body(api.requests[0]) == {
        "outbound_proxy": {"url": "https://proxy.example.com", "credentials_secret": "proxy-creds"}
    }
    assert json_body(api.requests[1]) == {"block_all": True, "outbound_proxy": None}
    assert updated.desired is not None
    assert updated.desired.version == 3
    assert updated.desired.outbound_proxy == OutboundProxy(
        url="https://proxy.example.com:443", credentials_secret="proxy-creds"
    )
    assert cleared.desired is not None and cleared.desired.outbound_proxy is None


def test_sync_client_reads_outbound_proxy_without_credentials() -> None:
    with FakeApi(
        [
            _policy_response(
                {
                    "version": 3,
                    "block_all": False,
                    "allow_cidrs": [],
                    "outbound_proxy": {"url": "http://proxy.example.com:80"},
                },
                status=200,
            )
        ]
    ) as api:
        client = Daytona(_config_at(api.url, api_key="key"))
        try:
            policy = lazy_sandbox(client, "sbx").get_network_policy()
        finally:
            client.close()

    assert policy.desired is not None
    assert policy.desired.outbound_proxy == OutboundProxy(url="http://proxy.example.com:80")
    assert policy.applied is None


@pytest.mark.parametrize(
    ("proxy", "message"),
    [
        ("https://proxy.example.com", "network_policy.outbound_proxy must be an object"),
        ({}, "network_policy.outbound_proxy.url must be a string"),
        ({"url": 8080}, "network_policy.outbound_proxy.url must be a string"),
        (
            {"url": "https://p.example", "port": 1},
            "network_policy.outbound_proxy contains unknown fields: port",
        ),
        ({"url": "https://p.example", "credentials_secret": 1}, "credentials_secret must be a string"),
        (
            {"url": "http://p.example", "credentials_secret": "creds"},
            "network_policy.outbound_proxy.url must use https when credentials_secret is set",
        ),
    ],
)
def test_the_serializer_refuses_an_invalid_outbound_proxy(proxy: object, message: str) -> None:
    with pytest.raises(BadRequestError, match=message) as raised:
        serialize_network_policy_input({"outbound_proxy": proxy})  # type: ignore[typeddict-item]
    assert (raised.value.status_code, raised.value.code, raised.value.source) == (400, "BAD_REQUEST", "SDK")


async def test_a_refused_outbound_proxy_sends_no_request() -> None:
    with FakeApi([]) as api:
        client = AsyncDaytona(_config_at(api.url, api_key="key"))
        try:
            with pytest.raises(BadRequestError, match="must use https when credentials_secret is set"):
                await lazy_sandbox(client, "sbx").update_network_policy(
                    network_policy={
                        "block_all": True,
                        "outbound_proxy": {"url": "http://p.example", "credentials_secret": "creds"},
                    },
                    if_match='"np-1"',
                )
            for invalid in (0, "true", None):
                with pytest.raises(BadRequestError, match="outbound_proxy.transparent_tcp must be a boolean"):
                    await client.create_macos(
                        "base-macos",
                        network_policy={
                            "outbound_proxy": {
                                "url": "https://p.example",
                                "transparent_tcp": invalid,  # type: ignore[typeddict-item]
                            }
                        },
                    )
            with pytest.raises(BadRequestError, match="outbound_proxy.url must be a string"):
                await client.create(
                    "python:3.12",
                    network_policy={"outbound_proxy": {"url": 8080}},  # type: ignore[typeddict-item]
                )
        finally:
            await client.close()
    assert api.requests == []


@pytest.mark.parametrize("url", ["http://proxy.example.com", "https://proxy.example.com"])
def test_an_empty_credentials_secret_is_no_credentials(url: str) -> None:
    # As in Go, whose empty CredentialsSecret is omitted: the same request in every SDK.
    assert serialize_network_policy_input({"outbound_proxy": {"url": url, "credentials_secret": ""}}) == {
        "outbound_proxy": {"url": url}
    }


@pytest.mark.parametrize(
    "proxy",
    [
        {"url": "HTTPS://proxy.example.com", "credentials_secret": "creds"},
        {"url": "http://proxy.example.com", "credentials_secret": None},
        {"url": "http://10.0.0.1:3128"},
    ],
)
def test_outbound_proxy_left_to_the_api(proxy: dict[str, object]) -> None:
    # Everything else the contract states about the URL (hosts, ports, paths,
    # private addresses) is checked by the API.
    assert serialize_network_policy_input({"outbound_proxy": proxy}) == {"outbound_proxy": proxy}  # type: ignore[typeddict-item]


@pytest.mark.parametrize(
    ("outbound_proxy", "expected"),
    [
        (None, None),
        (
            {"url": "http://p.example:80", "credentials_secret": None},
            OutboundProxy(url="http://p.example:80"),
        ),
        (
            {"url": "http://p.example:80", "transparent_tcp": None},
            OutboundProxy(url="http://p.example:80"),
        ),
    ],
)
async def test_a_null_optional_field_reads_as_absent(outbound_proxy: object, expected: object) -> None:
    # As for every optional response field, and as in TypeScript and Go.
    desired = {"version": 3, "block_all": False, "allow_cidrs": [], "outbound_proxy": outbound_proxy}
    with FakeApi([_policy_response(desired, status=200)]) as api:
        client = AsyncDaytona(_config_at(api.url, api_key="key"))
        try:
            policy = await lazy_sandbox(client, "sbx").get_network_policy()
        finally:
            await client.close()
    assert policy.desired is not None and policy.desired.outbound_proxy == expected


@pytest.mark.parametrize(
    ("outbound_proxy", "message"),
    [
        ("http://p.example", "desired.outbound_proxy must be an object"),
        ({}, "desired.outbound_proxy.url must be a string"),
        (
            {"url": "http://p.example:80", "credentials_secret": 7},
            "desired.outbound_proxy.credentials_secret",
        ),
        (
            {"url": "http://p.example:80", "transparent_tcp": "false"},
            "desired.outbound_proxy.transparent_tcp must be a boolean",
        ),
        (
            {"url": "http://p.example:80", "transparent_tcp": 1},
            "desired.outbound_proxy.transparent_tcp must be a boolean",
        ),
    ],
)
async def test_malformed_outbound_proxy_responses_are_contract_errors(
    outbound_proxy: object, message: str
) -> None:
    desired = {"version": 3, "block_all": False, "allow_cidrs": [], "outbound_proxy": outbound_proxy}
    with FakeApi([_policy_response(desired, status=200)]) as api:
        client = AsyncDaytona(_config_at(api.url, api_key="key"))
        try:
            with pytest.raises(BadRequestError, match=message) as raised:
                await lazy_sandbox(client, "sbx").get_network_policy()
        finally:
            await client.close()
    assert (raised.value.code, raised.value.source) == ("BAD_REQUEST", "SDK")


async def test_feature_unavailable_is_the_api_error() -> None:
    with FakeApi(
        [
            PlannedResponse(
                503,
                {
                    "code": "SERVICE_UNAVAILABLE",
                    "message": "outbound proxy is not available",
                    "source": "API",
                },
            )
        ]
    ) as api:
        client = AsyncDaytona(_config_at(api.url, api_key="key"))
        try:
            with pytest.raises(ServiceUnavailableError, match="outbound proxy is not available"):
                await lazy_sandbox(client, "sbx").update_network_policy(
                    network_policy={"outbound_proxy": {"url": "http://proxy.example.com"}},
                    if_match='"np-1"',
                )
        finally:
            await client.close()
    assert len(api.requests) == 1


@pytest.mark.parametrize("state", ["running", "paused"])
async def test_macos_proxy_reset_can_require_stopping_the_sandbox(state: str) -> None:
    code = "MACOS_OUTBOUND_PROXY_REMOVAL_REQUIRES_STOP"
    message = f"The sandbox is {state}. Stop the sandbox, then remove the proxy."
    with FakeApi([PlannedResponse(409, {"code": code, "message": message, "source": "DAYTONA_API"})]) as api:
        client = AsyncDaytona(_config_at(api.url, api_key="key"))
        try:
            with pytest.raises(ConflictError) as raised:
                await lazy_sandbox(client, "sbx").reset_network_policy(if_match='"np-1"')
        finally:
            await client.close()
    assert (raised.value.code, raised.value.message, raised.value.status_code) == (code, message, 409)
    assert len(api.requests) == 1
