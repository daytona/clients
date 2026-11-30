# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

from __future__ import annotations

from typing import Optional

#: The spacing between two reads of a sandbox wait that the server answered
#: at once, and the longest it grows to while their state does not change.
WAIT_FOR_STATE_MIN_INTERVAL_S = 0.2
WAIT_FOR_STATE_MAX_INTERVAL_S = 2.0


class PollSpacing:
    """The spacing of a wait's reads that the server answers without holding.

    A read answered sooner than the current spacing, with the same state as
    the read before it, doubles the spacing, up to ``maximum``. Any other read
    (a long poll the server held, or a changed state) resets it to
    ``minimum``. A state that does not move then costs one read per
    ``maximum`` instead of one per ``minimum``, and the read after a change
    still follows within ``minimum``.
    """

    def __init__(self, minimum: float, maximum: float) -> None:
        self.minimum = minimum
        self.maximum = maximum
        self.interval = minimum
        self._last: Optional[str] = None

    def observe(self, state: str, elapsed: float) -> float:
        """Record a read that answered ``state`` after ``elapsed`` seconds and
        return the pause due before the next read (``0`` when none is)."""
        if state == self._last and elapsed < self.interval:
            self.interval = min(self.interval * 2, self.maximum)
        else:
            self.interval = self.minimum
        self._last = state
        return max(0.0, self.interval - elapsed)
