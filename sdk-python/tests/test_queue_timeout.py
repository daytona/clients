# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Waiting for capacity: QueueTimeoutError, the start/resume/restart wait rule
(the version fence), the optional queue timeout, and the create mapping.

The TypeScript twin is ``tests/queue-timeout.test.ts``; Go holds the same rules
in ``sandbox_wake_test.go``, ``sandbox_wake_events_test.go`` and
``create_queue_timeout_test.go``.
"""

from __future__ import annotations

import asyncio
import contextlib
import copy
import dataclasses
import json
import pickle
from datetime import datetime, timezone
from typing import Callable, Optional, Union

import pytest
import respx
from _handles import lazy_sandbox

import daytona
from daytona import AsyncDaytona, Daytona, DaytonaConfig
from daytona.v2 import (
    BadRequestError,
    ConflictError,
    QueueTimeoutError,
    RequestTimeoutError,
    SandboxTerminalStateError,
)
from daytona.v2._body_limit import DEFAULT_MAX_RESPONSE_BYTES
from daytona.v2._core import RequestSpec
from daytona.v2._events import WaitHub, WaitOutcome, _evaluate, _TargetPredicate, _terminal_error
from daytona.v2.daytona import AsyncDaytona as AsyncV2Client
from daytona.v2.errors import create_error
from daytona.v2.sandbox import AsyncSandbox, _WakeAccepted
from daytona.v2.types import DaytonaConfig as V2Config
from daytona.v2.types import SandboxEventsConfig

pytestmark = pytest.mark.anyio

_DEADLINE = "2026-12-22T08:56:00Z"


def _detail(status: str, **fields: object) -> dict[str, object]:
    return {
        "class": "linux",
        "cpu": 1,
        "cores_max": 1,
        "id": "sbx",
        "memory_mib": 1024,
        "disk_mib": 2048,
        "name": "sbx",
        "port_map": [],
        "region_id": "region-a",
        "status": status,
        "toolbox_proxy_url": "https://proxy.example",
        **fields,
    }


class _Api:
    """Answers the lifecycle POST with ``accepted`` and each GET with the next
    scripted sandbox (the last one repeats; a batch-wait carries it as its
    one item)."""

    request_timeout_seconds = 30.0
    max_response_bytes = DEFAULT_MAX_RESPONSE_BYTES
    _source = "sdk-python-async"

    def __init__(self, accepted: object, reads: Optional[list[dict[str, object]]] = None) -> None:
        self.accepted = accepted
        self.reads = reads or [_detail("running")]
        self.specs: list[RequestSpec] = []

    async def send(self, spec: RequestSpec) -> object:
        self.specs.append(spec)
        if spec.method != "GET":
            return self.accepted
        read = self.reads.pop(0) if len(self.reads) > 1 else self.reads[0]
        if spec.path == "/sandboxes/batch-wait":
            return {"sandboxes": [read]}
        return read

    def posts(self) -> list[RequestSpec]:
        return [spec for spec in self.specs if spec.method == "POST"]

    async def close(self) -> None:
        pass


class _ScriptedHub:
    """Delivers the scripted observations in order, judging each as the real
    hub does; a script that decides nothing ends the hub's share of the budget."""

    enabled = True

    def __init__(self, *frames: WaitOutcome) -> None:
        self.frames = list(frames)
        self.predicates: list[_TargetPredicate] = []

    async def wait(
        self,
        sandbox_id: str,
        predicate: _TargetPredicate,
        *,
        on_observed: Callable[[WaitOutcome], None],
        **_options: object,
    ) -> WaitOutcome:
        self.predicates.append(predicate)
        for frame in self.frames:
            decision = _evaluate(predicate, frame, sandbox_id)
            if decision == "resolve":
                return frame
            if decision == "reject":
                on_observed(frame)
                raise _terminal_error(sandbox_id, predicate, frame)
            on_observed(frame)
        raise create_error(
            "sandbox failed to reach the requested state before timeout", 408, "REQUEST_TIMEOUT", "SDK"
        )

    def learn(self, *_args: object, **_kwargs: object) -> None:
        pass


def _frame(raw: str, version: int, **fields: object) -> WaitOutcome:
    public = {
        "running": "started",
        "stopped": "stopped",
        "stopping": "stopping",
        "paused": "paused",
        "assigned": "starting",
    }[raw]
    return WaitOutcome(public, raw, version=version, **fields)  # type: ignore[arg-type]


def _sandbox(
    api: _Api, hub: Optional[_ScriptedHub], state: str = "stopped", *, sandbox_id: str = "sbx"
) -> AsyncSandbox:
    sandbox = lazy_sandbox(AsyncV2Client(V2Config(api_key="key")), sandbox_id)
    sandbox._update(sandbox_class="linux", state=state, raw_state=state)  # type: ignore[arg-type]
    sandbox._api = api  # type: ignore[attr-defined]
    sandbox._hub = hub  # type: ignore[assignment]
    sandbox._hub_provider = None  # type: ignore[attr-defined]
    return sandbox


_TIMED_OUT: dict[str, object] = {
    "start_pending": False,
    "last_error": "QUEUE_TIMEOUT",
    "reason": "start was not placed in 300 s",
}


# ---------------------------------------------------------------------------
# The error
# ---------------------------------------------------------------------------


def test_queue_timeout_error_is_a_terminal_state_conflict_and_a_timeout() -> None:
    deadline = datetime(2026, 12, 22, 8, 56, tzinfo=timezone.utc)
    error = QueueTimeoutError(
        "sbx", "stopped", raw_state="stopped", reason="QUEUE_TIMEOUT", operation="start", timeout_at=deadline
    )

    assert isinstance(error, SandboxTerminalStateError)
    assert isinstance(error, ConflictError)
    assert isinstance(error, daytona.DaytonaTimeoutError)
    assert isinstance(error, daytona.DaytonaConflictError)
    assert (error.status_code, error.code, error.source) == (409, "CONFLICT", "SDK")
    assert str(error) == "start of sandbox sbx timed out in the queue; the sandbox is stopped"
    assert (error.sandbox_id, error.state, error.raw_state, error.operation, error.timeout_at) == (
        "sbx",
        "stopped",
        "stopped",
        "start",
        deadline,
    )
    for twin in (pickle.loads(pickle.dumps(error)), copy.copy(error), copy.deepcopy(error)):
        assert type(twin) is QueueTimeoutError
        assert str(twin) == str(error)
        assert twin.timeout_at == deadline


def test_a_create_queue_timeout_names_the_reason() -> None:
    error = QueueTimeoutError(
        "sbx", "error", raw_state="failed", reason="queue_timed_out", operation="create"
    )

    assert str(error) == "create of sandbox sbx timed out in the queue (queue_timed_out)"
    assert error.timeout_at is None


def test_queue_timeout_error_is_exported_from_every_entry_point() -> None:
    from daytona.v2 import _exports

    assert "QueueTimeoutError" in _exports.ROOT_EXPORTS
    assert daytona.v2.QueueTimeoutError is QueueTimeoutError


# ---------------------------------------------------------------------------
# The wait rule
# ---------------------------------------------------------------------------


@pytest.mark.parametrize(("verb", "resting"), [("start", "stopped"), ("resume", "paused")])
async def test_a_wake_that_timed_out_in_the_queue_raises_queue_timeout(verb: str, resting: str) -> None:
    # Given a wake accepted at version 11, a stale snapshot of the previous
    # attempt's timeout (version 8), the wait in the queue, and the timeout.
    api = _Api(
        {
            "id": "sbx",
            "status": "assigned",
            "version": 11,
            "start_pending": True,
            "start_timeout_at": _DEADLINE,
        }
    )
    hub = _ScriptedHub(
        _frame(resting, 8, **_TIMED_OUT),
        _frame("assigned", 11, start_pending=True),
        _frame(resting, 12, cause="start_timed_out", **_TIMED_OUT),
    )
    sandbox = _sandbox(api, hub, state=resting)

    # When it is called.
    with pytest.raises(QueueTimeoutError) as raised:
        await getattr(sandbox, verb)(timeout=30)

    # Then the queue timeout names the operation, the state and the deadline.
    assert str(raised.value) == f"{verb} of sandbox sbx timed out in the queue; the sandbox is {resting}"
    assert raised.value.operation == verb
    assert (raised.value.state, raised.value.raw_state) == (resting, resting)
    assert raised.value.timeout_at == datetime(2026, 12, 22, 8, 56, tzinfo=timezone.utc)
    assert hub.predicates[0].wake_version == 11
    assert sandbox.last_error == "QUEUE_TIMEOUT"
    assert sandbox.raw_last_error == "QUEUE_TIMEOUT"
    assert sandbox.start_pending is False


async def test_a_wake_that_ended_without_a_queue_timeout_raises_the_terminal_state() -> None:
    api = _Api({"id": "sbx", "status": "stopped", "version": 4, "start_pending": True})
    hub = _ScriptedHub(_frame("stopped", 5, start_pending=False, reason="the disk was not released"))
    sandbox = _sandbox(api, hub)

    with pytest.raises(SandboxTerminalStateError) as raised:
        await sandbox.start(timeout=30)

    assert not isinstance(raised.value, QueueTimeoutError)
    assert raised.value.reason == "the disk was not released"
    assert raised.value.operation == "start"


