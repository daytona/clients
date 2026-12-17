# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""The kvm create option (nested virtualization) and ``sandbox.kvm``."""

from __future__ import annotations

import json
from typing import Optional

import httpx
import pytest
import respx

from daytona import AsyncDaytona, Daytona, DaytonaConfig
from daytona.v2 import BadRequestError, ImageBuilder
from daytona.v2.types import JsonObject

_API = "https://api.invalid"

_IMAGE: JsonObject = {
    "id": "img_built",
    "name": "built",
    "anonymous": True,
    "class": "linux",
    "created_at": "2026-01-01T00:00:00Z",
    "updated_at": "2026-01-01T00:00:00Z",
    "status": "ready",
    "origin": "registry",
    "source": {"type": "registry", "ref": "python:3.12"},
    "region_id": "region-a",
    "region_ids": ["region-a"],
    "retention": "permanent",
    "format_outdated": False,
    "format_version": 2,
    "platform": False,
    "default": False,
    "deprecated": False,
}


def _detail(kvm: Optional[bool]) -> JsonObject:
    return {
        "id": "sbx",
        "class": "linux",
        "name": "example",
        "status": "running",
        "cpu": 1,
        "cores_max": 2,
        "memory_mib": 2048,
        "disk_mib": 2048,
        "region_id": "region-a",
        "port_map": [],
        "toolbox_proxy_url": "https://proxy.invalid",
        **({"kvm": kvm} if kvm is not None else {}),
    }


@pytest.fixture(autouse=True)
def _api_url(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("DAYTONA_V2_API_URL", _API)
    monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "0")


@pytest.mark.anyio
@respx.mock
@pytest.mark.parametrize("kvm", [True, False])
async def test_create_sends_kvm_and_the_handle_holds_the_requested_value(kvm: bool) -> None:
    route = respx.post(f"{_API}/sandboxes").respond(202, json={"id": "sbx", "status": "creating"})
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        sandbox = await root.v2.create("img_1", kvm=kvm, wait_seconds=0)
    assert json.loads(route.calls[0].request.content) == {"image": "img_1", "kvm": kvm, "wait_seconds": 0}
    # The create response has no such field: the request fixed it.
    assert sandbox.kvm is kvm
    assert sandbox.to_json()["kvm"] is kvm


@pytest.mark.anyio
@respx.mock
async def test_create_omits_an_unset_kvm_and_leaves_it_unknown() -> None:
    route = respx.post(f"{_API}/sandboxes").respond(202, json={"id": "sbx", "status": "creating"})
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        sandbox = await root.v2.create(kvm=None, wait_seconds=0)
    assert "kvm" not in json.loads(route.calls[0].request.content)
    assert sandbox.kvm is None
    assert "kvm" not in sandbox.to_json()


@pytest.mark.anyio
@respx.mock
async def test_create_refuses_a_kvm_that_is_not_a_boolean_before_any_request() -> None:
    route = respx.post(f"{_API}/sandboxes").respond(202, json={"id": "sbx"})
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        with pytest.raises(BadRequestError, match="kvm must be a boolean") as raised:
            await root.v2.create(kvm="yes", wait_seconds=0)  # type: ignore[arg-type]
    assert (raised.value.status_code, raised.value.code, raised.value.source) == (400, "BAD_REQUEST", "SDK")
    assert not route.called


@pytest.mark.anyio
@respx.mock
async def test_create_from_build_sends_kvm_on_the_sandbox_create_only() -> None:
    build = respx.post(f"{_API}/images").respond(200, json={"id": "img_built", "status": "pending"})
    respx.get(f"{_API}/images/img_built").respond(200, json=_IMAGE)
    create = respx.post(f"{_API}/sandboxes").respond(202, json={"id": "sbx"})
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        sandbox = await root.v2.create_from_build(
            ImageBuilder.from_registry("python:3.12"), kvm=True, wait_seconds=0
        )
    assert "kvm" not in json.loads(build.calls[0].request.content)
    assert json.loads(create.calls[0].request.content) == {
        "image": "img_built",
        "kvm": True,
        "wait_seconds": 0,
    }
    assert sandbox.kvm is True


@pytest.mark.anyio
@respx.mock
async def test_create_from_build_refuses_a_malformed_kvm_before_building() -> None:
    build = respx.post(f"{_API}/images").respond(200, json={"id": "img_built", "status": "pending"})
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        with pytest.raises(BadRequestError, match="kvm must be a boolean") as raised:
            await root.v2.create_from_build(
                ImageBuilder.from_registry("python:3.12"),
                kvm=1,  # type: ignore[arg-type]
                wait_seconds=0,
            )
    assert (raised.value.status_code, raised.value.code, raised.value.source) == (400, "BAD_REQUEST", "SDK")
    assert not build.called


@pytest.mark.anyio
@respx.mock
@pytest.mark.parametrize(("wire", "expected"), [(True, True), (False, False), (None, None)])
async def test_get_reads_kvm_from_the_detail(wire: Optional[bool], expected: Optional[bool]) -> None:
    respx.get(f"{_API}/sandboxes/sbx").respond(200, json=_detail(wire))
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        sandbox = await root.v2.get("sbx")
    assert sandbox.kvm is expected


@pytest.mark.anyio
@respx.mock
async def test_a_read_that_omits_kvm_keeps_the_known_value() -> None:
    respx.post(f"{_API}/sandboxes").respond(202, json={"id": "sbx", "status": "creating"})
    detail = respx.get(f"{_API}/sandboxes/sbx")
    detail.side_effect = [httpx.Response(200, json=_detail(None)), httpx.Response(200, json=_detail(False))]
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        sandbox = await root.v2.create("img_1", kvm=True, wait_seconds=0)
        await sandbox.refresh_data()
        assert sandbox.kvm is True
        # A read that names a value replaces it.
        await sandbox.refresh_data()
        assert sandbox.kvm is False


@pytest.mark.anyio
@respx.mock
@pytest.mark.parametrize("kvm", [True, False])
async def test_list_and_search_items_report_kvm(kvm: bool) -> None:
    respx.get(f"{_API}/sandboxes/search").respond(
        200, json={"sandboxes": [_detail(kvm)], "next_cursor": None, "total": 1, "total_relation": "eq"}
    )
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        listed = await root.v2.list()
        searched = await root.v2.search()
    assert listed.items[0].kvm is kvm
    assert searched.items[0].kvm is kvm


@pytest.mark.anyio
@respx.mock
@pytest.mark.parametrize("carried", [False, True])
async def test_a_batched_wait_read_keeps_a_known_kvm(carried: bool) -> None:
    # Given a handle that knows its kvm, and a wait read in batches whose item
    # omits it (or carries another value).
    respx.get(f"{_API}/sandboxes/sbx").respond(200, json={**_detail(True), "status": "starting"})
    batch = respx.get(f"{_API}/sandboxes/batch-wait").respond(
        200, json={"sandboxes": [_detail(False if carried else None)]}
    )
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        sandbox = await root.v2.get("sbx")
        await sandbox.wait(until="started", timeout=5)
    # Then an omitted kvm keeps the handle's; a carried one replaces it.
    assert batch.called
    assert sandbox.kvm is (not carried)


@respx.mock
def test_sync_create_sends_kvm() -> None:
    route = respx.post(f"{_API}/sandboxes").respond(202, json={"id": "sbx", "status": "creating"})
    with Daytona(DaytonaConfig(api_key="key")) as root:
        sandbox = root.v2.create("img_1", kvm=True, wait_seconds=0)
    assert json.loads(route.calls[0].request.content)["kvm"] is True
    assert sandbox.kvm is True
