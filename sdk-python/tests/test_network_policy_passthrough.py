# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

from __future__ import annotations

import pytest
from _handles import lazy_sandbox
from network_policy_test_server import FakeApi, PlannedResponse, json_body
from test_outbound_proxy import _config_at, _policy_response

from daytona.v2 import BadRequestError
from daytona.v2.daytona import AsyncDaytona
from daytona.v2.network_policy import serialize_network_policy_input

pytestmark = pytest.mark.anyio

_DOMAINS = ["pypi.org", "*.example.com"]


async def test_passthrough_domains_are_sent_on_create_and_update_and_read_back() -> None:
    desired = {
        "version": 5,
        "block_all": True,
        "allow_cidrs": [],
        "allow_domains": _DOMAINS,
        "passthrough_domains": ["*.example.com"],
    }
    with FakeApi(
        [PlannedResponse(200, {"id": "sbx-a", "status": "running"}), _policy_response(desired)]
    ) as api:
        client = AsyncDaytona(_config_at(api.url, api_key="key"))
        try:
            await client.create(
                "python:3.12",
                network_policy={"allow_domains": _DOMAINS, "passthrough_domains": ["*.example.com"]},
                wait_seconds=0,
            )
            updated = await lazy_sandbox(client, "sbx").update_network_policy(
                network_policy={"allow_domains": _DOMAINS, "passthrough_domains": ("*.example.com",)},
                if_match='"np-1"',
            )
        finally:
            await client.close()

    expected = {"allow_domains": _DOMAINS, "passthrough_domains": ["*.example.com"]}
    assert json_body(api.requests[0])["network_policy"] == expected
    assert json_body(api.requests[1]) == expected
    assert updated.desired is not None
    assert updated.desired.passthrough_domains == ("*.example.com",)


def test_empty_passthrough_domains_are_not_sent() -> None:
    # Empty is the default (every allowed domain is terminated), as in Go.
    assert serialize_network_policy_input({"allow_domains": _DOMAINS, "passthrough_domains": []}) == {
        "allow_domains": _DOMAINS
    }


@pytest.mark.parametrize("value", ["*.example.com", [1], None])
def test_passthrough_domains_that_are_not_a_list_of_strings_are_refused(value: object) -> None:
    with pytest.raises(BadRequestError, match="network_policy.passthrough_domains must be an array of strings"):
        serialize_network_policy_input({"allow_domains": _DOMAINS, "passthrough_domains": value})  # type: ignore[typeddict-item]


@pytest.mark.parametrize(
    ("wire", "expected"),
    [({}, ()), ({"passthrough_domains": None}, ()), ({"passthrough_domains": ["a.example"]}, ("a.example",))],
)
async def test_passthrough_domains_are_read_as_a_tuple(wire: dict[str, object], expected: tuple[str, ...]) -> None:
    # The API reports version 5 for a policy with passthrough domains, 2 without.
    desired = {"version": 5 if wire.get("passthrough_domains") else 2, "block_all": True, "allow_cidrs": [], **wire}
    with FakeApi([_policy_response(desired, status=200)]) as api:
        client = AsyncDaytona(_config_at(api.url, api_key="key"))
        try:
            policy = await lazy_sandbox(client, "sbx").get_network_policy()
        finally:
            await client.close()
    assert policy.desired is not None and policy.desired.passthrough_domains == expected


async def test_passthrough_domains_that_are_not_strings_in_a_response_are_refused() -> None:
    desired = {"version": 5, "block_all": True, "allow_cidrs": [], "passthrough_domains": [1]}
    with FakeApi([_policy_response(desired, status=200)]) as api:
        client = AsyncDaytona(_config_at(api.url, api_key="key"))
        try:
            with pytest.raises(BadRequestError, match="desired.passthrough_domains"):
                await lazy_sandbox(client, "sbx").get_network_policy()
        finally:
            await client.close()
