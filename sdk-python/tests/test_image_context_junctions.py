# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Windows directory junctions in a build context are links, never directories.

CPython reports only symbolic links as links: `lstat()` and `DirEntry.is_dir()`
describe a junction as a directory. These cases fake the Windows stat results
so they run on every platform; the last one creates a real junction on Windows.
"""

from __future__ import annotations

import os
import stat
import subprocess
import sys
import tarfile
from collections.abc import Iterator
from pathlib import Path
from typing import final

import pytest
from typing_extensions import Self

from daytona.v2 import BadRequestError, ImageBuilder, _image_source
from daytona.v2._image_context import write_builder_context, write_directory_context
from daytona.v2._image_source import names_other_path

_REPARSE_POINT = 0x400
_DIRECTORY = 0x10
_MOUNT_POINT = 0xA0000003
_SYMLINK = 0xA000000C
_LX_SYMLINK = 0xA000001D
_CLOUD = 0x9000001A


@final
class _WindowsStat:
    """The fields CPython's Windows lstat sets for a reparse point."""

    def __init__(self, mode: int, attributes: int, tag: int) -> None:
        self.st_mode = mode
        self.st_file_attributes = attributes
        self.st_reparse_tag = tag


_JUNCTION = _WindowsStat(stat.S_IFDIR | 0o755, _REPARSE_POINT | _DIRECTORY, _MOUNT_POINT)


@final
class _Listed:
    """A directory entry whose lstat is the faked Windows one for a junction."""

    def __init__(self, real: os.DirEntry[str], junction: bool) -> None:
        self._real = real
        self._junction = junction
        self.name = real.name
        self.path = real.path

    def is_dir(self, *, follow_symlinks: bool = True) -> bool:
        return self._real.is_dir(follow_symlinks=follow_symlinks)

    def stat(self, *, follow_symlinks: bool = True) -> object:
        if self._junction and not follow_symlinks:
            return _JUNCTION
        return self._real.stat(follow_symlinks=follow_symlinks)


@final
class _Listing:
    def __init__(self, entries: list[_Listed]) -> None:
        self._entries = entries

    def __enter__(self) -> Self:
        return self

    def __exit__(self, *_: object) -> None:
        return None

    def __iter__(self) -> Iterator[_Listed]:
        return iter(self._entries)


def _fake_windows(monkeypatch: pytest.MonkeyPatch, junctions: set[Path]) -> list[Path]:
    """Report each path in junctions as a junction; return the directories listed."""
    listed: list[Path] = []
    real_scandir = os.scandir
    real_lstat = Path.lstat

    def scandir(path: str | os.PathLike[str]) -> _Listing:
        listed.append(Path(os.fspath(path)))
        with real_scandir(path) as scanner:
            return _Listing([_Listed(entry, Path(entry.path) in junctions) for entry in scanner])

    def lstat(self: Path) -> object:
        return _JUNCTION if self in junctions else real_lstat(self)

    monkeypatch.setattr(_image_source, "_REPARSE_POINTS", True)
    monkeypatch.setattr(os, "scandir", scandir)
    monkeypatch.setattr(Path, "lstat", lstat)
    return listed


def _context(tmp_path: Path) -> tuple[Path, Path]:
    # A context whose `linked` directory stands for a junction to another tree.
    root = tmp_path / "context"
    (root / "linked").mkdir(parents=True)
    (root / "Dockerfile").write_text("FROM alpine\n")
    (root / "linked" / "marker").write_bytes(b"outside-marker")
    return root, root / "linked"


@pytest.mark.parametrize(
    ("metadata", "expected"),
    [
        (_JUNCTION, True),
        (_WindowsStat(stat.S_IFLNK | 0o777, _REPARSE_POINT, _SYMLINK), True),
        (_WindowsStat(stat.S_IFREG | 0o644, _REPARSE_POINT, _LX_SYMLINK), True),
        (_WindowsStat(stat.S_IFREG | 0o644, _REPARSE_POINT, _CLOUD), False),
        (_WindowsStat(stat.S_IFDIR | 0o755, _DIRECTORY, _MOUNT_POINT), False),
        (_WindowsStat(stat.S_IFDIR | 0o755, _DIRECTORY, 0), False),
    ],
)
def test_a_reparse_point_names_another_path_only_with_a_name_surrogate_tag(
    metadata: _WindowsStat, expected: bool
) -> None:
    assert names_other_path(metadata) is expected


