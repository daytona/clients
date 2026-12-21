# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

from __future__ import annotations

import typing
from datetime import datetime, timezone
from typing import Any

import pytest
from _handles import lazy_sandbox
from network_policy_test_server import FakeApi, PlannedResponse, json_body
from test_core import _config_at

from daytona.v2 import (
    BadRequestError,
    ConflictError,
    DaytonaError,
    NotFoundError,
    NotSupportedForClassError,
    PreconditionFailedError,
    codes,
)
from daytona.v2._gen.api import ProcessExitActionKind as WireKind
from daytona.v2._gen.api import ProcessExitActionStatus as WireStatus
from daytona.v2._process_exit_action import (
    PROCESS_EXIT_ACTION_KINDS,
    PROCESS_EXIT_ACTION_STATUSES,
    ProcessExitAction,
    ProcessExitActionKind,
    ProcessExitActionStatus,
    cancel_process_exit_action,
    create_process_exit_action,
    get_process_exit_action,
)
from daytona.v2._sync import Daytona
from daytona.v2.daytona import AsyncDaytona
from daytona.v2.sandbox import AsyncSandbox

pytestmark = pytest.mark.anyio

ARM_ID = "0123456789abcdef0123456789abcdef"
ARMED: dict[str, Any] = {
    "id": ARM_ID,
    "pid": 4242,
    "action": "delete",
    "delay_seconds": 30,
    "status": "armed",
    "created_at": "2026-12-18T08:00:00Z",
}
UNSET: dict[str, Any] = {
    "id": None,
    "pid": None,
    "action": None,
    "delay_seconds": None,
    "status": "unset",
    "created_at": None,
}


async def test_create_posts_the_process_and_action_and_returns_the_armed_action() -> None:
    with FakeApi([PlannedResponse(201, ARMED, headers={"ETag": f'"{ARM_ID}"'})]) as api:
        client = AsyncDaytona(_config_at(api.url, api_key="key"))
        try:
            armed = await create_process_exit_action(
                lazy_sandbox(client, "sbx"), pid=4242, action="delete", delay_seconds=30
            )
        finally:
            await client.close()

    request = api.requests[0]
    assert (request.method, request.path) == ("POST", "/sandboxes/sbx/process-exit-action")
    assert json_body(request) == {"pid": 4242, "action": "delete", "delay_seconds": 30}
    assert armed == ProcessExitAction(
        status="armed",
        raw_status="armed",
        id=ARM_ID,
        pid=4242,
        action="delete",
        raw_action="delete",
        delay_seconds=30,
        created_at=datetime(2026, 12, 18, 8, 0, tzinfo=timezone.utc),
    )


async def test_get_reads_an_unset_action_with_every_other_field_none() -> None:
    with FakeApi([PlannedResponse(200, UNSET)]) as api:
        client = AsyncDaytona(_config_at(api.url, api_key="key"))
        try:
            current = await get_process_exit_action(lazy_sandbox(client, "sbx"))
        finally:
            await client.close()

    assert (api.requests[0].method, api.requests[0].path) == ("GET", "/sandboxes/sbx/process-exit-action")
    assert current == ProcessExitAction(status="unset", raw_status="unset")


async def test_get_keeps_values_this_release_does_not_know_on_the_raw_fields() -> None:
    newer = {**ARMED, "action": "hibernate", "status": "cooling", "created_at": None}
    with FakeApi([PlannedResponse(200, newer)]) as api:
        client = AsyncDaytona(_config_at(api.url, api_key="key"))
        try:
            current = await get_process_exit_action(lazy_sandbox(client, "sbx"))
        finally:
            await client.close()

    assert (current.action, current.raw_action) == ("unknown", "hibernate")
    assert (current.status, current.raw_status) == ("unknown", "cooling")
    assert current.created_at is None


@pytest.mark.parametrize(
    ("body", "field"),
    [
        ({**ARMED, "status": None}, "status"),
        ({k: v for k, v in ARMED.items() if k != "status"}, "status"),
        ({**ARMED, "pid": "4242"}, "pid"),
        ({**ARMED, "pid": 2**31}, "pid"),
        ({**ARMED, "delay_seconds": -1}, "delay_seconds"),
        ({**ARMED, "created_at": "yesterday"}, "created_at"),
        ({**UNSET, "id": ARM_ID}, "id"),
        ({**UNSET, "pid": 7}, "pid"),
        ({**UNSET, "action": "delete"}, "action"),
    ],
)
async def test_a_response_that_breaks_the_contract_is_a_bad_request(body: dict[str, Any], field: str) -> None:
    with FakeApi([PlannedResponse(200, body)]) as api:
        client = AsyncDaytona(_config_at(api.url, api_key="key"))
        try:
            with pytest.raises(BadRequestError) as exc:
                await get_process_exit_action(lazy_sandbox(client, "sbx"))
        finally:
            await client.close()

    assert exc.value.source == "SDK"
    assert field in str(exc.value)


