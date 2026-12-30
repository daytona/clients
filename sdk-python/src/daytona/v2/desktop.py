# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""The desktop create option, the desktop settings a sandbox was created with,
and the computer-use resolution, which the create option also takes."""

from __future__ import annotations

from dataclasses import dataclass
from typing import Literal, Optional, TypedDict, Union

DesktopEnvironment = Literal["xfce", "gnome", "unknown"]


@dataclass(frozen=True, slots=True, kw_only=True)
class ComputerUseResolution:
    """A desktop resolution in pixels: 1024x768, 1280x720 or 1920x1080.

    The running desktop's size, which ``computer_use.start()`` / ``restart()``
    take; the settings a sandbox is created with are :class:`DesktopConfig` /
    :class:`DesktopResolution`. :class:`DesktopConfig` also takes it as its
    ``resolution``.
    """

    width: int
    height: int


class DesktopResolutionConfig(TypedDict):
    """Display dimensions in pixels. Supported sizes depend on the sandbox class."""

    width: int
    height: int


class MacosDesktopConfig(TypedDict, total=False):
    """macOS desktop size in pixels: 1280x800 (default), 1600x900 or 1920x1080."""

    resolution: Optional[Union[DesktopResolutionConfig, DesktopResolution, ComputerUseResolution]]


class DesktopConfig(TypedDict, total=False):
    """A desktop for a Linux sandbox created from an image (``create()``,
    ``create_from_build()``).

    ``environment`` is ``"xfce"`` or ``"gnome"`` and ``resolution`` one of
    1024x768, 1280x720 or 1920x1080; an omitted member uses the server's
    default (XFCE, 1280x720), so ``{}`` asks for XFCE at 1280x720. A ``None``
    member is omitted. ``resolution`` may also be the
    :class:`DesktopResolution` a sandbox reports (``sandbox.desktop.resolution``)
    or a :class:`ComputerUseResolution`. Unknown fields, wrong types, a blank
    environment and a resolution without both ``width`` and ``height`` raise
    :class:`BadRequestError` before any request.

    A dict matching this type (``DesktopConfig`` and
    :class:`DesktopResolutionConfig`) is the type-checked input, as for the
    other dict-shaped create options. Other mappings with the same keys, such
    as a ``MappingProxyType``, are accepted at run time too, but type checkers
    refuse them.

    Desktop creates are available only where the deployment enables them;
    elsewhere the create raises :class:`FeatureNotEnabledError` (403
    ``FEATURE_NOT_ENABLED``). The server raises :class:`BadRequestError` (400)
    for an unsupported environment or resolution, and when the sandbox's
    limits are below the desktop's floor: ``Resources.cpu_max`` /
    ``memory_max_mib`` (or their defaults) of at least 1 core and 2048 MiB for XFCE,
    2 cores and 8192 MiB for GNOME. Snapshot and fork creates take no
    desktop. For macOS use :class:`MacosDesktopConfig`.

    These are create-time settings. Computer use has its own vocabulary for
    the running desktop: :class:`ComputerUseResolution` and
    ``ComputerUseDesktopEnvironment``, which ``computer_use.start()`` /
    ``restart()`` take and its status reports. The environments are the same
    strings, and a :class:`ComputerUseResolution` is accepted as
    ``resolution``.
    """

    environment: Optional[Literal["xfce", "gnome"]]
    resolution: Optional[Union[DesktopResolutionConfig, DesktopResolution, ComputerUseResolution]]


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
