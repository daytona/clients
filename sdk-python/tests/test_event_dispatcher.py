# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

from __future__ import annotations

import asyncio
import gc
import socket
import threading
import time
import warnings
from collections.abc import Awaitable
from types import SimpleNamespace
from typing import Any, Callable
from urllib.parse import parse_qs, urlparse

import pytest
from aiohttp import WSMsgType, web

from daytona.internal import event_dispatcher as event_dispatcher_module
from daytona.internal.event_dispatcher import AsyncEventDispatcher, SyncEventDispatcher

_ENGINEIO_OPEN = '0{"sid":"engineio-test","upgrades":[],"pingInterval":25000,"pingTimeout":20000,"maxPayload":1000000}'


def _dispatcher() -> AsyncEventDispatcher:
    return AsyncEventDispatcher("https://test.daytona.io/api", "test-token")


async def _start_socketio_server(
    handler: Callable[[web.Request], Awaitable[web.StreamResponse]],
) -> tuple[web.AppRunner, int]:
    app = web.Application()
    app.router.add_get("/api/socket.io/", handler)
    # Handlers still waiting at cleanup are cancelled after this long instead of the default 60 s.
    runner = web.AppRunner(app, shutdown_timeout=0.5)
    await runner.setup()

    server_socket = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    server_socket.bind(("127.0.0.1", 0))
    server_socket.setblocking(False)
    port = server_socket.getsockname()[1]
    site = web.SockSite(runner, server_socket)
    try:
        await site.start()
    except BaseException:
        server_socket.close()
        await runner.cleanup()
        raise
    return runner, port


def _socketio_handler(
    *,
    requested: asyncio.Event | None = None,
    upgrade_gate: asyncio.Event | None = None,
    open_gate: asyncio.Event | None = None,
    open_attempted: asyncio.Event | None = None,
    namespace_connect: asyncio.Event | None = None,
    answer_namespace: bool = True,
) -> Callable[[web.Request], Awaitable[web.StreamResponse]]:
    """An Engine.IO/Socket.IO server just big enough for the dispatcher, with gates for each handshake step."""

    async def handler(request: web.Request) -> web.StreamResponse:
        if requested is not None:
            requested.set()
        if upgrade_gate is not None:
            await upgrade_gate.wait()
        websocket = web.WebSocketResponse()
        _ = await websocket.prepare(request)
        if open_gate is not None:
            await open_gate.wait()
        try:
            await websocket.send_str(_ENGINEIO_OPEN)
        except ConnectionError:
            return websocket  # the client is gone
        finally:
            if open_attempted is not None:
                open_attempted.set()
        async for message in websocket:
            if message.type is WSMsgType.TEXT and message.data.startswith("40"):
                if namespace_connect is not None:
                    namespace_connect.set()
                if answer_namespace:
                    await websocket.send_str('40{"sid":"socketio-test"}')
            elif message.type is WSMsgType.TEXT and message.data == "2":
                await websocket.send_str("3")
        return websocket

    return handler


def _dispatcher_for(port: int) -> AsyncEventDispatcher:
    return AsyncEventDispatcher(f"http://127.0.0.1:{port}/api", "test-token")


def _attempt_websocket(dispatcher: AsyncEventDispatcher) -> object:
    """The WebSocket of the connect attempt in progress, after the upgrade and before Engine.IO publishes it."""
    return getattr(getattr(dispatcher._sio, "eio", None), "_attempt_ws", None)


async def _until(condition: Callable[[], bool], timeout: float = 2.0) -> None:
    loop = asyncio.get_running_loop()
    deadline = loop.time() + timeout
    while not condition():
        assert loop.time() < deadline, "condition not met in time"
        await asyncio.sleep(0.01)


async def _unclosed_resources(scenario: Callable[[], Awaitable[None]]) -> list[str]:
    """Run the scenario and return aiohttp's "Unclosed ..." ResourceWarnings for what it left unreleased.

    aiohttp warns when an unreleased connection, or in asyncio debug mode an unclosed response, is
    garbage-collected. The scenario keeps its objects in its own frame, so all of them are collected
    once it returns.
    """
    loop = asyncio.get_running_loop()
    debug = loop.get_debug()
    loop.set_debug(True)
    try:
        with warnings.catch_warnings(record=True) as caught:
            warnings.simplefilter("always", ResourceWarning)
            await scenario()
            _ = gc.collect()
            _ = gc.collect()
    finally:
        loop.set_debug(debug)
    return [
        str(warning.message)
        for warning in caught
        if issubclass(warning.category, ResourceWarning) and str(warning.message).startswith("Unclosed")
    ]


