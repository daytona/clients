# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""``repr()`` of a handle shows its identity, under the name of the class the
caller holds: a synchronous handle never names the async object it wraps."""

from __future__ import annotations

from collections.abc import Iterator

import pytest

from daytona.v2._bridge import SyncBridge
from daytona.v2._sync import _runtime
from daytona.v2.process import AsyncProcessHandle
from daytona.v2.sandbox import AsyncSandbox
from daytona.v2.session import AsyncSession
from daytona.v2.types import AsyncInterpreterContext
from daytona.v2.types import _SandboxInfo as SandboxInfo

SECRET = "s3cret-credential-value"


@pytest.fixture
def bridge() -> Iterator[SyncBridge]:
    instance = SyncBridge()
    try:
        yield instance
    finally:
        instance.close()


def _handles() -> list[tuple[object, str]]:
    sandbox = AsyncSandbox(SandboxInfo(id="sbx-1", state="started"), None, None, _access_token=SECRET)
    return [
        (sandbox, "Sandbox(id='sbx-1', state='started')"),
        (
            AsyncProcessHandle("sbx-1", "proc-1", None, "exec"),
            "ProcessHandle(sandbox_id='sbx-1', id='proc-1', kind='exec')",
        ),
        (AsyncSession("sbx-1", "sess-1"), "Session(sandbox_id='sbx-1', id='sess-1')"),
        (
            AsyncInterpreterContext("sbx-1", "ctx-1", "python"),
            "InterpreterContext(sandbox_id='sbx-1', context_id='ctx-1', language='python')",
        ),
    ]


@pytest.mark.parametrize(("handle", "sync_repr"), _handles(), ids=lambda value: type(value).__name__)
def test_a_handle_repr_is_its_identity_under_its_own_class_name(
    handle: object, sync_repr: str, bridge: SyncBridge
) -> None:
    assert repr(handle) == "Async" + sync_repr
    assert repr(_runtime.wrap(handle, bridge)) == sync_repr


def test_a_sandbox_repr_follows_the_observed_state_and_never_shows_the_token(bridge: SyncBridge) -> None:
    sandbox = AsyncSandbox(SandboxInfo(id="sbx-1"), None, None, _access_token=SECRET)
    twin = _runtime.wrap(sandbox, bridge)
    assert repr(twin) == "Sandbox(id='sbx-1', state='unknown')"
    sandbox._update(state="stopped")
    assert repr(twin) == "Sandbox(id='sbx-1', state='stopped')"
    assert SECRET not in repr(sandbox) + repr(twin) + str(twin)