async def test_a_resting_sandbox_whose_start_is_pending_keeps_the_wait() -> None:
    # A macOS cold start waits stopped with start_pending.
    api = _Api({"id": "sbx", "status": "stopped", "version": 4, "start_pending": True})
    hub = _ScriptedHub(_frame("stopped", 4, start_pending=True), _frame("running", 6))
    sandbox = _sandbox(api, hub)

    await sandbox.start(timeout=30)

    assert sandbox.state == "started"


async def test_a_restart_ignores_the_running_before_it() -> None:
    api = _Api({"id": "sbx", "status": "stopping", "version": 20, "start_pending": True})
    hub = _ScriptedHub(
        _frame("running", 19),
        _frame("stopped", 22, start_pending=True),
        _frame("running", 23),
    )
    sandbox = _sandbox(api, hub, state="started")

    await sandbox.restart(timeout=30)

    assert sandbox.state == "started"
    assert hub.predicates[0].wake_version == 20


async def test_a_restart_ignores_a_running_without_a_version() -> None:
    # A running with no version cannot be placed after the restart: it may be
    # the one before it.
    api = _Api({"id": "sbx", "status": "stopping", "version": 20, "start_pending": True})
    hub = _ScriptedHub(
        WaitOutcome("started", "running"),
        _frame("stopped", 22, start_pending=True),
        _frame("running", 23),
    )
    sandbox = _sandbox(api, hub, state="started")

    await sandbox.restart(timeout=30)

    assert sandbox.state == "started"
    assert sandbox._info.version == 23
    assert hub.predicates[0].versioned_states == frozenset({"started"})


def test_a_versioned_state_counts_only_at_a_known_version_under_the_fence() -> None:
    first = _TargetPredicate(
        states=frozenset({"stopping", "stopped", "started"}),
        terminal_states=frozenset({"error"}),
        wake_version=20,
        versioned_states=frozenset({"started"}),
    )
    unfenced = _TargetPredicate(
        states=frozenset({"started"}),
        terminal_states=frozenset({"error"}),
        versioned_states=frozenset({"started"}),
    )

    assert _evaluate(first, WaitOutcome("started", "running"), "sbx") == "keep"
    assert _evaluate(first, "started", "sbx") == "keep"
    assert _evaluate(first, _frame("running", 19), "sbx") == "keep"
    assert _evaluate(first, _frame("running", 20), "sbx") == "resolve"
    assert _evaluate(first, WaitOutcome("stopping", "stopping"), "sbx") == "resolve"
    assert _evaluate(unfenced, WaitOutcome("started", "running"), "sbx") == "resolve"


@pytest.mark.parametrize("full_read", [False, True], ids=["batch-item", "plain-read"])
async def test_a_confirmed_queue_timeout_leaves_the_reports_wake_fields_on_the_handle(full_read: bool) -> None:
    # Given a confirming read at the report's version that omits the start's
    # fields, which the hub filled in from the report.
    api = _Api({"id": "sbx", "status": "assigned", "version": 11, "start_pending": True})
    read = (
        _detail("stopped", version=12)
        if full_read
        else {"id": "sbx", "status": "stopped", "version": 12, "error": None}
    )
    merged = WaitOutcome(
        "stopped",
        "stopped",
        version=12,
        start_pending=False,
        last_error="QUEUE_TIMEOUT",
        cause="start_timed_out",
        detail=read,
        full_read=full_read,
        wake_from_report=True,
    )
    sandbox = _sandbox(api, _ScriptedHub(merged))

    with pytest.raises(QueueTimeoutError):
        await sandbox.start(timeout=30)

    assert (sandbox.last_error, sandbox.raw_last_error) == ("QUEUE_TIMEOUT", "QUEUE_TIMEOUT")
    assert sandbox.start_pending is False


@pytest.mark.parametrize(
    ("from_report", "sent", "kept"),
    [(True, True, None), (True, False, "EARLIER"), (False, False, "EARLIER")],
    ids=["merged-null", "merged-omitted", "unmerged"],
)
async def test_a_confirming_read_takes_the_reports_null_last_error_as_a_clear(
    from_report: bool, sent: bool, kept: Optional[str]
) -> None:
    # Given a handle that saw a last error during the wait, and a confirming
    # read that omits the start's fields: merged from a report that sent a
    # null last error, that clears it; from one that omitted it, or with
    # nothing merged, the handle keeps its own.
    api = _Api({"id": "sbx", "status": "assigned", "version": 11, "start_pending": True})
    read = {"id": "sbx", "status": "stopped", "version": 12, "error": None}
    outcome = WaitOutcome(
        "stopped",
        "stopped",
        version=12,
        start_pending=False,
        detail=read,
        wake_from_report=from_report,
        last_error_sent=sent,
    )
    hub = _ScriptedHub(_frame("assigned", 11, start_pending=True, last_error="EARLIER"), outcome)
    sandbox = _sandbox(api, hub)

    with pytest.raises(SandboxTerminalStateError):
        await sandbox.start(timeout=30)

    assert sandbox.raw_last_error == kept


def test_a_confirming_read_marks_the_fields_it_took_from_the_report() -> None:
    from daytona.v2._events import _read_outcome, _with_report_wake

    report = WaitOutcome("stopped", "stopped", version=12, start_pending=False)
    same = _with_report_wake(_read_outcome({"id": "sbx", "status": "stopped", "version": 12}), report)
    later = _with_report_wake(_read_outcome({"id": "sbx", "status": "stopped", "version": 13}), report)

    assert (same.wake_from_report, same.last_error, same.start_pending) == (True, None, False)
    assert later.wake_from_report is False


@pytest.mark.parametrize("verb", ["start", "resume"])
async def test_a_wake_answered_at_version_0_is_not_fenced(verb: str) -> None:
    # Version 0 orders nothing (as on a batch-wait item): the wait is the
    # unfenced one, and the handle records no wake version.
    api = _Api({"id": "sbx", "status": "assigned", "version": 0, "start_pending": True})
    hub = _ScriptedHub(_frame("running", 3))
    sandbox = _sandbox(api, hub, state="paused" if verb == "resume" else "stopped")

    await getattr(sandbox, verb)(timeout=30)

    assert sandbox.state == "started"
    assert hub.predicates[0].wake_version is None
    assert (sandbox._wake_version, sandbox._wakes) == (None, 1)


@pytest.mark.parametrize("version", [{"version": 0}, {}], ids=["version-0", "no-version"])
async def test_an_unversioned_wake_answer_still_gives_the_handle_its_wake_fields(
    version: dict[str, object],
) -> None:
    # Given a start accepted without a version (0, or an older server that
    # omits it) that says it waits for capacity until the deadline.
    api = _Api({"id": "sbx", "status": "stopped", "start_pending": True, "start_timeout_at": _DEADLINE, **version})
    hub = _ScriptedHub(_frame("stopped", 1))
    sandbox = _sandbox(api, hub)
    sandbox._update(raw_last_error="QUEUE_TIMEOUT")

    # When its wait runs out.
    with pytest.raises(RequestTimeoutError):
        await sandbox.start(timeout=30)

    # Then the handle shows the pending start and its deadline, unfenced.
    assert hub.predicates[0].wake_version is None
    assert sandbox._wake_version is None
    assert (sandbox.start_pending, sandbox.raw_last_error) == (True, None)
    assert sandbox.start_timeout_at == datetime(2026, 12, 22, 8, 56, tzinfo=timezone.utc)


async def test_a_wake_answer_without_the_wake_fields_leaves_the_handles() -> None:
    api = _Api({"id": "sbx", "status": "stopped"})
    sandbox = _sandbox(api, _ScriptedHub(_frame("stopped", 1)))
    sandbox._update(raw_last_error="QUEUE_TIMEOUT")

    with pytest.raises(RequestTimeoutError):
        await sandbox.start(timeout=30)

    assert (sandbox.start_timeout_at, sandbox.raw_last_error, sandbox._wakes) == (None, "QUEUE_TIMEOUT", 0)


async def test_an_unversioned_restart_answer_gives_the_handle_its_wake_fields() -> None:
    api = _Api({"id": "sbx", "status": "stopping", "start_pending": True, "start_timeout_at": _DEADLINE})
    sandbox = _sandbox(api, _ScriptedHub(_frame("stopping", 1)), state="started")

    with pytest.raises(RequestTimeoutError):
        await sandbox.restart(timeout=30)

    assert sandbox.start_pending is True
    assert sandbox.start_timeout_at == datetime(2026, 12, 22, 8, 56, tzinfo=timezone.utc)


async def test_a_stop_answered_at_version_0_orders_nothing() -> None:
    hub = _StopThenWakeHub(_frame("stopped", 1))
    hub.release.set()
    sandbox = _sandbox(_StopThenWakeApi(0), hub, state="started")

    await sandbox.stop(timeout=30)

    assert sandbox._stop_version is None


