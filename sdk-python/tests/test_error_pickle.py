# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Errors survive ``pickle`` and ``copy`` with their class and every attribute.

Several errors take constructor arguments other than the rendered message
(``SandboxTerminalStateError(sandbox_id, state)``, ...); replaying ``args``
into those constructors failed or, for the create errors, silently put the
whole message into ``idempotency_key``.
"""

from __future__ import annotations

import copy
import pickle
import sys
from typing import Callable

import pytest

import daytona
from daytona.v2 import errors
from daytona.v2._bridge import BridgeError
from daytona.v2.build_logs import BuildLogInterruptedError
from daytona.v2.types import DockerStatus

_DOCKER_STARTING = DockerStatus(owner="daemon", raw_owner="daemon", state="starting", raw_state="starting")
_DOCKER_FAILED = DockerStatus(
    owner="daemon",
    raw_owner="daemon",
    state="failed",
    raw_state="failed",
    reason="daemon exited",
    process_id="proc-1",
)

_CASES: list[Callable[[], errors.DaytonaError]] = [
    lambda: errors.SandboxTerminalStateError("sb-1", "error", raw_state="failed", reason="out of capacity"),
    lambda: errors.SandboxTerminalStateError("sb-1", "destroyed"),
    lambda: errors.SandboxTerminalStateError("sb-1", "started", raw_state="running", operation="pause"),
    lambda: errors.SandboxCreateRequestTimeoutError("key-123"),
    lambda: errors.SandboxCreateConnectionError("key-123", "connection refused"),
    lambda: errors.DockerWaitTimeoutError(_DOCKER_STARTING),
    lambda: errors.DockerWaitTimeoutError(None),
    lambda: errors.DockerNotReadyError(_DOCKER_FAILED),
    lambda: errors.ClientTimeoutError(),
    lambda: errors.TransferCancelledError(),
    lambda: errors.ClientClosedError(),
    lambda: errors.ConnectionError("unreachable"),
    lambda: errors.LimitExceededError("limit", status_code=429, limit="max_sandboxes", current=3, max=3),
    lambda: errors.RateLimitError("slow down", status_code=429, code="RATE_LIMITED", retry_after_seconds=7),
    lambda: errors.NotFoundError("missing", status_code=404, code="NOT_FOUND", source="API", trace_id="t-1"),
    lambda: errors.ImageBuildFailedError(
        "build failed", status_code=409, image_id="img-1", build_error="exit 1"
    ),
    lambda: BuildLogInterruptedError("interrupted", cursor="c-9"),
    lambda: BridgeError("misuse"),
    lambda: errors.TextDecodeError(
        "file /a is not valid UTF-8", object=b"a\xff", start=1, end=2, reason="invalid start byte"
    ),
]


def _ids() -> list[str]:
    return [type(make()).__name__ for make in _CASES]


def _assert_same(original: errors.DaytonaError, restored: errors.DaytonaError) -> None:
    assert type(restored) is type(original)
    assert restored is not original
    assert str(restored) == str(original)
    assert restored.args == original.args
    assert vars(restored) == vars(original)


@pytest.mark.parametrize("make", _CASES, ids=_ids())
def test_pickle_round_trip_keeps_class_and_attributes(make: Callable[[], errors.DaytonaError]) -> None:
    original = make()
    _assert_same(original, pickle.loads(pickle.dumps(original)))


@pytest.mark.parametrize("make", _CASES, ids=_ids())
@pytest.mark.parametrize("copier", [copy.copy, copy.deepcopy], ids=["copy", "deepcopy"])
def test_copy_keeps_class_and_attributes(
    make: Callable[[], errors.DaytonaError], copier: Callable[[errors.DaytonaError], errors.DaytonaError]
) -> None:
    original = make()
    _assert_same(original, copier(original))


def test_create_errors_keep_the_idempotency_key() -> None:
    timeout = pickle.loads(pickle.dumps(errors.SandboxCreateRequestTimeoutError("key-123")))
    connection = copy.copy(errors.SandboxCreateConnectionError("key-456", "reset"))
    assert timeout.idempotency_key == "key-123"
    assert connection.idempotency_key == "key-456"
    # Still caught by the shared root categories.
    assert isinstance(timeout, daytona.DaytonaTimeoutError)
    assert isinstance(connection, daytona.DaytonaConnectionError)


def test_terminal_state_error_keeps_state_fields() -> None:
    restored = pickle.loads(
        pickle.dumps(
            errors.SandboxTerminalStateError("sb-1", "error", raw_state="failed", reason="no capacity")
        )
    )
    assert (restored.state, restored.raw_state, restored.reason) == ("error", "failed", "no capacity")
    assert restored.sandbox_id == "sb-1"
    assert restored.status_code == 409 and restored.code == "CONFLICT" and restored.source == "SDK"


def test_docker_errors_keep_status() -> None:
    restored = pickle.loads(pickle.dumps(errors.DockerNotReadyError(_DOCKER_FAILED)))
    assert restored.status == _DOCKER_FAILED
    assert pickle.loads(pickle.dumps(errors.DockerWaitTimeoutError(None))).status is None


@pytest.mark.skipif(sys.version_info < (3, 11), reason="add_note is Python 3.11+")
def test_round_trip_keeps_notes() -> None:
    original = errors.SandboxTerminalStateError("sb-1", "error")
    original.add_note("while waiting for started")
    assert pickle.loads(pickle.dumps(original)).__notes__ == ["while waiting for started"]


class _CallerError(errors.DaytonaError):
    """A caller's subclass with its own constructor shape."""

    def __init__(self, resource: str, attempt: int) -> None:
        super().__init__(f"{resource} failed on attempt {attempt}", source="APP")
        self.resource = resource
        self.attempt = attempt