class FakeSocketIO:
    """socketio.AsyncClient stand-in whose websocket, like aiohttp's, closes only after disconnect() returns."""

    def __init__(self) -> None:
        self.connection_lost: asyncio.Future[None] = asyncio.get_running_loop().create_future()
        protocol = SimpleNamespace(closed=self.connection_lost)
        self.eio = SimpleNamespace(ws=SimpleNamespace(_conn=SimpleNamespace(protocol=protocol)))
        self.disconnected = False

    async def disconnect(self) -> None:
        self.disconnected = True
        _ = asyncio.get_running_loop().call_later(0.05, self.connection_lost.set_result, None)


class TestAsyncEventDispatcherDisconnect:
    async def test_waits_for_the_cancelled_connect_task_to_clean_up(self):
        """Regression: disconnect() cancelled the connect task without awaiting it, so on a loop that
        stops right after close() (e.g. one driven by loop.run_until_complete) the cancelled task was
        left pending and its cleanup never ran.
        """
        dispatcher = _dispatcher()
        started = asyncio.Event()
        cleaned_up = False

        async def connect() -> None:
            nonlocal cleaned_up
            started.set()
            try:
                await asyncio.sleep(3600)
            finally:
                await asyncio.sleep(0)  # cleanup that needs another turn of the loop
                cleaned_up = True

        dispatcher._connect_task = asyncio.get_running_loop().create_task(connect())
        await started.wait()

        await dispatcher.disconnect()

        assert cleaned_up
        assert dispatcher._connect_task.done()

    async def test_closes_socketio_before_waiting_for_the_cancelled_connect_task(self):
        """Regression: waiting for the cancelled connect task before sio.disconnect() let a task cancelled
        mid-upgrade release its connection from engine.io's aiohttp session first, so the session close
        inside sio.disconnect() no longer waited for that socket.
        """
        dispatcher = _dispatcher()
        sio = FakeSocketIO()
        dispatcher._sio = sio
        started = asyncio.Event()
        order: list[str] = []

        async def connect() -> None:
            started.set()
            try:
                await asyncio.sleep(3600)
            finally:
                order.append("connect task cleaned up")

        dispatcher._connect_task = asyncio.get_running_loop().create_task(connect())
        await started.wait()
        fake_disconnect = sio.disconnect

        async def disconnect() -> None:
            order.append("socketio disconnected")
            await fake_disconnect()

        sio.disconnect = disconnect

        await dispatcher.disconnect()

        assert order == ["socketio disconnected", "connect task cleaned up"]

    async def test_waits_for_the_websocket_connection_to_close(self):
        """Regression: aiohttp closes the websocket's transport after sio.disconnect() returns, so
        close() returned with the event socket still open and a loop stopped right after leaked it.
        """
        dispatcher = _dispatcher()
        sio = FakeSocketIO()
        dispatcher._sio = sio

        await dispatcher.disconnect()

        assert sio.disconnected
        assert sio.connection_lost.done()

    async def test_is_bounded_when_a_task_ignores_cancellation(self):
        dispatcher = _dispatcher()
        dispatcher._CLOSE_TIMEOUT = 0.1
        release = asyncio.Event()

        async def stuck() -> None:
            while not release.is_set():
                try:
                    _ = await release.wait()
                except asyncio.CancelledError:
                    pass

        task = asyncio.get_running_loop().create_task(stuck())
        dispatcher._connect_task = task
        await asyncio.sleep(0)

        await asyncio.wait_for(dispatcher.disconnect(), timeout=2)

        assert not task.done()
        release.set()
        await task

    async def test_delayed_disconnect_does_not_wait_on_itself(self):
        dispatcher = _dispatcher()
        dispatcher._DISCONNECT_DELAY = 0
        sio = FakeSocketIO()
        dispatcher._sio = sio
        dispatcher._schedule_delayed_disconnect()
        task = dispatcher._disconnect_task
        assert task is not None

        await asyncio.wait_for(task, timeout=2)

        assert not task.cancelled()
        assert sio.disconnected
        assert dispatcher._sio is None


