# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Retry only explicit capacity refusals, never uncertain mutation outcomes."""

from . import _clock
from ._core import RequestSpec, TransportPayload, above_timer_maximum
from ._read_retry import retry_after_hint_seconds
from ._transport import AsyncTransport
from .errors import DaytonaError


async def send_with_capacity_retry(
    api: AsyncTransport, spec: RequestSpec, budget: float
) -> tuple[TransportPayload, float]:
    """Return the response and time before the accepted attempt.

    Zero admits no retry; above the timer maximum admits retries indefinitely.
    The budget admits attempts only: an admitted POST keeps its own request
    deadline and its actual outcome, even if it finishes after this window.
    """
    started = _clock.monotonic()
    deadline = None if above_timer_maximum(budget) else started + budget
    delay = 1.0
    attempt_started = started
    while True:
        try:
            payload = await api.send(spec)
            return payload, attempt_started - started
        except DaytonaError as error:
            retryable = error.status_code == 503 or (
                error.status_code == 429 and error.code != "LIMIT_EXCEEDED"
            )
            if not retryable:
                raise
            hint = retry_after_hint_seconds(error)
            pause = delay if hint is None else hint
            if deadline is not None and deadline - _clock.monotonic() <= pause:
                raise
            await api.retry_sleep(pause)
            if deadline is not None and _clock.monotonic() >= deadline:
                raise
            delay = min(delay * 2, 10.0)
            attempt_started = _clock.monotonic()
