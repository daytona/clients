# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Project lifecycle request/response boundary."""

from __future__ import annotations

from typing_extensions import assert_never

from ._core import TransportPayload, _expect_model_from_dict, expect_object
from ._gen import api
from .errors import create_error
from .project_lifecycle import (
    EffectiveLifecyclePolicies,
    EffectiveLifecyclePolicy,
    EffectiveLinuxLifecyclePolicies,
    EffectiveMacosLifecyclePolicies,
    EphemeralLifecycleDefaults,
    PersistentLifecycleDefaults,
    ProjectLifecycleDefaults,
    ProjectLifecyclePolicy,
    TimeoutSource,
    UpdateEphemeralLifecycleDefaults,
    UpdatePersistentLifecycleDefaults,
)
from .types import JsonObject


def project_lifecycle_block(
    value: UpdateEphemeralLifecycleDefaults | UpdatePersistentLifecycleDefaults,
    *,
    persistent: bool,
) -> JsonObject:
    """Parse a replacement block against its generated request schema."""
    data = expect_object(value)
    model_type = api.UpdatePersistentLifecycleDefaults if persistent else api.UpdateEphemeralLifecycleDefaults
    input_type = UpdatePersistentLifecycleDefaults if persistent else UpdateEphemeralLifecycleDefaults
    unknown = data.keys() - input_type.__optional_keys__
    if unknown:
        raise create_error(
            f"project lifecycle defaults contain unknown fields: {', '.join(sorted(unknown))}",
            400,
            "BAD_REQUEST",
            "SDK",
        )
    _expect_model_from_dict(data, model_type, "project lifecycle defaults", model_type.from_dict)
    return data


def expect_project_lifecycle_policy(value: TransportPayload) -> ProjectLifecyclePolicy:
    """Strictly parse every returned field, leaving future fields unread."""
    wire = _expect_model_from_dict(
        value,
        api.ProjectLifecyclePolicy,
        "project lifecycle policy response",
        api.ProjectLifecyclePolicy.from_dict,
    )
    ephemeral = wire.policy.ephemeral
    persistent = wire.policy.persistent
    return ProjectLifecyclePolicy(
        defaults=ProjectLifecycleDefaults(
            ephemeral=EphemeralLifecycleDefaults(
                timeout_seconds=ephemeral.timeout_seconds,
                idle_timeout_seconds=ephemeral.idle_timeout_seconds,
            ),
            persistent=PersistentLifecycleDefaults(
                timeout_seconds=persistent.timeout_seconds,
                idle_timeout_seconds=persistent.idle_timeout_seconds,
                on_timeout=persistent.on_timeout.value if persistent.on_timeout is not None else None,
                on_idle_timeout=persistent.on_idle_timeout.value
                if persistent.on_idle_timeout is not None
                else None,
                wake_on_request=persistent.wake_on_request,
            ),
        ),
        effective=EffectiveLifecyclePolicies(
            linux=EffectiveLinuxLifecyclePolicies(
                ephemeral=_effective_policy(wire.effective.linux.ephemeral),
                persistent=_effective_policy(wire.effective.linux.persistent),
            ),
            macos=EffectiveMacosLifecyclePolicies(
                ephemeral=_effective_policy(wire.effective.macos.ephemeral),
                persistent=_effective_policy(wire.effective.macos.persistent),
            ),
        ),
    )


def _effective_policy(wire: api.EffectiveLifecyclePolicy) -> EffectiveLifecyclePolicy:
    raw = wire.timeout_source.value
    source: TimeoutSource
    match wire.timeout_source:
        case api.TimeoutSource.PROJECT:
            source = "project"
        case api.TimeoutSource.PLATFORM:
            source = "platform"
        case api.TimeoutSource.NONE:
            source = "none"
        case api.TimeoutSource():
            source = "unknown"
        case unreachable:
            assert_never(unreachable)
    return EffectiveLifecyclePolicy(
        timeout_seconds=wire.timeout_seconds,
        on_timeout=wire.on_timeout.value if wire.on_timeout is not None else None,
        timeout_source=source,
        raw_timeout_source=raw,
        timeout_capped=wire.timeout_capped,
        idle_timeout_seconds=wire.idle_timeout_seconds,
        on_idle_timeout=wire.on_idle_timeout.value if wire.on_idle_timeout is not None else None,
        wake_on_request=wire.wake_on_request,
    )