class TestAsyncEventDispatcherHandshakeCleanup:
    """Against a local Engine.IO server: wherever close() or a connect timeout lands in the handshake, the
    event socket's connection is released, and close() does not wait for the server."""

    @pytest.mark.parametrize("open_after_close", [False, True], ids=["open-never-arrives", "open-arrives-after-close"])
    async def test_close_while_waiting_for_open_releases_the_websocket(self, open_after_close: bool):
        """Regression: close() after the WebSocket upgrade but before Engine.IO's OPEN packet left open the
        WebSocket python-engineio had not published yet, and its connection unreleased.
        """
        elapsed: list[float] = []

        async def scenario() -> None:
            open_gate = asyncio.Event()
            open_attempted = asyncio.Event()
            runner, port = await _start_socketio_server(
                _socketio_handler(open_gate=open_gate, open_attempted=open_attempted)
            )
            dispatcher = _dispatcher_for(port)
            try:
                dispatcher.ensure_connected()
                await _until(lambda: _attempt_websocket(dispatcher) is not None)
                loop = asyncio.get_running_loop()
                started = loop.time()
                await asyncio.wait_for(dispatcher.disconnect(), timeout=10)
                elapsed.append(loop.time() - started)
                if open_after_close:
                    open_gate.set()
                    await asyncio.wait_for(open_attempted.wait(), timeout=2)
            finally:
                await runner.cleanup()

        assert await _unclosed_resources(scenario) == []
        assert elapsed[0] < 1.0

    async def test_connect_timeout_while_waiting_for_open_releases_the_websocket(self):
        """Regression: a connect that timed out waiting for the OPEN packet left the WebSocket open, and close()
        later found no published WebSocket to close.
        """
        elapsed: list[float] = []

        async def scenario() -> None:
            runner, port = await _start_socketio_server(_socketio_handler(open_gate=asyncio.Event()))
            dispatcher = _dispatcher_for(port)
            try:
                loop = asyncio.get_running_loop()
                started = loop.time()
                with pytest.raises(ConnectionError, match="timed out"):
                    await dispatcher.connect(timeout=0.3)
                elapsed.append(loop.time() - started)
                await asyncio.wait_for(dispatcher.disconnect(), timeout=10)
            finally:
                await runner.cleanup()

        assert await _unclosed_resources(scenario) == []
        assert elapsed[0] < 1.0

    async def test_close_before_the_websocket_upgrade_returns_promptly(self):
        elapsed: list[float] = []

        async def scenario() -> None:
            requested = asyncio.Event()
            runner, port = await _start_socketio_server(
                _socketio_handler(requested=requested, upgrade_gate=asyncio.Event())
            )
            dispatcher = _dispatcher_for(port)
            try:
                dispatcher.ensure_connected()
                await asyncio.wait_for(requested.wait(), timeout=2)
                loop = asyncio.get_running_loop()
                started = loop.time()
                await asyncio.wait_for(dispatcher.disconnect(), timeout=10)
                elapsed.append(loop.time() - started)
                assert dispatcher._connect_task is not None and dispatcher._connect_task.done()
            finally:
                await runner.cleanup()

        assert await _unclosed_resources(scenario) == []
        assert elapsed[0] < 1.0

    async def test_close_while_waiting_for_the_namespace_returns_promptly(self):
        """Engine.IO has published the WebSocket; the server never answers the Socket.IO namespace connect."""
        elapsed: list[float] = []

        async def scenario() -> None:
            namespace_connect = asyncio.Event()
            runner, port = await _start_socketio_server(
                _socketio_handler(namespace_connect=namespace_connect, answer_namespace=False)
            )
            dispatcher = _dispatcher_for(port)
            try:
                dispatcher.ensure_connected()
                await asyncio.wait_for(namespace_connect.wait(), timeout=2)
                assert dispatcher._connect_task is not None and not dispatcher._connect_task.done()
                loop = asyncio.get_running_loop()
                started = loop.time()
                await asyncio.wait_for(dispatcher.disconnect(), timeout=10)
                elapsed.append(loop.time() - started)
            finally:
                await runner.cleanup()

        assert await _unclosed_resources(scenario) == []
        assert elapsed[0] < 1.0

    async def test_close_after_connecting_releases_the_websocket(self):
        async def scenario() -> None:
            runner, port = await _start_socketio_server(_socketio_handler())
            dispatcher = _dispatcher_for(port)
            try:
                await asyncio.wait_for(dispatcher.connect(), timeout=2)
                assert dispatcher.is_connected
                await asyncio.wait_for(dispatcher.disconnect(), timeout=10)
            finally:
                await runner.cleanup()

        assert await _unclosed_resources(scenario) == []