@pytest.mark.parametrize(
    "item",
    [
        {"id": "sbx", "status": "stopped", "version": 9, "start_pending": False, "start_timeout_at": _DEADLINE},
        {"id": "sbx", "status": "stopped", "version": 9, "start_pending": False},
        {"id": "sbx", "status": "running", "version": 9, "start_timeout_at": _DEADLINE},
        {"id": "sbx", "status": "running", "version": 9, "start_pending": True, "start_timeout_at": _DEADLINE},
    ],
    ids=["not-pending-with-a-deadline", "not-pending-without-one", "started-with-a-deadline", "started-says-pending"],
)
@pytest.mark.parametrize("full_read", [False, True], ids=["batch-item", "plain-read"])
async def test_a_start_that_no_longer_waits_has_no_deadline(item: dict[str, object], full_read: bool) -> None:
    api = _Api(None, reads=[_detail(str(item["status"]), **{k: v for k, v in item.items() if k != "status"})])
    sandbox = _sandbox(api, None, state="stopped")
    sandbox._update(start_pending=True, start_timeout_at=datetime(2026, 12, 22, tzinfo=timezone.utc))

    if full_read:
        await sandbox.refresh_data()
    else:
        sandbox._adopt_batch_item(item)

    assert (sandbox.start_pending, sandbox.start_timeout_at) == (False, None)


async def test_a_restart_whose_start_timed_out_raises_queue_timeout() -> None:
    api = _Api({"id": "sbx", "status": "stopping", "version": 20, "start_pending": True})
    hub = _ScriptedHub(_frame("running", 19), _frame("stopped", 25, cause="start_timed_out", **_TIMED_OUT))
    sandbox = _sandbox(api, hub, state="started")

    with pytest.raises(QueueTimeoutError) as raised:
        await sandbox.restart(timeout=30)

    assert raised.value.operation == "restart"


async def test_a_fenced_wake_that_runs_out_its_budget_says_it_is_still_waiting() -> None:
    api = _Api({"id": "sbx", "status": "assigned", "version": 11, "start_pending": True})
    sandbox = _sandbox(api, _ScriptedHub(_frame("assigned", 11, start_pending=True)))

    with pytest.raises(RequestTimeoutError) as raised:
        await sandbox.start(timeout=30)

    assert str(raised.value) == (
        "sandbox sbx is still waiting to start; it will start when capacity frees up, or call stop() to cancel"
    )
    assert (raised.value.status_code, raised.value.code, raised.value.source) == (
        408,
        "REQUEST_TIMEOUT",
        "SDK",
    )


async def test_a_server_without_the_version_keeps_the_previous_wait() -> None:
    # Given an older server: a plain AsyncOperation and no version anywhere.
    api = _Api({"id": "sbx", "status": "assigned"})
    hub = _ScriptedHub(WaitOutcome("stopped", "stopped", "start was not placed"))
    sandbox = _sandbox(api, hub)

    # Then a sandbox that stays stopped runs the budget out, as before.
    with pytest.raises(RequestTimeoutError) as raised:
        await sandbox.start(timeout=30)

    assert str(raised.value) == "sandbox failed to reach the requested state before timeout"
    assert hub.predicates[0].wake_version is None


@pytest.mark.parametrize(
    "payload", [None, "accepted", {"version": "11"}, {"version": True}, {"start_timeout_at": 3}]
)
async def test_an_unreadable_acceptance_is_an_unfenced_wake(payload: object) -> None:
    api = _Api(payload)
    hub = _ScriptedHub(_frame("running", 1))
    sandbox = _sandbox(api, hub)

    await sandbox.start(timeout=30)

    assert hub.predicates[0].wake_version is None


async def test_the_polling_wait_applies_the_rule_too() -> None:
    # Given no events hub: the handle polls plain reads.
    api = _Api(
        {"id": "sbx", "status": "assigned", "version": 11},
        reads=[
            _detail("stopped", version=8, start_pending=False, last_error="QUEUE_TIMEOUT"),
            _detail("assigned", version=11, start_pending=True, start_timeout_at=_DEADLINE),
            _detail(
                "stopped", version=12, start_pending=False, last_error="QUEUE_TIMEOUT", error="no runner"
            ),
        ],
    )
    sandbox = _sandbox(api, None)

    with pytest.raises(QueueTimeoutError) as raised:
        await sandbox.start(timeout=30)

    assert raised.value.reason == "no runner"
    assert len([spec for spec in api.specs if spec.method == "GET"]) == 3


# ---------------------------------------------------------------------------
# The queue timeout parameter
# ---------------------------------------------------------------------------


@pytest.mark.parametrize("verb", ["start", "resume", "restart"])
async def test_the_queue_timeout_is_sent_only_when_passed(verb: str) -> None:
    api = _Api({"id": "sbx", "status": "assigned", "version": 1})
    sandbox = _sandbox(api, _ScriptedHub(_frame("running", 1)))

    await getattr(sandbox, verb)(timeout=30)
    await getattr(sandbox, verb)(timeout=30, queue_timeout_seconds=20)
    await getattr(sandbox, verb)(timeout=30, queue_timeout_seconds=-1)

    assert [spec.json_body for spec in api.posts()] == [
        None,
        {"queue_timeout_seconds": 20},
        {"queue_timeout_seconds": -1},
    ]
    assert all(spec.path == f"/sandboxes/sbx/{verb}" for spec in api.posts())


@pytest.mark.parametrize("value", [True, "20", 1.5, -2, 2**53])
async def test_an_invalid_queue_timeout_is_refused_before_any_request(value: object) -> None:
    api = _Api({"id": "sbx", "status": "assigned"})
    sandbox = _sandbox(api, _ScriptedHub(_frame("running", 1)))

    with pytest.raises(BadRequestError, match="queue_timeout_seconds must be an integer"):
        await sandbox.start(timeout=30, queue_timeout_seconds=value)  # type: ignore[arg-type]

    assert api.specs == []


@respx.mock
def test_the_sync_client_sends_the_queue_timeout() -> None:
    route = respx.post("http://api.invalid/sandboxes/sbx/start").respond(
        202, json={"id": "sbx", "status": "assigned"}
    )
    respx.get("http://api.invalid/sandboxes/batch-wait").respond(
        200, json={"sandboxes": [{k: v for k, v in _detail("running").items() if k != "toolbox_proxy_url"}]}
    )
    with Daytona(DaytonaConfig(api_key="key")) as root:
        root.v2.start("sbx", timeout=10, queue_timeout_seconds=45)

    assert json.loads(route.calls[0].request.content) == {"queue_timeout_seconds": 45}


# ---------------------------------------------------------------------------
# The handle's fields
# ---------------------------------------------------------------------------


async def test_a_read_fills_in_the_start_fields() -> None:
    api = _Api(
        {},
        reads=[
            _detail("assigned", version=3, start_pending=True, start_timeout_at=_DEADLINE, last_error=None)
        ],
    )
    sandbox = _sandbox(api, None)

    await sandbox.refresh_data()

    assert sandbox.start_pending is True
    assert sandbox.start_timeout_at == datetime(2026, 12, 22, 8, 56, tzinfo=timezone.utc)
    assert sandbox.last_error is None

    api.reads = [_detail("stopped", start_pending=False, last_error="PLACEMENT_REFUSED")]
    await sandbox.refresh_data()

    assert sandbox.start_pending is False
    assert sandbox.start_timeout_at is None
    assert (sandbox.last_error, sandbox.raw_last_error) == ("unknown", "PLACEMENT_REFUSED")


# ---------------------------------------------------------------------------
# Creates
# ---------------------------------------------------------------------------


@pytest.mark.parametrize("wait_seconds", [0, 10])
@respx.mock
async def test_a_create_that_timed_out_in_the_queue_raises_queue_timeout(wait_seconds: int) -> None:
    # Given the create answer of a timed-out create (the one-hour replay of a key, say).
    respx.post("http://api.invalid/sandboxes").respond(
        202,
        json={
            "id": "sbx",
            "status": "failed",
            "error": "queue_timed_out",
            "create_timeout_at": _DEADLINE,
        },
    )
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        with pytest.raises(QueueTimeoutError) as raised:
            await root.v2.create("img_image", wait_seconds=wait_seconds, idempotency_key="key-1")

    assert str(raised.value) == "create of sandbox sbx timed out in the queue (queue_timed_out)"
    assert (raised.value.operation, raised.value.state, raised.value.raw_state, raised.value.reason) == (
        "create",
        "error",
        "failed",
        "queue_timed_out",
    )
    assert raised.value.timeout_at == datetime(2026, 12, 22, 8, 56, tzinfo=timezone.utc)


@pytest.mark.parametrize("reason", ["boot_timed_out", "image_build_timed_out", "the guest crashed"])
@respx.mock
async def test_other_create_failures_stay_terminal_state_errors(reason: str) -> None:
    respx.post("http://api.invalid/sandboxes").respond(
        202, json={"id": "sbx", "status": "failed", "error": reason}
    )
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        with pytest.raises(SandboxTerminalStateError) as raised:
            await root.v2.create("img_image", wait_seconds=0)

    assert not isinstance(raised.value, QueueTimeoutError)
    assert raised.value.reason == reason


async def test_a_create_wait_that_sees_the_queue_timeout_raises_it() -> None:
    from daytona.v2 import daytona as daytona_module

    error = daytona_module._create_terminal_error(
        "sbx", "error", raw_state="failed", reason="queue_timed_out", timeout_at=None
    )
    assert isinstance(error, QueueTimeoutError)
    other = daytona_module._create_terminal_error(
        "sbx", "error", raw_state="lost", reason="queue_timed_out", timeout_at=None
    )
    assert type(other) is SandboxTerminalStateError


# ---------------------------------------------------------------------------
# Organization limits
# ---------------------------------------------------------------------------

