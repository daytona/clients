# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""The desktop create option and the desktop settings a sandbox was created with."""

from __future__ import annotations

import dataclasses
import json
from types import MappingProxyType
from typing import Literal

import httpx
import pytest
import respx
from _handles import lazy_sandbox
from typing_extensions import assert_never

from daytona import AsyncDaytona, Daytona, DaytonaConfig
from daytona.v2 import (
    BadRequestError,
    ComputerUseResolution,
    DesktopConfig,
    DesktopResolution,
    DesktopSettings,
    FeatureNotEnabledError,
    ImageBuilder,
    MacosDesktopConfig,
    SandboxEventsConfig,
)
from daytona.v2._gen.api import Sandbox
from daytona.v2.sandbox import AsyncSandbox
from daytona.v2.types import JsonObject, JsonValue

_API = "https://api.invalid"


def _desktop(environment: str = "gnome") -> JsonObject:
    return {"environment": environment, "resolution": {"width": 1920, "height": 1080}}


def _detail(desktop: JsonValue) -> JsonObject:
    return {
        "id": "sbx",
        "class": "linux",
        "name": "example",
        "status": "running",
        "cpu": 1,
        "cores_max": 2,
        "memory_mib": 8192,
        "disk_mib": 2048,
        "region_id": "region-a",
        "port_map": [],
        "toolbox_proxy_url": "https://proxy.invalid",
        **({"desktop": desktop} if desktop is not None else {}),
    }