SLIM_STATE_EVENT = {
    "sandbox": {"id": "sb-1", "state": "started", "desiredState": "started"},
    "oldState": "starting",
    "newState": "started",
}


class FakeAsyncClient:
    """socketio.AsyncClient stand-in that records the handshake URL and emitted messages."""

    instances: list[FakeAsyncClient] = []
    after_emit: Callable[[], None] | None = None

    def __init__(self, **_kwargs: object) -> None:
        self.handlers: dict[str, Any] = {}
        self.connect_url: str | None = None
        self.connected = False
        self.emitted: list[tuple[str, Any]] = []
        self.fail_emit = False
        self.disconnect_calls = 0
        # Mirrors python-socketio: pending ack callbacks by namespace and ack id, dropped on disconnect.
        self.callbacks: dict[str, dict[int, Any]] = {}
        self.sent_callbacks: list[Any] = []  # the ack callback of each emitted message, or None
        self._ack_ids = 0
        FakeAsyncClient.instances.append(self)

    def event(self, handler: Any) -> Any:
        self.handlers[handler.__name__] = handler
        return handler

    def on(self, event: str, handler: Any) -> None:
        self.handlers[event] = handler

    async def connect(self, url: str, **_kwargs: object) -> None:
        self.connect_url = url
        await self.simulate_connect()

    async def simulate_connect(self) -> None:
        self.connected = True
        await self.handlers["connect"]()

    async def simulate_disconnect(self) -> None:
        self.connected = False
        self.callbacks = {}
        await self.handlers["disconnect"]()

    async def ack(self, message_index: int, *args: Any) -> None:
        """Delivers the server's acknowledgement of the emitted message at ``message_index``."""
        callback = self.sent_callbacks[message_index]
        pending = self.callbacks.get("/", {})
        ack_id = next((i for i, cb in pending.items() if cb is callback), None)
        if ack_id is None:
            return  # unknown ack id: ignored, as python-socketio does
        del pending[ack_id]
        await callback(*args)

    async def emit(self, event: str, data: Any, callback: Any = None) -> None:
        if self.fail_emit or not self.connected:
            raise RuntimeError("/ is not a connected namespace.")
        self.emitted.append((event, data))
        self.sent_callbacks.append(callback)
        if callback is not None:
            self._ack_ids += 1
            self.callbacks.setdefault("/", {})[self._ack_ids] = callback
        if self.after_emit is not None:
            self.after_emit()
        await asyncio.sleep(0)  # like a real send, give other tasks a turn

    async def disconnect(self) -> None:
        self.disconnect_calls += 1
        if self.connected:
            await self.simulate_disconnect()


class FakeSyncClient:
    """socketio.Client stand-in that records the handshake URL and emitted messages."""

    instances: list[FakeSyncClient] = []
    # When set, connect() blocks until it is set, so a test can act while a connect is in flight.
    connect_gate: threading.Event | None = None

    def __init__(self, **_kwargs: object) -> None:
        self.handlers: dict[str, Any] = {}
        self.connect_url: str | None = None
        self.connected = False
        self.emitted: list[tuple[str, Any]] = []
        self.fail_emit = False
        self.disconnect_calls = 0
        # Mirrors python-socketio: pending ack callbacks by namespace and ack id, dropped on disconnect.
        self.callbacks: dict[str, dict[int, Any]] = {}
        self.sent_callbacks: list[Any] = []  # the ack callback of each emitted message, or None
        self._ack_ids = 0
        FakeSyncClient.instances.append(self)

    def event(self, handler: Any) -> Any:
        self.handlers[handler.__name__] = handler
        return handler

    def on(self, event: str, handler: Any) -> None:
        self.handlers[event] = handler

    def connect(self, url: str, **_kwargs: object) -> None:
        self.connect_url = url
        if self.connect_gate is not None:
            assert self.connect_gate.wait(timeout=5), "connect gate never opened"
        self.simulate_connect()

    def simulate_connect(self) -> None:
        self.connected = True
        self.handlers["connect"]()

    def simulate_disconnect(self) -> None:
        self.connected = False
        self.callbacks = {}
        self.handlers["disconnect"]()

    def ack(self, message_index: int, *args: Any) -> None:
        """Delivers the server's acknowledgement of the emitted message at ``message_index``."""
        callback = self.sent_callbacks[message_index]
        pending = self.callbacks.get("/", {})
        ack_id = next((i for i, cb in pending.items() if cb is callback), None)
        if ack_id is None:
            return  # unknown ack id: ignored, as python-socketio does
        del pending[ack_id]
        callback(*args)

    def emit(self, event: str, data: Any, callback: Any = None) -> None:
        if self.fail_emit or not self.connected:
            raise RuntimeError("/ is not a connected namespace.")
        self.emitted.append((event, data))
        self.sent_callbacks.append(callback)
        if callback is not None:
            self._ack_ids += 1
            self.callbacks.setdefault("/", {})[self._ack_ids] = callback

    def disconnect(self) -> None:
        self.disconnect_calls += 1
        if self.connected:
            self.simulate_disconnect()