_USAGE = {"limit": 10, "usage": 2}
_LIMITS: dict[str, object] = {
    "sandboxes": {
        "concurrent": _USAGE,
        "total": {"limit": None, "usage": 4},
        "windows_concurrent": _USAGE,
    },
    "gpus": {"concurrent": _USAGE},
    "sandbox_timeout": {"max_seconds": 3600, "ceiling_seconds": 86400},
    "image_builds": {"concurrent": _USAGE},
    "storage": {"volumes": _USAGE, "images": _USAGE, "snapshots": _USAGE},
    "secrets_per_project": _USAGE,
    "api_keys_per_project": _USAGE,
    "api_keys_per_organization": _USAGE,
}


def test_the_limits_report_queued_work_apart_from_concurrent() -> None:
    from daytona.v2._api_core import expect_organization_limits

    sandboxes = {**_LIMITS["sandboxes"], "queued": {"limit": None, "usage": 0}}  # type: ignore[dict-item]
    limits = expect_organization_limits({**_LIMITS, "sandboxes": sandboxes})  # type: ignore[dict-item]

    assert limits.sandboxes.queued is not None
    assert (limits.sandboxes.queued.limit, limits.sandboxes.queued.usage) == (None, 0)
    assert (limits.sandboxes.concurrent.limit, limits.sandboxes.concurrent.usage) == (10, 2)


def test_limits_from_a_server_without_queued_work_read_it_as_absent() -> None:
    from daytona.v2._api_core import expect_organization_limits

    limits = expect_organization_limits(_LIMITS)  # type: ignore[arg-type]

    assert limits.sandboxes.queued is None
    assert limits.sandboxes.concurrent.usage == 2


# ---------------------------------------------------------------------------
# The handle during a fenced wake
# ---------------------------------------------------------------------------


async def test_an_accepted_wake_shows_on_the_handle_even_when_nothing_is_observed() -> None:
    # Given a handle that still holds the previous start's queue timeout.
    api = _Api(
        {
            "id": "sbx",
            "status": "assigned",
            "version": 11,
            "start_pending": True,
            "start_timeout_at": _DEADLINE,
        }
    )
    sandbox = _sandbox(api, _ScriptedHub())
    sandbox._update(start_pending=False, raw_last_error="QUEUE_TIMEOUT")

    with pytest.raises(RequestTimeoutError):
        await sandbox.start(timeout=30)

    assert sandbox.start_pending is True
    assert sandbox.start_timeout_at == datetime(2026, 12, 22, 8, 56, tzinfo=timezone.utc)
    assert sandbox.last_error is None


async def test_an_observation_from_before_the_wake_leaves_the_handle_alone() -> None:
    api = _Api({"id": "sbx", "status": "assigned", "version": 11, "start_pending": True})
    sandbox = _sandbox(api, _ScriptedHub(_frame("stopped", 8, **_TIMED_OUT)))

    with pytest.raises(RequestTimeoutError):
        await sandbox.start(timeout=30)

    assert sandbox.start_pending is True
    assert sandbox.last_error is None
    assert sandbox.error is None


async def test_a_stale_poll_read_leaves_the_handle_alone() -> None:
    api = _Api(
        {"id": "sbx", "status": "assigned", "version": 11, "start_pending": True},
        reads=[
            _detail("stopped", version=8, start_pending=False, last_error="QUEUE_TIMEOUT", error="old"),
            _detail("running", version=12, start_pending=False),
        ],
    )
    sandbox = _sandbox(api, None)
    seen: list[tuple[object, object]] = []
    real = sandbox._judge_poll

    def judge(predicate: _TargetPredicate) -> bool:
        seen.append((sandbox.raw_state, sandbox.raw_last_error))
        return real(predicate)

    sandbox._judge_poll = judge  # type: ignore[method-assign]
    await sandbox.start(timeout=30)

    # The stale read was neither adopted nor judged.
    assert seen == [("running", None)]
    assert sandbox.state == "started"
    assert len([spec for spec in api.specs if spec.method == "GET"]) == 2


async def test_a_polled_restart_ignores_the_running_before_it() -> None:
    api = _Api(
        {"id": "sbx", "status": "stopping", "version": 10, "start_pending": True},
        reads=[
            _detail("running", version=9),
            _detail("stopping", version=11, start_pending=True),
            _detail("stopped", version=12, start_pending=True),
            _detail("assigned", version=13, start_pending=True),
            _detail("running", version=14, start_pending=False),
        ],
    )
    sandbox = _sandbox(api, None, state="started")

    await sandbox.restart(timeout=60)

    assert sandbox.state == "started"
    assert len([spec for spec in api.specs if spec.method == "GET"]) == 5


@pytest.mark.parametrize(
    ("fields", "last_error"),
    [
        ({"last_error_sent": True}, None),
        ({"start_pending": False}, "QUEUE_TIMEOUT"),
        ({}, "QUEUE_TIMEOUT"),
    ],
    ids=["null-last-error-only", "start-pending-only", "neither"],
)
async def test_a_frame_applies_only_the_wake_fields_it_sent(fields: dict[str, object], last_error: Optional[str]) -> None:
    # Given a handle whose start timed out in the queue, and a running frame
    # that sends only some of the wake fields.
    sandbox = _sandbox(_Api(None), _ScriptedHub(_frame("running", 7, **fields)))
    sandbox._update(start_pending=True, raw_last_error="QUEUE_TIMEOUT")

    await sandbox.wait(until="started", timeout=30)

    # Then an explicit null last_error clears the handle's, an omitted one
    # keeps it, and a running sandbox has no pending start either way.
    assert (sandbox.start_pending, sandbox.raw_last_error) == (False, last_error)


@pytest.mark.parametrize(
    "fields",
    [{}, {"start_pending": True}, {"start_pending": True, "last_error": "QUEUE_TIMEOUT"}],
    ids=["no-fields", "pending", "pending-with-error"],
)
async def test_a_started_frame_clears_start_pending(fields: dict[str, object]) -> None:
    api = _Api(
        {
            "id": "sbx",
            "status": "assigned",
            "version": 11,
            "start_pending": True,
            "start_timeout_at": _DEADLINE,
        }
    )
    sandbox = _sandbox(api, _ScriptedHub(_frame("running", 12, **fields)))

    await sandbox.start(timeout=30)

    # A running sandbox has no pending start, whatever the frame says.
    assert sandbox.start_pending is False
    assert sandbox.start_timeout_at is None


# ---------------------------------------------------------------------------
# Review follow-ups
# ---------------------------------------------------------------------------


async def test_a_restart_whose_start_leg_ends_stopped_without_the_fields_raises_the_terminal_state() -> None:
    # Reads that omit start_pending (batched items): the restart's steps decide, as before.
    api = _Api({"id": "sbx", "status": "stopping", "version": 20})
    hub = _ScriptedHub(
        _frame("running", 19), _frame("stopping", 21), _frame("assigned", 23), _frame("stopped", 24)
    )
    sandbox = _sandbox(api, hub, state="started")

    with pytest.raises(SandboxTerminalStateError) as raised:
        await sandbox.restart(timeout=30)

    assert not isinstance(raised.value, QueueTimeoutError)
    assert raised.value.operation == "restart"
    assert all(predicate.wake_version == 20 for predicate in hub.predicates)


async def test_a_fenced_resume_does_not_hold_reads_for_running() -> None:
    api = _Api({"id": "sbx", "status": "assigned", "version": 11, "start_pending": True})
    queries: list[object] = []

    class Hub(_ScriptedHub):
        async def wait(self, sandbox_id: str, predicate: _TargetPredicate, **options: object) -> WaitOutcome:
            read_query = options["read_query"]
            assert callable(read_query)
            queries.append(read_query())
            return await super().wait(sandbox_id, predicate, **options)  # type: ignore[arg-type]

    await _sandbox(api, Hub(_frame("running", 12)), state="paused").resume(timeout=30)
    await _sandbox(
        _Api({"id": "sbx", "status": "assigned"}), Hub(_frame("running", 12)), state="paused"
    ).resume(timeout=30)

    assert queries == [None, ("wait", "running")]


async def test_a_stop_that_cancelled_a_pending_resume_waits_for_paused() -> None:
    api = _Api({"id": "sbx", "status": "paused"})
    sandbox = _sandbox(api, _ScriptedHub(_frame("paused", 13)), state="paused")
    sandbox._update(start_pending=True)

    await sandbox.stop(timeout=30)

    assert sandbox.state == "paused"
    assert sandbox.start_pending is False


@pytest.mark.parametrize("accepted", ["stopping", "paused"])
async def test_an_accepted_stop_whose_wait_times_out_still_clears_the_pending_start(accepted: str) -> None:
    # Given a start waiting for capacity, and a stop whose wait sees only a
    # lagging frame that still says the start is pending.
    api = _Api({"id": "sbx", "status": accepted})
    hub = _ScriptedHub(_frame("assigned", 11, start_pending=True))
    sandbox = _sandbox(api, hub, state="starting")
    sandbox._update(start_pending=True, start_timeout_at=datetime(2026, 12, 22, 8, 56, tzinfo=timezone.utc))

    with pytest.raises(RequestTimeoutError):
        await sandbox.stop(timeout=30)

    assert (sandbox.start_pending, sandbox.start_timeout_at) == (False, None)


