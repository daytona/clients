# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""GPU creation: POST /sandboxes/gpu, GpuType, and the gpu_count / gpu_type fields."""

import json
from typing import Any, Optional, Union

import httpx
import pytest
import respx

from daytona import AsyncDaytona, Daytona, DaytonaConfig
from daytona.v2 import (
    BadRequestError,
    FeatureNotEnabledError,
    GpuType,
    GpuTypeV2,
    Resources,
    ServiceUnavailableError,
)

BASE = "https://api.invalid"
CREATED = {"id": "sbx", "status": "running", "wait_cap_seconds": 3}


# A DGX Spark (GB10) sandbox as the API reports it: class linux, one GPU of type
# gb10.
SPARK_DETAIL = {
    "id": "sbx",
    "name": "sbx",
    "class": "linux",
    "status": "running",
    "region_id": "spark-region",
    "cpu": 4,
    "cores_max": 8,
    "memory_mib": 16384,
    "disk_mib": 51200,
    "port_map": [],
    "gpu_count": 1,
    "gpu_type": "gb10",
    "toolbox_proxy_url": "https://proxy.invalid/sandboxes",
}


@pytest.fixture(autouse=True)
def _api_url(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("DAYTONA_V2_API_URL", BASE)
    monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "0")


def _body(route: respx.Route) -> dict[str, Any]:
    return json.loads(route.calls[0].request.content)


@pytest.mark.anyio
@respx.mock
async def test_create_gpu_posts_the_gpu_route_with_one_gpu_by_default() -> None:
    route = respx.post(f"{BASE}/sandboxes/gpu").mock(return_value=httpx.Response(202, json=CREATED))
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        sandbox = await root.v2.create_gpu("img_abc", region="gpu-region")
    assert _body(route) == {"image": "img_abc", "region_id": "gpu-region", "gpu": 1, "wait_seconds": 60}
    assert route.calls[0].request.headers["x-daytona-region"] == "gpu-region"
    # The class depends on the type the API picked: unknown until a read reports it.
    assert (sandbox.sandbox_class, sandbox.raw_sandbox_class) == (None, None)
    assert (sandbox.gpu_count, sandbox.gpu_type) == (None, None)
    # Never persistent, which the request fixes (its body has no such field).
    assert sandbox.persistent is False


@pytest.mark.anyio
@respx.mock
@pytest.mark.parametrize(
    ("gpu_type", "wire"),
    [
        (GpuType.GB10, "gb10"),
        ("gb10", "gb10"),
        # Open: a type this SDK does not list is sent unchanged.
        ("future-gpu", "future-gpu"),
        ([GpuType.GB10, "h100"], ["gb10", "h100"]),
        (("h100", "gb10"), ["h100", "gb10"]),
    ],
)
async def test_create_gpu_sends_gpu_count_and_type(
    gpu_type: Union[GpuType, str, list[Union[GpuType, str]]], wire: Union[str, list[str]]
) -> None:
    route = respx.post(f"{BASE}/sandboxes/gpu").mock(return_value=httpx.Response(202, json=CREATED))
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        await root.v2.create_gpu("img_abc", gpu_type=gpu_type, gpu_count=2)
    raw = route.calls[0].request.content
    body = _body(route)
    assert (body["gpu"], body["gpu_type"]) == (2, wire)
    assert b"GpuType" not in raw  # the slug, never the enum's repr


@pytest.mark.anyio
@respx.mock
@pytest.mark.parametrize("kwargs", [{"gpu_count": 0}, {"gpu_count": 9}, {"gpu_type": []}, {"gpu_type": ""}])
async def test_create_gpu_leaves_counts_and_types_to_the_api(kwargs: dict[str, Any]) -> None:
    # No client-side GPU rules: the API owns them and its 400 explains them.
    route = respx.post(f"{BASE}/sandboxes/gpu").mock(
        return_value=httpx.Response(
            400, json={"code": "BAD_REQUEST", "message": "unknown gpu_type; valid types: gb10"}
        )
    )
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        with pytest.raises(BadRequestError, match="valid types: gb10"):
            await root.v2.create_gpu("img_abc", **kwargs)
    assert route.call_count == 1


@pytest.mark.anyio
@respx.mock
@pytest.mark.parametrize(
    ("status", "code", "error"),
    [
        (403, "FEATURE_NOT_ENABLED", FeatureNotEnabledError),
        (503, "SERVICE_UNAVAILABLE", ServiceUnavailableError),
    ],
)
async def test_create_gpu_raises_the_typed_api_errors(status: int, code: str, error: type[Exception]) -> None:
    respx.post(f"{BASE}/sandboxes/gpu").mock(
        return_value=httpx.Response(status, json={"code": code, "source": "DAYTONA_API", "message": "nope"})
    )
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        with pytest.raises(error):
            await root.v2.create_gpu("img_abc", gpu_type=GpuType.GB10, wait_seconds=0)


