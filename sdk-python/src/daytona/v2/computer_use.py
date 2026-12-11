# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

from __future__ import annotations

from typing import Literal

from . import _codes as codes
from ._core import RequestSpec, TransportPayload
from ._transport import AsyncTransport
from .computer_use_core import (
    expect_computer_use_display_info_response,
    expect_computer_use_lifecycle_response,
    parse_computer_use_displays,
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
    ComputerUseRestartResponse,
    ComputerUseStatusResponse,
)
from .desktop import ComputerUseResolution
from .errors import UnsupportedOperationError, create_error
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


def _start_body(
    resolution: ComputerUseResolution | None, environment: Literal["xfce", "gnome"] | None
) -> JsonValue:
    body: dict[str, JsonValue] = {}
    if resolution is not None:
        body["resolution"] = {"width": resolution.width, "height": resolution.height}
    if environment is not None:
        # Typed callers cannot pass anything else; refuse it before a request,
        # as the TypeScript SDK does.
        if not isinstance(environment, str):
            raise create_error(
                f"environment must be a string, got {type(environment).__name__}", 400, "BAD_REQUEST", "SDK"
            )
        body["environment"] = environment
    return body or None


def _format_resolution(resolution: ComputerUseResolution) -> str:
    return f"{resolution.width}x{resolution.height}"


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
        """Read the desktop state and its settings.

        ``resolution`` and, on Linux, ``environment`` are the running desktop's
        settings, otherwise the ones the next start uses. ``resolution`` is
        absent on macOS, and on Windows until the console is known to support
        resolution changes; ``environment`` on Windows and macOS; and both from
        guests that predate them. An environment this SDK does not know reads
        as ``"unknown"``, with the reported value in ``raw_environment``.
        """
        return _parse_status(await self._send(RequestSpec("GET", "/computeruse/status")))

    async def start(
        self,
        *,
        resolution: ComputerUseResolution | None = None,
        environment: Literal["xfce", "gnome"] | None = None,
    ) -> ComputerUseLifecycleResponse:
        """Start the desktop.

        ``resolution`` selects its size (1024x768, 1280x720 or 1920x1080) and
        ``environment`` its Linux desktop environment (``xfce`` or ``gnome``);
        both are kept for later starts and restarts. An omitted setting reuses
        the last selection, or 1280x720 (1024x768 on Windows) and xfce if none
        was made. GNOME needs a system layer with GNOME (otherwise
        ``UnsupportedOperationError``), at least 4 vCPUs and 8192 MiB
        (otherwise ``BadRequestError``) and a successful preflight. Starting a
        running desktop with different settings raises ``ConflictError``; call
        ``restart`` instead. macOS refuses both settings and Windows refuses
        ``environment``, with ``UnsupportedOperationError``, as does a Windows
        console that cannot change its resolution.

        With either setting, the SDK then reads the status once and raises
        ``UnsupportedOperationError`` when the desktop does not run the
        requested settings, since a guest that predates resolution selection
        accepts the request and ignores it. A status without a resolution is
        checked against the first display, and one without an environment
        means xfce, the only environment of guests that predate the selection.
        A guest with resolution selection but not environment selection refuses
        ``environment`` with ``UnprocessableEntityError``. If the read fails,
        its error is raised although the start took effect; starting again with
        the same settings changes nothing.
        """
        started = parse_computer_use_lifecycle(
            expect_computer_use_lifecycle_response(
                await self._send(
                    RequestSpec("POST", "/computeruse/start", json_body=_start_body(resolution, environment))
                )
            )
        )
        if resolution is not None or environment is not None:
            await self._read_back_settings(resolution, environment)
        return started

    async def stop(self) -> ComputerUseLifecycleResponse:
        return parse_computer_use_lifecycle(
            expect_computer_use_lifecycle_response(await self._send(RequestSpec("POST", "/computeruse/stop")))
        )

    async def restart(
        self,
        *,
        resolution: ComputerUseResolution | None = None,
        environment: Literal["xfce", "gnome"] | None = None,
    ) -> ComputerUseRestartResponse:
        """Restart the desktop and return once it is ready.

        ``resolution`` and ``environment`` work as in ``start`` and are kept for
        later starts; an omitted setting keeps the current selection. Use this to
        change a running desktop's settings. A concurrent restart with different
        settings raises ``ConflictError``. With either setting, the SDK confirms
        it with one status read, as ``start`` does.
        """
        restarted = parse_computer_use_restart(
            await self._send(
                RequestSpec("POST", "/computeruse/restart", json_body=_start_body(resolution, environment))
            )
        )
        if resolution is not None or environment is not None:
            await self._read_back_settings(resolution, environment)
        return restarted

    async def _read_back_settings(
        self, requested: ComputerUseResolution | None, environment: Literal["xfce", "gnome"] | None
    ) -> None:
        """Confirm the requested settings with one status read: a guest that
        predates resolution selection accepts the request and ignores it. A
        status without a resolution is checked against the first display; one
        without an environment comes from a guest that runs only xfce. A
        failed read raises too."""
        status = await self.status()
        runs_environment = "xfce" if status.raw_environment is None else status.raw_environment
        if environment is not None and runs_environment != environment:
            raise UnsupportedOperationError(
                f"desktop runs {runs_environment or 'an unknown environment'}, not the requested {environment}; "
                "a guest that predates desktop settings ignores it, or another start or restart changed it",
                status_code=400,
                code=codes.UNSUPPORTED_OPERATION,
                source="SDK",
            )
        if requested is None:
            return
        actual = status.resolution
        if actual is None:
            displays = parse_computer_use_displays(
                expect_computer_use_display_info_response(
                    await self._send(RequestSpec("GET", "/computeruse/display/info"))
                )
            )
            if displays:
                actual = ComputerUseResolution(width=displays[0].width, height=displays[0].height)
        if actual is not None and actual.width == requested.width and actual.height == requested.height:
            return
        runs_at = "an unknown resolution" if actual is None else _format_resolution(actual)
        raise UnsupportedOperationError(
            f"desktop runs at {runs_at}, not the requested {_format_resolution(requested)}; "
            "a guest that predates resolution selection ignores it, or another start or restart changed it",
            status_code=400,
            code=codes.UNSUPPORTED_OPERATION,
            source="SDK",
        )

    async def _send(self, spec: RequestSpec) -> TransportPayload:
        return await self._transport.send(spec)