class _StopThenWakeHub(_ScriptedHub):
    """Holds the stop's wait (target ``stopped``) until ``release``, then ends
    it with ``stop_end`` (an outcome, or an error to raise); a wake's wait
    (target ``started``) waits until cancelled."""

    def __init__(self, stop_end: Union[WaitOutcome, BaseException]) -> None:
        super().__init__()
        self.release = asyncio.Event()
        self.stop_end = stop_end

    async def wait(
        self,
        sandbox_id: str,
        predicate: _TargetPredicate,
        *,
        on_observed: Callable[[WaitOutcome], None],
        **_options: object,
    ) -> WaitOutcome:
        if "started" in predicate.states:
            await asyncio.Event().wait()
        await self.release.wait()
        if isinstance(self.stop_end, BaseException):
            raise self.stop_end
        on_observed(self.stop_end)
        return self.stop_end


class _StopThenWakeApi(_Api):
    """Answers a stop with ``stop_version`` (none when ``None``) and a wake
    pending at ``wake_version``."""

    def __init__(self, stop_version: Optional[int] = None, wake_version: int = 7) -> None:
        super().__init__(None)
        self.stop_version = stop_version
        self.wake_version = wake_version

    async def send(self, spec: RequestSpec) -> object:
        if spec.method == "GET":
            return await super().send(spec)
        self.specs.append(spec)
        if spec.path.endswith("/stop"):
            stop: dict[str, object] = {"id": "sbx", "status": "stopping"}
            if self.stop_version is not None:
                stop["version"] = self.stop_version
            return stop
        return {
            "id": "sbx",
            "status": "assigned",
            "version": self.wake_version,
            "start_pending": True,
            "start_timeout_at": _DEADLINE,
        }


@pytest.mark.parametrize(
    "stop_end",
    [
        create_error("sandbox failed to reach the requested state before timeout", 408, "REQUEST_TIMEOUT", "SDK"),
        _frame("stopped", 6),
        asyncio.CancelledError(),
    ],
    ids=["timeout", "stopped", "cancelled"],
)
async def test_a_wake_accepted_while_a_stop_waits_stays_pending(stop_end: Union[WaitOutcome, BaseException]) -> None:
    # Given a stop waiting, and the same handle's resume accepted at version 7.
    hub = _StopThenWakeHub(stop_end)
    sandbox = _sandbox(_StopThenWakeApi(), hub, state="paused")
    sandbox._update(start_pending=True)
    stop = asyncio.create_task(sandbox.stop(timeout=30))
    await asyncio.sleep(0)
    resume = asyncio.create_task(sandbox.resume(timeout=30))
    for _ in range(5):
        await asyncio.sleep(0)
    assert sandbox.start_pending is True

    # When the stop's wait ends, however it ends.
    hub.release.set()
    with contextlib.suppress(RequestTimeoutError, asyncio.CancelledError):
        await stop
    resume.cancel()
    with contextlib.suppress(asyncio.CancelledError):
        await resume

    # Then the newer wake still shows as pending, with its deadline.
    assert sandbox.start_pending is True
    assert sandbox.start_timeout_at == datetime(2026, 12, 22, 8, 56, tzinfo=timezone.utc)


async def test_a_frame_from_before_the_latest_wake_keeps_its_fields() -> None:
    # Given a resume accepted at version 7, and the stop's wait (no fence)
    # ending on a frame from version 6 that says no start is pending.
    hub = _StopThenWakeHub(_frame("stopped", 6, start_pending=False, last_error="QUEUE_TIMEOUT"))
    sandbox = _sandbox(_StopThenWakeApi(), hub, state="paused")
    stop = asyncio.create_task(sandbox.stop(timeout=30))
    await asyncio.sleep(0)
    resume = asyncio.create_task(sandbox.resume(timeout=30))
    for _ in range(5):
        await asyncio.sleep(0)

    hub.release.set()
    await stop
    resume.cancel()
    with contextlib.suppress(asyncio.CancelledError):
        await resume

    # Then the frame's state is taken, but not its wake fields.
    assert sandbox.state == "stopped"
    assert (sandbox.start_pending, sandbox.raw_last_error) == (True, None)
    assert sandbox.start_timeout_at == datetime(2026, 12, 22, 8, 56, tzinfo=timezone.utc)
    assert sandbox._info.version == 7


async def test_a_read_from_before_the_latest_wake_keeps_its_fields() -> None:
    api = _Api({}, reads=[_detail("stopped", version=6, start_pending=False, last_error="QUEUE_TIMEOUT")])
    sandbox = _sandbox(api, None)
    sandbox._wake_version = 7
    sandbox._update(start_pending=True, start_timeout_at=datetime(2026, 12, 22, 8, 56, tzinfo=timezone.utc), version=7)

    await sandbox.refresh_data()
    sandbox._adopt_batch_item({k: v for k, v in _detail("stopped", version=6, start_pending=False).items()})

    assert (sandbox.state, sandbox.start_pending, sandbox.raw_last_error) == ("stopped", True, None)
    assert sandbox.start_timeout_at is not None

    # A read at the wake's version or newer is taken whole.
    api.reads = [_detail("stopped", version=8, start_pending=False, last_error="QUEUE_TIMEOUT")]
    await sandbox.refresh_data()
    assert (sandbox.start_pending, sandbox.start_timeout_at, sandbox.raw_last_error) == (False, None, "QUEUE_TIMEOUT")


async def test_a_macos_read_after_the_target_is_fenced() -> None:
    # The read that follows a started event is from before the start: ignored.
    api = _Api(
        {"id": "sbx", "status": "stopped", "version": 11, "start_pending": True},
        reads=[
            _detail("running", version=8, **{"class": "macos"}),
            _detail(
                "stopped", version=14, start_pending=False, last_error="QUEUE_TIMEOUT", **{"class": "macos"}
            ),
        ],
    )
    sandbox = _sandbox(api, _ScriptedHub(_frame("running", 12)))
    sandbox._update(sandbox_class="macos")

    with pytest.raises(QueueTimeoutError):
        await sandbox.start(timeout=30)


@respx.mock
async def test_a_header_only_retry_hint_reaches_the_error() -> None:
    respx.post("http://api.invalid/sandboxes/sbx/start").respond(
        503, headers={"Retry-After": "10"}, json={"code": "SERVICE_UNAVAILABLE", "message": "no runner"}
    )
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        with pytest.raises(daytona.v2.ServiceUnavailableError) as raised:
            await root.v2.start("sbx", timeout=5)

    assert raised.value.retry_after_seconds == 10


@respx.mock
async def test_a_body_retry_hint_wins_over_the_header() -> None:
    respx.post("http://api.invalid/sandboxes/sbx/start").respond(
        503, headers={"Retry-After": "10"}, json={"code": "SERVICE_UNAVAILABLE", "retry_after_seconds": 30}
    )
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        with pytest.raises(daytona.v2.ServiceUnavailableError) as raised:
            await root.v2.start("sbx", timeout=5)

    assert raised.value.retry_after_seconds == 30


def _events_off_hub() -> WaitHub:
    hub = WaitHub("http://api.invalid", "key", config=SandboxEventsConfig(enabled=False))
    hub._batch_min_interval_s = 0.01
    return hub


def _gets(api: _Api) -> list[RequestSpec]:
    return [spec for spec in api.specs if spec.method == "GET"]


async def test_a_fenced_wake_with_events_off_is_read_by_an_unheld_batch_wait() -> None:
    # Batch-wait items carry the start's fields: the item decides the wake.
    hub = _events_off_hub()
    api = _Api(
        {"id": "sbx", "status": "assigned", "version": 11, "start_pending": True},
        reads=[_detail("paused", version=12, start_pending=False, last_error="QUEUE_TIMEOUT")],
    )
    try:
        with pytest.raises(QueueTimeoutError):
            await _sandbox(api, hub, state="paused").resume(timeout=30)
    finally:
        await hub._close_hub()

    assert [(spec.path, spec.params) for spec in _gets(api)] == [("/sandboxes/batch-wait", {"ids": "sbx"})]


async def test_a_batch_item_without_start_pending_is_followed_by_a_plain_read() -> None:
    # An older server's item omits the start's fields: the wake is read plainly.
    hub = _events_off_hub()
    api = _Api(
        {"id": "sbx", "status": "assigned", "version": 11, "start_pending": True},
        reads=[
            _detail("paused", version=12),
            _detail("paused", version=12, start_pending=False, last_error="QUEUE_TIMEOUT"),
        ],
    )
    try:
        with pytest.raises(QueueTimeoutError):
            await _sandbox(api, hub, state="paused").resume(timeout=30)
    finally:
        await hub._close_hub()

    assert [spec.path for spec in _gets(api)] == ["/sandboxes/batch-wait", "/sandboxes/sbx"]


