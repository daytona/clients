# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Windows creation: POST /sandboxes/windows and the windows sandbox class."""

import json
from typing import Any

import httpx
import pytest
import respx

from daytona import AsyncDaytona, Daytona, DaytonaConfig
from daytona.v2 import (
    BadRequestError,
    FeatureNotEnabledError,
    ImageBuilder,
    LifecyclePolicyOptions,
    PortMapping,
    Resources,
)

BASE = "https://api.invalid"
CREATED = {"id": "sbx", "status": "running", "wait_cap_seconds": 3}


@pytest.fixture(autouse=True)
def _api_url(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("DAYTONA_V2_API_URL", BASE)
    monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "0")


def _body(route: respx.Route) -> dict[str, Any]:
    return json.loads(route.calls[0].request.content)


@pytest.mark.anyio
@respx.mock
async def test_create_windows_sends_every_option() -> None:
    route = respx.post(f"{BASE}/sandboxes/windows").mock(return_value=httpx.Response(202, json=CREATED))
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        sandbox = await root.v2.create_windows(
            "img_win",
            name="desk",
            env={"MODE": "test"},
            labels={"team": "qa"},
            resources=Resources(
                cpu=2, cpu_max=4, memory_mib=8192, memory_max_mib=16384, disk_mib=65536, disk_max_mib=131072
            ),
            ports=[PortMapping(port=8080)],
            secrets=["API_TOKEN"],
            spot=True,
            persistent=True,
            lifecycle_policy=LifecyclePolicyOptions(timeout_seconds=3600, on_timeout="pause"),
            network_policy=None,
            region="win-region",
            create_timeout_seconds=1800,
        )
    assert _body(route) == {
        "image": "img_win",
        "name": "desk",
        "env": {"MODE": "test"},
        "labels": {"team": "qa", "name": "desk"},
        "cpu": 2,
        "cores_max": 4,
        "memory_mib": 8192,
        "memory_max_mib": 16384,
        "disk_mib": 65536,
        "disk_max_mib": 131072,
        "ports": [{"port": 8080, "proto": "tcp"}],
        "secrets": ["API_TOKEN"],
        "spot": True,
        "persistent": True,
        "lifecycle_policy": {"timeout_seconds": 3600, "on_timeout": "pause"},
        "network_policy": None,
        "region_id": "win-region",
        "wait_seconds": 60,
        "create_timeout_seconds": 1800,
    }
    assert route.calls[0].request.headers["x-daytona-region"] == "win-region"
    assert route.calls[0].request.headers["idempotency-key"] == "name:desk"
    assert (sandbox.sandbox_class, sandbox.raw_sandbox_class) == ("windows", "windows")
    assert sandbox.persistent is True


@respx.mock
def test_sync_create_windows_sends_only_what_was_given() -> None:
    route = respx.post(f"{BASE}/sandboxes/windows").mock(return_value=httpx.Response(202, json=CREATED))
    with Daytona(DaytonaConfig(api_key="key")) as root:
        assert root.v2.create_windows("win2025").sandbox_class == "windows"
    assert _body(route) == {"image": "win2025", "wait_seconds": 60}


@pytest.mark.anyio
@respx.mock
async def test_create_windows_without_access_raises_feature_not_enabled() -> None:
    respx.post(f"{BASE}/sandboxes/windows").mock(
        return_value=httpx.Response(
            403, json={"code": "FEATURE_NOT_ENABLED", "source": "DAYTONA_API", "message": "nope"}
        )
    )
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        with pytest.raises(FeatureNotEnabledError):
            await root.v2.create_windows("win2025")


@pytest.mark.anyio
@pytest.mark.parametrize(
    ("kwargs", "message"),
    [
        ({"lifecycle_policy": {"timeout_seconds": 60, "on_timeout": "stop"}}, "on_timeout=stop"),
        ({"lifecycle_policy": {"timeout_seconds": 60, "on_timeout": "pause"}}, "on_timeout=pause"),
        ({"persistent": True, "lifecycle_policy": {"wake_on_request": True}}, "wake_on_request"),
        ({"resources": Resources(cpu_max=1.25)}, "multiple of 0.5"),
    ],
)
async def test_create_windows_refuses_bad_options_before_any_request(
    kwargs: dict[str, Any], message: str
) -> None:
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        with pytest.raises(BadRequestError, match=message):
            await root.v2.create_windows("win2025", **kwargs)


@pytest.mark.anyio
async def test_create_windows_does_not_build_an_image() -> None:
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        with pytest.raises(BadRequestError, match="create_windows.*Windows sandboxes boot registered"):
            await root.v2.create_windows(ImageBuilder.from_dockerfile("FROM scratch"))  # type: ignore[arg-type]


@pytest.mark.anyio
@respx.mock
async def test_search_filters_by_the_windows_class() -> None:
    route = respx.get(f"{BASE}/sandboxes/search").mock(
        return_value=httpx.Response(
            200, json={"sandboxes": [], "next_cursor": None, "total": 0, "total_relation": "eq"}
        )
    )
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        await root.v2.search(sandbox_class="windows")
    assert route.calls[0].request.url.params["class"] == "windows"