def test_a_posix_stat_result_names_no_other_path(tmp_path: Path) -> None:
    (tmp_path / "dir").mkdir()
    assert names_other_path(os.lstat(tmp_path / "dir")) is False


def test_a_junction_in_a_directory_context_is_refused_and_not_listed(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    # Given a context whose `linked` entry is a junction.
    root, junction = _context(tmp_path)
    listed = _fake_windows(monkeypatch, {junction})
    destination = tmp_path / "context.tar"

    # When it is archived, then the junction is refused by path, its target
    # is never listed, and no archive is written.
    with pytest.raises(BadRequestError) as raised:
        write_directory_context(root, "Dockerfile", destination)
    assert str(raised.value) == f'unsupported file type in build context: "{junction}"'
    assert raised.value.status_code == 400
    assert junction not in listed
    assert not destination.exists()


def test_a_junction_in_an_added_local_directory_is_refused_and_not_listed(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    # Given a builder that adds a directory holding a junction.
    root, junction = _context(tmp_path)
    builder = ImageBuilder.from_registry("alpine").add_local_dir(root, "/app")
    listed = _fake_windows(monkeypatch, {junction})
    destination = tmp_path / "context.tar"

    # When it is archived, then the junction is refused the same way.
    with pytest.raises(BadRequestError) as raised:
        write_builder_context(builder, destination)
    assert str(raised.value) == f'unsupported file type in build context: "{junction}"'
    assert junction not in listed
    assert not destination.exists()


def test_an_ignored_junction_is_not_listed_even_when_a_child_is_reincluded(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    # Given an ignored junction whose child an ignore pattern re-includes,
    # which would make the walk look inside a directory.
    root, junction = _context(tmp_path)
    (root / ".dockerignore").write_text("linked\n!linked/marker\n")
    listed = _fake_windows(monkeypatch, {junction})
    destination = tmp_path / "context.tar"

    # When it is archived.
    write_directory_context(root, "Dockerfile", destination)

    # Then the junction is skipped like an ignored file and never listed.
    assert junction not in listed
    with tarfile.open(destination) as archive:
        assert sorted(archive.getnames()) == [".dockerignore", "Dockerfile"]
        for member in archive.getmembers():
            extracted = archive.extractfile(member)
            assert extracted is None or b"outside-marker" not in extracted.read()


def test_a_plain_directory_is_still_listed_with_reparse_checks_on(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    # Given an ordinary directory while the Windows checks are active.
    root, directory = _context(tmp_path)
    listed = _fake_windows(monkeypatch, set())
    destination = tmp_path / "context.tar"

    # When it is archived, then it is listed and archived as before.
    write_directory_context(root, "Dockerfile", destination)
    assert directory in listed
    with tarfile.open(destination) as archive:
        assert sorted(archive.getnames()) == ["Dockerfile", "linked", "linked/marker"]


@pytest.mark.skipif(sys.platform != "win32", reason="directory junctions exist only on Windows")
def test_a_real_junction_is_refused_by_both_entry_points(tmp_path: Path) -> None:
    # Given a context with `mklink /J linked <outside>` and a marker outside it.
    outside = tmp_path / "outside"
    outside.mkdir()
    (outside / "marker").write_bytes(b"outside-marker")
    root = tmp_path / "context"
    root.mkdir()
    (root / "Dockerfile").write_text("FROM alpine\n")
    junction = root / "linked"
    subprocess.run(
        ["cmd", "/c", "mklink", "/J", str(junction), str(outside)], check=True, capture_output=True
    )
    destination = tmp_path / "context.tar"

    # When it is archived as a context directory or an added directory, then
    # it is refused and no archive is written.
    with pytest.raises(BadRequestError) as raised:
        write_directory_context(root, "Dockerfile", destination)
    assert str(raised.value) == f'unsupported file type in build context: "{junction}"'
    assert not destination.exists()
    builder = ImageBuilder.from_registry("alpine").add_local_dir(root, "/app")
    with pytest.raises(BadRequestError) as raised:
        write_builder_context(builder, destination)
    assert str(raised.value) == f'unsupported file type in build context: "{junction}"'
    assert not destination.exists()
