# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Capacity admission retries preserve the actual mutation outcome."""

from __future__ import annotations

import anyio
import httpx
import pytest
import respx
from test_transition_retry import Clock, patch_pause

from daytona.v2 import ClientClosedError, ClientTimeoutError, ConnectionError, DaytonaError
from daytona.v2._capacity_retry import send_with_capacity_retry
from daytona.v2._core import RequestSpec
from daytona.v2._transport import AsyncTransport
from daytona.v2.errors import create_error

SPEC = RequestSpec("POST", "/sandboxes/sbx/start")
URL = "https://api.invalid/sandboxes/sbx/start"
pytest_plugins = ["test_transition_retry"]


@pytest.mark.anyio
@respx.mock
@pytest.mark.parametrize(
    ("status", "code", "retry"),
    [(503, "FUTURE", True), (503, "LIMIT_EXCEEDED", True), (429, "FUTURE", True),
     (429, "LIMIT_EXCEEDED", False), (409, "CONFLICT", False), (500, "INTERNAL", False),
     (502, "BAD_GATEWAY", False), (504, "GATEWAY_TIMEOUT", False), (403, "FORBIDDEN", False)],
)
async def test_only_safe_refusals_retry(clock: Clock, status: int, code: str, retry: bool) -> None:
    # Given an explicit refusal with diagnostic metadata.
    error = create_error("refused", status, code, "DAYTONA_API", trace_id="trace", region="region")
    route = respx.post(URL).mock(side_effect=[error, httpx.Response(202, json={})])
    api = AsyncTransport("https://api.invalid", "key")
    try:
        # When submitting with enough admission budget.
        if retry:
            await send_with_capacity_retry(api, SPEC, 20)
        else:
            with pytest.raises(DaytonaError) as raised:
                await send_with_capacity_retry(api, SPEC, 20)
            assert raised.value is error
    finally:
        await api.close()
    # Then only 503 and non-quota 429 can send another mutation.
    assert route.call_count == (2 if retry else 1)
    assert clock.delays == ([1] if retry else [])


@pytest.mark.anyio
@respx.mock
async def test_fallback_doubles_to_ten_seconds(clock: Clock) -> None:
    # Given six refusals without hints.
    route = respx.post(URL).mock(
        side_effect=[httpx.Response(503) for _ in range(6)] + [httpx.Response(202, json={})]
    )
    api = AsyncTransport("https://api.invalid", "key")
    try:
        # When the caller has enough budget.
        _, elapsed = await send_with_capacity_retry(api, SPEC, 60)
    finally:
        await api.close()
    # Then fallback backoff, not the server hint, is capped.
    assert clock.delays == [1, 2, 4, 8, 10, 10]
    assert elapsed == 35
    assert route.call_count == 7


@pytest.mark.anyio
@respx.mock
@pytest.mark.parametrize(
    ("body", "header", "delay"),
    [({"retryAfterMs": 250}, None, 0.25),
     ({"retry_after_seconds": 12}, None, 12),
     ({}, "15", 15),
     ({"retryAfterMs": 500, "retry_after_seconds": 4}, "8", 0.5),
     ({"retryAfterMs": 0}, "8", 0), ({"retry_after_seconds": 0}, None, 0),
     ({}, "0", 0)],
)
async def test_server_hint_precedence(
    clock: Clock, body: dict[str, int], header: str | None, delay: float
) -> None:
    # Given a server hint, including one longer than fallback's cap.
    headers = {"Retry-After": header} if header is not None else {}
    respx.post(URL).mock(side_effect=[
        httpx.Response(503, json={"message": "busy", **body}, headers=headers),
        httpx.Response(202, json={}),
    ])
    api = AsyncTransport("https://api.invalid", "key")
    try:
        # When retrying the refusal.
        await send_with_capacity_retry(api, SPEC, 30)
    finally:
        await api.close()
    # Then the existing body-first hint decoder controls the pause.
    assert clock.delays == [delay]


@pytest.mark.anyio
@respx.mock
@pytest.mark.parametrize("budget", [0, 1, 0.5])
async def test_insufficient_budget_raises_the_last_refusal_without_sleep(clock: Clock, budget: float) -> None:
    # Given a refusal whose retry cannot start before the admission deadline.
    error = create_error("busy", 503, "CAPACITY", "DAYTONA_API", trace_id="trace")
    route = respx.post(URL).mock(side_effect=error)
    api = AsyncTransport("https://api.invalid", "key")
    try:
        # When no retry fits.
        with pytest.raises(DaytonaError) as raised:
            await send_with_capacity_retry(api, SPEC, budget)
    finally:
        await api.close()
    # Then the original refusal and metadata are retained, without waiting.
    assert raised.value is error
    assert clock.delays == []
    assert route.call_count == 1


@pytest.mark.anyio
@respx.mock
@pytest.mark.parametrize("budget", [2_147_484, 10**1000])
async def test_above_timer_maximum_is_unlimited(clock: Clock, budget: int) -> None:
    # Given a hint beyond the finite timer range.
    respx.post(URL).mock(side_effect=[
        httpx.Response(503, json={"retry_after_seconds": 3_000_000}),
        httpx.Response(202, json={}),
    ])
    api = AsyncTransport("https://api.invalid", "key")
    try:
        # When the caller explicitly has no admission deadline.
        await send_with_capacity_retry(api, SPEC, budget)
    finally:
        await api.close()
    # Then neither the budget nor the hint is clamped to a finite timer.
    assert clock.delays == [3_000_000]


