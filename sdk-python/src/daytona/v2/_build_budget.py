# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""The create budget shared by the image queue and sandbox capacity wait."""

from __future__ import annotations

import math
from dataclasses import dataclass

from . import _clock
from .errors import ImageBuildTimeoutError


@dataclass(frozen=True, slots=True)
class BuildQueueBudget:
    seconds: int
    started: float
    image_id: str

    @property
    def deadline(self) -> float:
        return self.started + self.seconds

    def timed_out(self) -> ImageBuildTimeoutError:
        return ImageBuildTimeoutError(
            f"image build did not start within create_timeout_seconds ({self.seconds} s); "
            "no sandbox was created",
            status_code=408,
            code="REQUEST_TIMEOUT",
            source="SDK",
            image_id=self.image_id,
        )

    def remaining(self, run_seconds: float) -> int:
        queue_wait = max(0.0, _clock.monotonic() - self.started - run_seconds)
        remaining = math.floor(self.seconds - queue_wait)
        if remaining < 1:
            raise ImageBuildTimeoutError(
                f"create_timeout_seconds ({self.seconds} s) ran out while the image build waited to start; "
                "no sandbox was created",
                status_code=408,
                code="REQUEST_TIMEOUT",
                source="SDK",
                image_id=self.image_id,
            )
        return remaining