def test_gpu_type_is_an_open_str_enum() -> None:
    assert GpuType.GB10 == "gb10"
    assert str(GpuType.GB10) == "gb10"
    assert GpuType.H100 == "h100"
    assert GpuType.RTX_PRO_6000 == "rtx-pro-6000"
    assert GpuType.T4 == "t4"
    assert {member.value for member in GpuType} == {"gb10", "h100", "rtx-pro-6000", "t4"}
    assert GpuTypeV2 is GpuType


def test_gpu_type_lists_the_contract_types() -> None:
    # The named members are the contract's GpuType values, no more, no fewer.
    from daytona.v2._gen.api import GpuType as WireGpuType

    wire = {member.value for member in WireGpuType if member.name != "UNKNOWN_DEFAULT_OPEN_API"}
    assert {member.value for member in GpuType} == wire


@pytest.mark.anyio
@respx.mock
async def test_create_gpu_sends_linux_sizing_and_never_linux_only_fields() -> None:
    route = respx.post(f"{BASE}/sandboxes/gpu").mock(return_value=httpx.Response(202, json=CREATED))
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        await root.v2.create_gpu(
            "img_abc",
            resources=Resources(cpu=4, cpu_max=8, memory_mib=16384, disk_mib=51200),
            user="root",
            network_policy={"block_all": True},
        )
    body = _body(route)
    assert (body["cpu"], body["cores_max"], body["memory_mib"], body["disk_mib"]) == (4, 8, 16384, 51200)
    assert body["user"] == "root"
    assert body["network_policy"] == {"block_all": True}
    # CreateGpuSandboxRequest is closed (additionalProperties: false).
    assert not {"persistent", "spot", "cpu_arch", "cpu_type", "desktop"} & set(body)


@pytest.mark.anyio
@respx.mock
@pytest.mark.parametrize(
    ("kwargs", "message"),
    [
        ({"gpu_count": True}, "gpu_count must be an integer"),
        ({"gpu_count": 1.0}, "gpu_count must be an integer"),
        ({"gpu_count": None}, "gpu_count must be an integer"),
        ({"gpu_type": 10}, "gpu_type must be a string or a list of strings"),
        ({"gpu_type": ["gb10", 10]}, "gpu_type must be a string or a list of strings"),
        ({"gpu_type": "gb\ud80010"}, "gpu_type entries must not contain a lone surrogate"),
        ({"gpu_type": ["gb10", "h\udc00100"]}, "gpu_type entries must not contain a lone surrogate"),
        ({"lifecycle_policy": {"on_timeout": "stop"}}, "lifecycle_policy.on_timeout=stop"),
        ({"lifecycle_policy": {"on_timeout": "pause"}}, "lifecycle_policy.on_timeout=pause"),
    ],
)
async def test_create_gpu_refuses_invalid_input_before_any_request(
    kwargs: dict[str, Any], message: str
) -> None:
    route = respx.post(f"{BASE}/sandboxes/gpu")
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        with pytest.raises(BadRequestError, match=message):
            await root.v2.create_gpu("img_abc", **kwargs)
    assert route.call_count == 0


@pytest.mark.anyio
@respx.mock
async def test_gpu_sandbox_detail_reports_class_and_gpu_count() -> None:
    detail = {
        "id": "sbx",
        "name": "sbx",
        "class": "gpu",
        "status": "running",
        "region_id": "gpu-region",
        "cpu": 4,
        "cores_max": 8,
        "memory_mib": 16384,
        "disk_mib": 51200,
        "port_map": [],
        "gpu_count": 1,
    }
    respx.get(f"{BASE}/sandboxes/sbx").mock(return_value=httpx.Response(200, json=detail))
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        sandbox = await root.v2.get("sbx")
    assert (sandbox.sandbox_class, sandbox.gpu_count) == ("gpu", 1)


GPU_DETAIL = {
    "id": "sbx",
    "name": "sbx",
    "class": "gpu",
    "status": "running",
    "region_id": "gpu-region",
    "cpu": 4,
    "cores_max": 8,
    "memory_mib": 16384,
    "disk_mib": 51200,
    "port_map": [],
    "gpu_count": 1,
    "gpu_type": "h100",
    "toolbox_proxy_url": "https://proxy.invalid/sandboxes",
}