@pytest.mark.anyio
@respx.mock
@pytest.mark.parametrize("error", [ClientTimeoutError(), ConnectionError("disconnected", source="SDK")])
async def test_uncertain_outcomes_are_not_retried(clock: Clock, error: DaytonaError) -> None:
    # Given an accepted attempt could have lost its response.
    route = respx.post(URL).mock(side_effect=error)
    api = AsyncTransport("https://api.invalid", "key")
    try:
        # When submission has a connection or client deadline failure.
        with pytest.raises(type(error)) as raised:
            await send_with_capacity_retry(api, SPEC, 60)
    finally:
        await api.close()
    # Then the same uncertain failure escapes without another mutation.
    assert raised.value is error
    assert route.call_count == 1
    assert clock.delays == []


@pytest.mark.anyio
@respx.mock
@pytest.mark.parametrize("accepted", [True, False])
async def test_admitted_post_keeps_its_deadline_and_actual_outcome(clock: Clock, accepted: bool) -> None:
    # Given a retry admitted just before the window closes.
    final_error = create_error("latest", 503, "LATEST", "DAYTONA_API", trace_id="latest-trace")
    attempts = 0

    async def respond(request: httpx.Request) -> httpx.Response:
        nonlocal attempts
        attempts += 1
        if attempts == 1:
            clock.now = 8
            return httpx.Response(503)
        assert anyio.current_effective_deadline() - anyio.current_time() > 30
        clock.now = 12
        await anyio.lowlevel.checkpoint()
        if accepted:
            return httpx.Response(202, json={"id": "accepted"})
        raise final_error

    route = respx.post(URL).mock(side_effect=respond)
    api = AsyncTransport("https://api.invalid", "key")
    try:
        # When the admitted POST finishes after the retry budget.
        if accepted:
            result, elapsed = await send_with_capacity_retry(api, SPEC, 10)
            assert result == {"id": "accepted"}
            assert elapsed == 12
        else:
            with pytest.raises(DaytonaError) as raised:
                await send_with_capacity_retry(api, SPEC, 10)
            assert raised.value is final_error
    finally:
        await api.close()
    # Then a prior refusal never replaces acceptance or the actual last error.
    assert route.call_count == 2


@pytest.mark.anyio
@respx.mock
async def test_close_interrupts_capacity_pause(monkeypatch: pytest.MonkeyPatch) -> None:
    # Given the client closes as a retry starts sleeping.
    route = respx.post(URL).respond(503)
    api = AsyncTransport("https://api.invalid", "key")

    original = AsyncTransport.retry_sleep

    async def closing(self: AsyncTransport, seconds: float) -> None:
        await self.close()
        await original(self, seconds)

    monkeypatch.setattr(AsyncTransport, "retry_sleep", closing)
    # When closing interrupts the pause.
    with pytest.raises(ClientClosedError):
        await send_with_capacity_retry(api, SPEC, 60)
    # Then no second POST is sent.
    assert route.call_count == 1


@pytest.mark.anyio
@respx.mock
async def test_late_wakeup_admits_no_post(clock: Clock, monkeypatch: pytest.MonkeyPatch) -> None:
    # Given the retry pause resumes after its admission window.
    error = create_error("busy", 503, "CAPACITY", "DAYTONA_API")
    route = respx.post(URL).mock(side_effect=error)

    async def late(seconds: float) -> None:
        await clock.sleep(seconds + 10)

    patch_pause(monkeypatch, late)
    api = AsyncTransport("https://api.invalid", "key")
    try:
        # When scheduling delay consumes the remaining budget.
        with pytest.raises(DaytonaError) as raised:
            await send_with_capacity_retry(api, SPEC, 10)
    finally:
        await api.close()
    # Then the actual last refusal raises with no late mutation.
    assert raised.value is error
    assert route.call_count == 1


@pytest.mark.anyio
@respx.mock
async def test_cancellation_ends_capacity_pause(monkeypatch: pytest.MonkeyPatch) -> None:
    # Given a capacity retry sleeping in the caller's cancel scope.
    sleeping = anyio.Event()
    cancelled = anyio.Event()

    async def pause(seconds: float) -> None:
        sleeping.set()
        await anyio.sleep_forever()

    patch_pause(monkeypatch, pause)
    route = respx.post(URL).respond(503)
    api = AsyncTransport("https://api.invalid", "key")

    async def submit() -> None:
        try:
            await send_with_capacity_retry(api, SPEC, 60)
        except anyio.get_cancelled_exc_class():
            cancelled.set()
            raise

    try:
        # When the caller cancels during the pause.
        async with anyio.create_task_group() as tasks:
            tasks.start_soon(submit)
            await sleeping.wait()
            tasks.cancel_scope.cancel()
    finally:
        await api.close()
    # Then cancellation, not a refusal or another mutation, is the outcome.
    assert cancelled.is_set()
    assert route.call_count == 1