def _noop(_event: str, _data: Any) -> None:
    pass


def _wait_until(condition: Callable[[], bool], timeout: float = 5.0) -> bool:
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if condition():
            return True
        time.sleep(0.01)
    return condition()


async def _settle() -> None:
    for _ in range(20):
        await asyncio.sleep(0)


@pytest.fixture
def fake_async_sio(monkeypatch: pytest.MonkeyPatch) -> type[FakeAsyncClient]:
    FakeAsyncClient.instances = []
    monkeypatch.setattr(event_dispatcher_module, "_TrackedSocketIOClient", FakeAsyncClient)
    return FakeAsyncClient


@pytest.fixture
def fake_sync_sio(monkeypatch: pytest.MonkeyPatch) -> type[FakeSyncClient]:
    FakeSyncClient.instances = []
    monkeypatch.setattr(FakeSyncClient, "connect_gate", None)
    monkeypatch.setattr(event_dispatcher_module.socketio, "Client", FakeSyncClient)
    return FakeSyncClient


def _subscribe_messages(sio: FakeAsyncClient | FakeSyncClient) -> list[list[str]]:
    return [data["sandboxIds"] for event, data in sio.emitted if event == "subscribe"]


class TestAsyncEventDispatcherExplicitSubscriptions:
    async def test_construction_does_not_connect(self, fake_async_sio):
        dispatcher = AsyncEventDispatcher("https://test.daytona.io/api", "test-token")

        await _settle()

        assert dispatcher._connect_task is None
        assert not fake_async_sio.instances

    async def test_first_subscription_connects_in_background(self, fake_async_sio):
        dispatcher = AsyncEventDispatcher("https://test.daytona.io/api", "test-token")

        _ = dispatcher.subscribe("sb-1", _noop, ["sandbox.state.updated"])
        assert not dispatcher.is_connected  # does not block the caller
        assert dispatcher._connect_task is not None
        await dispatcher._connect_task

        assert dispatcher.is_connected
        assert _subscribe_messages(fake_async_sio.instances[0]) == [["sb-1"]]
        await dispatcher.disconnect()

    async def test_handshake_opts_into_explicit_subscriptions(self, fake_async_sio):
        dispatcher = AsyncEventDispatcher(
            "https://test.daytona.io/api", "test-token", "org-1", "sdk-python-async", "1.2.3"
        )

        await dispatcher.connect()

        url = fake_async_sio.instances[0].connect_url
        assert url is not None
        query = parse_qs(urlparse(url).query)
        assert query["subscriptionMode"] == ["explicit"]
        assert query["organizationId"] == ["org-1"]
        assert query["source"] == ["sdk-python-async"]
        assert query["sdkVersion"] == ["1.2.3"]
        await dispatcher.disconnect()

    async def test_connect_and_reconnect_send_the_full_set_in_chunks(self, fake_async_sio, monkeypatch):
        dispatcher = AsyncEventDispatcher("https://test.daytona.io/api", "test-token")
        monkeypatch.setattr(dispatcher, "ensure_connected", lambda: None)
        ids = [f"sb-{i}" for i in range(250)]
        for resource_id in ids:
            _ = dispatcher.subscribe(resource_id, _noop, ["sandbox.state.updated"])

        await dispatcher.connect()
        sio = fake_async_sio.instances[0]

        chunks = _subscribe_messages(sio)
        assert [len(chunk) for chunk in chunks] == [100, 100, 50]
        assert [i for chunk in chunks for i in chunk] == ids

        # python-socketio reconnects with the same client object and fires its connect handler again.
        await sio.simulate_disconnect()
        sio.emitted.clear()
        await sio.simulate_connect()

        assert len(fake_async_sio.instances) == 1
        assert [i for chunk in _subscribe_messages(sio) for i in chunk] == ids
        await dispatcher.disconnect()

    async def test_unsubscribe_during_the_full_set_is_sent_after_it(self, fake_async_sio, monkeypatch):
        dispatcher = AsyncEventDispatcher("https://test.daytona.io/api", "test-token")
        monkeypatch.setattr(dispatcher, "ensure_connected", lambda: None)
        unsubscribes = {
            f"sb-{i}": dispatcher.subscribe(f"sb-{i}", _noop, ["sandbox.state.updated"]) for i in range(250)
        }
        unsubscribed = False

        def unsubscribe_after_first_chunk() -> None:
            nonlocal unsubscribed
            if not unsubscribed:
                unsubscribed = True
                unsubscribes["sb-240"]()  # sb-240 is in the third chunk

        monkeypatch.setattr(fake_async_sio, "after_emit", staticmethod(unsubscribe_after_first_chunk))

        await dispatcher.connect()
        await _settle()

        sio = fake_async_sio.instances[0]
        events = [(event, data["sandboxIds"]) for event, data in sio.emitted]
        assert [event for event, _ in events] == ["subscribe", "subscribe", "subscribe", "unsubscribe"]
        assert "sb-240" in events[2][1]
        assert events[3] == ("unsubscribe", ["sb-240"])
        await dispatcher.disconnect()

    async def test_first_and_last_listener_emit_while_connected(self, fake_async_sio):
        dispatcher = AsyncEventDispatcher("https://test.daytona.io/api", "test-token")
        await dispatcher.connect()
        sio = fake_async_sio.instances[0]

        unsub_a = dispatcher.subscribe("sb-1", _noop, ["sandbox.state.updated"])
        unsub_b = dispatcher.subscribe("sb-1", _noop, ["sandbox.state.updated"])
        await _settle()
        assert sio.emitted == [("subscribe", {"sandboxIds": ["sb-1"]})]

        unsub_a()
        await _settle()
        assert len(sio.emitted) == 1

        unsub_b()
        await _settle()
        assert sio.emitted[1:] == [("unsubscribe", {"sandboxIds": ["sb-1"]})]
        await dispatcher.disconnect()

    async def test_nothing_is_sent_while_disconnected(self, fake_async_sio):
        dispatcher = AsyncEventDispatcher("https://test.daytona.io/api", "test-token")
        await dispatcher.connect()
        stale = fake_async_sio.instances[0]
        await stale.simulate_disconnect()

        # Subscribing while disconnected starts a new connection on a new client. Its connect task
        # only runs at the next await, after these calls.
        unsub = dispatcher.subscribe("sb-1", _noop, ["sandbox.state.updated"])
        unsub()
        unsub_2 = dispatcher.subscribe("sb-2", _noop, ["sandbox.state.updated"])
        assert stale.emitted == []
        await _settle()

        assert len(fake_async_sio.instances) == 2
        fresh = fake_async_sio.instances[-1]
        assert fresh.connected and dispatcher.is_connected
        # The new socket sends only the ids still listened to; sb-1 came and went unsent.
        assert fresh.emitted == [("subscribe", {"sandboxIds": ["sb-2"]})]
        assert stale.emitted == []
        assert stale.disconnect_calls == 1  # released, so its own reconnect loop stops
        unsub_2()
        await dispatcher.disconnect()

    async def test_emit_failure_does_not_reach_the_caller(self, fake_async_sio):
        dispatcher = AsyncEventDispatcher("https://test.daytona.io/api", "test-token")
        await dispatcher.connect()
        fake_async_sio.instances[0].fail_emit = True

        unsub = dispatcher.subscribe("sb-1", _noop, ["sandbox.state.updated"])
        unsub()
        await _settle()

        assert not dispatcher._emit_tasks
        await dispatcher.disconnect()

    async def test_slim_state_payload_is_routed_by_sandbox_id(self, fake_async_sio):
        dispatcher = AsyncEventDispatcher("https://test.daytona.io/api", "test-token")
        await dispatcher.connect()
        received: list[tuple[str, Any]] = []
        other: list[Any] = []
        _ = dispatcher.subscribe("sb-1", lambda event, data: received.append((event, data)), ["sandbox.state.updated"])
        _ = dispatcher.subscribe("sb-2", lambda _event, data: other.append(data), ["sandbox.state.updated"])

        await fake_async_sio.instances[0].handlers["sandbox.state.updated"](SLIM_STATE_EVENT)

        assert received == [("sandbox.state.updated", SLIM_STATE_EVENT)]
        assert other == []
        await dispatcher.disconnect()