@pytest.fixture(autouse=True)
def _api_url(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("DAYTONA_V2_API_URL", _API)
    monkeypatch.delenv("DAYTONA_API_URL", raising=False)


@pytest.mark.anyio
@pytest.mark.parametrize("image", [None, "base-image"])
@pytest.mark.parametrize(
    ("desktop", "sent"),
    [
        (None, None),
        ({}, {}),
        ({"environment": "gnome"}, {"environment": "gnome"}),
        ({"resolution": {"width": 1024, "height": 768}}, {"resolution": {"width": 1024, "height": 768}}),
        (
            {"environment": "xfce", "resolution": {"width": 1280, "height": 720}},
            {"environment": "xfce", "resolution": {"width": 1280, "height": 720}},
        ),
        # A None member is omitted, as every create option is.
        ({"environment": None, "resolution": None}, {}),
    ],
)
@respx.mock
async def test_create_sends_desktop_as_given(
    image: str | None, desktop: DesktopConfig | None, sent: JsonObject | None
) -> None:
    # Given
    route = respx.post(f"{_API}/sandboxes").respond(202, json={"id": "sbx"})
    # When
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        await root.v2.create(image, desktop=desktop, wait_seconds=0)
    # Then
    body = json.loads(route.calls[0].request.content)
    assert body.get("desktop") == sent
    assert ("desktop" in body) is (sent is not None)
    assert ("image" in body) is (image is not None)


@pytest.mark.anyio
@pytest.mark.parametrize(
    ("desktop", "message"),
    [
        ("xfce", "desktop must be an object"),
        ({"env": "xfce"}, "desktop contains unknown fields: env"),
        ({"environment": 1}, "desktop.environment must be a string"),
        ({"resolution": [1280, 720]}, "desktop.resolution must be an object"),
        (
            {"resolution": {"width": 1280, "height": 720, "dpi": 96}},
            "desktop.resolution contains unknown fields: dpi",
        ),
        ({"resolution": {"width": "1280", "height": 720}}, "desktop.resolution.width must be an integer"),
        ({"resolution": {"width": 1280, "height": True}}, "desktop.resolution.height must be an integer"),
        ({"resolution": {"width": 1280}}, "desktop.resolution.height must be an integer"),
        ({"resolution": {"width": None, "height": 720}}, "desktop.resolution.width must be an integer"),
        ({"environment": "\ud800"}, "desktop.environment must not contain a lone surrogate"),
        ({"environment": ""}, "desktop.environment must not be blank"),
        ({"environment": " \t"}, "desktop.environment must not be blank"),
        (
            {"resolution": {"width": -1, "height": 720}},
            "desktop.resolution.width must be a non-negative 32-bit integer",
        ),
        (
            {"resolution": {"width": 1280, "height": 2147483648}},
            "desktop.resolution.height must be a non-negative 32-bit integer",
        ),
    ],
)
@respx.mock
async def test_create_refuses_malformed_desktop_before_any_request(desktop: object, message: str) -> None:
    # Given
    route = respx.post(f"{_API}/sandboxes").respond(202, json={"id": "sbx"})
    # When / Then
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        with pytest.raises(BadRequestError, match=message) as caught:
            await root.v2.create(desktop=desktop, wait_seconds=0)  # type: ignore[arg-type]
    assert caught.value.source == "SDK"
    assert caught.value.code == "BAD_REQUEST"
    assert not route.called


@pytest.mark.anyio
@respx.mock
async def test_create_surfaces_a_disabled_desktop_as_feature_not_enabled() -> None:
    # Given: a deployment where desktop creates are not enabled.
    respx.post(f"{_API}/sandboxes").respond(
        403,
        json={
            "code": "FEATURE_NOT_ENABLED",
            "source": "DAYTONA_API",
            "message": "feature 'desktop' is not enabled for this organization",
            "feature": "desktop",
        },
    )
    # When
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        with pytest.raises(FeatureNotEnabledError) as caught:
            await root.v2.create(desktop={}, wait_seconds=0)
    # Then
    assert caught.value.status_code == 403
    assert caught.value.code == "FEATURE_NOT_ENABLED"
    assert caught.value.feature == "desktop"
    assert str(caught.value) == "feature 'desktop' is not enabled for this organization"


@pytest.mark.anyio
@pytest.mark.parametrize("operation", ["get", "refresh", "list", "search", "create"])
@pytest.mark.parametrize("environment", [None, "xfce", "gnome", "future-desktop"])
@respx.mock
async def test_desktop_is_read_from_every_response_that_reports_it(
    operation: Literal["get", "refresh", "list", "search", "create"],
    environment: str | None,
) -> None:
    # Given: details and list and search items carry the desktop when the
    # sandbox has one; the create response has no such field.
    desktop = _desktop(environment) if environment is not None else None
    respx.get(f"{_API}/sandboxes/sbx").respond(200, json=_detail(desktop))
    item = {**_detail(desktop), "cursor": "c1"}
    respx.get(f"{_API}/sandboxes/search").respond(
        200, json={"sandboxes": [item], "next_cursor": None, "total": 1, "total_relation": "eq"}
    )
    respx.post(f"{_API}/sandboxes").respond(202, json={"id": "sbx", "status": "pending"})
    reported = operation != "create"
    # When
    async with AsyncDaytona(DaytonaConfig(api_key="key", events=SandboxEventsConfig(enabled=False))) as root:
        match operation:
            case "get":
                sandbox = await root.v2.get("sbx")
            case "refresh":
                sandbox = await root.v2.create(desktop={}, wait_seconds=0)
                assert sandbox.desktop is None
                await sandbox.refresh_data()
            case "list":
                sandbox = (await root.v2.list()).items[0]
            case "search":
                sandbox = (await root.v2.search()).items[0]
            case "create":
                sandbox = await root.v2.create(desktop={}, wait_seconds=0)
            case unreachable:
                assert_never(unreachable)
    # Then
    if environment is None or not reported:
        assert sandbox.desktop is None
        assert "desktop" not in sandbox.to_json()
        return
    expected = environment if environment in ("xfce", "gnome") else "unknown"
    assert sandbox.desktop == DesktopSettings(
        environment=expected,
        raw_environment=environment,
        resolution=DesktopResolution(width=1920, height=1080),
    )
    assert sandbox.to_json()["desktop"] == {
        "environment": expected,
        "rawEnvironment": environment,
        "resolution": {"width": 1920, "height": 1080},
    }
    with pytest.raises(dataclasses.FrozenInstanceError):
        sandbox.desktop.resolution.width = 1  # type: ignore[misc]


def test_generated_detail_model_keeps_desktop() -> None:
    # Given
    wire = Sandbox.from_dict(_detail(_desktop("future-desktop")))
    assert wire is not None
    # When
    sandbox = AsyncSandbox._from_api(wire, None, None)
    # Then
    assert sandbox.desktop is not None
    assert sandbox.desktop.environment == "unknown"
    assert sandbox.desktop.raw_environment == "future-desktop"


@pytest.mark.anyio
@pytest.mark.parametrize(
    "desktop",
    [
        False,
        {},
        {"environment": "gnome"},
        {"environment": 1, "resolution": {"width": 1, "height": 1}},
        {"environment": "xfce", "resolution": {"width": "1280", "height": 720}},
        {"environment": "xfce", "resolution": {"width": -1, "height": 720}},
        {"environment": "xfce", "resolution": {"width": 2147483648, "height": 720}},
        {"environment": "xfce", "resolution": {"width": 1280, "height": 2147483648}},
    ],
)
@respx.mock
async def test_detail_refuses_malformed_desktop(desktop: JsonValue) -> None:
    # Given
    respx.get(f"{_API}/sandboxes/sbx").respond(200, json=_detail(desktop))
    # When / Then
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        with pytest.raises(BadRequestError, match="desktop|environment|width") as caught:
            await root.v2.get("sbx")
    assert caught.value.source == "SDK"


@pytest.mark.anyio
@pytest.mark.parametrize("desktop", [None, {}, {"resolution": {"width": 1600, "height": 900}}])
@respx.mock
async def test_macos_desktop_request(desktop: MacosDesktopConfig | None) -> None:
    route = respx.post(f"{_API}/sandboxes/macos").respond(202, json={"id": "sbx"})
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        await root.v2.create_macos("base-macos", desktop=desktop, wait_seconds=0)
    body = json.loads(route.calls[0].request.content)
    assert ("desktop" in body) is (desktop is not None)
    assert body.get("desktop") == desktop


@respx.mock
def test_sync_macos_desktop_request() -> None:
    route = respx.post(f"{_API}/sandboxes/macos").respond(202, json={"id": "sbx"})
    with Daytona(DaytonaConfig(api_key="key")) as root:
        root.v2.create_macos(
            "base-macos", desktop={"resolution": DesktopResolution(width=1920, height=1080)}, wait_seconds=0
        )
    assert json.loads(route.calls[0].request.content)["desktop"] == {
        "resolution": {"width": 1920, "height": 1080}
    }


@pytest.mark.anyio
@pytest.mark.parametrize(
    ("desktop", "message"),
    [
        ({"environment": "xfce"}, "desktop contains unknown fields: environment"),
        ({"resolution": {"width": 1600}}, "desktop.resolution.height must be an integer"),
        ({"resolution": {"width": 0, "height": 900}}, "desktop.resolution.width must be a positive"),
    ],
)
@respx.mock
async def test_macos_rejects_invalid_desktop_before_create(desktop: object, message: str) -> None:
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        with pytest.raises(BadRequestError, match=message):
            await root.v2.create_macos("base-macos", desktop=desktop, wait_seconds=0)  # type: ignore[arg-type]
    assert not respx.calls


@pytest.mark.parametrize("sync", [False, True])
@respx.mock
def test_snapshot_and_fork_creates_take_no_desktop(sync: bool) -> None:
    # Given
    client = Daytona if sync else AsyncDaytona
    root = client(DaytonaConfig(api_key="key"))
    sandbox = lazy_sandbox(root.v2, "sbx")
    # When / Then: Python's explicit signatures reject unsupported keywords.
    with pytest.raises(TypeError, match="desktop"):
        root.v2.create_from_snapshot("snap", desktop={})  # type: ignore[call-arg]
    with pytest.raises(TypeError, match="desktop"):
        sandbox.fork(desktop={})  # type: ignore[call-arg]
    assert not respx.calls
    if sync:
        root.close()  # type: ignore[union-attr]


@respx.mock
def test_sync_create_sends_desktop_and_refresh_reads_it() -> None:
    # Given
    route = respx.post(f"{_API}/sandboxes").respond(202, json={"id": "sbx"})
    respx.get(f"{_API}/sandboxes/sbx").respond(200, json=_detail(_desktop()))
    # When
    with Daytona(DaytonaConfig(api_key="key")) as root:
        sandbox = root.v2.create(desktop={"environment": "gnome"}, wait_seconds=0)
        before = sandbox.desktop
        sandbox.refresh_data()
    # Then
    assert json.loads(route.calls[0].request.content)["desktop"] == {"environment": "gnome"}
    assert before is None
    assert sandbox.desktop is not None
    assert sandbox.desktop.environment == "gnome"


_IMAGE = {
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


@pytest.mark.anyio
@pytest.mark.parametrize("desktop", [{}, {"environment": "gnome"}])
@respx.mock
async def test_build_forwards_desktop_only_to_the_sandbox_create(desktop: DesktopConfig) -> None:
    # Given
    build = respx.post(f"{_API}/images").respond(200, json={"id": "img_built", "status": "pending"})
    respx.get(f"{_API}/images/img_built").respond(200, json=_IMAGE)
    create = respx.post(f"{_API}/sandboxes").respond(202, json={"id": "sbx"})
    # When
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        await root.v2.create_from_build(
            ImageBuilder.from_registry("python:3.12"), desktop=desktop, wait_seconds=0
        )
    # Then
    assert "desktop" not in json.loads(build.calls[0].request.content)
    assert json.loads(create.calls[0].request.content) == {
        "image": "img_built",
        "desktop": desktop,
        "wait_seconds": 0,
    }


@pytest.mark.anyio
@respx.mock
async def test_build_refuses_a_malformed_desktop_before_building() -> None:
    # Given
    build = respx.post(f"{_API}/images").respond(200, json={"id": "img_built", "status": "pending"})
    # When / Then
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        with pytest.raises(BadRequestError, match="desktop contains unknown fields"):
            await root.v2.create_from_build(
                ImageBuilder.from_registry("python:3.12"),
                desktop={"environment": "xfce", "size": "large"},  # type: ignore[typeddict-unknown-key]
                wait_seconds=0,
            )
    assert not build.called


@pytest.mark.anyio
@respx.mock
async def test_build_sends_the_desktop_it_checked_before_building() -> None:
    # Given a desktop the caller changes while the image builds.
    desktop: DesktopConfig = {"environment": "gnome", "resolution": {"width": 1920, "height": 1080}}

    def build(request: httpx.Request) -> httpx.Response:
        desktop["environment"] = "xfce"
        desktop["resolution"]["width"] = -1  # type: ignore[index]
        return httpx.Response(200, json={"id": "img_built", "status": "pending"})

    respx.post(f"{_API}/images").mock(side_effect=build)
    respx.get(f"{_API}/images/img_built").respond(200, json=_IMAGE)
    create = respx.post(f"{_API}/sandboxes").respond(202, json={"id": "sbx"})
    # When
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        await root.v2.create_from_build(
            ImageBuilder.from_registry("python:3.12"), desktop=desktop, wait_seconds=0
        )
    # Then the create sends the value checked before the build.
    assert json.loads(create.calls[0].request.content)["desktop"] == {
        "environment": "gnome",
        "resolution": {"width": 1920, "height": 1080},
    }


@pytest.mark.anyio
@respx.mock
async def test_create_accepts_none_members_as_typed() -> None:
    # Given members typed Optional, as the docs say None omits them.
    route = respx.post(f"{_API}/sandboxes").respond(202, json={"id": "sbx"})
    desktop: DesktopConfig = {"environment": None, "resolution": None}
    # When
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        await root.v2.create(desktop=desktop, wait_seconds=0)
    # Then
    assert json.loads(route.calls[0].request.content)["desktop"] == {}


_OUT_OF_RANGE = {"environment": "xfce", "resolution": {"width": 2147483648, "height": 720}}


@pytest.mark.anyio
@respx.mock
async def test_fork_keeps_its_handle_when_the_detail_desktop_is_out_of_range() -> None:
    # Given an accepted fork whose detail breaks the contract in its desktop.
    respx.get(f"{_API}/sandboxes/src").respond(200, json={**_detail(None), "id": "src"})
    fork = respx.post(f"{_API}/sandboxes/src/fork").respond(
        202, json={"id": "forked", "status": "running", "forked_from": "src"}
    )
    detail = respx.get(f"{_API}/sandboxes/forked").respond(
        200, json={**_detail(_OUT_OF_RANGE), "id": "forked"}
    )
    # When
    async with AsyncDaytona(DaytonaConfig(api_key="key", events=SandboxEventsConfig(enabled=False))) as root:
        source = await root.v2.get("src")
        forked = await source.fork(wait_seconds=5)
    # Then the fork exists, so the caller gets its handle: a failed read never
    # costs it (a retry would create a second fork).
    assert fork.call_count == 1
    assert detail.called
    assert forked.id == "forked"
    assert forked.desktop is None


@pytest.mark.anyio
@respx.mock
async def test_list_keeps_an_item_whose_toolbox_lookup_has_an_out_of_range_desktop() -> None:
    # Given a list item without a toolbox URL, whose detail breaks the contract.
    item = {**_detail(None), "cursor": "c1"}
    del item["toolbox_proxy_url"]
    respx.get(f"{_API}/sandboxes/search").respond(
        200, json={"sandboxes": [item], "next_cursor": None, "total": 1, "total_relation": "eq"}
    )
    detail = respx.get(f"{_API}/sandboxes/sbx").respond(200, json=_detail(_OUT_OF_RANGE))
    # When
    async with AsyncDaytona(DaytonaConfig(api_key="key", events=SandboxEventsConfig(enabled=False))) as root:
        page = await root.v2.list()
    # Then the detail was read, and the page stands with the list item, as for
    # any unreadable detail.
    assert detail.call_count == 1
    assert [sandbox.id for sandbox in page.items] == ["sbx"]
    assert page.items[0].desktop is None


@pytest.mark.anyio
@pytest.mark.parametrize("carried", [False, True])
@respx.mock
async def test_a_batched_wait_read_keeps_a_known_desktop(carried: bool) -> None:
    # Given a handle that knows its desktop, and a wait read in batches whose
    # item omits it, as batch-wait snapshots do (or carries it).
    respx.get(f"{_API}/sandboxes/sbx").respond(200, json={**_detail(_desktop()), "status": "starting"})
    item = {**_detail(_desktop("xfce") if carried else None), "status": "running"}
    batch = respx.get(f"{_API}/sandboxes/batch-wait").respond(200, json={"sandboxes": [item]})
    # When
    async with AsyncDaytona(DaytonaConfig(api_key="key", events=SandboxEventsConfig(enabled=False))) as root:
        sandbox = await root.v2.get("sbx")
        await sandbox.wait(until="started", timeout=5)
    # Then an omitted desktop keeps the handle's; a carried one replaces it.
    assert batch.called
    assert sandbox.desktop is not None
    assert sandbox.desktop.environment == ("xfce" if carried else "gnome")


@pytest.mark.anyio
@respx.mock
async def test_create_accepts_a_read_back_resolution_and_any_mapping() -> None:
    # Given the resolution a sandbox reports, inside a read-only mapping.
    route = respx.post(f"{_API}/sandboxes").respond(202, json={"id": "sbx"})
    resolution = DesktopResolution(width=1920, height=1080)
    desktop = MappingProxyType({"environment": "gnome", "resolution": resolution})
    # When
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        await root.v2.create(desktop=desktop, wait_seconds=0)  # type: ignore[arg-type]
        await root.v2.create(desktop={"resolution": resolution}, wait_seconds=0)
    # Then both are sent as plain JSON objects.
    assert json.loads(route.calls[0].request.content)["desktop"] == {
        "environment": "gnome",
        "resolution": {"width": 1920, "height": 1080},
    }
    assert json.loads(route.calls[1].request.content)["desktop"] == {
        "resolution": {"width": 1920, "height": 1080}
    }


@pytest.mark.anyio
@respx.mock
async def test_create_accepts_a_computer_use_resolution() -> None:
    # Given a resolution typed with the computer-use vocabulary.
    route = respx.post(f"{_API}/sandboxes").respond(202, json={"id": "sbx"})
    desktop: DesktopConfig = {"resolution": ComputerUseResolution(width=1920, height=1080)}
    # When creating with it.
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        await root.v2.create(desktop=desktop, wait_seconds=0)
    # Then it is sent as the desktop resolution.
    assert json.loads(route.calls[0].request.content)["desktop"] == {
        "resolution": {"width": 1920, "height": 1080}
    }


@pytest.mark.anyio
@respx.mock
async def test_create_refuses_a_read_back_resolution_as_the_whole_desktop() -> None:
    # Given a server that must not be reached.
    route = respx.post(f"{_API}/sandboxes").respond(202, json={"id": "sbx"})
    # When / Then: only the resolution member takes a DesktopResolution.
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        with pytest.raises(BadRequestError, match="desktop must be an object"):
            await root.v2.create(desktop=DesktopResolution(width=1920, height=1080), wait_seconds=0)  # type: ignore[arg-type]
    assert not route.called


@pytest.mark.anyio
@pytest.mark.parametrize("operation", ["list", "search"])
@respx.mock
async def test_a_page_whose_item_carries_a_malformed_desktop_is_refused(operation: str) -> None:
    # Given a page item (with a toolbox URL, so no detail is read) whose desktop
    # breaks the contract.
    item = {**_detail({"environment": "xfce"}), "cursor": "c1"}
    respx.get(f"{_API}/sandboxes/search").respond(
        200, json={"sandboxes": [item], "next_cursor": None, "total": 1, "total_relation": "eq"}
    )
    # When / Then the page is refused, as for any malformed item.
    async with AsyncDaytona(DaytonaConfig(api_key="key", events=SandboxEventsConfig(enabled=False))) as root:
        with pytest.raises(BadRequestError) as caught:
            await (root.v2.list() if operation == "list" else root.v2.search())
    assert caught.value.source == "SDK"


@pytest.mark.anyio
@respx.mock
async def test_a_list_item_keeps_its_desktop_when_the_toolbox_lookup_omits_it() -> None:
    # Given a list item that reports its desktop but no toolbox URL, and a
    # detail that omits the desktop.
    item = {**_detail(_desktop()), "cursor": "c1"}
    del item["toolbox_proxy_url"]
    respx.get(f"{_API}/sandboxes/search").respond(
        200, json={"sandboxes": [item], "next_cursor": None, "total": 1, "total_relation": "eq"}
    )
    detail = respx.get(f"{_API}/sandboxes/sbx").respond(200, json=_detail(None))
    # When
    async with AsyncDaytona(DaytonaConfig(api_key="key", events=SandboxEventsConfig(enabled=False))) as root:
        page = await root.v2.list()
    # Then the handle takes the detail's toolbox and keeps the item's desktop.
    assert detail.call_count == 1
    assert page.items[0].desktop is not None
    assert page.items[0].desktop.environment == "gnome"
