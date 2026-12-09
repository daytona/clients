# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

from __future__ import annotations

from dataclasses import dataclass
from datetime import datetime
from typing import Final, Literal

from ._core import (
    INT32_MAX,
    _expect_model_from_dict,
    enum_str,
    int32_field,
    parse_json_response,
    parse_timestamp,
)
from ._gen.api import ProcessExitActionKind as WireKind
from ._gen.api import ProcessExitActionStatus as WireStatus
from ._gen.api import SandboxProcessExitAction
from .errors import create_error
from .types import JsonObject, JsonValue

_KINDS: Final[dict[WireKind, Literal["delete", "stop", "pause"]]] = {
    WireKind.DELETE: "delete",
    WireKind.STOP: "stop",
    WireKind.PAUSE: "pause",
}
_STATUSES: Final[dict[WireStatus, Literal["unset", "armed", "fired"]]] = {
    WireStatus.UNSET: "unset",
    WireStatus.ARMED: "armed",
    WireStatus.FIRED: "fired",
}


@dataclass(frozen=True, kw_only=True, slots=True)
class ProcessExitAction:
    """The sandbox's process exit action, or ``status="unset"`` if absent.

    Pass ``id`` as ``if_match`` to cancel an armed action. ``created_at`` may
    be absent for an action restored from another sandbox's memory.
    """

    status: Literal["unset", "armed", "fired", "unknown"]
    id: str | None = None
    pid: int | None = None
    action: Literal["delete", "stop", "pause", "unknown"] | None = None
    delay_seconds: int | None = None
    created_at: datetime | None = None
    raw_status: str | None = None
    raw_action: str | None = None


def process_exit_action_body(
    pid: int, action: Literal["delete", "stop", "pause"], delay_seconds: int
) -> JsonObject:
    if type(pid) is not int or not -INT32_MAX - 1 <= pid <= INT32_MAX:
        raise create_error("pid must be a signed 32-bit integer", 400, "BAD_REQUEST", "SDK")
    if action not in _KINDS.values():
        raise create_error("action must be delete, stop or pause", 400, "BAD_REQUEST", "SDK")
    if type(delay_seconds) is not int or not 0 <= delay_seconds <= 86_400:
        raise create_error("delay_seconds must be an integer between 0 and 86400", 400, "BAD_REQUEST", "SDK")
    body: JsonObject = {"pid": pid, "action": action}
    if delay_seconds:
        body["delay_seconds"] = delay_seconds
    return body


def parse_process_exit_action(content: bytes) -> ProcessExitAction:
    payload: JsonValue = parse_json_response(content, what="process exit action response")
    wire = _expect_model_from_dict(
        payload,
        SandboxProcessExitAction,
        "process exit action response",
        SandboxProcessExitAction.from_dict,
    )
    pid = int32_field(wire.pid, "pid", "process exit action response")
    if wire.delay_seconds is not None and wire.delay_seconds > 2**63 - 1:
        raise create_error("response field delay_seconds must be an int64", 400, "BAD_REQUEST", "SDK")
    return ProcessExitAction(
        status=_STATUSES.get(wire.status, "unknown"),
        raw_status=enum_str(wire.status),
        id=wire.id,
        pid=pid,
        action=_KINDS.get(wire.action, "unknown") if wire.action is not None else None,
        raw_action=enum_str(wire.action) if wire.action is not None else None,
        delay_seconds=wire.delay_seconds,
        created_at=parse_timestamp(wire.created_at),
    )