async def test_cancel_sends_the_action_id_as_if_match_and_reads_no_body() -> None:
    with FakeApi([PlannedResponse(204, None)]) as api:
        client = AsyncDaytona(_config_at(api.url, api_key="key"))
        try:
            result = await cancel_process_exit_action(lazy_sandbox(client, "sbx"), if_match=ARM_ID)
        finally:
            await client.close()

    request = api.requests[0]
    assert result is None
    assert (request.method, request.path) == ("DELETE", "/sandboxes/sbx/process-exit-action")
    assert request.headers["If-Match"] == ARM_ID


@pytest.mark.parametrize(
    ("status", "code", "error"),
    [
        (412, "STALE_PROCESS_EXIT_ACTION", PreconditionFailedError),
        (404, "NOT_FOUND", NotFoundError),
        (409, "CONFLICT", ConflictError),
        (409, "NOT_SUPPORTED_FOR_CLASS", NotSupportedForClassError),
    ],
)
async def test_cancel_refusals_raise_their_typed_errors(
    status: int, code: str, error: type[DaytonaError]
) -> None:
    with FakeApi(
        [PlannedResponse(status, {"code": code, "message": "refused", "source": "DAYTONA_API"})]
    ) as api:
        client = AsyncDaytona(_config_at(api.url, api_key="key"))
        try:
            with pytest.raises(error) as exc:
                await cancel_process_exit_action(lazy_sandbox(client, "sbx"), if_match=ARM_ID)
        finally:
            await client.close()

    assert exc.value.code == code


def _contract_values(enum: type[WireKind | WireStatus]) -> set[str]:
    return {str(member.value) for member in enum if member.name != "UNKNOWN_DEFAULT_OPEN_API"}


def test_the_public_literals_match_the_contract_enums() -> None:
    # The Literals are written by hand; the runtime checks read the contract enums.
    assert set(typing.get_args(ProcessExitActionKind)) == _contract_values(WireKind)
    assert set(PROCESS_EXIT_ACTION_KINDS) == _contract_values(WireKind)
    assert set(typing.get_args(ProcessExitActionStatus)) == _contract_values(WireStatus) | {"unknown"}
    assert set(PROCESS_EXIT_ACTION_STATUSES) == _contract_values(WireStatus)
    action_hint = typing.get_type_hints(ProcessExitAction)["action"]
    (action_literal,) = (arg for arg in typing.get_args(action_hint) if arg is not type(None))
    assert set(typing.get_args(action_literal)) == _contract_values(WireKind) | {"unknown"}
    create_hint = typing.get_type_hints(create_process_exit_action, localns={"AsyncSandbox": AsyncSandbox})[
        "action"
    ]
    assert set(typing.get_args(create_hint)) == _contract_values(WireKind)


def test_stale_process_exit_action_is_in_the_code_catalog() -> None:
    assert "STALE_PROCESS_EXIT_ACTION" in codes.API_ERROR_CODES
    assert codes.CODE_STATUS["STALE_PROCESS_EXIT_ACTION"] == 412


@pytest.mark.parametrize(
    ("kwargs", "message"),
    [
        ({"pid": 0, "action": "delete"}, "pid"),
        ({"pid": -1, "action": "delete"}, "pid"),
        ({"pid": 2**31, "action": "delete"}, "pid"),
        ({"pid": True, "action": "delete"}, "pid"),
        ({"pid": 1.0, "action": "delete"}, "pid"),
        ({"pid": 1, "action": "restart"}, "action"),
        ({"pid": 1, "action": "DELETE"}, "action"),
        ({"pid": 1, "action": "delete", "delay_seconds": -1}, "delay_seconds"),
        ({"pid": 1, "action": "delete", "delay_seconds": 86_401}, "delay_seconds"),
        ({"pid": 1, "action": "delete", "delay_seconds": 1.5}, "delay_seconds"),
        ({"pid": 1, "action": "delete", "delay_seconds": False}, "delay_seconds"),
    ],
)
async def test_create_refuses_invalid_arguments_before_any_request(
    kwargs: dict[str, Any], message: str
) -> None:
    with FakeApi([]) as api:
        client = AsyncDaytona(_config_at(api.url, api_key="key"))
        try:
            with pytest.raises(BadRequestError) as exc:
                await create_process_exit_action(lazy_sandbox(client, "sbx"), **kwargs)
        finally:
            await client.close()

    assert api.requests == []
    assert exc.value.source == "SDK"
    assert message in str(exc.value)