class _SlottedError(errors.DaytonaError):
    __slots__ = ("attempt",)

    def __init__(self, attempt: int) -> None:
        super().__init__(f"attempt {attempt}")
        self.attempt = attempt


@pytest.mark.parametrize("copier", [copy.copy, copy.deepcopy, lambda e: pickle.loads(pickle.dumps(e))])
def test_slotted_subclasses_keep_their_slots(copier: Callable[[_SlottedError], _SlottedError]) -> None:
    restored = copier(_SlottedError(4))
    assert type(restored) is _SlottedError
    assert restored.attempt == 4
    assert restored.message == "attempt 4"


def test_caller_subclasses_round_trip() -> None:
    restored = pickle.loads(pickle.dumps(_CallerError("db", 3)))
    assert type(restored) is _CallerError
    assert (restored.resource, restored.attempt, restored.source) == ("db", 3, "APP")


def _raised_from(cause: BaseException) -> errors.DaytonaError:
    try:
        raise errors.SandboxCreateConnectionError("key-1", "reset") from cause
    except errors.DaytonaError as error:
        return error


def test_copy_keeps_the_exception_chain() -> None:
    cause = OSError("connection reset")
    original = _raised_from(cause)
    duplicate = copy.copy(original)
    assert duplicate.__cause__ is cause
    assert duplicate.__suppress_context__ is True
    assert duplicate.__traceback__ is original.__traceback__
    assert duplicate.idempotency_key == "key-1"


def test_pickle_leaves_the_chain_out_like_builtin_exceptions() -> None:
    class _Unpicklable(Exception):
        def __reduce__(self) -> tuple[object, ...]:
            raise TypeError("not picklable")

    restored = pickle.loads(pickle.dumps(_raised_from(_Unpicklable("holds a credential"))))
    assert restored.__cause__ is None
    assert restored.idempotency_key == "key-1"


def _decode_error() -> errors.TextDecodeError:
    try:
        b"ok\xc3".decode("utf-8")
    except UnicodeDecodeError as cause:
        try:
            raise errors.TextDecodeError(
                "file /a is not valid UTF-8",
                encoding=cause.encoding,
                object=cause.object,
                start=cause.start,
                end=cause.end,
                reason=cause.reason,
            ) from cause
        except errors.TextDecodeError as error:
            return error
    raise AssertionError("decoded")


def _decode_fields(error: UnicodeDecodeError) -> tuple[object, ...]:
    return (error.encoding, error.object, error.start, error.end, error.reason)


@pytest.mark.parametrize(
    "copier",
    [copy.copy, copy.deepcopy, lambda e: pickle.loads(pickle.dumps(e))],
    ids=["copy", "deepcopy", "pickle"],
)
def test_text_decode_error_keeps_the_decoder_fields_and_cause(
    copier: Callable[[errors.TextDecodeError], errors.TextDecodeError],
) -> None:
    original = _decode_error()
    restored = copier(original)
    assert type(restored) is errors.TextDecodeError
    assert isinstance(restored, errors.BadRequestError) and isinstance(restored, UnicodeDecodeError)
    assert str(restored) == "file /a is not valid UTF-8"
    assert repr(restored) == "TextDecodeError('file /a is not valid UTF-8')"
    assert (restored.status_code, restored.code, restored.source) == (400, "BAD_REQUEST", "SDK")
    assert _decode_fields(restored) == ("utf-8", b"ok\xc3", 2, 3, "unexpected end of data")
    cause = restored.__cause__
    assert isinstance(cause, UnicodeDecodeError) and type(cause) is UnicodeDecodeError
    assert _decode_fields(cause) == _decode_fields(original)
    assert restored.__suppress_context__


def test_text_decode_error_leaves_out_a_cause_of_another_class() -> None:
    class _HoldsAHandle(UnicodeDecodeError):
        def __reduce__(self) -> tuple[object, ...]:
            raise TypeError("not picklable")

    try:
        raise errors.TextDecodeError("not text") from _HoldsAHandle(
            "utf-8", b"\xff", 0, 1, "invalid start byte"
        )
    except errors.TextDecodeError as error:
        restored = pickle.loads(pickle.dumps(error))
    assert restored.__cause__ is None
    assert restored.reason == ""
