# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Retry a request the API refused only because a sandbox is transitioning.

Used by fork (the source sandbox is still starting, stopping or pausing),
image capture (still starting on Linux and Windows, still stopping on macOS),
snapshot creation (still starting), and image and snapshot deletion (when
the API sends ``SANDBOX_TRANSITION_IN_PROGRESS`` because the only sandboxes
still referencing the artifact are being deleted). Every other refusal, a plain ``CONFLICT``
included, is raised at once.
"""

from typing import Final

from . import _clock, _codes
from ._core import RequestSpec, TransportPayload
from ._transport import AsyncTransport
from .errors import DaytonaError

_RETRY_BUDGET_SECONDS: Final = 30.0


async def send_with_transition_retry(api: AsyncTransport, spec: RequestSpec) -> tuple[TransportPayload, bool]:
    """Admit retries for 30 seconds without shortening an in-flight request."""
    deadline = _clock.monotonic() + _RETRY_BUDGET_SECONDS
    retried = False
    while True:
        try:
            return await api.send(spec), retried
        except DaytonaError as error:
            if error.code != _codes.SANDBOX_TRANSITION_IN_PROGRESS:
                raise
            delay = min(5, max(1, error.retry_after_seconds or 1))
            # A retry the window cannot admit after the full pause is not worth
            # waiting for: the refusal raises at once.
            if deadline - _clock.monotonic() <= delay:
                raise
            # The client's close ends the pause at once with ClientClosedError.
            await api.retry_sleep(delay)
            # A late wake-up past the window admits no further attempt.
            if _clock.monotonic() >= deadline:
                raise
            retried = True
