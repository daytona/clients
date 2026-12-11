# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""The desktop create option and the desktop settings a sandbox was created with."""

from __future__ import annotations

from dataclasses import dataclass
from typing import Literal, Optional, TypedDict, Union

DesktopEnvironment = Literal["xfce", "gnome", "unknown"]


class DesktopResolutionConfig(TypedDict):
    """Display dimensions; supported pairs are 1024x768, 1280x720 and 1920x1080."""

    width: int
    height: int


class DesktopConfig(TypedDict, total=False):
    """A desktop for a Linux sandbox created from an image (``create()``,
    ``create_from_build()``).

    ``environment`` is ``"xfce"`` or ``"gnome"`` and ``resolution`` one of
    1024x768, 1280x720 or 1920x1080; an omitted member uses the server's
    default (XFCE, 1280x720), so ``{}`` asks for XFCE at 1280x720. A ``None``
    member is omitted. ``resolution`` may also be the
    :class:`DesktopResolution` a sandbox reports (``sandbox.desktop.resolution``),
    and any mapping with these keys is accepted. Unknown fields, wrong types,
    a blank environment and a resolution without both ``width`` and
    ``height`` raise :class:`BadRequestError` before any request.

    Desktop creates are available only where the deployment enables them;
    elsewhere the create raises :class:`FeatureNotEnabledError` (403
    ``FEATURE_NOT_ENABLED``). The server raises :class:`BadRequestError` (400)
    for an unsupported environment or resolution, and when the sandbox's
    limits are below the desktop's floor: ``Resources.cpu_max`` /
    ``memory_max`` (or their defaults) of at least 1 core and 2 GiB for XFCE,
    2 cores and 8 GiB for GNOME. Snapshot, macOS and fork creates take no
    desktop.

    These are create-time settings. Computer use has its own vocabulary for
    the running desktop: :class:`ComputerUseResolution` and
    ``ComputerUseDesktopEnvironment``, which ``computer_use.start()`` /
    ``restart()`` take and its status reports. The environments are the same
    strings; a :class:`ComputerUseResolution` is not accepted as
    ``resolution``, so pass ``{"width": r.width, "height": r.height}``.
    """

    environment: Optional[Literal["xfce", "gnome"]]
    resolution: Optional[Union[DesktopResolutionConfig, DesktopResolution]]


@dataclass(frozen=True, slots=True, kw_only=True)
class DesktopResolution:
    """Desktop dimensions in pixels."""

    width: int
    height: int


@dataclass(frozen=True, slots=True, kw_only=True)
class DesktopSettings:
    """The desktop settings a sandbox was created with.

    For a sandbox created with ``desktop``, the request with the server's
    defaults filled in; for one restored from a snapshot or forked, the
    settings captured from its source. This is not live state: a desktop
    restart can change the settings the sandbox runs with, and
    ``sandbox.computer_use.display.info()`` reports the live display size. An environment this SDK does not know is
    ``"unknown"``, with the server's value in ``raw_environment``.
    """

    environment: DesktopEnvironment
    raw_environment: str
    resolution: DesktopResolution


class DesktopResolutionJSON(TypedDict):
    """Resolved geometry in a serialized sandbox handle."""

    width: int
    height: int


class DesktopSettingsJSON(TypedDict):
    """:class:`DesktopSettings` in a serialized sandbox handle: the settings the
    sandbox was created with, or for a restored or forked sandbox the ones
    captured from its source."""

    environment: DesktopEnvironment
    rawEnvironment: str
    resolution: DesktopResolutionJSON
