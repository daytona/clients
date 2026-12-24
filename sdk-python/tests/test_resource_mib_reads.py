# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""MiB metadata stays exact without duplicating state; warnings are input-only."""

import inspect
import os
import subprocess
import sys
import warnings
from dataclasses import replace
from pathlib import Path

import pytest

from daytona.v2 import MacosResources, Resources
from daytona.v2._bridge import SyncBridge
from daytona.v2._sync.sandbox import Sandbox
from daytona.v2.sandbox import AsyncSandbox
from daytona.v2.types import (
    MACOS_RESOURCES_GIB_DEPRECATION,
    RESOURCES_GIB_DEPRECATION,
    _SandboxInfo,
)


@pytest.mark.parametrize("field", ["memory", "memory_max", "disk", "disk_max"])
def test_one_warning_when_gib_is_set(field: str) -> None:
    # Given one legacy field set (zero still counts as set).
    with pytest.warns(FutureWarning) as captured:
        replace(Resources(), **{field: 0})
    # Then exactly one deprecation warning is emitted.
    assert len(captured) == 1
    assert str(captured[0].message) == RESOURCES_GIB_DEPRECATION
    # replace() constructs on our behalf; a direct constructor is checked below.


def test_warning_points_to_direct_constructor_when_all_gib_fields_are_set() -> None:
    # Given a caller constructing all deprecated resource axes.
    frame = inspect.currentframe()
    assert frame is not None
    line = frame.f_lineno + 2
    with pytest.warns(FutureWarning) as captured:
        Resources(memory=1, memory_max=2, disk=3, disk_max=4)
    # Then one warning targets exactly that constructor line.
    assert len(captured) == 1
    assert (captured[0].filename, captured[0].lineno) == (str(Path(__file__)), line)
    assert str(captured[0].message) == RESOURCES_GIB_DEPRECATION


@pytest.mark.parametrize(
    ("construct", "message"),
    [
        ("Resources(memory=2)", RESOURCES_GIB_DEPRECATION),
        ("MacosResources(disk=80)", MACOS_RESOURCES_GIB_DEPRECATION),
    ],
)
def test_gib_warning_is_shown_by_default_from_a_library_module(
    construct: str, message: str, tmp_path: Path
) -> None:
    # Given application code in an imported module (not __main__), where Python's
    # default filters hide DeprecationWarning.
    (tmp_path / "sizing.py").write_text(
        f"from daytona.v2 import MacosResources, Resources\nresources = {construct}\n"
    )
    env = {key: value for key, value in os.environ.items() if key != "PYTHONWARNINGS"}
    env["PYTHONPATH"] = str(tmp_path)
    # When a fresh interpreter with the default warning filters imports it.
    result = subprocess.run(
        [sys.executable, "-c", "import sizing"],
        env=env,
        capture_output=True,
        text=True,
        check=True,
        timeout=60,
    )
    # Then the warning reaches stderr, pointing at the caller's line.
    assert f"sizing.py:2: FutureWarning: {message}" in result.stderr


@pytest.mark.parametrize("field", ["memory", "disk"])
def test_macos_warns_once_when_gib_is_set(field: str) -> None:
    # Given legacy macOS sizing.
    with pytest.warns(FutureWarning) as captured:
        replace(MacosResources(), **{field: 100})
    # Then it uses the shared spec's macOS warning text.
    assert len(captured) == 1
    assert str(captured[0].message) == MACOS_RESOURCES_GIB_DEPRECATION


def test_macos_warning_points_to_direct_constructor() -> None:
    # Given both legacy macOS axes.
    frame = inspect.currentframe()
    assert frame is not None
    line = frame.f_lineno + 2
    with pytest.warns(FutureWarning) as captured:
        MacosResources(memory=8, disk=100)
    # Then one warning targets the caller's constructor.
    assert len(captured) == 1
    assert (captured[0].filename, captured[0].lineno) == (str(Path(__file__)), line)


def test_no_warning_when_mib_is_used_or_gib_is_none() -> None:
    # Given warning-as-error handling, as in a strict consuming application.
    with warnings.catch_warnings():
        warnings.simplefilter("error")
        # When using MiB, omitting sizes, or explicitly passing None.
        Resources()
        MacosResources()
        Resources(memory=None, memory_max=None, disk=None, disk_max=None)
        Resources(memory_mib=1537, memory_max_mib=2049, disk_mib=1, disk_max_mib=10241)
        MacosResources(memory=None, disk=None, memory_mib=4096, disk_mib=81920)
        # Then no warning is raised.