@pytest.mark.anyio
@respx.mock
@pytest.mark.parametrize(
    ("fields", "expected"),
    [
        ({"gpu_type": "h100"}, "h100"),
        ({"gpu_type": "gb10"}, "gb10"),
        # Open: a type this SDK does not list is kept as reported.
        ({"gpu_type": "future-gpu"}, "future-gpu"),
        # Absent: no GPUs, or a GPU sandbox not placed on a machine yet.
        ({"gpu_type": None}, None),
        ({}, None),
        # An empty type names no type.
        ({"gpu_type": ""}, None),
    ],
)
async def test_a_sandbox_read_reports_its_gpu_type(fields: dict[str, Any], expected: Optional[str]) -> None:
    detail = {key: value for key, value in GPU_DETAIL.items() if key != "gpu_type"}
    detail.update({key: value for key, value in fields.items() if value is not None})
    respx.get(f"{BASE}/sandboxes/sbx").mock(return_value=httpx.Response(200, json=detail))
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        sandbox = await root.v2.get("sbx")
    assert sandbox.gpu_type == expected
    assert sandbox.to_json().get("gpuType") == expected


@pytest.mark.anyio
@respx.mock
async def test_the_gpu_type_compares_with_gpu_type_members() -> None:
    respx.get(f"{BASE}/sandboxes/sbx").mock(return_value=httpx.Response(200, json=SPARK_DETAIL))
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        sandbox = await root.v2.get("sbx")
    assert sandbox.gpu_type == GpuType.GB10
    assert type(sandbox.gpu_type) is str


@pytest.mark.anyio
@respx.mock
@pytest.mark.parametrize("value", [10, True, ["h100"], {"type": "h100"}])
async def test_a_gpu_type_that_is_not_a_string_is_a_malformed_response(value: object) -> None:
    respx.get(f"{BASE}/sandboxes/sbx").mock(
        return_value=httpx.Response(200, json={**GPU_DETAIL, "gpu_type": value})
    )
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        with pytest.raises(BadRequestError) as raised:
            await root.v2.get("sbx")
    assert (raised.value.code, raised.value.source) == ("BAD_REQUEST", "SDK")


@pytest.mark.anyio
@respx.mock
async def test_list_and_search_items_report_their_gpu_type() -> None:
    # list() reads the search route too.
    items = [
        {**GPU_DETAIL, "id": "sbx-h100"},
        {**SPARK_DETAIL, "id": "sbx-spark"},
        {
            **{key: value for key, value in GPU_DETAIL.items() if key not in ("gpu_type", "gpu_count")},
            "class": "linux",
            "id": "sbx-cpu",
        },
    ]
    respx.get(f"{BASE}/sandboxes/search").mock(
        return_value=httpx.Response(
            200, json={"sandboxes": items, "next_cursor": None, "total": 3, "total_relation": "eq"}
        )
    )
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        listed = await root.v2.list()
        found = await root.v2.search(sandbox_class="gpu")
    for page in (listed, found):
        assert [(item.id, item.gpu_type) for item in page.items] == [
            ("sbx-h100", "h100"),
            ("sbx-spark", "gb10"),
            ("sbx-cpu", None),
        ]


@pytest.mark.anyio
@respx.mock
@pytest.mark.parametrize(
    ("carried", "expected"),
    [
        ({"gpu_type": "gb10"}, "gb10"),
        # Omitted or null: batch-wait items leave it out; the handle keeps its own.
        ({}, "h100"),
        ({"gpu_type": None}, "h100"),
        # Carried empty: no type, which clears the handle's.
        ({"gpu_type": ""}, None),
    ],
)
async def test_a_batched_wait_read_takes_the_gpu_type_it_carries(
    carried: dict[str, Any], expected: Optional[str]
) -> None:
    item = {key: value for key, value in GPU_DETAIL.items() if key not in ("gpu_type", "toolbox_proxy_url")}
    item.update(carried)
    respx.get(f"{BASE}/sandboxes/sbx").mock(
        return_value=httpx.Response(200, json={**GPU_DETAIL, "status": "starting"})
    )
    respx.get(f"{BASE}/sandboxes/batch-wait").mock(
        return_value=httpx.Response(200, json={"sandboxes": [item]})
    )
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        sandbox = await root.v2.get("sbx")
        assert sandbox.gpu_type == "h100"
        await sandbox.wait(timeout=5)
    assert sandbox.state == "started"
    assert sandbox.gpu_type == expected


@respx.mock
def test_the_sync_handle_reports_the_gpu_type() -> None:
    respx.get(f"{BASE}/sandboxes/sbx").mock(return_value=httpx.Response(200, json=GPU_DETAIL))
    with Daytona(DaytonaConfig(api_key="key")) as root:
        sandbox = root.v2.get("sbx")
    assert (sandbox.gpu_count, sandbox.gpu_type) == (1, "h100")


