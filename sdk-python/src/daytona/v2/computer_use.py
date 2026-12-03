# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

from __future__ import annotations

from ._core import RequestSpec, TransportPayload
from ._transport import AsyncTransport
from .computer_use_core import (
    expect_computer_use_lifecycle_response,
    parse_computer_use_lifecycle,
    parse_computer_use_restart,
)
from .computer_use_core import parse_computer_use_status as _parse_status
from .computer_use_services import (
    AsyncA11yService,
    AsyncAddonProcessesService,
    AsyncDisplayService,
    AsyncKeyboardService,
    AsyncMouseService,
    AsyncRecordingService,
    AsyncScreenService,
)
from .computer_use_types import (
    ComputerUseLifecycleResponse,
    ComputerUseResolution,
    ComputerUseRestartResponse,
    ComputerUseStatusResponse,
)
from .types import JsonValue


def parse_computer_use_status(body: object) -> ComputerUseStatusResponse:
    """Decode a computer-use status response body exactly as ``sandbox.computer_use.status()`` does.

    For apps that reach the toolbox through their own transport: ``body`` is the
    decoded JSON value of the toolbox's ``GET /computeruse/status`` response
    (``json.loads(text)``, a mapping), not the response bytes or text, which
    are refused as not an object. An unrecognized status/desktop pair comes
    back as ``ComputerUseUnknownStatus`` with the raw values; a body that
    breaks the contract raises ``BadRequestError`` (400, ``BAD_REQUEST``,
    source ``SDK``) naming the field.
    """
    return _parse_status(body)


def _start_body(resolution: ComputerUseResolution | None) -> JsonValue:
    if resolution is None:
        return None
    return {"resolution": {"width": resolution.width, "height": resolution.height}}


class AsyncComputerUseService:
    def __init__(self, _transport: AsyncTransport) -> None:
        self._transport = _transport
        self.service: AsyncAddonProcessesService = AsyncAddonProcessesService(_transport)
        self.mouse: AsyncMouseService = AsyncMouseService(_transport)
        self.keyboard: AsyncKeyboardService = AsyncKeyboardService(_transport)
        self.screen: AsyncScreenService = AsyncScreenService(_transport)
        self.display: AsyncDisplayService = AsyncDisplayService(_transport)
        self.a11y: AsyncA11yService = AsyncA11yService(_transport)
        self.recording: AsyncRecordingService = AsyncRecordingService(_transport)

    async def status(self) -> ComputerUseStatusResponse:
        return _parse_status(await self._send(RequestSpec("GET", "/computeruse/status")))

    async def start(self, *, resolution: ComputerUseResolution | None = None) -> ComputerUseLifecycleResponse:
        """Start the desktop.

        ``resolution`` selects its size (1024x768, 1280x720 or 1920x1080) and is
        kept for later starts and restarts. Omitted, the desktop uses the
        resolution it last started at, or 1280x720. Starting a running desktop at
        a different resolution raises ``ConflictError``; call ``restart`` with
        the new resolution instead. Linux sandboxes only: other platforms raise
        ``UnsupportedOperationError`` for a ``resolution``.
        """
        return parse_computer_use_lifecycle(
            expect_computer_use_lifecycle_response(
                await self._send(RequestSpec("POST", "/computeruse/start", json_body=_start_body(resolution)))
            )
        )

    async def stop(self) -> ComputerUseLifecycleResponse:
        return parse_computer_use_lifecycle(
            expect_computer_use_lifecycle_response(await self._send(RequestSpec("POST", "/computeruse/stop")))
        )

    async def restart(self, *, resolution: ComputerUseResolution | None = None) -> ComputerUseRestartResponse:
        """Restart the desktop, at ``resolution`` when given (kept for later
        starts). Omitted, it restarts at its current resolution. Linux sandboxes
        only: other platforms raise ``UnsupportedOperationError`` for a
        ``resolution``.
        """
        return parse_computer_use_restart(
            await self._send(RequestSpec("POST", "/computeruse/restart", json_body=_start_body(resolution)))
        )

    async def _send(self, spec: RequestSpec) -> TransportPayload:
        return await self._transport.send(spec)
