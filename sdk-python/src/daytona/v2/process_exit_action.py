# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Request and response mapping of a sandbox's process exit action
(``/sandboxes/{id}/process-exit-action``)."""

from __future__ import annotations

from typing import Final, Literal, Optional

from typing_extensions import TypeGuard

from ._core import (
    INT32_MAX,
    _expect_model_from_dict,
    enum_str,
    header_text,
    int32_field,
    parse_json_response,
    parse_timestamp,
)
from ._gen.api import ProcessExitActionKind as WireKind
from ._gen.api import ProcessExitActionStatus as WireStatus
from ._gen.api import SandboxProcessExitAction
from .errors import DaytonaError, create_error
from .types import (
    JsonObject,
    JsonValue,
    ProcessExitAction,
    ProcessExitActionKind,
    ProcessExitActionStatus,
)

MAX_DELAY_SECONDS: Final = 86_400
"""The longest delay between the process's exit and the action (24 hours)."""

# The known values come from the contract's enums (the generated open-enum
# pseudo-member excluded), so a contract refresh reaches every check at once.
PROCESS_EXIT_ACTION_KINDS: Final = tuple(
    str(member.value) for member in WireKind if member.name != "UNKNOWN_DEFAULT_OPEN_API"
)
PROCESS_EXIT_ACTION_STATUSES: Final = tuple(
    str(member.value) for member in WireStatus if member.name != "UNKNOWN_DEFAULT_OPEN_API"
)


def _is_kind(value: object) -> TypeGuard[ProcessExitActionKind]:
    return isinstance(value, str) and value in PROCESS_EXIT_ACTION_KINDS


def _is_status(value: str) -> TypeGuard[Literal["unset", "armed", "fired"]]:
    return value in PROCESS_EXIT_ACTION_STATUSES


_WHAT: Final = "process exit action response"


def process_exit_action_body(pid: object, action: object, delay_seconds: object) -> JsonObject:
    """The create request body, checked before any request."""
    if type(pid) is not int or not 1 <= pid <= INT32_MAX:
        raise create_error(
            f"pid must be a process id, an integer from 1 to {INT32_MAX}", 400, "BAD_REQUEST", "SDK"
        )
    if not _is_kind(action):
        allowed = ", ".join(repr(kind) for kind in PROCESS_EXIT_ACTION_KINDS)
        raise create_error(f"action must be one of {allowed}", 400, "BAD_REQUEST", "SDK")
    if type(delay_seconds) is not int or not 0 <= delay_seconds <= MAX_DELAY_SECONDS:
        raise create_error(
            f"delay_seconds must be a whole number of seconds from 0 to {MAX_DELAY_SECONDS}",
            400,
            "BAD_REQUEST",
            "SDK",
        )
    return {"pid": pid, "action": action, "delay_seconds": delay_seconds}


def read_if_match(action_id: Optional[str]) -> str:
    """The ``id`` of the armed action a cancel read, as its ``If-Match``: an id
    that is not a header value (empty, not printable ASCII, padded) breaks the
    contract and is refused before the cancel is sent."""
    try:
        return header_text(action_id or "", "id")
    except DaytonaError:
        raise create_error(
            f"{_WHAT} has an id that cannot be sent as If-Match", 400, "BAD_REQUEST", "SDK"
        ) from None


def parse_process_exit_action(content: bytes) -> ProcessExitAction:
    """The public model of a process exit action response body."""
    payload: JsonValue = parse_json_response(content, what=_WHAT)
    wire = _expect_model_from_dict(
        payload, SandboxProcessExitAction, _WHAT, SandboxProcessExitAction.from_dict
    )
    action: Optional[Literal[ProcessExitActionKind, "unknown"]] = None
    raw_action: Optional[str] = None
    if wire.action is not None:
        raw_action = enum_str(wire.action)
        action = raw_action if _is_kind(raw_action) else "unknown"
    raw_status = enum_str(wire.status)
    if raw_status == "unset":
        for name in ("id", "pid", "action", "delay_seconds", "created_at"):
            if getattr(wire, name) is not None:
                raise create_error(f"{_WHAT} has status unset with a {name}", 400, "BAD_REQUEST", "SDK")
    status: ProcessExitActionStatus = raw_status if _is_status(raw_status) else "unknown"
    return ProcessExitAction(
        status=status,
        raw_status=raw_status,
        id=wire.id,
        pid=int32_field(wire.pid, "pid", _WHAT),
        action=action,
        raw_action=raw_action,
        delay_seconds=wire.delay_seconds,
        created_at=parse_timestamp(wire.created_at),
    )
