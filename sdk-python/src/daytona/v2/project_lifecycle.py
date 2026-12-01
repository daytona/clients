# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""SDK-owned project lifecycle defaults and effective policies."""

from __future__ import annotations

from dataclasses import dataclass
from typing import Literal

from typing_extensions import TypedDict

from .types import LifecycleAction

TimeoutSource = Literal["project", "platform", "none", "unknown"]


class UpdateEphemeralLifecycleDefaults(TypedDict, total=False):
    """Replacement ephemeral defaults; missing fields are unset, not preserved."""

    timeout_seconds: int | None
    idle_timeout_seconds: int | None


class UpdatePersistentLifecycleDefaults(UpdateEphemeralLifecycleDefaults, total=False):
    """Replacement persistent defaults; missing fields are unset, not preserved."""

    on_timeout: LifecycleAction | None
    on_idle_timeout: LifecycleAction | None


@dataclass(frozen=True, slots=True, kw_only=True)
class EphemeralLifecycleDefaults:
    """Stored ephemeral defaults; ``None`` means inherit/disabled."""

    timeout_seconds: int | None
    idle_timeout_seconds: int | None


@dataclass(frozen=True, slots=True, kw_only=True)
class PersistentLifecycleDefaults(EphemeralLifecycleDefaults):
    """Stored persistent defaults; actions retain unknown server values.

    Read-only ``wake_on_request`` reports whether incoming traffic resumes the sandbox.
    """

    on_timeout: str | None
    on_idle_timeout: str | None
    wake_on_request: bool


@dataclass(frozen=True, slots=True, kw_only=True)
class ProjectLifecycleDefaults:
    """Stored defaults for newly created sandboxes."""

    ephemeral: EphemeralLifecycleDefaults
    persistent: PersistentLifecycleDefaults


@dataclass(frozen=True, slots=True, kw_only=True)
class EffectiveLifecyclePolicy:
    """Resolved policy, including the uncensored timeout source.

    Read-only ``wake_on_request`` reports whether incoming traffic resumes the sandbox.
    """

    timeout_seconds: int | None
    on_timeout: str | None
    timeout_source: TimeoutSource
    raw_timeout_source: str
    timeout_capped: bool
    idle_timeout_seconds: int | None
    on_idle_timeout: str | None
    wake_on_request: bool


@dataclass(frozen=True, slots=True, kw_only=True)
class EffectiveLinuxLifecyclePolicies:
    """Resolved Linux policies by persistence."""

    ephemeral: EffectiveLifecyclePolicy
    persistent: EffectiveLifecyclePolicy


@dataclass(frozen=True, slots=True, kw_only=True)
class EffectiveMacosLifecyclePolicies:
    """Resolved macOS policies by persistence."""

    ephemeral: EffectiveLifecyclePolicy
    persistent: EffectiveLifecyclePolicy


@dataclass(frozen=True, slots=True, kw_only=True)
class EffectiveLifecyclePolicies:
    """Resolved policies by sandbox class."""

    linux: EffectiveLinuxLifecyclePolicies
    macos: EffectiveMacosLifecyclePolicies


@dataclass(frozen=True, slots=True, kw_only=True)
class ProjectLifecyclePolicy:
    """Stored project defaults plus effective class/persistence policies."""

    defaults: ProjectLifecycleDefaults
    effective: EffectiveLifecyclePolicies
