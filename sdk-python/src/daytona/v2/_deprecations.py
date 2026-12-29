# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Deprecation warnings that name the caller's own line.

Synchronous calls run on the client's bridge loop, whose stack does not reach
the caller, so the bridge records the calling line for the warning. A coroutine
handed straight to ``asyncio.gather()``, ``create_task()`` or ``wait_for()``
runs from the event loop, with no caller on its stack: its warning names an
``asyncio`` line.
"""

from __future__ import annotations

import sys
import warnings
from contextvars import ContextVar
from types import FrameType
from typing import Dict, NamedTuple, Optional

_SDK_PACKAGE = "daytona.v2"


class CallSite(NamedTuple):
    filename: str
    lineno: int
    module_globals: Dict[str, object]


#: Where the synchronous call now running on a bridge loop was made.
sync_call_site: ContextVar[Optional[CallSite]] = ContextVar("daytona_sync_call_site", default=None)


def _in_sdk(frame: FrameType) -> bool:
    name = str(frame.f_globals.get("__name__", ""))
    return name == _SDK_PACKAGE or name.startswith(f"{_SDK_PACKAGE}.")


def caller_site() -> CallSite:
    """The nearest line on this thread's stack outside the v2 SDK."""
    frame = sys._getframe(1)
    while _in_sdk(frame) and frame.f_back is not None:
        frame = frame.f_back
    return CallSite(frame.f_code.co_filename, frame.f_lineno, frame.f_globals)


def warn_deprecated(message: str) -> None:
    """Emit a ``FutureWarning``, which Python shows by default from any module
    (``DeprecationWarning`` only from ``__main__``), at the caller's line."""
    site = sync_call_site.get() or caller_site()
    registry = site.module_globals.setdefault("__warningregistry__", {})
    warnings.warn_explicit(
        message,
        FutureWarning,
        site.filename,
        site.lineno,
        module=str(site.module_globals.get("__name__") or "<unknown>"),
        registry=registry if isinstance(registry, dict) else {},
    )
