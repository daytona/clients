# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""A sandbox's process exit action (``/sandboxes/{id}/process-exit-action``).

Internal: not part of the public surface until the platform enables process
exit actions. The calls take a sandbox handle instead of being its methods."""

from __future__ import annotations

from dataclasses import dataclass
from datetime import datetime
from typing import TYPE_CHECKING, Final, Literal, Optional

from typing_extensions import TypeGuard

from ._core import (
    INT32_MAX,
    _expect_model_from_dict,
    enum_str,
    header_text,
    int32_field,
    parse_json_response,
    parse_timestamp,
    path_segment,
)
from ._gen.api import ProcessExitActionKind as WireKind
from ._gen.api import ProcessExitActionStatus as WireStatus
from ._gen.api import SandboxProcessExitAction
from .errors import DaytonaError, create_error
from .types import JsonObject, JsonValue

if TYPE_CHECKING:
    from .sandbox import AsyncSandbox

ProcessExitActionKind = Literal["delete", "stop", "pause"]
"""What a process exit action does to the sandbox once the process exits."""

ProcessExitActionStatus = Literal["unset", "armed", "fired", "unknown"]
"""``unset``: nothing is armed. ``armed``: the process runs, or it has exited
and the delay has not elapsed yet. ``fired``: the process exited and the delay
elapsed; the action is being run. ``unknown``: a status this release does not
know (the wire value is on ``raw_status``)."""


@dataclass(frozen=True, kw_only=True)
class ProcessExitAction:
    """A sandbox's process exit action, as ``create_process_exit_action()`` and
    ``get_process_exit_action()`` report it.

    Every field but ``status`` / ``raw_status`` is ``None`` when ``status`` is
    ``unset``. Pass ``id`` as ``if_match`` to ``cancel_process_exit_action()``.
    ``created_at`` is ``None`` for an action armed in another sandbox whose
    memory this one was restored from.
    """

    status: ProcessExitActionStatus
    raw_status: str
    id: Optional[str] = None
    pid: Optional[int] = None
    action: Optional[Literal[ProcessExitActionKind, "unknown"]] = None
    raw_action: Optional[str] = None
    delay_seconds: Optional[int] = None
    created_at: Optional[datetime] = None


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


async def create_process_exit_action(
    sandbox: AsyncSandbox,
    *,
    pid: int,
    action: ProcessExitActionKind,
    delay_seconds: int = 0,
) -> ProcessExitAction:
    """Delete, stop or pause the sandbox when one of its processes exits
    (``POST /sandboxes/{id}/process-exit-action``).

    ``pid`` is the id of a process running in the sandbox (``ProcessInfo.pid``
    of a started process); ``delay_seconds`` waits that many whole seconds
    (0 to 86400) after it exits before the action runs. The action is armed
    with the client's credential, from outside the sandbox: nothing is
    placed inside it. A ``delete`` action also needs the permission to delete
    the sandbox. ``stop`` and ``pause`` need a persistent sandbox (``pause``:
    Linux, without volumes); on a sandbox with zero data retention they raise
    :class:`FeatureNotEnabledError`.

    A sandbox holds one process exit action at a time: arming another raises
    :class:`ConflictError` (cancel the current one first). The sandbox must be
    running; one that is not, or that does not support process exit actions
    yet, raises :class:`ConflictError` too. A sandbox class without them
    (macOS), or ``pause`` outside Linux, raises
    :class:`NotSupportedForClassError`, and a ``pid`` that is not a running
    process raises :class:`BadRequestError`. The process is tracked by its
    identity, not its number: a later process that reuses the pid does not
    keep the action from firing. After :class:`ServiceUnavailableError` the
    action may have been armed anyway: read it with
    :func:`get_process_exit_action` before arming again.
    """
    body = process_exit_action_body(pid, action, delay_seconds)
    response = await sandbox._require_api().post(
        f"/sandboxes/{path_segment(sandbox.id, 'sandbox id')}/process-exit-action", json=body
    )
    return parse_process_exit_action(response.content)


async def get_process_exit_action(sandbox: AsyncSandbox) -> ProcessExitAction:
    """Read the sandbox's process exit action (``GET /sandboxes/{id}/process-exit-action``).

    ``status`` is ``"unset"`` when none is armed, ``"armed"`` while the
    process runs or its delay has not elapsed, and ``"fired"`` once the action
    is being run.
    """
    response = await sandbox._require_api().get(
        f"/sandboxes/{path_segment(sandbox.id, 'sandbox id')}/process-exit-action"
    )
    return parse_process_exit_action(response.content)


async def cancel_process_exit_action(sandbox: AsyncSandbox, *, if_match: Optional[str] = None) -> None:
    """Cancel the sandbox's process exit action before it fires
    (``DELETE /sandboxes/{id}/process-exit-action``).

    Without ``if_match``, the armed action is read first and cancelled; none
    armed raises :class:`NotFoundError`; the read needs ``read:sandboxes``
    too. With ``if_match``, the action's ``id``
    (from :func:`create_process_exit_action` or :func:`get_process_exit_action`),
    only that action is cancelled: another one armed since raises
    :class:`PreconditionFailedError` (``STALE_PROCESS_EXIT_ACTION``) and stays
    armed, which can also happen without ``if_match`` when another action is
    armed between the read and the cancel. ``if_match`` must be a non-empty
    string of printable ASCII without leading or trailing spaces, or it raises
    :class:`BadRequestError` before any request; the API answers any other id
    that is not an action id with :class:`BadRequestError`.

    None armed raises :class:`NotFoundError`; one that has already fired
    raises :class:`ConflictError`. Cancelling a ``delete`` action, or one whose
    ``created_at`` is ``None``, also needs the permission to delete the
    sandbox.
    """
    if if_match is None:
        current = await get_process_exit_action(sandbox)
        if current.status == "unset":
            raise create_error("the sandbox has no process exit action", 404, "NOT_FOUND", "SDK")
        if_match = read_if_match(current.id)
    else:
        _require_action_id(if_match)
    await sandbox._require_api().delete(
        f"/sandboxes/{path_segment(sandbox.id, 'sandbox id')}/process-exit-action",
        headers={"If-Match": if_match},
    )


def _require_action_id(if_match: object) -> None:
    if not isinstance(if_match, str) or not if_match:
        raise create_error(
            "if_match must be a non-empty string (the id of the process exit action)",
            400,
            "BAD_REQUEST",
            "SDK",
        )
    header_text(if_match, "if_match")
