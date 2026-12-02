# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""The sandbox handle's SSH gateway host and port. The TypeScript twin is
tests/sandbox-ssh-gateway.test.ts."""

from __future__ import annotations

from typing import Optional

import httpx
import pytest
import respx

from daytona import AsyncDaytona, Daytona, DaytonaConfig
from daytona.v2 import BadRequestError
from daytona.v2._gen.api import Sandbox as SandboxModel

_BASE = "https://api.ssh-gateway.test"


@pytest.fixture(autouse=True)
def _env(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("DAYTONA_V2_API_URL", _BASE)
    monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "0")


def _sandbox(sandbox_id: str = "sbx", **extra: object) -> dict[str, object]:
    return {
        "class": "linux",
        "cpu": 1,
        "id": sandbox_id,
        "memory_mib": 1024,
        "name": sandbox_id,
        "port_map": [],
        "region_id": "r1",
        "disk_mib": 2048,
        "status": "running",
        "cores_max": 1,
        "toolbox_proxy_url": "http://toolbox",
        **extra,
    }


def _page(*sandboxes: dict[str, object], next_cursor: Optional[str] = None) -> httpx.Response:
    return httpx.Response(
        200,
        json={"sandboxes": list(sandboxes), "next_cursor": next_cursor, "total": 1, "total_relation": "eq"},
    )


_GATEWAY = {"ssh_gateway_host": "ssh.example", "ssh_gateway_port": 2222}


def _client() -> AsyncDaytona:
    return AsyncDaytona(DaytonaConfig(api_key="key"))


@respx.mock
@pytest.mark.anyio
async def test_a_read_exposes_the_gateway_and_keeps_it_out_of_the_json() -> None:
    route = respx.get(f"{_BASE}/sandboxes/sbx").mock(
        return_value=httpx.Response(200, json=_sandbox(**_GATEWAY))
    )
    async with _client() as root:
        sandbox = await root.v2.get("sbx")

    assert (sandbox.ssh_gateway_host, sandbox.ssh_gateway_port) == ("ssh.example", 2222)
    assert not {key for key in sandbox.to_json() if "ssh" in key.lower()}
    assert len(route.calls) == 1, "no request beyond the read"


@pytest.mark.parametrize(
    "fields",
    [
        {},
        {"ssh_gateway_host": None, "ssh_gateway_port": None},
        {"ssh_gateway_host": "", "ssh_gateway_port": None},
        {"ssh_gateway_host": " ", "ssh_gateway_port": 0},
        {"ssh_gateway_host": "\t", "ssh_gateway_port": None},
        {"ssh_gateway_host": "\x1c", "ssh_gateway_port": None},
    ],
    ids=["absent", "null", "empty-host", "space-host-port-0", "tab-host", "separator-host"],
)
@respx.mock
@pytest.mark.anyio
async def test_an_absent_null_blank_or_zero_gateway_is_none(fields: dict[str, object]) -> None:
    respx.get(f"{_BASE}/sandboxes/sbx").mock(return_value=httpx.Response(200, json=_sandbox(**fields)))
    async with _client() as root:
        sandbox = await root.v2.get("sbx")

    assert (sandbox.ssh_gateway_host, sandbox.ssh_gateway_port) == (None, None)


@pytest.mark.parametrize(
    ("fields", "expected"),
    [
        ({"ssh_gateway_host": " ", "ssh_gateway_port": 2222}, (None, 2222)),
        ({"ssh_gateway_host": "ssh.example", "ssh_gateway_port": 0}, ("ssh.example", None)),
        ({"ssh_gateway_port": 2_147_483_647}, (None, 2_147_483_647)),
    ],
    ids=["blank-host-keeps-port", "port-0-keeps-host", "int32-max-port"],
)
@respx.mock
@pytest.mark.anyio
async def test_the_host_and_port_are_read_independently(
    fields: dict[str, object], expected: tuple[Optional[str], Optional[int]]
) -> None:
    respx.get(f"{_BASE}/sandboxes/sbx").mock(return_value=httpx.Response(200, json=_sandbox(**fields)))
    async with _client() as root:
        sandbox = await root.v2.get("sbx")

    assert (sandbox.ssh_gateway_host, sandbox.ssh_gateway_port) == expected


@respx.mock
@pytest.mark.anyio
async def test_a_create_handle_has_no_gateway_until_a_read() -> None:
    respx.post(f"{_BASE}/sandboxes").mock(
        return_value=httpx.Response(
            200, json={"id": "sbx", "status": "pending", "toolbox_proxy_url": "http://toolbox", "name": "n"}
        )
    )
    detail = respx.get(f"{_BASE}/sandboxes/sbx").mock(
        return_value=httpx.Response(200, json=_sandbox(**_GATEWAY))
    )
    async with _client() as root:
        sandbox = await root.v2.create("img_1", wait_seconds=0)
        assert (sandbox.ssh_gateway_host, sandbox.ssh_gateway_port) == (None, None)
        assert not detail.called, "the create reads nothing more for the gateway"
        await sandbox.refresh_data()
        assert (sandbox.ssh_gateway_host, sandbox.ssh_gateway_port) == ("ssh.example", 2222)


@respx.mock
@pytest.mark.anyio
async def test_list_and_search_pages_carry_the_gateway() -> None:
    respx.get(f"{_BASE}/sandboxes/search").mock(
        side_effect=[_page(_sandbox("a", **_GATEWAY)), _page(_sandbox("b", **_GATEWAY))]
    )
    async with _client() as root:
        listed = (await root.v2.list()).items[0]
        found = (await root.v2.search(q="b")).items[0]
    for sandbox in (listed, found):
        assert (sandbox.ssh_gateway_host, sandbox.ssh_gateway_port) == ("ssh.example", 2222)


@respx.mock
@pytest.mark.anyio
async def test_plain_list_fallback_items_carry_the_gateway() -> None:
    respx.get(f"{_BASE}/sandboxes/search").mock(
        return_value=httpx.Response(
            501, json={"code": "SEARCH_NOT_CONFIGURED", "message": "search is not configured"}
        )
    )
    listed_route = respx.get(f"{_BASE}/sandboxes").mock(
        return_value=httpx.Response(200, json={"sandboxes": [_sandbox("a", **_GATEWAY)], "next_cursor": None})
    )
    async with _client() as root:
        listed = (await root.v2.list()).items[0]

    assert listed_route.called, "the list came from the plain /sandboxes fallback"
    assert (listed.ssh_gateway_host, listed.ssh_gateway_port) == ("ssh.example", 2222)


@pytest.mark.parametrize("read", ["get", "list", "search"])
@respx.mock
@pytest.mark.anyio
async def test_a_port_above_int32_is_refused_on_every_read(read: str) -> None:
    bad = _sandbox("sbx", ssh_gateway_host="ssh.example", ssh_gateway_port=2_147_483_648)
    respx.get(f"{_BASE}/sandboxes/sbx").mock(return_value=httpx.Response(200, json=bad))
    respx.get(f"{_BASE}/sandboxes/search").mock(return_value=_page(bad))
    async with _client() as root:
        with pytest.raises(BadRequestError, match="ssh_gateway_port"):
            if read == "get":
                await root.v2.get("sbx")
            elif read == "list":
                await root.v2.list()
            else:
                await root.v2.search(q="sbx")


@respx.mock
@pytest.mark.anyio
async def test_a_refresh_replaces_the_gateway() -> None:
    respx.get(f"{_BASE}/sandboxes/sbx").mock(
        side_effect=[
            httpx.Response(200, json=_sandbox(**_GATEWAY)),
            httpx.Response(200, json=_sandbox(ssh_gateway_host="ssh2.example", ssh_gateway_port=2200)),
        ]
    )
    async with _client() as root:
        sandbox = await root.v2.get("sbx")
        await sandbox.refresh_data()

    assert (sandbox.ssh_gateway_host, sandbox.ssh_gateway_port) == ("ssh2.example", 2200)


@pytest.mark.parametrize(
    ("field", "value"),
    [
        ("ssh_gateway_port", -1),
        ("ssh_gateway_port", 2_147_483_648),
        ("ssh_gateway_port", "2222"),
        ("ssh_gateway_port", 22.5),
        ("ssh_gateway_host", 7),
    ],
)
@respx.mock
@pytest.mark.anyio
async def test_a_malformed_gateway_is_refused_naming_its_field(field: str, value: object) -> None:
    respx.get(f"{_BASE}/sandboxes/sbx").mock(
        return_value=httpx.Response(200, json=_sandbox(**{field: value}))
    )
    async with _client() as root:
        with pytest.raises(BadRequestError, match=field) as raised:
            await root.v2.get("sbx")
    assert (raised.value.status_code, raised.value.code, raised.value.source) == (400, "BAD_REQUEST", "SDK")


@respx.mock
def test_the_sync_handle_reads_the_gateway() -> None:
    respx.get(f"{_BASE}/sandboxes/sbx").mock(return_value=httpx.Response(200, json=_sandbox(**_GATEWAY)))
    with Daytona(DaytonaConfig(api_key="key")) as root:
        sandbox = root.v2.get("sbx")
        assert (sandbox.ssh_gateway_host, sandbox.ssh_gateway_port) == ("ssh.example", 2222)


def test_a_handle_from_the_generated_model_keeps_the_gateway() -> None:
    from daytona.v2.sandbox import AsyncSandbox

    sandbox = AsyncSandbox._from_api(SandboxModel.from_dict(_sandbox(**_GATEWAY)), None, None)
    assert (sandbox.ssh_gateway_host, sandbox.ssh_gateway_port) == ("ssh.example", 2222)