@pytest.mark.parametrize("verb", ["start", "resume", "restart"])
@pytest.mark.parametrize("batch", ["omitted", "501"])
async def test_a_failed_or_omitting_batch_wait_is_followed_by_a_plain_read(verb: str, batch: str) -> None:
    # Given a fenced wake (events off) whose batch-wait omits the sandbox or
    # is not served, and a plain read that says the start timed out.
    hub = _events_off_hub()

    class BatchlessApi(_Api):
        async def send(self, spec: RequestSpec) -> object:
            if spec.path == "/sandboxes/batch-wait":
                self.specs.append(spec)
                if batch == "501":
                    raise create_error("not implemented", 501, "NOT_IMPLEMENTED", "API")
                return {"sandboxes": []}
            return await super().send(spec)

    api = BatchlessApi(
        {"id": "sbx", "status": "stopping" if verb == "restart" else "assigned", "version": 10},
        reads=[_detail("stopped", version=11, start_pending=False, last_error="QUEUE_TIMEOUT")],
    )
    state = {"start": "stopped", "resume": "paused", "restart": "started"}[verb]
    try:
        # Then the plain read decides the wake.
        with pytest.raises(QueueTimeoutError):
            await getattr(_sandbox(api, hub, state=state), verb)(timeout=30)
    finally:
        await hub._close_hub()

    assert [spec.path for spec in _gets(api)] == ["/sandboxes/batch-wait", "/sandboxes/sbx"]


@pytest.mark.parametrize(
    ("pending", "queue_timeout"),
    [("absent", False), (None, False), (False, True)],
    ids=["start-pending-absent", "start-pending-null", "start-pending-false"],
)
async def test_only_a_settled_start_raises_queue_timeout(pending: object, queue_timeout: bool) -> None:
    # Given a fenced resume accepted at version 5, and a read at version 6
    # that shows it stopped with last_error QUEUE_TIMEOUT.
    hub = _events_off_hub()
    read = _detail("stopped", version=6, last_error="QUEUE_TIMEOUT")
    if pending != "absent":
        read["start_pending"] = pending
    api = _Api({"id": "sbx", "status": "assigned", "version": 5, "start_pending": True}, reads=[read])
    try:
        with pytest.raises(SandboxTerminalStateError) as raised:
            await _sandbox(api, hub, state="paused").resume(timeout=30)
    finally:
        await hub._close_hub()

    # Then only a read that says the start is no longer pending is a queue
    # timeout; the others end the resume as its own failure state.
    assert isinstance(raised.value, QueueTimeoutError) is queue_timeout
    assert raised.value.raw_state == "stopped"


def test_a_start_timed_out_cause_without_a_settled_start_is_no_queue_timeout() -> None:
    fenced = _TargetPredicate(states=frozenset({"started"}), terminal_states=frozenset({"stopped"}), wake_version=5)
    frame = WaitOutcome("stopped", "stopped", version=6, cause="start_timed_out")

    assert type(_terminal_error("sbx", fenced, frame)) is SandboxTerminalStateError
    settled = dataclasses.replace(frame, start_pending=False)
    assert isinstance(_terminal_error("sbx", fenced, settled), QueueTimeoutError)


class _SharedApi(_Api):
    """One reader for many sandboxes: each GET of a sandbox answers that
    sandbox's next scripted read (the last one repeats)."""

    def __init__(self, accepted: dict[str, object], reads: dict[str, list[dict[str, object]]]) -> None:
        super().__init__(accepted)
        self.by_id = reads

    async def send(self, spec: RequestSpec) -> object:
        self.specs.append(spec)
        sandbox_id = spec.path.split("/")[2]
        if spec.method != "GET":
            return {**self.accepted, "id": sandbox_id}
        if sandbox_id == "batch-wait":
            return {"sandboxes": [self._next(i) for i in str(spec.params["ids"]).split(",")]}
        return self._next(sandbox_id)

    def _next(self, sandbox_id: str) -> dict[str, object]:
        reads = self.by_id[sandbox_id]
        return reads.pop(0) if len(reads) > 1 else reads[0]


@pytest.mark.parametrize("verb", ["start", "resume", "restart"])
async def test_fenced_wakes_with_events_off_share_unheld_batch_waits(verb: str) -> None:
    # Given the events stream off and fenced wakes of many sandboxes waiting
    # at once through one client (one reader, so one hub slot table).
    hub = _events_off_hub()
    ids = [f"sbx{i}" for i in range(5)]
    api = _SharedApi(
        {"status": "stopping" if verb == "restart" else "assigned", "version": 11},
        {
            sandbox_id: [
                _detail("assigned", id=sandbox_id, version=12, start_pending=True),
                _detail("assigned", id=sandbox_id, version=12, start_pending=True),
                _detail("running", id=sandbox_id, version=13, start_pending=False),
            ]
            for sandbox_id in ids
        },
    )
    state = {"start": "stopped", "resume": "paused", "restart": "started"}[verb]
    try:
        await asyncio.gather(
            *(getattr(_sandbox(api, hub, state=state, sandbox_id=i), verb)(timeout=30) for i in ids)
        )
    finally:
        await hub._close_hub()

    # Then the sandboxes share unheld batch-waits, fewer requests than one
    # read of each per hub round, and none is read on its own.
    gets = _gets(api)
    assert all(spec.path == "/sandboxes/batch-wait" and set(spec.params) == {"ids"} for spec in gets)
    assert len(gets) < len(ids) * 3


async def test_a_plain_read_that_ends_a_fenced_wake_clears_its_deadline() -> None:
    # Given a start that waited in the queue with a deadline.
    hub = _events_off_hub()
    api = _Api(
        {"id": "sbx", "status": "assigned", "version": 11, "start_pending": True, "start_timeout_at": _DEADLINE},
        reads=[_detail("running", version=12, start_pending=False)],
    )
    sandbox = _sandbox(api, hub)
    try:
        await sandbox.start(timeout=30)
    finally:
        await hub._close_hub()

    # Then the plain read that ended it is the whole sandbox: nothing is pending.
    assert (sandbox.state, sandbox.start_pending, sandbox.start_timeout_at) == ("started", False, None)


async def test_a_plain_read_that_times_a_fenced_wake_out_clears_its_deadline() -> None:
    hub = _events_off_hub()
    api = _Api(
        {"id": "sbx", "status": "assigned", "version": 11, "start_pending": True, "start_timeout_at": _DEADLINE},
        reads=[_detail("stopped", version=12, start_pending=False, last_error="QUEUE_TIMEOUT")],
    )
    sandbox = _sandbox(api, hub)
    try:
        with pytest.raises(QueueTimeoutError):
            await sandbox.start(timeout=30)
    finally:
        await hub._close_hub()

    assert (sandbox.start_pending, sandbox.start_timeout_at, sandbox.raw_last_error) == (
        False,
        None,
        "QUEUE_TIMEOUT",
    )


async def test_a_batched_running_item_clears_the_pending_start() -> None:
    # Given a start that ran its budget out in the queue, and a later
    # wait(until="started") read in batches (events off), whose items carry
    # neither start_pending nor start_timeout_at.
    hub = _events_off_hub()
    item = {k: v for k, v in _detail("running", version=13).items() if k != "toolbox_proxy_url"}

    class BatchApi(_Api):
        async def send(self, spec: RequestSpec) -> object:
            self.specs.append(spec)
            assert spec.path == "/sandboxes/batch-wait"
            return {"sandboxes": [item]}

    api = BatchApi(None)
    sandbox = _sandbox(api, hub)
    sandbox._update(start_pending=True, start_timeout_at=datetime(2026, 12, 22, 8, 56, tzinfo=timezone.utc))
    try:
        await sandbox.wait(until="started", timeout=30)
    finally:
        await hub._close_hub()

    # Then the running sandbox has no pending start.
    assert (sandbox.state, sandbox.start_pending, sandbox.start_timeout_at) == ("started", False, None)


def test_a_batch_item_with_the_wake_fields_replaces_the_handles() -> None:
    # Given a handle whose start was pending with a deadline.
    sandbox = _sandbox(_Api(None), None)
    sandbox._update(start_pending=True, start_timeout_at=datetime(2026, 12, 22, 8, 56, tzinfo=timezone.utc))
    item = {k: v for k, v in _detail("stopped", version=13).items() if k != "toolbox_proxy_url"}

    # When an item says the start timed out in the queue.
    sandbox._adopt_batch_item({**item, "start_pending": False, "start_timeout_at": None, "last_error": "QUEUE_TIMEOUT"})
    assert (sandbox.start_pending, sandbox.start_timeout_at, sandbox.raw_last_error) == (False, None, "QUEUE_TIMEOUT")

    # And a newer one says a new start is pending, with no error (null).
    sandbox._adopt_batch_item(
        {**item, "version": 14, "start_pending": True, "start_timeout_at": _DEADLINE, "last_error": None}
    )
    assert (sandbox.start_pending, sandbox.raw_last_error) == (True, None)
    assert sandbox.start_timeout_at == datetime(2026, 12, 22, 8, 56, tzinfo=timezone.utc)


def test_a_batched_item_of_another_state_keeps_the_pending_start() -> None:
    sandbox = _sandbox(_Api(None), None)
    deadline = datetime(2026, 12, 22, 8, 56, tzinfo=timezone.utc)
    sandbox._update(start_pending=True, start_timeout_at=deadline)

    sandbox._adopt_batch_item({k: v for k, v in _detail("stopped", version=13).items() if k != "toolbox_proxy_url"})

    assert (sandbox.start_pending, sandbox.start_timeout_at) == (True, deadline)


