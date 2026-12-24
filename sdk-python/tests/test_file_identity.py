# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""File identities that name no single file never make two files the same.

A file system without inode numbers reports 0, and Windows reports all ones for a file whose ID it
cannot give. These tests stub the identities, so they need no links and run on every platform.
"""

from __future__ import annotations

import os
from pathlib import Path

import pytest


def with_file_id(monkeypatch: pytest.MonkeyPatch, file_id: int) -> None:
    """Make every stat result report ``file_id`` on device 0, as a file system without usable IDs."""
    from daytona._utils import dockerignore as dockerignore_module

    for name in ("stat", "lstat"):
        real = getattr(os, name)

        def fake(path, *args, _real=real, **kwargs):
            result = _real(path, *args, **kwargs)
            fields = list(result[:10])
            fields[1], fields[2] = file_id, 0
            return os.stat_result(fields)

        monkeypatch.setattr(dockerignore_module.os, name, fake)


@pytest.mark.parametrize(("file_id", "windows"), [(0, False), (0, True), (2**64 - 1, True), (2**128 - 1, True)])
def test_unusable_file_ids_never_make_two_directories_the_same(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch, file_id: int, windows: bool
) -> None:
    from daytona._utils import dockerignore as dockerignore_module

    context = tmp_path / "ctx"
    (context / "sub").mkdir(parents=True)
    outside = tmp_path / "outside"
    outside.mkdir()
    monkeypatch.setattr(dockerignore_module, "_WINDOWS", windows, raising=False)
    with_file_id(monkeypatch, file_id)

    assert not dockerignore_module.is_within_by_same_file(str(outside / "x"), str(context))
    # The paths themselves still decide.
    assert dockerignore_module.is_within_by_same_file(str(context / "sub" / "x"), str(context))


def test_file_id_rules() -> None:
    from daytona._utils.dockerignore import _is_known_file_id  # pyright: ignore[reportPrivateUsage]

    assert not _is_known_file_id(0, windows=False)
    assert _is_known_file_id(2**64 - 1, windows=False)
    assert not _is_known_file_id(2**64 - 1, windows=True)
    assert not _is_known_file_id(2**128 - 1, windows=True)
    assert _is_known_file_id(42, windows=True)
