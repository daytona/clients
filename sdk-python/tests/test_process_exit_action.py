# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

from datetime import datetime, timezone
from typing import Literal

import httpx
import pytest
import respx
from _handles import lazy_sandbox

from daytona.v2 import BadRequestError, PreconditionFailedError, PreconditionRequiredError, ProcessExitAction
from daytona.v2.daytona import AsyncDaytona
from daytona.v2.types import DaytonaConfig, JsonObject

pytestmark = pytest.mark.anyio
URL = "http://api.invalid/sandboxes/sbx/process-exit-action"


@pytest.mark.parametrize(("delay", "wire"), [(0, {}), (86400, {"delay_seconds": 86400})])
@respx.mock
async def test_arm_process_exit_action(delay: int, wire: JsonObject) -> None:
    route = respx.post(URL, json={"pid": 42, "action": "stop", **wire}).mock(
        return_value=httpx.Response(
            201,
            headers={"ETag": '"action-1"'},
            json={
                "id": "action-1",
                "pid": 42,
                "action": "stop",
                "delay_seconds": delay,
                "status": "armed",
                "created_at": "2026-01-01T00:00:00Z",
                "future_field": True,
            },
        )
    )
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as client:
        result = await lazy_sandbox(client, "sbx").create_process_exit_action(
            pid=42, action="stop", delay_seconds=delay
        )
    assert route.call_count == 1
    assert result == ProcessExitAction(
        id="action-1",
        pid=42,
        action="stop",
        raw_action="stop",
        delay_seconds=delay,
        status="armed",
        raw_status="armed",
        created_at=datetime(2026, 1, 1, tzinfo=timezone.utc),
    )


@pytest.mark.parametrize(
    "fields", [{}, {"id": None, "pid": None, "action": None, "delay_seconds": None, "created_at": None}]
)
@respx.mock
async def test_read_unset_action_without_etag(fields: JsonObject) -> None:
    respx.get(URL).respond(200, json={"status": "unset", **fields})
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as client:
        result = await lazy_sandbox(client, "sbx").get_process_exit_action()
    assert result == ProcessExitAction(status="unset", raw_status="unset")


@respx.mock
async def test_read_preserves_future_enum_values() -> None:
    respx.get(URL).respond(200, json={"status": "future-status", "action": "future-action"})
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as client:
        result = await lazy_sandbox(client, "sbx").get_process_exit_action()
    assert result == ProcessExitAction(
        status="unknown", raw_status="future-status", action="unknown", raw_action="future-action"
    )


@pytest.mark.parametrize(
    "payload",
    [
        {},
        {"status": 12},
        {"status": "armed", "pid": True},
        {"status": "armed", "created_at": "2026-01-01"},
        {"status": "armed", "delay_seconds": -1},
    ],
)
@respx.mock
async def test_read_rejects_malformed_response(payload: JsonObject) -> None:
    respx.get(URL).respond(200, json=payload)
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as client:
        with pytest.raises(BadRequestError) as exc:
            await lazy_sandbox(client, "sbx").get_process_exit_action()
    assert exc.value.source == "SDK"


@respx.mock
async def test_cancel_sends_if_match_verbatim() -> None:
    route = respx.delete(URL, headers={"If-Match": '"action-1"'}).respond(204)
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as client:
        assert await lazy_sandbox(client, "sbx").cancel_process_exit_action(if_match='"action-1"') is None
    assert route.calls.last.request.content == b""


@pytest.mark.parametrize(
    ("status", "code", "error"),
    [
        (412, "STALE_PROCESS_EXIT_ACTION", PreconditionFailedError),
        (428, "IF_MATCH_REQUIRED", PreconditionRequiredError),
    ],
)
@respx.mock
async def test_cancel_preserves_api_precondition_error(
    status: int, code: str, error: type[PreconditionFailedError] | type[PreconditionRequiredError]
) -> None:
    route = respx.delete(URL).respond(
        status, json={"code": code, "source": "DAYTONA_API", "message": "refused"}
    )
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as client:
        with pytest.raises(error) as exc:
            await lazy_sandbox(client, "sbx").cancel_process_exit_action(if_match="action-1")
    assert (exc.value.status_code, exc.value.code, exc.value.source) == (status, code, "DAYTONA_API")
    assert route.call_count == 1


@pytest.mark.parametrize(
    ("pid", "action", "delay"), [(2**31, "stop", 0), (42, "restart", 0), (42, "stop", 86401)]
)
@respx.mock
async def test_arm_rejects_invalid_options_before_io(
    pid: int, action: Literal["delete", "stop", "pause"], delay: int
) -> None:
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as client:
        with pytest.raises(BadRequestError) as exc:
            await lazy_sandbox(client, "sbx").create_process_exit_action(
                pid=pid, action=action, delay_seconds=delay
            )
    assert exc.value.source == "SDK"
    assert not respx.calls
