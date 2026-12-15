# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""MiB inputs reach every create route unchanged, before any billed work."""

import json
import warnings
from dataclasses import replace
from typing import Literal

import pytest
import respx
from typing_extensions import assert_never

from daytona import AsyncDaytona, DaytonaConfig
from daytona.v2 import BadRequestError, ImageBuilder, MacosResources, Resources
from daytona.v2.daytona import AsyncDaytona as AsyncV2
from daytona.v2.daytona import _create_body

BASE = "http://api.invalid"
Route = Literal["create", "gpu", "build"]
FIELDS = ("memory_mib", "memory_max_mib", "disk_mib", "disk_max_mib")
pytestmark = pytest.mark.anyio


async def _create(client: AsyncV2, route: Route, resources: Resources) -> None:
    match route:
        case "create":
            await client.create("img_1", resources=resources, wait_seconds=0)
        case "gpu":
            await client.create_gpu("img_1", resources=resources, wait_seconds=0)
        case "build":
            await client.create_from_build(
                ImageBuilder.from_registry("alpine"), resources=resources, wait_seconds=0
            )
        case unreachable:
            assert_never(unreachable)


@pytest.mark.parametrize("route", ["create", "gpu", "build"])
async def test_sizes_are_unchanged_when_creating_in_mib(route: Route, respx_mock: respx.MockRouter) -> None:
    # Given a completed image build and an accepted create.
    respx_mock.post(f"{BASE}/images").respond(200, json={"id": "img_built"})
    respx_mock.get(f"{BASE}/images/img_built").respond(
        200,
        json={
            "id": "img_built",
            "name": "built",
            "status": "ready",
            "anonymous": False,
            "class": "linux",
            "created_at": "2026-01-01T00:00:00Z",
            "updated_at": "2026-01-01T00:00:00Z",
            "default": False,
            "deprecated": False,
            "format_outdated": False,
            "format_version": 2,
            "origin": "registry",
            "platform": False,
            "region_id": "region-a",
            "region_ids": ["region-a"],
            "retention": "permanent",
        },
    )
    path = {"create": "/sandboxes", "build": "/sandboxes", "gpu": "/sandboxes/gpu"}[route]
    posted = respx_mock.post(f"{BASE}{path}").respond(200, json={"id": "sbx", "status": "running"})
    resources = Resources(memory_mib=1537, memory_max_mib=2147483647, disk_mib=1, disk_max_mib=10241)

    # When creating through the public client.
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        await _create(root.v2, route, resources)

    # Then each MiB integer survives serialization, with no deprecated input reported.
    assert "X-Daytona-Deprecated" not in posted.calls[0].request.headers
    body = json.loads(posted.calls[0].request.content)
    assert {field: body[field] for field in FIELDS} == {
        "memory_mib": 1537,
        "memory_max_mib": 2147483647,
        "disk_mib": 1,
        "disk_max_mib": 10241,
    }


@pytest.mark.parametrize("route", ["create", "gpu", "build"])
@pytest.mark.parametrize("field", FIELDS)
@pytest.mark.parametrize("value", [True, 1.0, 1.5, 0, -1, 2147483648, 10**400])
async def test_invalid_mib_is_refused_before_requests(
    route: Route, field: str, value: float, respx_mock: respx.MockRouter
) -> None:
    # Given an invalid runtime value, including bool (an int subclass).
    resources = replace(Resources(), **{field: value})
    # When creating, even the build route must validate before a request.
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        with pytest.raises(BadRequestError) as raised:
            await _create(root.v2, route, resources)
    # Then the error names the supplied field and no work was submitted.
    assert str(raised.value) == (
        f"resources.{field} must be an integer number of MiB between 1 and 2147483647"
    )
    assert (raised.value.status_code, raised.value.code, raised.value.source) == (400, "BAD_REQUEST", "SDK")
    assert not respx_mock.calls