class TestSyncEventDispatcherExplicitSubscriptions:
    def test_construction_does_not_connect(self, fake_sync_sio):
        dispatcher = SyncEventDispatcher("https://test.daytona.io/api", "test-token")

        assert dispatcher._bg_thread is None
        assert not fake_sync_sio.instances

    def test_first_subscription_connects_in_background(self, fake_sync_sio):
        dispatcher = SyncEventDispatcher("https://test.daytona.io/api", "test-token")

        _ = dispatcher.subscribe("sb-1", _noop, ["sandbox.state.updated"])
        assert dispatcher._bg_thread is not None
        dispatcher._bg_thread.join(timeout=5)

        assert dispatcher.is_connected
        assert _subscribe_messages(fake_sync_sio.instances[0]) == [["sb-1"]]
        dispatcher.disconnect()

    def test_handshake_opts_into_explicit_subscriptions(self, fake_sync_sio):
        dispatcher = SyncEventDispatcher("https://test.daytona.io/api", "test-token", "org-1", "sdk-python", "1.2.3")

        dispatcher.connect()

        url = fake_sync_sio.instances[0].connect_url
        assert url is not None
        query = parse_qs(urlparse(url).query)
        assert query["subscriptionMode"] == ["explicit"]
        assert query["organizationId"] == ["org-1"]
        assert query["source"] == ["sdk-python"]
        assert query["sdkVersion"] == ["1.2.3"]
        dispatcher.disconnect()

    def test_connect_and_reconnect_send_the_full_set_in_chunks(self, fake_sync_sio, monkeypatch):
        dispatcher = SyncEventDispatcher("https://test.daytona.io/api", "test-token")
        monkeypatch.setattr(dispatcher, "ensure_connected", lambda: None)
        ids = [f"sb-{i}" for i in range(201)]
        for resource_id in ids:
            _ = dispatcher.subscribe(resource_id, _noop, ["sandbox.state.updated"])

        dispatcher.connect()
        sio = fake_sync_sio.instances[0]

        chunks = _subscribe_messages(sio)
        assert [len(chunk) for chunk in chunks] == [100, 100, 1]
        assert [i for chunk in chunks for i in chunk] == ids

        # python-socketio reconnects with the same client object and fires its connect handler again.
        sio.simulate_disconnect()
        sio.emitted.clear()
        sio.simulate_connect()

        assert len(fake_sync_sio.instances) == 1
        assert [i for chunk in _subscribe_messages(sio) for i in chunk] == ids
        dispatcher.disconnect()

    def test_first_and_last_listener_emit_while_connected(self, fake_sync_sio):
        dispatcher = SyncEventDispatcher("https://test.daytona.io/api", "test-token")
        dispatcher.connect()
        sio = fake_sync_sio.instances[0]

        unsub_a = dispatcher.subscribe("sb-1", _noop, ["sandbox.state.updated"])
        unsub_b = dispatcher.subscribe("sb-1", _noop, ["sandbox.state.updated"])
        assert sio.emitted == [("subscribe", {"sandboxIds": ["sb-1"]})]

        unsub_a()
        assert len(sio.emitted) == 1

        unsub_b()
        assert sio.emitted[1:] == [("unsubscribe", {"sandboxIds": ["sb-1"]})]
        dispatcher.disconnect()

    def test_nothing_is_sent_while_disconnected(self, fake_sync_sio, monkeypatch):
        dispatcher = SyncEventDispatcher("https://test.daytona.io/api", "test-token")
        dispatcher.connect()
        stale = fake_sync_sio.instances[0]
        stale.simulate_disconnect()

        # Subscribing while disconnected starts a new connection on a new client, in a background
        # thread; hold its handshake until the listeners below have changed.
        gate = threading.Event()
        monkeypatch.setattr(fake_sync_sio, "connect_gate", gate)
        unsub = dispatcher.subscribe("sb-1", _noop, ["sandbox.state.updated"])
        unsub()
        unsub_2 = dispatcher.subscribe("sb-2", _noop, ["sandbox.state.updated"])
        assert stale.emitted == []

        gate.set()
        assert _wait_until(lambda: dispatcher.is_connected)
        assert len(fake_sync_sio.instances) == 2
        fresh = fake_sync_sio.instances[-1]
        # The new socket sends only the ids still listened to; sb-1 came and went unsent.
        assert fresh.emitted == [("subscribe", {"sandboxIds": ["sb-2"]})]
        assert stale.emitted == []
        assert stale.disconnect_calls == 1  # released, so its own reconnect loop stops
        unsub_2()
        dispatcher.disconnect()

    def test_emit_failure_does_not_reach_the_caller(self, fake_sync_sio):
        dispatcher = SyncEventDispatcher("https://test.daytona.io/api", "test-token")
        dispatcher.connect()
        fake_sync_sio.instances[0].fail_emit = True

        unsub = dispatcher.subscribe("sb-1", _noop, ["sandbox.state.updated"])
        unsub()

        assert dispatcher._listeners == {}
        dispatcher.disconnect()

    def test_slim_state_payload_is_routed_by_sandbox_id(self, fake_sync_sio):
        dispatcher = SyncEventDispatcher("https://test.daytona.io/api", "test-token")
        dispatcher.connect()
        received: list[tuple[str, Any]] = []
        other: list[Any] = []
        _ = dispatcher.subscribe("sb-1", lambda event, data: received.append((event, data)), ["sandbox.state.updated"])
        _ = dispatcher.subscribe("sb-2", lambda _event, data: other.append(data), ["sandbox.state.updated"])

        fake_sync_sio.instances[0].handlers["sandbox.state.updated"](SLIM_STATE_EVENT)

        assert received == [("sandbox.state.updated", SLIM_STATE_EVENT)]
        assert other == []
        dispatcher.disconnect()