async def test_a_macos_start_a_plain_read_ended_reads_it_only_once() -> None:
    # The plain read that resolved the wait (after an item without the
    # start's fields) already carries the boot mode and reservation.
    hub = _events_off_hub()
    api = _Api(
        {"id": "sbx", "status": "stopped", "version": 11, "start_pending": True},
        reads=[
            _detail("running", version=12, **{"class": "macos"}),
            _detail("running", version=12, start_pending=False, **{"class": "macos"}),
        ],
    )
    sandbox = _sandbox(api, hub)
    sandbox._update(sandbox_class="macos")
    try:
        await sandbox.start(timeout=30)
    finally:
        await hub._close_hub()

    assert sandbox.state == "started"
    assert [spec.path for spec in _gets(api)] == ["/sandboxes/batch-wait", "/sandboxes/sbx"]


_STOP_ENDS = pytest.mark.parametrize(
    "stop_end",
    [
        create_error("sandbox failed to reach the requested state before timeout", 408, "REQUEST_TIMEOUT", "SDK"),
        _frame("stopped", 8),
    ],
    ids=["timeout", "stopped"],
)


async def _stop_with_a_wake_answered_during_its_wait(
    api: _StopThenWakeApi, stop_end: Union[WaitOutcome, BaseException]
) -> AsyncSandbox:
    hub = _StopThenWakeHub(stop_end)
    sandbox = _sandbox(api, hub, state="paused")
    sandbox._update(start_pending=True)
    stop = asyncio.create_task(sandbox.stop(timeout=30))
    await asyncio.sleep(0)
    resume = asyncio.create_task(sandbox.resume(timeout=30))
    for _ in range(5):
        await asyncio.sleep(0)
    hub.release.set()
    with contextlib.suppress(RequestTimeoutError):
        await stop
    resume.cancel()
    with contextlib.suppress(asyncio.CancelledError):
        await resume
    return sandbox


@_STOP_ENDS
async def test_a_delayed_answer_to_a_wake_the_stop_cancelled_does_not_keep_it_pending(
    stop_end: Union[WaitOutcome, BaseException],
) -> None:
    # Given a stop accepted at version 6, and the answer to a resume the server
    # accepted before it (version 5) arriving while the stop waits.
    sandbox = await _stop_with_a_wake_answered_during_its_wait(_StopThenWakeApi(6, 5), stop_end)

    # Then the stop cancelled that wake: nothing is pending.
    assert (sandbox.start_pending, sandbox.start_timeout_at) == (False, None)


@_STOP_ENDS
async def test_a_wake_accepted_after_the_stops_version_stays_pending(
    stop_end: Union[WaitOutcome, BaseException],
) -> None:
    sandbox = await _stop_with_a_wake_answered_during_its_wait(_StopThenWakeApi(6, 7), stop_end)

    assert sandbox.start_pending is True
    assert sandbox.start_timeout_at == datetime(2026, 12, 22, 8, 56, tzinfo=timezone.utc)


async def test_a_delayed_wake_answer_after_the_stop_returned_is_not_adopted() -> None:
    hub = _StopThenWakeHub(_frame("stopped", 6))
    hub.release.set()
    sandbox = _sandbox(_StopThenWakeApi(6), hub, state="started")
    await sandbox.stop(timeout=30)

    sandbox._adopt_wake(_WakeAccepted(version=5, start_timeout_at=datetime(2026, 12, 22, tzinfo=timezone.utc)))

    assert (sandbox.start_pending, sandbox.start_timeout_at) == (False, None)
    assert sandbox._wakes == 0


async def test_a_stop_older_than_an_adopted_wake_does_not_clear_it() -> None:
    # Given a resume accepted at version 7 whose answer arrived first, and a
    # stop the server accepted before it (version 6).
    hub = _StopThenWakeHub(create_error("timed out", 408, "REQUEST_TIMEOUT", "SDK"))
    hub.release.set()
    sandbox = _sandbox(_StopThenWakeApi(6), hub, state="paused")
    sandbox._adopt_wake(_WakeAccepted(version=7, start_timeout_at=datetime(2026, 12, 22, tzinfo=timezone.utc)))

    with pytest.raises(RequestTimeoutError):
        await sandbox.stop(timeout=30)

    assert sandbox.start_pending is True
    assert sandbox.start_timeout_at == datetime(2026, 12, 22, tzinfo=timezone.utc)


async def test_a_read_older_than_the_stop_keeps_the_stops_clear() -> None:
    # Given a wake accepted at version 5, then a stop accepted at version 6.
    hub = _StopThenWakeHub(_frame("stopped", 6))
    hub.release.set()
    api = _StopThenWakeApi(6)
    api.reads = [_detail("stopped", version=5, start_pending=True)]
    sandbox = _sandbox(api, hub, state="paused")
    sandbox._adopt_wake(_WakeAccepted(version=5, start_timeout_at=datetime(2026, 12, 22, tzinfo=timezone.utc)))
    await sandbox.stop(timeout=30)

    # When a refresh from before the stop (version 5) says a start is pending.
    await sandbox.refresh_data()

    # Then the stop's clear stands.
    assert (sandbox.start_pending, sandbox.start_timeout_at) == (False, None)


@pytest.mark.parametrize(
    "stop_end",
    [
        create_error("sandbox failed to reach the requested state before timeout", 408, "REQUEST_TIMEOUT", "SDK"),
        _frame("stopped", 6),
        _frame("stopped", 8),
    ],
    ids=["timeout", "stopped-at-the-stop", "stopped-later"],
)
async def test_a_pending_start_a_refresh_saw_after_the_stop_stays_pending(
    stop_end: Union[WaitOutcome, BaseException],
) -> None:
    # Given a stop accepted at version 6, and a refresh during its wait that
    # shows another caller's start, pending at version 7.
    hub = _StopThenWakeHub(stop_end)
    api = _StopThenWakeApi(6)
    api.reads = [_detail("stopped", version=7, start_pending=True, start_timeout_at=_DEADLINE)]
    sandbox = _sandbox(api, hub, state="started")
    stop = asyncio.create_task(sandbox.stop(timeout=30))
    for _ in range(3):
        await asyncio.sleep(0)
    await sandbox.refresh_data()
    assert sandbox.start_pending is True

    # When the stop's wait ends.
    hub.release.set()
    with contextlib.suppress(RequestTimeoutError):
        await stop

    # Then the newer start still shows as pending, with its deadline.
    assert sandbox.start_pending is True
    assert sandbox.start_timeout_at == datetime(2026, 12, 22, 8, 56, tzinfo=timezone.utc)


async def test_a_batch_item_without_start_pending_does_not_mark_a_later_pending_start() -> None:
    # Given a start seen pending at version 5, then a batch item at version 7
    # that omits start_pending (the handle keeps its own, but the item said
    # nothing about it).
    hub = _StopThenWakeHub(_frame("stopped", 8))
    hub.release.set()
    api = _StopThenWakeApi(6)
    api.reads = [_detail("stopped", version=5, start_pending=True, start_timeout_at=_DEADLINE)]
    sandbox = _sandbox(api, hub, state="stopped")
    await sandbox.refresh_data()
    sandbox._adopt_batch_item({"id": "sbx", "status": "stopped", "version": 7})
    assert sandbox.start_pending is True

    # When a stop is accepted at version 6.
    await sandbox.stop(timeout=30)

    # Then it cancels that start: only version 5 said it was pending.
    assert (sandbox.start_pending, sandbox.start_timeout_at) == (False, None)


async def test_a_pending_start_seen_before_the_stop_is_cleared() -> None:
    hub = _StopThenWakeHub(_frame("stopped", 6))
    hub.release.set()
    api = _StopThenWakeApi(6)
    api.reads = [_detail("stopped", version=5, start_pending=True, start_timeout_at=_DEADLINE)]
    sandbox = _sandbox(api, hub, state="stopped")
    await sandbox.refresh_data()

    await sandbox.stop(timeout=30)

    assert (sandbox.start_pending, sandbox.start_timeout_at) == (False, None)


async def test_a_read_without_a_version_keeps_an_accepted_wakes_fields() -> None:
    # Given a wake accepted at version 7, still waiting for capacity.
    api = _Api(None, reads=[_detail("stopped", start_pending=False, last_error="QUEUE_TIMEOUT")])
    sandbox = _sandbox(api, None, state="stopped")
    deadline = datetime(2026, 12, 22, tzinfo=timezone.utc)
    sandbox._adopt_wake(_WakeAccepted(version=7, start_timeout_at=deadline, start_pending=True))

    # When a refresh without a version says the start is over.
    await sandbox.refresh_data()

    # Then it cannot be placed after the wake: the wake's fields stand.
    assert (sandbox.start_pending, sandbox.start_timeout_at, sandbox.raw_last_error) == (True, deadline, None)
    assert sandbox._info.version == 7


async def test_a_read_without_a_version_keeps_an_accepted_stops_clear() -> None:
    hub = _StopThenWakeHub(_frame("stopped", 6))
    hub.release.set()
    api = _StopThenWakeApi(6)
    api.reads = [_detail("stopped", start_pending=True, start_timeout_at=_DEADLINE)]
    sandbox = _sandbox(api, hub, state="started")
    await sandbox.stop(timeout=30)

    await sandbox.refresh_data()

    assert (sandbox.start_pending, sandbox.start_timeout_at) == (False, None)


async def test_without_versions_anywhere_a_read_still_replaces_the_wake_fields() -> None:
    api = _Api(None, reads=[_detail("stopped", start_pending=True, start_timeout_at=_DEADLINE)])
    sandbox = _sandbox(api, None, state="stopped")

    await sandbox.refresh_data()

    assert sandbox.start_pending is True
    assert sandbox.start_timeout_at == datetime(2026, 12, 22, 8, 56, tzinfo=timezone.utc)


