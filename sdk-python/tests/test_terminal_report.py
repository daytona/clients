# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""A terminal state the events hub reports is confirmed by the snapshot of a
fresh subscribe, never by an HTTP read: a target state returns, a terminal
state raises with the snapshot's state and reason, and any other state means
the report was stale, so the wait goes on.

The hub can report a state it held before the new request's frames arrive: an
``error`` from an earlier wait, while a DELETE already moves the sandbox to
``destroying``. The TypeScript twin is ``tests/terminal-report.test.ts``.
"""

from __future__ import annotations

import asyncio
import contextlib
from collections.abc import AsyncIterator

import httpx
import pytest
import respx
from _handles import lazy_sandbox
from test_events import FakeConnector, FakeWS
from test_events_socket_only import _Api, _subscribed, _ticket, _until

import daytona.v2._events as events_module
from daytona.v2 import SandboxTerminalStateError
from daytona.v2._events import _TargetPredicate
from daytona.v2.daytona import AsyncDaytona
from daytona.v2.sandbox import AsyncSandbox
from daytona.v2.types import DaytonaConfig

pytestmark = pytest.mark.anyio

_ID = "abc-region-a"


class _Held:
    """A client whose hub holds ``state`` for the sandbox from an earlier wait
    (a background waiter keeps the subscription alive)."""

    def __init__(self, client: AsyncDaytona, ws: FakeWS, api: _Api, keeper: asyncio.Task[object]) -> None:
        self.client = client
        self.ws = ws
        self.api = api
        self.keeper = keeper

    def sandbox(self) -> AsyncSandbox:
        return lazy_sandbox(self.client, _ID)

    def frame(self, kind: str, status: str, version: int, error: str | None = None) -> None:
        self.ws.inject({"type": kind, "id": _ID, "status": status, "version": version, "error": error})


@contextlib.asynccontextmanager
async def _holding(monkeypatch: pytest.MonkeyPatch, state: str) -> AsyncIterator[_Held]:
    monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "1")
    monkeypatch.setenv("DAYTONA_V2_API_URL", "https://api.test")
    fc = FakeConnector()
    monkeypatch.setattr(events_module, "_default_connector", fc)
    client = AsyncDaytona(DaytonaConfig(api_key="dtn_test_key"))
    api = _Api(lambda _sid: "running")
    ws = fc.prepare()
    with respx.mock(assert_all_called=False) as router:
        api.install(router, _ticket)
        router.delete(f"https://api.test/sandboxes/{_ID}").mock(return_value=httpx.Response(202, json={}))
        router.post(f"https://api.test/sandboxes/{_ID}/pause").mock(return_value=httpx.Response(202, json={}))
        hub = client._acquire_hub()
        assert hub is not None
        keeper: asyncio.Task[object] = asyncio.create_task(
            hub.wait(
                _ID,
                _TargetPredicate(states=frozenset({"destroyed"}), terminal_states=frozenset()),
                timeout=60,
            )
        )
        await _until(lambda: len(_subscribed(ws)) == 1)
        ws.inject(
            {"type": "snapshot", "id": _ID, "status": state, "version": 1, "error": "an earlier failure"}
        )
        await _until(lambda: any(sock.states.get(_ID) is not None for sock in hub._sockets.values()))
        held = _Held(client, ws, api, keeper)
        try:
            yield held
        finally:
            keeper.cancel()
            # A NOT_FOUND ends the background waiter too.
            with contextlib.suppress(asyncio.CancelledError, Exception):
                await keeper
            await client.close()
    # No sandbox was read over HTTP: the socket decided every case.
    assert api.single_reads == []
    assert api.batches == []


async def test_a_held_error_then_destroying_waits_on_until_the_delete_finishes(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    async with _holding(monkeypatch, "failed") as held:
        sandbox = held.sandbox()
        task = asyncio.create_task(sandbox.delete(timeout=10))
        # The held `error` is confirmed by re-subscribing the id...
        await _until(lambda: len(_subscribed(held.ws)) == 2)
        # ...and the snapshot shows the deletion going on: the report was stale.
        held.frame("snapshot", "deleting", 2)
        await asyncio.sleep(0.05)
        assert not task.done()
        held.frame("event", "deleted", 3)
        await asyncio.wait_for(task, timeout=5)
        assert sandbox.state == "destroyed"


async def test_a_held_error_then_not_found_is_a_finished_delete(monkeypatch: pytest.MonkeyPatch) -> None:
    async with _holding(monkeypatch, "failed") as held:
        sandbox = held.sandbox()
        task = asyncio.create_task(sandbox.delete(timeout=10))
        await _until(lambda: len(_subscribed(held.ws)) == 2)
        held.ws.inject({"type": "error", "id": _ID, "code": "NOT_FOUND", "was_known": True})
        await asyncio.wait_for(task, timeout=5)
        assert sandbox.state == "destroyed"


@pytest.mark.parametrize(("confirmed", "reason"), [("failed", "deletion did not finish"), ("lost", None)])
async def test_a_held_error_confirmed_by_the_snapshot_raises_with_the_snapshot_state(
    monkeypatch: pytest.MonkeyPatch, confirmed: str, reason: str | None
) -> None:
    async with _holding(monkeypatch, "failed") as held:
        sandbox = held.sandbox()
        task = asyncio.create_task(sandbox.wait(until="destroyed", timeout=10))
        await _until(lambda: len(_subscribed(held.ws)) == 2)
        held.frame("snapshot", confirmed, 2, reason)
        with pytest.raises(SandboxTerminalStateError) as raised:
            await asyncio.wait_for(task, timeout=5)
        # The snapshot's wire status and reason, never the held report's.
        assert (raised.value.state, raised.value.raw_state, raised.value.reason) == (
            "error",
            confirmed,
            reason,
        )
        assert (sandbox.state, sandbox.raw_state, sandbox.error) == ("error", confirmed, reason)


async def test_a_held_terminal_state_then_starting_waits_on_until_started(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    async with _holding(monkeypatch, "lost") as held:
        sandbox = held.sandbox()
        task = asyncio.create_task(sandbox.wait(until="started", timeout=10))
        await _until(lambda: len(_subscribed(held.ws)) == 2)
        held.frame("snapshot", "booting", 2)
        await asyncio.sleep(0.05)
        assert not task.done()
        held.frame("event", "running", 3)
        await asyncio.wait_for(task, timeout=5)
        assert sandbox.state == "started"


async def test_a_held_state_before_a_pause_is_its_failure_only_once_a_snapshot_shows_it(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # For a pause, `started` is the failure state and also the state before
    # it: the hub's held `running` is confirmed by a snapshot first.
    async with _holding(monkeypatch, "running") as held:
        sandbox = held.sandbox()
        task = asyncio.create_task(sandbox.pause(timeout=10))
        await _until(lambda: len(_subscribed(held.ws)) == 2)
        held.frame("snapshot", "pausing", 2)
        await asyncio.sleep(0.05)
        assert not task.done()
        held.frame("event", "paused", 3)
        await asyncio.wait_for(task, timeout=5)
        assert sandbox.state == "paused"


async def test_a_terminal_event_during_a_wait_is_confirmed_by_one_read_before_it_raises(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    async with _holding(monkeypatch, "booting") as held:
        held.api.status = lambda _sid: "failed"
        sandbox = held.sandbox()
        task = asyncio.create_task(sandbox.wait(until="started", timeout=10))
        await _until(lambda: len(_subscribed(held.ws)) == 2)
        held.frame("snapshot", "booting", 2)
        held.frame("event", "failed", 3, "the guest crashed")
        # One read of the sandbox confirms it, and its state raises.
        with pytest.raises(SandboxTerminalStateError) as raised:
            await asyncio.wait_for(task, timeout=5)
        assert raised.value.raw_state == "failed"
        assert held.api.single_reads == [_ID]
        held.api.single_reads.clear()


async def test_an_unconfirmed_terminal_report_runs_the_wait_out(monkeypatch: pytest.MonkeyPatch) -> None:
    # The confirming snapshot never comes: the report alone decides nothing,
    # and the wait times out (the live socket keeps its waiters off HTTP).
    async with _holding(monkeypatch, "failed") as held:
        hub = held.client._acquire_hub()
        assert hub is not None
        # No final check: its read would decide this short wait.
        hub._final_check_reserve_s = 0.0
        sandbox = held.sandbox()
        with pytest.raises(Exception) as raised:
            await asyncio.wait_for(sandbox.wait(until="started", timeout=0.4), timeout=5)
        assert getattr(raised.value, "code", None) == "REQUEST_TIMEOUT"
        # An unconfirmed held state never reaches the handle.
        assert (sandbox.state, sandbox.raw_state) == ("unknown", None)


@pytest.mark.parametrize("events", ["off", "refused-mint"])
async def test_a_terminal_state_a_batched_read_finds_carries_its_wire_status_and_reason(
    monkeypatch: pytest.MonkeyPatch, events: str
) -> None:
    # A batched read is a full read: it decides at once, with no confirmation.
    monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "0" if events == "off" else "1")
    monkeypatch.setenv("DAYTONA_V2_API_URL", "https://api.test")
    fc = FakeConnector()
    monkeypatch.setattr(events_module, "_default_connector", fc)
    client = AsyncDaytona(DaytonaConfig(api_key="dtn_test_key"))
    api = _Api(lambda _sid: "failed")
    api.reason = lambda _sid: "the guest crashed"
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, lambda: httpx.Response(404, json={"code": "NOT_FOUND", "message": "no"}))
            sandbox = lazy_sandbox(client, _ID)
            with pytest.raises(SandboxTerminalStateError) as raised:
                await asyncio.wait_for(sandbox.wait(until="started", timeout=10), timeout=5)
        assert (raised.value.state, raised.value.raw_state) == ("error", "failed")
        assert raised.value.reason == "the guest crashed"
        assert sandbox.error == "the guest crashed"
        assert api.single_reads == []
        assert len(api.batches) == 1
    finally:
        await client.close()


async def test_a_stale_error_snapshot_ends_the_delete_once_the_sandbox_is_gone(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # delete() sends the DELETE and subscribes; the snapshot that answers still
    # says `failed` (taken before the DELETE moved the sandbox on). One read
    # confirms it and shows the deletion going on, so the delete waits on the
    # socket to its end.
    monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "1")
    monkeypatch.setenv("DAYTONA_V2_API_URL", "https://api.test")
    fc = FakeConnector()
    monkeypatch.setattr(events_module, "_default_connector", fc)
    client = AsyncDaytona(DaytonaConfig(api_key="dtn_test_key"))
    api = _Api(lambda _sid: "deleting")
    ws = fc.prepare()
    try:
        with respx.mock(assert_all_called=False) as router:
            api.install(router, _ticket)
            router.delete(f"https://api.test/sandboxes/{_ID}").mock(return_value=httpx.Response(202, json={}))
            sandbox = lazy_sandbox(client, _ID)
            task = asyncio.create_task(sandbox.delete(timeout=10))
            await _until(lambda: len(_subscribed(ws)) == 1)
            ws.inject({"type": "snapshot", "id": _ID, "status": "failed", "version": 1, "error": "boom"})
            await _until(lambda: len(api.single_reads) == 1)
            await asyncio.sleep(0.05)
            assert not task.done()
            ws.inject({"type": "snapshot", "id": _ID, "status": "deleting", "version": 2})
            await asyncio.sleep(0.05)
            assert not task.done()
            ws.inject({"type": "error", "id": _ID, "code": "NOT_FOUND", "was_known": True})
            await asyncio.wait_for(task, timeout=5)
        assert (sandbox.state, sandbox.raw_state) == ("destroyed", "deleted")
        assert api.single_reads == [_ID]
        assert api.batches == []
    finally:
        await client.close()
