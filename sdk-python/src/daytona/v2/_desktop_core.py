# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Desktop create option and metadata boundary mapping."""

from collections.abc import Mapping
from typing import Final, Literal, TypeGuard, get_args

from . import _gen
from ._core import INT32_MAX, _expect_model_from_dict, has_surrogate, int32_field
from .desktop import ComputerUseResolution, DesktopEnvironment, DesktopResolution, DesktopSettings
from .errors import create_error
from .types import JsonObject, JsonValue

_CONFIG_FIELDS: Final[frozenset[str]] = frozenset({"environment", "resolution"})
_MACOS_CONFIG_FIELDS: Final[frozenset[str]] = frozenset({"resolution"})
_RESOLUTION_FIELDS: Final[frozenset[str]] = frozenset({"width", "height"})


# The public type's values decide what is known, so a value a contract refresh
# adds stays `unknown` until the type lists it (a drift test pins the two).
_KNOWN_ENVIRONMENTS: Final[frozenset[str]] = frozenset(
    value for value in get_args(DesktopEnvironment) if value != "unknown"
)


def _known_environment(value: str) -> TypeGuard[Literal["xfce", "gnome"]]:
    return value in _KNOWN_ENVIRONMENTS


def _object_fields(value: object, name: str, known: frozenset[str]) -> dict[str, object]:
    if not isinstance(value, Mapping):
        raise create_error(f"{name} must be an object", 400, "BAD_REQUEST", "SDK")
    unknown = [str(key) for key in value if key not in known]
    if unknown:
        raise create_error(f"{name} contains unknown fields: {', '.join(unknown)}", 400, "BAD_REQUEST", "SDK")
    return {str(key): item for key, item in value.items()}


def desktop_config_body(value: object, *, macos: bool = False) -> JsonObject | None:
    """The create request's ``desktop`` object, or ``None`` to omit it.

    Any mapping is accepted at run time (the public type is
    :class:`DesktopConfig` or :class:`MacosDesktopConfig`), and a :class:`DesktopResolution` or a
    :class:`ComputerUseResolution` as the resolution. Unknown fields, wrong types, a blank environment and a
    resolution without both axes are refused before any request; ``None``
    members are omitted, as every create option is. Supported environments and
    resolutions are the server's to decide, so values are sent as given.
    """
    if value is None:
        return None
    fields = _object_fields(value, "desktop", _MACOS_CONFIG_FIELDS if macos else _CONFIG_FIELDS)
    body: JsonObject = {}
    environment = fields.get("environment")
    if environment is not None:
        if not isinstance(environment, str):
            raise create_error("desktop.environment must be a string", 400, "BAD_REQUEST", "SDK")
        # As every blank create field is refused (the server's enum has no
        # blank value); Go's zero-value Environment is "omitted" instead.
        if not environment.strip():
            raise create_error("desktop.environment must not be blank", 400, "BAD_REQUEST", "SDK")
        if has_surrogate(environment):
            raise create_error(
                "desktop.environment must not contain a lone surrogate", 400, "BAD_REQUEST", "SDK"
            )
        body["environment"] = environment
    resolution = fields.get("resolution")
    if resolution is not None:
        # A read-back or computer-use resolution is create input too (its
        # fields are the same), here only: as the whole option it is refused
        # like any non-mapping.
        axes = (
            {"width": resolution.width, "height": resolution.height}
            if isinstance(resolution, (DesktopResolution, ComputerUseResolution))
            else _object_fields(resolution, "desktop.resolution", _RESOLUTION_FIELDS)
        )
        wire: JsonObject = {}
        # The contract requires both axes.
        for axis in ("width", "height"):
            size = axes.get(axis)
            if not isinstance(size, int) or isinstance(size, bool):
                raise create_error(f"desktop.resolution.{axis} must be an integer", 400, "BAD_REQUEST", "SDK")
            if not (1 if macos else 0) <= size <= INT32_MAX:
                bound = "positive" if macos else "non-negative"
                raise create_error(
                    f"desktop.resolution.{axis} must be a {bound} 32-bit integer",
                    400,
                    "BAD_REQUEST",
                    "SDK",
                )
            wire[axis] = size
        body["resolution"] = wire
    return body


def desktop_settings_from_wire(value: JsonValue) -> DesktopSettings | None:
    """Parse optional metadata with the standard malformed-response error."""
    if value is None:
        return None
    wire = _expect_model_from_dict(
        value, _gen.api.DesktopSettings, "sandbox desktop", _gen.api.DesktopSettings.from_dict
    )
    environment = str(wire.environment.value)
    # The contract's int32 axes (the generated model checks only the minimum).
    for axis, size in (("width", wire.resolution.width), ("height", wire.resolution.height)):
        int32_field(size, f"resolution.{axis}", "sandbox desktop", non_negative=True)
    return DesktopSettings(
        environment=environment if _known_environment(environment) else "unknown",
        raw_environment=environment,
        resolution=DesktopResolution(width=wire.resolution.width, height=wire.resolution.height),
    )