@pytest.mark.parametrize("sandbox_class", ["linux", "gpu", "macos"])
def test_mib_and_gib_reads_remain_exact_when_metadata_is_present(sandbox_class: str) -> None:
    # Given odd MiB sizes, which are still exact after the existing GiB conversion.
    sandbox = AsyncSandbox._from_api(
        {
            "id": "sbx",
            "status": "running",
            "class": sandbox_class,
            "memory_mib": 1537,
            "memory_max_mib": 2147483647,
            "disk_mib": 81921,
            "disk_max_mib": 102401,
        },
        None,
        None,
    )
    with warnings.catch_warnings():
        warnings.simplefilter("error")
        # When reading both units and serializing the handle.
        sizes = (sandbox.memory_mib, sandbox.memory_max_mib, sandbox.disk_mib, sandbox.disk_max_mib)
        legacy = (sandbox.memory, sandbox.memory_max, sandbox.disk, sandbox.disk_max)
        payload = sandbox.to_json()
    # Then reads and JSON preserve the exact API integers with no runtime warning.
    assert sizes == (1537, 2147483647, 81921, 102401)
    assert legacy == (1537 / 1024, 2147483647 / 1024, 81921 / 1024, 102401 / 1024)
    assert (
        payload.get("memoryMib"),
        payload.get("memoryMaxMib"),
        payload.get("diskMib"),
        payload.get("diskMaxMib"),
    ) == sizes
    assert (
        payload.get("memory"),
        payload.get("memoryMax"),
        payload.get("disk"),
        payload.get("diskMax"),
    ) == legacy
    assert all(
        type(payload.get(key)) is int for key in ("memoryMib", "memoryMaxMib", "diskMib", "diskMaxMib")
    )


def test_mib_is_absent_when_matching_metadata_is_absent() -> None:
    # Given an unsized handle.
    sandbox = AsyncSandbox._from_api({"id": "sbx", "status": "running"}, None, None)
    # When reading and serializing it.
    sizes = (sandbox.memory_mib, sandbox.memory_max_mib, sandbox.disk_mib, sandbox.disk_max_mib)
    payload = sandbox.to_json()
    # Then unknown sizes stay unknown in both units.
    assert sizes == (None, None, None, None)
    assert (
        not {"memory", "memoryMax", "disk", "diskMax", "memoryMib", "memoryMaxMib", "diskMib", "diskMaxMib"}
        & payload.keys()
    )


def test_mib_maxima_are_absent_when_only_requests_are_reported() -> None:
    # Given request sizes without maxima.
    sandbox = AsyncSandbox._from_api(
        {"id": "sbx", "status": "running", "memory_mib": 0, "disk_mib": 1}, None, None
    )
    # When serializing the handle.
    payload = sandbox.to_json()
    # Then even a reported zero is preserved, but missing maxima are not invented.
    assert (sandbox.memory_mib, sandbox.disk_mib, sandbox.memory_max_mib, sandbox.disk_max_mib) == (
        0,
        1,
        None,
        None,
    )
    assert (payload.get("memoryMib"), payload.get("diskMib")) == (0, 1)
    assert not {"memoryMax", "diskMax", "memoryMaxMib", "diskMaxMib"} & payload.keys()


def test_info_mib_properties_follow_existing_gib_state() -> None:
    # Given the SDK-owned metadata used for both detail reads and batch merges.
    info = _SandboxInfo(id="sbx", memory=1.5, disk=100.5)
    # When replacing the GiB metadata, as refresh/batch adoption does.
    updated = replace(info, memory=2.25, memory_max=3.5)
    # Then MiB values are derived, never stale copies.
    assert (updated.memory_mib, updated.memory_max_mib, updated.disk_mib, updated.disk_max_mib) == (
        2304,
        3584,
        102912,
        None,
    )


def test_sync_resource_metadata_remains_readable_when_bridge_is_closed() -> None:
    # Given a sync handle whose client bridge has closed.
    with SyncBridge() as bridge:
        sandbox = Sandbox(
            AsyncSandbox._from_api(
                {
                    "id": "sbx",
                    "status": "running",
                    "memory_mib": 1537,
                    "memory_max_mib": 2049,
                    "disk_mib": 81921,
                    "disk_max_mib": 102401,
                },
                None,
                None,
            ),
            bridge,
        )
    # When reading cached capacity without a running bridge.
    sizes = (
        sandbox.memory,
        sandbox.memory_mib,
        sandbox.memory_max_mib,
        sandbox.disk_mib,
        sandbox.disk_max_mib,
    )
    # Then MiB metadata is as accessible as the existing GiB metadata.
    assert sizes == (1537 / 1024, 1537, 2049, 81921, 102401)