@pytest.mark.parametrize(("field", "floor"), [("memory_mib", 4096), ("disk_mib", 81920)])
@pytest.mark.parametrize("value", [True, 81920.0, 0, -1, 2147483648, 10**400, None])
async def test_macos_bounds_are_checked_before_requests(
    field: str, floor: int, value: float | None, respx_mock: respx.MockRouter
) -> None:
    # Given a wrong type, out-of-range size, or a size one MiB below the floor.
    resources = replace(MacosResources(), **{field: floor - 1 if value is None else value})
    # When creating a Mac.
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        with pytest.raises(BadRequestError) as raised:
            await root.v2.create_macos("base", resources=resources, wait_seconds=0)
    # Then the error uses macOS's floor and the user's field name.
    assert str(raised.value) == (
        f"resources.{field} must be an integer number of MiB between {floor} and 2147483647"
    )
    assert (raised.value.status_code, raised.value.code, raised.value.source) == (400, "BAD_REQUEST", "SDK")
    assert not respx_mock.calls


@pytest.mark.parametrize(("memory", "disk"), [(4096, 81920), (2147483647, 2147483647)])
async def test_macos_accepts_inclusive_bounds(memory: int, disk: int, respx_mock: respx.MockRouter) -> None:
    # Given an accepted macOS create.
    posted = respx_mock.post(f"{BASE}/sandboxes/macos").respond(200, json={"id": "mac", "status": "running"})
    # When sizing in MiB.
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        await root.v2.create_macos(
            "base", resources=MacosResources(memory_mib=memory, disk_mib=disk), wait_seconds=0
        )
    # Then both sizes are unchanged.
    body = json.loads(posted.calls[0].request.content)
    assert (body["memory_mib"], body["disk_mib"]) == (memory, disk)


@pytest.mark.parametrize("field", ["memory", "memory_max", "disk", "disk_max"])
@pytest.mark.parametrize("agree", [True, False])
async def test_both_units_must_agree_for_each_axis(
    field: str, agree: bool, respx_mock: respx.MockRouter
) -> None:
    # Given legacy GiB and new MiB for one axis.
    with pytest.warns(DeprecationWarning):
        resources = replace(Resources(), **{field: 1.5, f"{field}_mib": 1536 if agree else 1537})
    posted = respx_mock.post(f"{BASE}/sandboxes").respond(200, json={"id": "sbx", "status": "running"})
    # When creating with both units.
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        if agree:
            await root.v2.create(resources=resources, wait_seconds=0)
        else:
            with pytest.raises(
                BadRequestError,
                match=rf"resources\.{field} and resources\.{field}_mib disagree; set only resources\.{field}_mib",
            ):
                await root.v2.create(resources=resources, wait_seconds=0)
    # Then agreement alone permits a request, and a GiB size with its MiB twin is not reported.
    assert posted.call_count == int(agree)
    if agree:
        assert "X-Daytona-Deprecated" not in posted.calls[0].request.headers


@pytest.mark.parametrize("field", ["memory", "disk"])
@pytest.mark.parametrize("agree", [True, False])
async def test_macos_units_must_agree(field: str, agree: bool, respx_mock: respx.MockRouter) -> None:
    # Given a valid GiB size plus its MiB equivalent, or a conflicting size.
    with pytest.warns(DeprecationWarning):
        resources = replace(MacosResources(), **{field: 100.5, f"{field}_mib": 102912 if agree else 102913})
    posted = respx_mock.post(f"{BASE}/sandboxes/macos").respond(200, json={"id": "mac", "status": "running"})
    # When creating with both units.
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        if agree:
            await root.v2.create_macos("base", resources=resources, wait_seconds=0)
        else:
            with pytest.raises(
                BadRequestError, match=f"resources.{field} and resources.{field}_mib disagree"
            ):
                await root.v2.create_macos("base", resources=resources, wait_seconds=0)
    # Then conflicting units never reach the API.
    assert posted.call_count == int(agree)