async def test_cancel_without_if_match_cancels_the_armed_action() -> None:
    with FakeApi([PlannedResponse(200, ARMED), PlannedResponse(204, None)]) as api:
        client = AsyncDaytona(_config_at(api.url, api_key="key"))
        try:
            await cancel_process_exit_action(lazy_sandbox(client, "sbx"))
        finally:
            await client.close()

    assert [(r.method, r.path) for r in api.requests] == [
        ("GET", "/sandboxes/sbx/process-exit-action"),
        ("DELETE", "/sandboxes/sbx/process-exit-action"),
    ]
    assert api.requests[1].headers["If-Match"] == ARM_ID


async def test_cancel_without_if_match_and_nothing_armed_is_not_found_and_sends_no_cancel() -> None:
    with FakeApi([PlannedResponse(200, UNSET)]) as api:
        client = AsyncDaytona(_config_at(api.url, api_key="key"))
        try:
            with pytest.raises(NotFoundError) as exc:
                await cancel_process_exit_action(lazy_sandbox(client, "sbx"))
        finally:
            await client.close()

    assert exc.value.source == "SDK"
    assert [r.method for r in api.requests] == ["GET"]


@pytest.mark.parametrize("action_id", ["", " padded", "id\r\nX-Injected: 1", None])
async def test_cancel_without_if_match_refuses_an_id_that_is_no_header_value(action_id: object) -> None:
    with FakeApi([PlannedResponse(200, {**ARMED, "id": action_id})]) as api:
        client = AsyncDaytona(_config_at(api.url, api_key="key"))
        try:
            with pytest.raises(BadRequestError, match="cannot be sent as If-Match") as exc:
                await cancel_process_exit_action(lazy_sandbox(client, "sbx"))
        finally:
            await client.close()

    assert exc.value.source == "SDK"
    assert [r.method for r in api.requests] == ["GET"]


async def test_cancel_names_the_action_id_when_if_match_is_missing() -> None:
    with FakeApi([]) as api:
        client = AsyncDaytona(_config_at(api.url, api_key="key"))
        try:
            with pytest.raises(BadRequestError, match=r"\(the id of the process exit action\)"):
                await cancel_process_exit_action(lazy_sandbox(client, "sbx"), if_match="")
        finally:
            await client.close()


@pytest.mark.parametrize("if_match", ["", 7, " id", "id\r\nX-Injected: 1"])
async def test_cancel_refuses_an_invalid_if_match_before_any_request(if_match: object) -> None:
    with FakeApi([]) as api:
        client = AsyncDaytona(_config_at(api.url, api_key="key"))
        try:
            with pytest.raises(BadRequestError):
                await cancel_process_exit_action(lazy_sandbox(client, "sbx"), if_match=if_match)  # type: ignore[arg-type]
        finally:
            await client.close()

    assert api.requests == []


def test_the_sync_client_arms_reads_and_cancels() -> None:
    with (
        FakeApi(
            [
                PlannedResponse(201, {**ARMED, "action": "stop", "delay_seconds": 0}),
                PlannedResponse(200, {**ARMED, "action": "stop", "delay_seconds": 0}),
                PlannedResponse(204, None),
                PlannedResponse(200, {**ARMED, "action": "stop", "delay_seconds": 0}),
                PlannedResponse(204, None),
            ]
        ) as api,
        Daytona(_config_at(api.url, api_key="key")) as client,
    ):
        sandbox = lazy_sandbox(client, "sbx")
        armed = sandbox._bridge.call(lambda: create_process_exit_action(sandbox._impl, pid=7, action="stop"))
        current = sandbox._bridge.call(lambda: get_process_exit_action(sandbox._impl))
        armed_id = armed.id
        assert armed_id is not None
        sandbox._bridge.call(lambda: cancel_process_exit_action(sandbox._impl, if_match=armed_id))
        sandbox._bridge.call(lambda: cancel_process_exit_action(sandbox._impl))

    assert current.action == "stop"
    assert [(r.method, r.path) for r in api.requests] == [
        ("POST", "/sandboxes/sbx/process-exit-action"),
        ("GET", "/sandboxes/sbx/process-exit-action"),
        ("DELETE", "/sandboxes/sbx/process-exit-action"),
        ("GET", "/sandboxes/sbx/process-exit-action"),
        ("DELETE", "/sandboxes/sbx/process-exit-action"),
    ]
    assert json_body(api.requests[0]) == {"pid": 7, "action": "stop", "delay_seconds": 0}
    assert api.requests[2].headers["If-Match"] == ARM_ID