class TestConnectionEpoch:
    async def test_async_connect_and_reconnect_bump_the_epoch(self, fake_async_sio, monkeypatch):
        from daytona.internal.event_subscription_manager import AsyncEventSubscriptionManager

        dispatcher = AsyncEventDispatcher("https://test.daytona.io/api", "test-token")
        manager = AsyncEventSubscriptionManager(dispatcher)
        monkeypatch.setattr(dispatcher, "ensure_connected", lambda: None)
        assert manager.connection_epoch == 0

        await dispatcher.connect()
        assert manager.connection_epoch == 1

        sio = fake_async_sio.instances[0]
        await sio.simulate_disconnect()
        assert manager.connection_epoch == 1
        await sio.simulate_connect()
        assert manager.connection_epoch == 2
        await dispatcher.disconnect()

    def test_sync_reconnects_on_the_socket_thread_bump_the_epoch(self, fake_sync_sio, monkeypatch):
        from daytona.internal.event_subscription_manager import SyncEventSubscriptionManager

        dispatcher = SyncEventDispatcher("https://test.daytona.io/api", "test-token")
        manager = SyncEventSubscriptionManager(dispatcher)
        monkeypatch.setattr(dispatcher, "ensure_connected", lambda: None)
        assert manager.connection_epoch == 0

        dispatcher.connect()
        sio = fake_sync_sio.instances[0]

        def reconnect_repeatedly() -> None:
            for _ in range(200):
                sio.simulate_disconnect()
                sio.simulate_connect()

        threads = [threading.Thread(target=reconnect_repeatedly) for _ in range(4)]
        for thread in threads:
            thread.start()
        for thread in threads:
            thread.join()

        assert manager.connection_epoch == 801
        manager.shutdown()
        dispatcher.disconnect()

    def test_manager_without_a_dispatcher_reports_epoch_zero(self):
        from daytona.internal.event_subscription_manager import SyncEventSubscriptionManager

        assert SyncEventSubscriptionManager(None).connection_epoch == 0