@pytest.mark.parametrize("field", FIELDS)
@pytest.mark.parametrize("value", [1, 2147483647])
def test_each_axis_accepts_inclusive_int32_bounds(field: str, value: int) -> None:
    # Given a resource axis exactly at either bound.
    resources = replace(Resources(), **{field: value})
    # When serializing a create.
    body = _create_body({"route": "linux", "source_kind": "image", "resources": resources})
    # Then the boundary value is unchanged.
    assert body[field] == value


def test_axes_can_mix_units_independently() -> None:
    # Given MiB memory and legacy GiB disk.
    with pytest.warns(DeprecationWarning):
        resources = Resources(memory_mib=1537, disk=2.5)
    # When serializing a create.
    body = _create_body({"route": "linux", "source_kind": "image", "resources": resources})
    # Then each axis retains its size.
    assert (body["memory_mib"], body["disk_mib"]) == (1537, 2560)


@pytest.mark.parametrize("field", ["memory", "memory_max", "disk", "disk_max"])
def test_legacy_validation_runs_when_both_units_are_supplied(field: str) -> None:
    # Given invalid legacy GiB alongside valid MiB.
    with pytest.warns(DeprecationWarning):
        resources = replace(Resources(), **{field: 1.0001, f"{field}_mib": 1024})
    # When serializing, legacy validation must run before unit agreement.
    with pytest.raises(BadRequestError, match=f"resources.{field} must be a GiB value"):
        _create_body({"route": "linux", "source_kind": "image", "resources": resources})
    # Then the legacy error is preserved.


@pytest.mark.parametrize("route", ["create", "gpu", "build"])
@pytest.mark.parametrize("field", ["memory", "memory_max", "disk", "disk_max"])
async def test_gib_only_size_is_reported_as_deprecated(
    route: Route, field: str, respx_mock: respx.MockRouter
) -> None:
    # Given one axis sized in GiB alone, and an image build for create_from_build.
    respx_mock.post(f"{BASE}/images").respond(200, json={"id": "img_built"})
    respx_mock.get(f"{BASE}/images/img_built").respond(
        200,
        json={
            "id": "img_built",
            "name": "built",
            "status": "ready",
            "anonymous": False,
            "class": "linux",
            "created_at": "2026-01-01T00:00:00Z",
            "updated_at": "2026-01-01T00:00:00Z",
            "default": False,
            "deprecated": False,
            "format_outdated": False,
            "format_version": 2,
            "origin": "registry",
            "platform": False,
            "region_id": "region-a",
            "region_ids": ["region-a"],
            "retention": "permanent",
        },
    )
    path = {"create": "/sandboxes", "build": "/sandboxes", "gpu": "/sandboxes/gpu"}[route]
    posted = respx_mock.post(f"{BASE}{path}").respond(200, json={"id": "sbx", "status": "running"})
    with pytest.warns(DeprecationWarning):
        resources = replace(Resources(), **{field: 2})

    # When creating.
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        await _create(root.v2, route, resources)

    # Then the create names the deprecated input for the API to count.
    assert posted.calls[0].request.headers["X-Daytona-Deprecated"] == "resources-gib"


@pytest.mark.parametrize(
    ("kwargs", "reported"),
    [
        ({"memory_mib": 4096}, False),
        ({"memory": 4}, True),
        ({"disk": 80, "disk_mib": 81920}, False),
        ({"memory_mib": 4096, "disk": 80}, True),
    ],
)
async def test_macos_gib_only_size_is_reported_as_deprecated(
    kwargs: dict[str, int], reported: bool, respx_mock: respx.MockRouter
) -> None:
    # Given a macOS size in MiB, in GiB alone, or in both units.
    posted = respx_mock.post(f"{BASE}/sandboxes/macos").respond(200, json={"id": "mac", "status": "running"})
    with warnings.catch_warnings():
        warnings.simplefilter("ignore", DeprecationWarning)
        resources = MacosResources(**kwargs)

    # When creating.
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        await root.v2.create_macos("base", resources=resources, wait_seconds=0)

    # Then only a GiB size without its MiB twin is reported.
    assert posted.calls[0].request.headers.get("X-Daytona-Deprecated") == (
        "resources-gib" if reported else None
    )