class _HeldWakeApi(_Api):
    """Answers a stop at once, without a version, and holds a start's
    unversioned answer (pending until the deadline) until ``release``."""

    def __init__(self) -> None:
        super().__init__(None)
        self.release = asyncio.Event()

    async def send(self, spec: RequestSpec) -> object:
        if spec.method == "GET":
            return await super().send(spec)
        self.specs.append(spec)
        if spec.path.endswith("/stop"):
            return {"id": "sbx", "status": "stopping"}
        await self.release.wait()
        return {"id": "sbx", "status": "stopped", "start_pending": True, "start_timeout_at": _DEADLINE}


async def test_an_unversioned_wake_answer_sent_before_a_stop_does_not_undo_it() -> None:
    # Given a start sent, then a stop sent and accepted while the start's
    # answer is still on its way (no versions anywhere).
    hub = _StopThenWakeHub(WaitOutcome("stopped", "stopped", start_pending=True))
    api = _HeldWakeApi()
    sandbox = _sandbox(api, hub)
    sandbox._update(raw_last_error="QUEUE_TIMEOUT")
    start = asyncio.create_task(sandbox.start(timeout=30))
    await asyncio.sleep(0)
    stop = asyncio.create_task(sandbox.stop(timeout=30))
    for _ in range(5):
        await asyncio.sleep(0)
    assert [spec.path for spec in api.posts()] == ["/sandboxes/sbx/start", "/sandboxes/sbx/stop"]

    # When the start's answer arrives, pending until the deadline.
    api.release.set()
    for _ in range(5):
        await asyncio.sleep(0)

    # Then the stop's clear stands, and the start's answer counts as no wake.
    assert (sandbox.start_pending, sandbox.start_timeout_at) == (False, None)
    assert sandbox.raw_last_error == "QUEUE_TIMEOUT"
    assert sandbox._wakes == 0

    # And the stop's final clear still runs once its wait ends.
    hub.release.set()
    await stop
    assert (sandbox.start_pending, sandbox.start_timeout_at) == (False, None)
    start.cancel()
    with contextlib.suppress(asyncio.CancelledError):
        await start


async def test_an_unversioned_wake_answer_sent_before_a_refused_stop_applies() -> None:
    # Given a start sent, then a stop sent and refused while the start's
    # answer is still on its way.
    class RefusedStopApi(_HeldWakeApi):
        async def send(self, spec: RequestSpec) -> object:
            if spec.path.endswith("/stop"):
                self.specs.append(spec)
                raise create_error("sandbox is not running", 409, "CONFLICT", "API")
            return await super().send(spec)

    hub = _StopThenWakeHub(WaitOutcome("stopped", "stopped", start_pending=True))
    api = RefusedStopApi()
    sandbox = _sandbox(api, hub)
    start = asyncio.create_task(sandbox.start(timeout=30))
    await asyncio.sleep(0)
    with pytest.raises(ConflictError):
        await sandbox.stop(timeout=30)

    # When the start's answer arrives, pending until the deadline.
    api.release.set()
    for _ in range(5):
        await asyncio.sleep(0)

    # Then the refused stop cancelled nothing: the start is pending.
    assert sandbox.start_pending is True
    assert sandbox.start_timeout_at == datetime(2026, 12, 22, 8, 56, tzinfo=timezone.utc)
    assert sandbox._wakes == 1
    start.cancel()
    with contextlib.suppress(asyncio.CancelledError):
        await start


async def test_an_unversioned_wake_answer_sent_after_a_stop_applies() -> None:
    hub = _StopThenWakeHub(_frame("stopped", 1))
    hub.release.set()
    api = _HeldWakeApi()
    api.release.set()
    sandbox = _sandbox(api, hub, state="started")
    await sandbox.stop(timeout=30)
    sandbox._update(raw_last_error="QUEUE_TIMEOUT")

    start = asyncio.create_task(sandbox.start(timeout=30))
    for _ in range(5):
        await asyncio.sleep(0)

    assert sandbox.start_pending is True
    assert sandbox.start_timeout_at == datetime(2026, 12, 22, 8, 56, tzinfo=timezone.utc)
    assert (sandbox.raw_last_error, sandbox._wakes) == (None, 1)
    start.cancel()
    with contextlib.suppress(asyncio.CancelledError):
        await start


@pytest.mark.parametrize("lagging_refresh", [False, True], ids=["no-refresh", "lagging-refresh"])
async def test_a_late_versioned_wake_answer_older_than_an_observed_end_is_not_adopted(lagging_refresh: bool) -> None:
    # Given a start whose answer (version 5) is delayed, and the same handle's
    # unversioned stop that ends on stopped at version 6, no start pending
    # (and perhaps a lagging refresh that reads version 4 after it).
    class HeldVersionedWakeApi(_HeldWakeApi):
        async def send(self, spec: RequestSpec) -> object:
            answer = await super().send(spec)
            if spec.path.endswith("/start"):
                return {**answer, "version": 5}  # type: ignore[dict-item]
            return answer

    class RecordingHub(_StopThenWakeHub):
        async def wait(self, sandbox_id: str, predicate: _TargetPredicate, **options: object) -> WaitOutcome:
            self.predicates.append(predicate)
            return await super().wait(sandbox_id, predicate, **options)  # type: ignore[arg-type]

    hub = RecordingHub(_frame("stopped", 6, start_pending=False))
    hub.release.set()
    api = HeldVersionedWakeApi()
    sandbox = _sandbox(api, hub)
    start = asyncio.create_task(sandbox.start(timeout=30))
    await asyncio.sleep(0)
    await sandbox.stop(timeout=30)
    assert (sandbox.start_pending, sandbox._info.version) == (False, 6)
    if lagging_refresh:
        api.reads = [_detail("stopped", version=4, start_pending=False)]
        await sandbox.refresh_data()
        assert (sandbox.start_pending, sandbox._seen_version) == (False, 6)

    # When the start's answer arrives, pending until the deadline.
    api.release.set()
    for _ in range(5):
        await asyncio.sleep(0)

    # Then the pending start the handle already saw end does not come back,
    # while the start's own wait is still fenced at its version.
    assert (sandbox.start_pending, sandbox.start_timeout_at) == (False, None)
    assert (sandbox._wakes, sandbox._wake_version) == (0, None)
    assert [p.wake_version for p in hub.predicates] == [None, 5]
    start.cancel()
    with contextlib.suppress(asyncio.CancelledError):
        await start


async def test_a_delayed_read_older_than_one_the_handle_took_keeps_its_wake_fields() -> None:
    # Given a resume accepted at version 11, then an unversioned stop whose
    # wait ends on paused at version 12, no start pending.
    hub = _StopThenWakeHub(_frame("paused", 12, start_pending=False))
    hub.release.set()
    api = _StopThenWakeApi(None, 11)
    sandbox = _sandbox(api, hub, state="paused")
    resume = asyncio.create_task(sandbox.resume(timeout=30))
    for _ in range(3):
        await asyncio.sleep(0)
    assert (sandbox._wake_version, sandbox.start_pending) == (11, True)
    await sandbox.stop(timeout=30)

    # When a delayed read from version 11 says the start is pending.
    api.reads = [_detail("paused", version=11, start_pending=True, start_timeout_at=_DEADLINE)]
    await sandbox.refresh_data()

    # Then the newer end the handle took stands.
    assert (sandbox.start_pending, sandbox.start_timeout_at) == (False, None)
    resume.cancel()
    with contextlib.suppress(asyncio.CancelledError):
        await resume


def test_each_attempt_of_a_lifecycle_request_takes_the_next_send_number() -> None:
    sandbox = _sandbox(_Api(None), None)
    spec, submitted = sandbox._submitted(RequestSpec("POST", "/sandboxes/sbx/start"))
    first = submitted()
    _, other = sandbox._submitted(RequestSpec("POST", "/sandboxes/sbx/stop"))

    assert spec.on_send is not None
    spec.on_send()

    assert first < other() < submitted()


async def test_a_late_answer_to_an_older_wake_keeps_the_newer_wakes_fields() -> None:
    # Given a resume accepted at version 7 whose answer arrived first, then the
    # late answer to a start the server accepted at version 5.
    newer = datetime(2026, 12, 22, 9, tzinfo=timezone.utc)
    hub = _StopThenWakeHub(create_error("timed out", 408, "REQUEST_TIMEOUT", "SDK"))
    hub.release.set()
    sandbox = _sandbox(_StopThenWakeApi(6), hub, state="paused")
    sandbox._adopt_wake(_WakeAccepted(version=7, start_timeout_at=newer, start_pending=True))
    sandbox._adopt_wake(_WakeAccepted(version=5, start_timeout_at=datetime(2026, 12, 22, tzinfo=timezone.utc)))

    # Then the newer wake's fields stand, and its count is one.
    assert (sandbox.start_pending, sandbox.start_timeout_at, sandbox._wake_version) == (True, newer, 7)
    assert sandbox._wakes == 1

    # And a stop accepted at version 6 does not clear the newer wake.
    with pytest.raises(RequestTimeoutError):
        await sandbox.stop(timeout=30)
    assert (sandbox.start_pending, sandbox.start_timeout_at) == (True, newer)