@pytest.mark.anyio
@respx.mock
async def test_search_accepts_the_gpu_class() -> None:
    route = respx.get(f"{BASE}/sandboxes/search").mock(
        return_value=httpx.Response(
            200, json={"sandboxes": [], "next_cursor": None, "total": 0, "total_relation": "eq"}
        )
    )
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        await root.v2.search(sandbox_class="gpu")
    assert route.calls[0].request.url.params["class"] == "gpu"


@respx.mock
def test_sync_create_gpu_forwards_to_the_async_client() -> None:
    route = respx.post(f"{BASE}/sandboxes/gpu").mock(return_value=httpx.Response(202, json=CREATED))
    with Daytona(DaytonaConfig(api_key="key")) as root:
        sandbox = root.v2.create_gpu("img_abc", gpu_type=GpuType.GB10, gpu_count=1)
    assert _body(route)["gpu_type"] == "gb10"
    assert sandbox.sandbox_class is None


@pytest.mark.anyio
@respx.mock
@pytest.mark.parametrize("refresh_first", [False, True])
async def test_a_gb10_create_takes_its_class_from_the_first_read(refresh_first: bool) -> None:
    # No class is assumed at create: fork() reads the source first, so it
    # behaves the same before and after refresh_data().
    respx.post(f"{BASE}/sandboxes/gpu").mock(return_value=httpx.Response(202, json=CREATED))
    respx.get(f"{BASE}/sandboxes/sbx").mock(return_value=httpx.Response(200, json=SPARK_DETAIL))
    fork_route = respx.post(f"{BASE}/sandboxes/sbx/fork").mock(
        return_value=httpx.Response(
            202,
            json={
                "id": "sbx-fork",
                "status": "running",
                "forked_from": "sbx",
                "toolbox_proxy_url": "https://proxy.invalid/sandboxes",
            },
        )
    )
    respx.get(f"{BASE}/sandboxes/sbx-fork").mock(
        return_value=httpx.Response(200, json={**SPARK_DETAIL, "id": "sbx-fork", "forked_from": "sbx"})
    )
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        sandbox = await root.v2.create_gpu("img_abc", gpu_type=GpuType.GB10, wait_seconds=0)
        assert sandbox.sandbox_class is None
        if refresh_first:
            await sandbox.refresh_data()
            assert (sandbox.sandbox_class, sandbox.gpu_count, sandbox.gpu_type) == ("linux", 1, "gb10")
        forked = await sandbox.fork(wait_seconds=5)
    assert fork_route.call_count == 1
    assert (sandbox.sandbox_class, sandbox.gpu_count, sandbox.gpu_type) == ("linux", 1, "gb10")
    assert forked.id == "sbx-fork"


@pytest.mark.anyio
@respx.mock
@pytest.mark.parametrize("count", [2**31, -(2**31) - 1, 2**32 + 1])
async def test_a_gpu_count_outside_int32_is_a_malformed_response(count: int) -> None:
    respx.get(f"{BASE}/sandboxes/sbx").mock(
        return_value=httpx.Response(200, json={**SPARK_DETAIL, "gpu_count": count})
    )
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        with pytest.raises(BadRequestError, match="gpu_count") as raised:
            await root.v2.get("sbx")
    assert (raised.value.code, raised.value.source) == ("BAD_REQUEST", "SDK")


@pytest.mark.anyio
@respx.mock
@pytest.mark.parametrize("count", [2**31 - 1, -(2**31)])
async def test_a_gpu_count_at_the_int32_bounds_is_accepted(count: int) -> None:
    respx.get(f"{BASE}/sandboxes/sbx").mock(
        return_value=httpx.Response(200, json={**SPARK_DETAIL, "gpu_count": count})
    )
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        sandbox = await root.v2.get("sbx")
    assert sandbox.gpu_count == count


@pytest.mark.anyio
@respx.mock
async def test_a_gpu_create_learns_its_endpoint_for_the_created_id(monkeypatch: pytest.MonkeyPatch) -> None:
    # The regional endpoint a create answers from is learned for the new
    # sandbox's id, never for the route's last segment.
    from daytona.v2.sandbox import AsyncSandbox

    learned: list[tuple[str, Optional[str]]] = []
    monkeypatch.setattr(
        AsyncSandbox, "_learn_endpoint", lambda self, endpoint: learned.append((self.id, endpoint))
    )
    respx.post(f"{BASE}/sandboxes/gpu").mock(
        return_value=httpx.Response(202, json=CREATED, headers={"X-Daytona-Cell": "endpoint-b"})
    )
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        await root.v2.create_gpu("img_abc", wait_seconds=0)
    assert learned == [("sbx", "endpoint-b")]
