# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Request and response mapping of a sandbox's process exit action
(``/sandboxes/{id}/process-exit-action``)."""

from __future__ import annotations

from typing import Final, Literal, Optional

from ._core import (
    INT32_MAX,
    _expect_model_from_dict,
    enum_str,
    int32_field,
    parse_json_response,
    parse_timestamp,
)
from ._gen.api import SandboxProcessExitAction
from .errors import create_error
from .types import JsonObject, JsonValue, ProcessExitAction, ProcessExitActionStatus

MAX_DELAY_SECONDS: Final = 86_400
"""The longest delay between the process's exit and the action (24 hours)."""

_KINDS: Final[dict[str, Literal["delete", "stop", "pause"]]] = {
    "delete": "delete",
    "stop": "stop",
    "pause": "pause",
}
_STATUSES: Final[dict[str, ProcessExitActionStatus]] = {
    "unset": "unset",
    "armed": "armed",
    "fired": "fired",
}
_WHAT: Final = "process exit action response"


def process_exit_action_body(pid: object, action: object, delay_seconds: object) -> JsonObject:
    """The create request body, checked before any request."""
    if type(pid) is not int or not 1 <= pid <= INT32_MAX:
        raise create_error(
            f"pid must be a process id, an integer from 1 to {INT32_MAX}", 400, "BAD_REQUEST", "SDK"
        )
    if not isinstance(action, str) or action not in _KINDS:
        raise create_error("action must be 'delete', 'stop' or 'pause'", 400, "BAD_REQUEST", "SDK")
    if type(delay_seconds) is not int or not 0 <= delay_seconds <= MAX_DELAY_SECONDS:
        raise create_error(
            f"delay_seconds must be a whole number of seconds from 0 to {MAX_DELAY_SECONDS}",
            400,
            "BAD_REQUEST",
            "SDK",
        )
    return {"pid": pid, "action": _KINDS[action], "delay_seconds": delay_seconds}


def parse_process_exit_action(content: bytes) -> ProcessExitAction:
    """The public model of a process exit action response body."""
    payload: JsonValue = parse_json_response(content, what=_WHAT)
    wire = _expect_model_from_dict(
        payload, SandboxProcessExitAction, _WHAT, SandboxProcessExitAction.from_dict
    )
    action: Optional[Literal["delete", "stop", "pause", "unknown"]] = None
    raw_action: Optional[str] = None
    if wire.action is not None:
        raw_action = enum_str(wire.action)
        action = _KINDS.get(raw_action, "unknown")
    raw_status = enum_str(wire.status)
    return ProcessExitAction(
        status=_STATUSES.get(raw_status, "unknown"),
        raw_status=raw_status,
        id=wire.id,
        pid=int32_field(wire.pid, "pid", _WHAT),
        action=action,
        raw_action=raw_action,
        delay_seconds=wire.delay_seconds,
        created_at=parse_timestamp(wire.created_at),
    )
