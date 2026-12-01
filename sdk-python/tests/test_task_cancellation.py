# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Cancelling the task that awaits a command, a code run or a git remote call
ends the call: the request in flight is closed and nothing more is sent. The
sandbox-side command keeps running. The TypeScript suite holds `signal` to the
same rules (tests/abort-signal.test.ts)."""

from __future__ import annotations

import asyncio
import json
from collections.abc import AsyncIterator, Awaitable, Callable
from contextlib import asynccontextmanager
from dataclasses import dataclass, field
from typing import Optional

import pytest

from daytona.v2._transport import AsyncTransport
from daytona.v2.git import AsyncGitService
from daytona.v2.interpreter import AsyncInterpreterService
from daytona.v2.process import AsyncProcessService

pytestmark = pytest.mark.anyio

Answer = Callable[[str, str], Optional[dict[str, object]]]


def _process(state: str, **overrides: object) -> dict[str, object]:
    payload: dict[str, object] = {
        "id": "proc",
        "kind": "exec",
        "state": state,
        "createdAt": "2026-01-01T00:00:00Z",
        "cwd": "/",
        "stdin": "closed",
        "keepLogs": "on_exit_ttl",
        "truncatedHead": False,
    }
    payload.update(overrides)
    return payload


@dataclass
class Peer:
    """A toolbox stand-in: answers a request when `answer` returns a body,
    otherwise holds it until the client closes the connection."""

    url: str = ""
    answer: Answer = lambda _method, _path: None
    seen: list[str] = field(default_factory=list)
    closed_early: list[asyncio.Event] = field(default_factory=list)


async def _serve(peer: Peer, reader: asyncio.StreamReader, writer: asyncio.StreamWriter) -> None:
    try:
        while True:
            head = await reader.readuntil(b"\r\n\r\n")
            lines = head.decode("latin1").split("\r\n")
            method, target, _ = lines[0].split(" ", 2)
            length = 0
            for line in lines[1:]:
                name, _, value = line.partition(":")
                if name.strip().lower() == "content-length":
                    length = int(value.strip())
            if length:
                await reader.readexactly(length)
            path = target.split("?", 1)[0]
            peer.seen.append(f"{method} {path}")
            closed = asyncio.Event()
            peer.closed_early.append(closed)
            body = peer.answer(method, target)
            if body is None:
                await reader.read()  # held: returns once the client closes
                closed.set()
                return
            data = json.dumps(body).encode()
            writer.write(
                b"HTTP/1.1 200 OK\r\nContent-Type: application/json\r\n"
                + f"Content-Length: {len(data)}\r\n\r\n".encode()
                + data
            )
            await writer.drain()
    except (asyncio.IncompleteReadError, ConnectionError):
        return
    finally:
        writer.close()


@pytest.fixture
async def peer() -> AsyncIterator[Peer]:
    state = Peer()

    async def handler(reader: asyncio.StreamReader, writer: asyncio.StreamWriter) -> None:
        await _serve(state, reader, writer)

    server = await asyncio.start_server(handler, "127.0.0.1", 0)
    port = server.sockets[0].getsockname()[1]
    state.url = f"http://127.0.0.1:{port}"
    try:
        yield state
    finally:
        server.close()


@asynccontextmanager
async def _transport(peer: Peer) -> AsyncIterator[AsyncTransport]:
    transport = AsyncTransport(peer.url, "tok")
    try:
        yield transport
    finally:
        await transport.close()


async def _cancel_after_requests(peer: Peer, call: Awaitable[object], count: int) -> None:
    task = asyncio.ensure_future(call)
    for _ in range(400):
        if len(peer.seen) >= count:
            break
        await asyncio.sleep(0.005)
    assert len(peer.seen) >= count, (
        f"the server received {len(peer.seen)} of {count} expected requests: {peer.seen}"
    )
    task.cancel()
    with pytest.raises(asyncio.CancelledError):
        await task
    await asyncio.wait_for(peer.closed_early[count - 1].wait(), timeout=5)


async def test_cancelling_run_closes_its_start_request_and_sends_nothing_more(peer: Peer) -> None:
    async with _transport(peer) as transport:
        await _cancel_after_requests(peer, AsyncProcessService("sbx", transport).run("sleep 100"), 1)
        await asyncio.sleep(0.05)
    assert peer.seen == ["POST /processes"]


async def test_cancelling_run_closes_a_wait_round_without_retrying_it(peer: Peer) -> None:
    peer.answer = lambda method, _target: _process("running") if method == "POST" else None
    async with _transport(peer) as transport:
        await _cancel_after_requests(peer, AsyncProcessService("sbx", transport).run("sleep 100"), 2)
        await asyncio.sleep(0.05)
    assert peer.seen == ["POST /processes", "GET /processes/proc/wait"]


async def test_cancelling_session_run_and_handle_wait_closes_the_request(peer: Peer) -> None:
    async with _transport(peer) as transport:
        service = AsyncProcessService("sbx", transport)
        await _cancel_after_requests(peer, service.connect_session("sess").run("sleep 100"), 1)
        await _cancel_after_requests(peer, service.connect("proc").wait(), 2)
        await asyncio.sleep(0.05)
    assert peer.seen == ["POST /processes", "GET /processes/proc/wait"]


async def test_cancelling_a_code_run_closes_its_request(peer: Peer) -> None:
    async with _transport(peer) as transport:
        interpreter = AsyncInterpreterService("sbx", transport, AsyncProcessService("sbx", transport))
        await _cancel_after_requests(peer, interpreter.run("import time; time.sleep(100)"), 1)
        context = interpreter.connect_context("ctx", language="python")
        await _cancel_after_requests(peer, context.run("import time; time.sleep(100)"), 2)
    assert peer.seen == ["POST /processes", "POST /processes"]


async def test_a_cancelled_queued_code_run_leaves_the_queue_and_it_keeps_going(peer: Peer) -> None:
    release = asyncio.Event()
    posts: list[str] = []

    def answer(method: str, target: str) -> Optional[dict[str, object]]:
        if method == "POST":
            posts.append(target)
            return _process("running", kind="code")
        if "/wait" in target:
            # The first run's wait is held until the test releases it.
            return {"reason": "exited", "exitCode": 0} if release.is_set() else None
        return {"frames": [], "nextCursor": "0", "eof": True, "truncatedHead": False}

    peer.answer = answer
    async with _transport(peer) as transport:
        interpreter = AsyncInterpreterService("sbx", transport, AsyncProcessService("sbx", transport))
        context = interpreter.connect_context("ctx", language="python")
        first = asyncio.ensure_future(context.run("1"))
        for _ in range(400):
            if any(entry.endswith("/wait") for entry in peer.seen):
                break
            await asyncio.sleep(0.005)
        queued = asyncio.ensure_future(context.run("2"))
        await asyncio.sleep(0.05)
        queued.cancel()
        with pytest.raises(asyncio.CancelledError):
            await queued
        assert len(posts) == 1  # the cancelled run never reached the sandbox
        first.cancel()
        with pytest.raises(asyncio.CancelledError):
            await first
        release.set()
        result = await asyncio.wait_for(context.run("3"), timeout=10)
    assert result.process.exit_code == 0
    assert len(posts) == 2


async def test_cancelling_git_remote_calls_closes_their_requests(peer: Peer) -> None:
    async with _transport(peer) as transport:
        git = AsyncGitService(transport)
        await _cancel_after_requests(peer, git.clone("https://example.invalid/r.git", "/r"), 1)
        await _cancel_after_requests(peer, git.pull("/r"), 2)
        await _cancel_after_requests(peer, git.push("/r"), 3)
    assert peer.seen == ["POST /git/clone", "POST /git/pull", "POST /git/push"]
