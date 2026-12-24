# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

# Shared with the TypeScript SDK's networkPolicyPassthrough.test.ts.

from __future__ import annotations

import dataclasses
import os
from typing import Any

import httpx
import pytest
from _handles import lazy_sandbox
from network_policy_test_server import FakeApi, PlannedResponse, json_body
from test_core import _sandbox_detail_payload

from daytona.v2 import BadRequestError
from daytona.v2.daytona import AsyncDaytona
from daytona.v2.network_policy import parse_network_policy_response, serialize_network_policy_input
from daytona.v2.types import DaytonaConfig

pytestmark = pytest.mark.anyio


def _config_at(api_url: str, **kwargs: object) -> DaytonaConfig:
    os.environ["DAYTONA_V2_API_URL"] = api_url
    return DaytonaConfig(**kwargs)


def _policy_response(desired: dict[str, Any]) -> httpx.Response:
    return httpx.Response(
        200,
        json={"desired": desired, "desired_revision": 1, "applied": None},
        headers={"ETag": '"np-1"'},
    )


def test_serializes_passthrough_domains() -> None:
    assert serialize_network_policy_input(
        {
            "allow_domains": ["pinned.example.com", "*.example.org"],
            "passthrough_domains": ["pinned.example.com", "*.example.org"],
        }
    ) == {
        "allow_domains": ["pinned.example.com", "*.example.org"],
        "passthrough_domains": ["pinned.example.com", "*.example.org"],
    }


def test_sends_an_empty_passthrough_list_as_given() -> None:
    assert serialize_network_policy_input({"allow_domains": [], "passthrough_domains": []}) == {
        "allow_domains": [],
        "passthrough_domains": [],
    }


def test_accepts_a_tuple_and_copies_it() -> None:
    domains = ["a.example"]
    body = serialize_network_policy_input({"allow_domains": domains, "passthrough_domains": tuple(domains)})
    domains.append("b.example")
    assert body["passthrough_domains"] == ["a.example"]


def test_leaves_the_allow_domains_membership_check_to_the_api() -> None:
    assert serialize_network_policy_input({"passthrough_domains": ["a.example"]}) == {
        "passthrough_domains": ["a.example"]
    }


@pytest.mark.parametrize(
    "value",
    [None, "a.example", b"a.example", [1], ["a.example", None], {"a.example": True}],
)
def test_refuses_malformed_passthrough_domains(value: object) -> None:
    policy: dict[str, object] = {"allow_domains": ["a.example"], "passthrough_domains": value}
    with pytest.raises(BadRequestError) as caught:
        serialize_network_policy_input(policy)  # type: ignore[arg-type]
    assert caught.value.message == "network_policy.passthrough_domains must be an array of strings"
    assert caught.value.status_code == 400
    assert caught.value.code == "BAD_REQUEST"
    assert caught.value.source == "SDK"


def test_unknown_field_check_knows_passthrough_domains() -> None:
    policy: dict[str, object] = {"passthrough_domains": [], "passthrough": []}
    with pytest.raises(BadRequestError, match="network_policy contains unknown fields: passthrough$"):
        serialize_network_policy_input(policy)  # type: ignore[arg-type]


def test_reads_a_non_empty_passthrough_list() -> None:
    info = parse_network_policy_response(
        _policy_response(
            {
                "version": 2,
                "block_all": True,
                "allow_cidrs": [],
                "allow_domains": ["a.example"],
                "passthrough_domains": ["a.example"],
            }
        )
    )
    assert info.desired is not None
    assert info.desired.passthrough_domains == ("a.example",)
    with pytest.raises(dataclasses.FrozenInstanceError):
        info.desired.passthrough_domains = ()  # type: ignore[misc]


@pytest.mark.parametrize("extra", [{}, {"passthrough_domains": None}, {"passthrough_domains": []}])
def test_reads_an_absent_null_or_empty_passthrough_list_as_none(extra: dict[str, Any]) -> None:
    info = parse_network_policy_response(
        _policy_response(
            {"version": 2, "block_all": True, "allow_cidrs": [], "allow_domains": ["a.example"], **extra}
        )
    )
    assert info.desired is not None
    assert info.desired.passthrough_domains is None


@pytest.mark.parametrize("value", ["a.example", [1]])
def test_refuses_a_malformed_passthrough_list_in_a_response(value: object) -> None:
    with pytest.raises(BadRequestError) as caught:
        parse_network_policy_response(
            _policy_response(
                {
                    "version": 2,
                    "block_all": True,
                    "allow_cidrs": [],
                    "allow_domains": ["a.example"],
                    "passthrough_domains": value,
                }
            )
        )
    assert caught.value.message == "desired.passthrough_domains must be an array of strings"
    assert caught.value.source == "SDK"


async def test_sends_passthrough_domains_on_create_and_update() -> None:
    policy = {
        "version": 2,
        "block_all": True,
        "allow_cidrs": [],
        "allow_domains": ["a.example"],
        "passthrough_domains": ["a.example"],
    }
    with FakeApi(
        [
            PlannedResponse(200, {"id": "sbx-a", "status": "pending"}),
            PlannedResponse(200, _sandbox_detail_payload("sbx-a", "running")),
            PlannedResponse(
                202,
                {"desired": policy, "desired_revision": 2, "applied": None, "status": "pending"},
                headers={"ETag": '"np-2"'},
            ),
        ]
    ) as api:
        client = AsyncDaytona(_config_at(api.url, api_key="key"))
        try:
            await client.create(
                "python:3.12",
                network_policy={"allow_domains": ["a.example"], "passthrough_domains": ["a.example"]},
            )
            updated = await lazy_sandbox(client, "sbx").update_network_policy(
                network_policy={"allow_domains": ["a.example"], "passthrough_domains": ["a.example"]},
                if_match='"np-1"',
            )
        finally:
            await client.close()

    expected = {"allow_domains": ["a.example"], "passthrough_domains": ["a.example"]}
    assert json_body(api.requests[0])["network_policy"] == expected
    assert json_body(api.requests[2]) == expected
    assert updated.desired is not None
    assert updated.desired.passthrough_domains == ("a.example",)
