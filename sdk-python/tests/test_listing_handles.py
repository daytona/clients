# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Sandbox listing and handle metadata: the search iterator, ``find_by_name``'s
page retry, and the created / updated / started / stopped timestamps on the
handle and its JSON. The TypeScript twin is tests/listing-handles.test.ts."""

from __future__ import annotations

import inspect
import json
from datetime import datetime, timedelta, timezone
from typing import Optional

import httpx
import pytest
import respx

from daytona import AsyncDaytona, Daytona, DaytonaConfig
from daytona.v2 import BadRequestError, InternalServerError, _pages
from daytona.v2._gen.api import Sandbox as SandboxModel
from daytona.v2._gen.api import SandboxListItem as SandboxListItemModel
from daytona.v2._sync.daytona import Daytona as _SyncV2
from daytona.v2.daytona import AsyncDaytona as _AsyncV2
from daytona.v2.errors import DaytonaError

_BASE = "https://api.listing.test"

_TIMESTAMPS = {
    "created_at": "2026-01-02T03:04:05.123456789Z",
    "updated_at": "2026-01-02T04:00:00+01:00",
    "started_at": "2026-01-02T03:05:00Z",
    "stopped_at": "2026-01-01T23:59:59.5Z",
}


@pytest.fixture(autouse=True)
def _env(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("DAYTONA_V2_API_URL", _BASE)
    monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "0")


@pytest.fixture
def sleeps(monkeypatch: pytest.MonkeyPatch) -> list[float]:
    recorded: list[float] = []

    async def record(seconds: float) -> None:
        recorded.append(seconds)

    monkeypatch.setattr(_pages, "_sleep", record)
    return recorded


def _sandbox(sandbox_id: str, status: str = "running", **extra: object) -> dict[str, object]:
    return {
        "class": "linux",
        "cpu": 1,
        "id": sandbox_id,
        "memory_mib": 1024,
        "name": sandbox_id,
        "port_map": [],
        "region_id": "r1",
        "disk_mib": 2048,
        "status": status,
        "cores_max": 1,
        "toolbox_proxy_url": "http://toolbox",
        **extra,
    }


def _page(*sandboxes: dict[str, object], next_cursor: Optional[str] = None) -> httpx.Response:
    return httpx.Response(
        200,
        json={
            "sandboxes": [{**sandbox, "cursor": f"c-{sandbox['id']}"} for sandbox in sandboxes],
            "next_cursor": next_cursor,
            "total": 9,
            "total_relation": "eq",
        },
    )


def _gateway_error(status: int = 502) -> httpx.Response:
    return httpx.Response(status, text="<html>bad gateway</html>", headers={"content-type": "text/html"})


def _client() -> AsyncDaytona:
    return AsyncDaytona(DaytonaConfig(api_key="key"))


def _params(request: httpx.Request) -> dict[str, str]:
    return dict(request.url.params)


# --- search_iter -------------------------------------------------------------


@respx.mock
@pytest.mark.anyio
async def test_search_iter_walks_every_page_with_one_request_per_page_and_the_same_filters(
    sleeps: list[float],
) -> None:
    route = respx.get(f"{_BASE}/sandboxes/search").mock(
        side_effect=[
            _page(_sandbox("a"), _sandbox("b"), next_cursor="p2"),
            _page(_sandbox("c"), next_cursor="p3"),
            _page(_sandbox("d")),
        ]
    )
    labels = {"team": "sdk"}
    async with _client() as root:
        walk = root.v2.search_iter(labels=labels, states="started", sort="name", order="asc", limit=2)
        ids = []
        async for sandbox in walk:
            ids.append(sandbox.id)
            # Changing the caller's dict mid-walk does not change the filter.
            labels["team"] = "other"

    assert ids == ["a", "b", "c", "d"]
    assert len(route.calls) == 3, "one request per page, nothing more"
    sent = [_params(call.request) for call in route.calls]
    assert [params.get("cursor") for params in sent] == [None, "p2", "p3"]
    for params in sent:
        assert json.loads(params["labels"]) == {"team": "sdk"}
        assert (params["sort"], params["order"], params["limit"]) == ("name", "asc", "2")
    assert sleeps == []


@respx.mock
@pytest.mark.anyio
async def test_search_iter_reads_only_the_pages_the_caller_iterates() -> None:
    route = respx.get(f"{_BASE}/sandboxes/search").mock(
        side_effect=[_page(_sandbox("a"), next_cursor="p2"), _page(_sandbox("b"))]
    )
    async with _client() as root:
        async for sandbox in root.v2.search_iter(q="a"):
            assert sandbox.id == "a"
            break

    assert len(route.calls) == 1


@respx.mock
@pytest.mark.anyio
async def test_search_iter_retries_a_transient_page_failure_and_resumes_from_page_cursor(
    sleeps: list[float],
) -> None:
    route = respx.get(f"{_BASE}/sandboxes/search").mock(
        side_effect=[
            _page(_sandbox("a"), next_cursor="p2"),
            _gateway_error(503),
            _page(_sandbox("b"), next_cursor="p3"),
            _gateway_error(),
            _gateway_error(),
            _gateway_error(),
            _page(_sandbox("c")),
        ]
    )
    async with _client() as root:
        seen: list[str] = []
        with pytest.raises(InternalServerError) as raised:
            async for sandbox in root.v2.search_iter(q="x"):
                seen.append(sandbox.id)
        assert raised.value.page_cursor == "p3"
        seen.extend(
            [sandbox.id async for sandbox in root.v2.search_iter(q="x", cursor=raised.value.page_cursor)]
        )

    assert seen == ["a", "b", "c"]
    assert [_params(call.request).get("cursor") for call in route.calls] == [
        None,
        "p2",
        "p2",
        "p3",
        "p3",
        "p3",
        "p3",
    ]
    assert all(_params(call.request)["q"] == "x" for call in route.calls)
    assert len(sleeps) == 3


@respx.mock
@pytest.mark.anyio
async def test_search_iter_ends_on_a_repeated_cursor() -> None:
    route = respx.get(f"{_BASE}/sandboxes/search").mock(
        side_effect=[
            _page(_sandbox("a"), next_cursor="p2"),
            _page(_sandbox("b"), next_cursor="p2"),
        ]
    )
    async with _client() as root:
        assert [sandbox.id async for sandbox in root.v2.search_iter()] == ["a", "b"]
    assert len(route.calls) == 2


@respx.mock
@pytest.mark.anyio
async def test_search_iter_refuses_invalid_filters_before_any_request() -> None:
    route = respx.get(f"{_BASE}/sandboxes/search").mock(return_value=_page())
    async with _client() as root:
        with pytest.raises(BadRequestError, match="limit"):
            [sandbox async for sandbox in root.v2.search_iter(limit=0)]
        with pytest.raises(BadRequestError, match="sort"):
            [sandbox async for sandbox in root.v2.search_iter(sort="nope")]  # type: ignore[arg-type]
        with pytest.raises(BadRequestError, match="cursor"):
            [sandbox async for sandbox in root.v2.search_iter(cursor=5)]  # type: ignore[arg-type]
    assert route.calls.call_count == 0


@respx.mock
def test_the_sync_search_iter_yields_sandbox_handles_across_pages() -> None:
    from daytona.v2._sync.sandbox import Sandbox

    route = respx.get(f"{_BASE}/sandboxes/search").mock(
        side_effect=[_page(_sandbox("a"), next_cursor="p2"), _page(_sandbox("b"))]
    )
    with Daytona(DaytonaConfig(api_key="key")) as root:
        found = list(root.v2.search_iter(name_prefix="a"))

    assert [sandbox.id for sandbox in found] == ["a", "b"]
    assert all(isinstance(sandbox, Sandbox) for sandbox in found)
    assert len(route.calls) == 2


# --- find_by_name page retry ------------------------------------------------


@respx.mock
@pytest.mark.anyio
async def test_find_by_name_retries_a_transient_page_failure(sleeps: list[float]) -> None:
    route = respx.get(f"{_BASE}/sandboxes/search").mock(
        side_effect=[
            _page(_sandbox("a"), _sandbox("gone", "deleted"), next_cursor="p2"),
            _gateway_error(502),
            _page(_sandbox("b")),
        ]
    )
    async with _client() as root:
        found = await root.v2.find_by_name("dup")

    assert [sandbox.id for sandbox in found] == ["a", "b"]
    assert [_params(call.request).get("cursor") for call in route.calls] == [None, "p2", "p2"]
    assert all(json.loads(_params(call.request)["labels"]) == {"name": "dup"} for call in route.calls)
    assert len(sleeps) == 1


@respx.mock
@pytest.mark.anyio
async def test_find_by_name_makes_one_request_per_page_on_success(sleeps: list[float]) -> None:
    route = respx.get(f"{_BASE}/sandboxes/search").mock(
        side_effect=[_page(_sandbox("a"), next_cursor="p2"), _page(_sandbox("b"))]
    )
    async with _client() as root:
        assert [sandbox.id for sandbox in await root.v2.find_by_name("dup")] == ["a", "b"]
    assert len(route.calls) == 2
    assert sleeps == []


@respx.mock
@pytest.mark.anyio
async def test_find_by_name_raises_the_last_failure_after_three_reads(sleeps: list[float]) -> None:
    route = respx.get(f"{_BASE}/sandboxes/search").mock(side_effect=[_gateway_error(504)] * 3)
    async with _client() as root:
        with pytest.raises(DaytonaError) as raised:
            await root.v2.find_by_name("dup")

    assert raised.value.status_code == 504
    assert raised.value.page_cursor is None
    assert len(route.calls) == 3
    assert len(sleeps) == 2


# --- handle timestamps ------------------------------------------------------


def _at(text: str) -> datetime:
    return datetime.fromisoformat(text.replace("Z", "+00:00"))


@respx.mock
@pytest.mark.anyio
async def test_a_read_handle_exposes_its_timestamps_and_writes_them_verbatim() -> None:
    route = respx.get(f"{_BASE}/sandboxes/sbx").mock(
        return_value=httpx.Response(200, json=_sandbox("sbx", **_TIMESTAMPS))
    )
    async with _client() as root:
        sandbox = await root.v2.get("sbx")

    assert sandbox.created_at == datetime(2026, 1, 2, 3, 4, 5, 123456, tzinfo=timezone.utc)
    assert sandbox.updated_at == datetime(2026, 1, 2, 4, 0, tzinfo=timezone(timedelta(hours=1)))
    assert sandbox.started_at == _at("2026-01-02T03:05:00Z")
    assert sandbox.stopped_at == _at("2026-01-01T23:59:59.500000Z")
    for value in (sandbox.created_at, sandbox.updated_at, sandbox.started_at, sandbox.stopped_at):
        assert value is not None and value.tzinfo is not None
    serialized = sandbox.to_json()
    assert {key: serialized.get(key) for key in ("createdAt", "updatedAt", "startedAt", "stoppedAt")} == {
        "createdAt": _TIMESTAMPS["created_at"],
        "updatedAt": _TIMESTAMPS["updated_at"],
        "startedAt": _TIMESTAMPS["started_at"],
        "stoppedAt": _TIMESTAMPS["stopped_at"],
    }
    assert len(route.calls) == 1, "no request beyond the read"


@respx.mock
@pytest.mark.anyio
async def test_absent_or_null_timestamps_are_none_and_left_out_of_the_json() -> None:
    respx.get(f"{_BASE}/sandboxes/sbx").mock(
        return_value=httpx.Response(
            200, json=_sandbox("sbx", created_at="2026-01-02T03:04:05Z", stopped_at=None)
        )
    )
    async with _client() as root:
        sandbox = await root.v2.get("sbx")

    assert (sandbox.updated_at, sandbox.started_at, sandbox.stopped_at) == (None, None, None)
    serialized = sandbox.to_json()
    assert serialized["createdAt"] == "2026-01-02T03:04:05Z"
    assert not {"updatedAt", "startedAt", "stoppedAt"} & serialized.keys()


@respx.mock
@pytest.mark.anyio
async def test_a_create_handle_has_no_timestamps_until_a_read() -> None:
    respx.post(f"{_BASE}/sandboxes").mock(
        return_value=httpx.Response(
            200, json={"id": "sbx", "status": "pending", "toolbox_proxy_url": "http://toolbox", "name": "n"}
        )
    )
    respx.get(f"{_BASE}/sandboxes/sbx").mock(
        return_value=httpx.Response(200, json=_sandbox("sbx", **_TIMESTAMPS))
    )
    async with _client() as root:
        sandbox = await root.v2.create("img_1", wait_seconds=0)
        assert sandbox.created_at is None and "createdAt" not in sandbox.to_json()
        await sandbox.refresh_data()
        assert sandbox.to_json()["createdAt"] == _TIMESTAMPS["created_at"]


@respx.mock
@pytest.mark.anyio
async def test_list_and_search_pages_carry_the_timestamps() -> None:
    respx.get(f"{_BASE}/sandboxes/search").mock(
        side_effect=[_page(_sandbox("a", **_TIMESTAMPS)), _page(_sandbox("b", **_TIMESTAMPS))]
    )
    async with _client() as root:
        listed = (await root.v2.list()).items[0]
        found = (await root.v2.search(q="b")).items[0]
    for sandbox in (listed, found):
        assert sandbox.started_at == _at("2026-01-02T03:05:00Z")
        assert sandbox.to_json()["updatedAt"] == _TIMESTAMPS["updated_at"]


@respx.mock
@pytest.mark.anyio
async def test_a_refresh_replaces_the_timestamps() -> None:
    respx.get(f"{_BASE}/sandboxes/sbx").mock(
        side_effect=[
            httpx.Response(200, json=_sandbox("sbx", "stopped", **_TIMESTAMPS)),
            httpx.Response(
                200,
                json=_sandbox(
                    "sbx", **{**_TIMESTAMPS, "started_at": "2026-02-01T00:00:00Z", "stopped_at": None}
                ),
            ),
        ]
    )
    async with _client() as root:
        sandbox = await root.v2.get("sbx")
        await sandbox.refresh_data()

    assert sandbox.started_at == _at("2026-02-01T00:00:00Z")
    assert sandbox.stopped_at is None
    assert sandbox.to_json()["startedAt"] == "2026-02-01T00:00:00Z"
    assert "stoppedAt" not in sandbox.to_json()


@respx.mock
@pytest.mark.anyio
async def test_a_lifecycle_echo_keeps_the_handle_timestamps_verbatim() -> None:
    respx.get(f"{_BASE}/sandboxes/sbx").mock(
        return_value=httpx.Response(
            200,
            json=_sandbox(
                "sbx",
                **_TIMESTAMPS,
                lifecycle_policy={
                    "idle_expiry_seconds": 60,
                    "last_activity_at": "2026-01-02T03:04:05Z",
                    "wake_on_request": False,
                },
            ),
        )
    )
    respx.post(f"{_BASE}/sandboxes/sbx/reset-idle-timer").mock(
        return_value=httpx.Response(
            200,
            json={
                "id": "sbx",
                "lifecycle_policy": {
                    "idle_expiry_seconds": 60,
                    "last_activity_at": "2026-01-02T03:10:00.25Z",
                    "wake_on_request": False,
                },
            },
        )
    )
    async with _client() as root:
        sandbox = await root.v2.get("sbx")
        await sandbox.reset_idle_timer()

    serialized = sandbox.to_json()
    assert serialized["createdAt"] == _TIMESTAMPS["created_at"]
    assert serialized["stoppedAt"] == _TIMESTAMPS["stopped_at"]
    assert serialized["lifecyclePolicy"].get("lastActivityAt") == "2026-01-02T03:10:00.25Z"


@respx.mock
def test_the_sync_handle_reads_the_timestamps() -> None:
    respx.get(f"{_BASE}/sandboxes/sbx").mock(
        return_value=httpx.Response(200, json=_sandbox("sbx", **_TIMESTAMPS))
    )
    with Daytona(DaytonaConfig(api_key="key")) as root:
        sandbox = root.v2.get("sbx")
        assert sandbox.created_at == datetime(2026, 1, 2, 3, 4, 5, 123456, tzinfo=timezone.utc)
        assert sandbox.stopped_at == _at("2026-01-01T23:59:59.500000Z")
        assert sandbox.to_json()["startedAt"] == _TIMESTAMPS["started_at"]


@pytest.mark.parametrize("client", [_AsyncV2, _SyncV2], ids=["async", "sync"])
def test_search_iter_takes_exactly_the_parameters_search_takes(client: type) -> None:
    # One search contract: a filter added to search() must reach search_iter() too.

    search = inspect.signature(client.search).parameters
    walk = inspect.signature(client.search_iter).parameters
    assert list(walk) == list(search)
    for name, parameter in search.items():
        assert (walk[name].kind, walk[name].default) == (parameter.kind, parameter.default), name
        assert str(walk[name].annotation) == str(parameter.annotation), name


@pytest.mark.parametrize("field", ["created_at", "updated_at", "started_at", "stopped_at"])
@pytest.mark.parametrize("read", ["get", "list", "search"])
@respx.mock
@pytest.mark.anyio
async def test_a_malformed_timestamp_is_refused_naming_its_field(field: str, read: str) -> None:
    # Never read as an absent value: the response breaks the contract.
    bad = _sandbox("sbx", **{field: "yesterday"})
    respx.get(f"{_BASE}/sandboxes/sbx").mock(return_value=httpx.Response(200, json=bad))
    respx.get(f"{_BASE}/sandboxes/search").mock(return_value=_page(bad))
    async with _client() as root:
        with pytest.raises(BadRequestError, match=field) as raised:
            if read == "get":
                await root.v2.get("sbx")
            elif read == "list":
                await root.v2.list()
            else:
                await root.v2.search(q="sbx")
    assert (raised.value.status_code, raised.value.code, raised.value.source) == (400, "BAD_REQUEST", "SDK")


@pytest.mark.parametrize("model", [SandboxModel, SandboxListItemModel], ids=["Sandbox", "SandboxListItem"])
def test_a_handle_from_a_generated_model_keeps_its_timestamps(model: type) -> None:
    # A generated model's to_dict() carries datetime values, not the wire strings.
    from daytona.v2.sandbox import AsyncSandbox

    payload = _sandbox("sbx", **_TIMESTAMPS, cursor="c-sbx")
    sandbox = AsyncSandbox._from_api(model.from_dict(payload), None, None)

    assert sandbox.created_at == datetime(2026, 1, 2, 3, 4, 5, 123456, tzinfo=timezone.utc)
    assert sandbox.updated_at == datetime(2026, 1, 2, 3, 0, tzinfo=timezone.utc)
    assert sandbox.started_at == _at("2026-01-02T03:05:00Z")
    assert sandbox.stopped_at == _at("2026-01-01T23:59:59.500000Z")
    assert {
        key: sandbox.to_json().get(key) for key in ("createdAt", "updatedAt", "startedAt", "stoppedAt")
    } == {
        "createdAt": "2026-01-02T03:04:05.123456Z",
        "updatedAt": "2026-01-02T03:00:00Z",
        "startedAt": "2026-01-02T03:05:00Z",
        "stoppedAt": "2026-01-01T23:59:59.500000Z",
    }
