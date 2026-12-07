# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Start acceptance and event observations have separate lifetimes."""

import anyio
import httpx
import pytest
import respx
from _handles import lazy_sandbox
from test_core import _sandbox_detail_payload
from test_events import FakeConnector, drain, ticket_mock

from daytona import AsyncDaytona, DaytonaConfig
from daytona.v2 import _clock, _events
from daytona.v2._events import _TargetPredicate


@pytest.mark.anyio
async def test_start_wait_keeps_its_full_budget_after_slow_acceptance(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # Given submission takes longer than the caller's entire wait budget.
    now = [1000.0]
    monkeypatch.setattr(_clock, "monotonic", lambda: now[0])

    def accept(_request: httpx.Request) -> httpx.Response:
        now[0] += 21
        return httpx.Response(202, json={"id": "sbx", "status": "booting"})

    with respx.mock(base_url="http://api.invalid") as router:
        router.post("/sandboxes/sbx/start").mock(side_effect=accept)
        read = router.get("/sandboxes/sbx").respond(200, json=_sandbox_detail_payload("sbx", "running"))
        async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
            sandbox = lazy_sandbox(root.v2, "sbx")

            # When start is accepted, waiting receives the full caller budget.
            await sandbox.start(timeout=20)

            # Then a post-acceptance observation succeeds, without a preflight.
            assert sandbox.state == "started"
            assert [call.request.method for call in router.calls] == ["POST", "GET"]
            assert read.calls[0].request.url.params["timeout_ms"] == "20000"


@pytest.mark.anyio
@pytest.mark.parametrize("held", [True, False])
@pytest.mark.parametrize("lagging_status", ["stopped", "paused"])
async def test_start_confirms_only_the_target_held_before_its_wait(
    monkeypatch: pytest.MonkeyPatch, held: bool, lagging_status: str
) -> None:
    # Given another subscriber can keep an old running snapshot in the hub.
    monkeypatch.setenv("DAYTONA_V2_API_URL", "https://api.test")
    monkeypatch.setenv("DAYTONA_SANDBOX_EVENTS", "1")
    connector = FakeConnector()
    monkeypatch.setattr(_events, "_default_connector", connector)
    sandbox_id = "abc-region-a"
    ws = connector.prepare()

    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        hub = root.v2._acquire_hub()
        assert hub is not None
        sandbox = lazy_sandbox(root.v2, sandbox_id)
        completed = anyio.Event()

        async def keep_subscription() -> None:
            await hub.wait(
                sandbox_id,
                _TargetPredicate(states=frozenset({"destroyed"}), terminal_states=frozenset()),
            )

        async def start() -> None:
            await sandbox.start(timeout=20)
            completed.set()

        with respx.mock as router:
            ticket_mock()
            submission = respx.post(f"https://api.test/sandboxes/{sandbox_id}/start").respond(
                202, json={"id": sandbox_id, "status": "booting"}
            )
            read = respx.get(f"https://api.test/sandboxes/{sandbox_id}").mock(
                side_effect=[
                    httpx.Response(200, json=_sandbox_detail_payload(sandbox_id, lagging_status)),
                    httpx.Response(200, json=_sandbox_detail_payload(sandbox_id, "running")),
                ]
            )
            async with anyio.create_task_group() as tasks:
                tasks.start_soon(keep_subscription)
                await drain()
                if held:
                    ws.inject({"type": "snapshot", "id": sandbox_id, "status": "running", "version": 1})
                    await drain()

                # When the POST is accepted, only a fresh target can finish without a read.
                tasks.start_soon(start)
                if not held:
                    with anyio.fail_after(5):
                        while len(hub._waiters.get(sandbox_id, [])) < 2:
                            await anyio.lowlevel.checkpoint()
                    ws.inject({"type": "event", "id": sandbox_id, "status": "running", "version": 1})
                with anyio.fail_after(5):
                    await completed.wait()
                tasks.cancel_scope.cancel()

            # Then a held target is checked after POST; lagging resting rows keep polling.
            assert submission.call_count == 1
            assert read.call_count == (2 if held else 0)
            assert sandbox.state == "started"
            assert [
                call.request.method
                for call in router.calls
                if call.request.url.path == f"/sandboxes/{sandbox_id}"
                or call.request.url.path == f"/sandboxes/{sandbox_id}/start"
            ] == ["POST", *(["GET", "GET"] if held else [])]
            if held:
                assert not read.calls[0].request.url.params
                assert read.calls[1].request.url.params["wait"] == "running"
