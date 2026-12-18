# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Windows directory junctions in a build context are left out, never listed or read.

CPython on Windows reports a directory junction as a directory and not as a link, so a walk
would descend into its target. These cases fake the Windows ``lstat`` result for one directory
of the context, so they run on every platform, and cover both archive paths (with and without
``.dockerignore`` rules) and the context hash, sync and async.
"""

from __future__ import annotations

import io
import os
import stat
import sys
import tarfile
from pathlib import Path
from typing import final
from unittest.mock import AsyncMock, MagicMock, patch

import pytest

from daytona._utils import dockerignore as dockerignore_module
from daytona._utils.dockerignore import stands_for_other_path

_REPARSE_POINT = 0x400
_DIRECTORY = 0x10
_MOUNT_POINT = 0xA0000003
_SYMLINK = 0xA000000C
_LX_SYMLINK = 0xA000001D
_CLOUD = 0x9000001A
_MARKER = b"outside-marker-bytes"


@final
class _WindowsStat:
    """A real ``lstat`` result plus the reparse fields CPython sets on Windows."""

    def __init__(self, real: os.stat_result, attributes: int, tag: int, mode: int | None = None) -> None:
        self._real = real
        self.st_file_attributes = attributes
        self.st_reparse_tag = tag
        self.st_mode = real.st_mode if mode is None else mode

    def __getattr__(self, name: str) -> object:
        return getattr(self._real, name)


def _fake_stat(mode: int, attributes: int, tag: int) -> _WindowsStat:
    return _WindowsStat(os.lstat(os.curdir), attributes, tag, mode)


@pytest.mark.parametrize(
    ("metadata", "expected"),
    [
        (_fake_stat(stat.S_IFDIR | 0o755, _REPARSE_POINT | _DIRECTORY, _MOUNT_POINT), True),
        (_fake_stat(stat.S_IFREG | 0o644, _REPARSE_POINT, _LX_SYMLINK), True),
        # A symbolic link is kept as a link, as before.
        (_fake_stat(stat.S_IFLNK | 0o777, _REPARSE_POINT, _SYMLINK), False),
        # Not a name surrogate: a cloud placeholder holds its own data.
        (_fake_stat(stat.S_IFREG | 0o644, _REPARSE_POINT, _CLOUD), False),
        (_fake_stat(stat.S_IFDIR | 0o755, _DIRECTORY, _MOUNT_POINT), False),
        (_fake_stat(stat.S_IFDIR | 0o755, _DIRECTORY, 0), False),
    ],
)
def test_stands_for_other_path(metadata: _WindowsStat, expected: bool) -> None:
    assert stands_for_other_path(metadata) is expected  # pyright: ignore[reportArgumentType]


def test_plain_stat_result_never_stands_for_other_path(tmp_path: Path) -> None:
    (tmp_path / "dir").mkdir()
    assert not stands_for_other_path(os.lstat(tmp_path / "dir"))


def _context(tmp_path: Path, dockerignore: bool) -> tuple[Path, Path]:
    """A context whose ``node_modules/local-dep`` stands for a junction to an outside directory."""
    root = tmp_path / "context"
    junction = root / "node_modules" / "local-dep"
    junction.mkdir(parents=True)
    (junction / "marker.txt").write_bytes(_MARKER)
    (root / "app.py").write_text("print('hello')\n", encoding="utf-8")
    (root / "Dockerfile").write_text("FROM alpine\nCOPY . /app\n", encoding="utf-8")
    if dockerignore:
        (root / ".dockerignore").write_text("*.log\n", encoding="utf-8")
    return root, junction


def _fake_junction(monkeypatch: pytest.MonkeyPatch, junction: Path) -> list[str]:
    """Report ``junction`` as Windows reports a directory junction; return what was listed below it."""
    real_lstat = os.lstat
    real_listdir = os.listdir
    real_scandir = os.scandir
    listed: list[str] = []
    target = os.path.normcase(os.path.abspath(junction))

    def is_junction(path: object) -> bool:
        return os.path.normcase(os.path.abspath(os.fspath(path))) == target  # pyright: ignore[reportArgumentType]

    def lstat(path: object, *args: object, **kwargs: object) -> object:
        result = real_lstat(path, *args, **kwargs)  # pyright: ignore[reportArgumentType, reportCallIssue]
        if is_junction(path):
            return _WindowsStat(result, _REPARSE_POINT | _DIRECTORY, _MOUNT_POINT)
        return result

    def listdir(path: object = ".") -> list[str]:
        if is_junction(path):
            listed.append(os.fspath(path))  # pyright: ignore[reportArgumentType]
        return real_listdir(path)  # pyright: ignore[reportArgumentType]

    def scandir(path: object = ".") -> object:
        if is_junction(path):
            listed.append(os.fspath(path))  # pyright: ignore[reportArgumentType]
        return real_scandir(path)  # pyright: ignore[reportArgumentType]

    monkeypatch.setattr(dockerignore_module, "_REPARSE_POINTS", True)
    monkeypatch.setattr(os, "lstat", lstat)
    monkeypatch.setattr(os, "listdir", listdir)
    monkeypatch.setattr(os, "scandir", scandir)
    return listed


def _sync_storage():
    from daytona._sync.object_storage import ObjectStorage

    with patch("daytona._sync.object_storage.S3Store") as store_cls:
        store = MagicMock()
        store_cls.return_value = store
        storage = ObjectStorage("https://s3.example", "key", "secret", "token", bucket_name="bucket", region="r")
    return storage, store


def _async_storage():
    from daytona._async.object_storage import AsyncObjectStorage

    with patch("daytona._async.object_storage.S3Store") as store_cls:
        store = MagicMock()
        store.head_async = AsyncMock()
        store.put_async = AsyncMock()
        store_cls.return_value = store
        storage = AsyncObjectStorage("https://s3.example", "key", "secret", "token", bucket_name="bucket", region="r")
    return storage, store


def _archive_names(data: bytes) -> list[str]:
    with tarfile.open(fileobj=io.BytesIO(data)) as archive:
        return archive.getnames()


@pytest.mark.parametrize("with_dockerignore", [False, True])
def test_sync_archive_leaves_junction_out(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch, with_dockerignore: bool
) -> None:
    root, junction = _context(tmp_path, with_dockerignore)
    listed = _fake_junction(monkeypatch, junction)
    storage, store = _sync_storage()
    captured: list[bytes] = []
    store.put.side_effect = lambda _key, chunks, **_kwargs: captured.append(b"".join(chunks))
    dockerignore = str(root / ".dockerignore") if with_dockerignore else None

    storage._upload_as_tar("org/hash/context.tar", str(root), "context", dockerignore)

    assert _MARKER not in captured[0]
    names = _archive_names(captured[0])
    assert "context/app.py" in names
    assert "context/node_modules" in names
    assert not any(name.startswith("context/node_modules/local-dep") for name in names)
    assert listed == []


@pytest.mark.parametrize("with_dockerignore", [False, True])
async def test_async_archive_leaves_junction_out(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch, with_dockerignore: bool
) -> None:
    root, junction = _context(tmp_path, with_dockerignore)
    listed = _fake_junction(monkeypatch, junction)
    storage, store = _async_storage()
    captured: list[bytes] = []

    async def consume(_key: str, chunks: object, **_kwargs: object) -> None:
        captured.append(b"".join([chunk async for chunk in chunks]))  # pyright: ignore[reportGeneralTypeIssues]

    store.put_async.side_effect = consume
    dockerignore = str(root / ".dockerignore") if with_dockerignore else None

    await storage._upload_as_tar("org/hash/context.tar", str(root), "context", dockerignore)

    assert _MARKER not in captured[0]
    names = _archive_names(captured[0])
    assert "context/app.py" in names
    assert not any(name.startswith("context/node_modules/local-dep") for name in names)
    assert listed == []


def _hash_reads(monkeypatch: pytest.MonkeyPatch, junction: Path) -> list[str]:
    """Record every file the hash opens below ``junction``."""
    import builtins

    import aiofiles

    real_open = builtins.open
    real_aio_open = aiofiles.open
    opened: list[str] = []
    below = os.path.abspath(junction) + os.sep

    def record(path: object) -> None:
        if isinstance(path, (str, os.PathLike)) and os.path.abspath(os.fspath(path)).startswith(below):
            opened.append(os.fspath(path))

    def open_(file: object, *args: object, **kwargs: object) -> object:
        record(file)
        return real_open(file, *args, **kwargs)  # pyright: ignore[reportCallIssue, reportArgumentType]

    def aio_open(file: object, *args: object, **kwargs: object) -> object:
        record(file)
        return real_aio_open(file, *args, **kwargs)  # pyright: ignore[reportCallIssue, reportArgumentType]

    monkeypatch.setattr(builtins, "open", open_)
    monkeypatch.setattr(aiofiles, "open", aio_open)
    return opened


@pytest.mark.parametrize("with_dockerignore", [False, True])
def test_sync_hash_does_not_read_through_junction(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch, with_dockerignore: bool
) -> None:
    root, junction = _context(tmp_path, with_dockerignore)
    storage, _store = _sync_storage()
    dockerignore = str(root / ".dockerignore") if with_dockerignore else None
    listed = _fake_junction(monkeypatch, junction)
    opened = _hash_reads(monkeypatch, junction)

    before = storage._compute_hash_for_path_md5(str(root), "context", dockerignore)
    (junction / "marker.txt").write_bytes(b"changed outside the context")
    after = storage._compute_hash_for_path_md5(str(root), "context", dockerignore)

    assert before == after
    assert opened == []
    assert listed == []


@pytest.mark.parametrize("with_dockerignore", [False, True])
async def test_async_hash_does_not_read_through_junction(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch, with_dockerignore: bool
) -> None:
    root, junction = _context(tmp_path, with_dockerignore)
    storage, _store = _async_storage()
    dockerignore = str(root / ".dockerignore") if with_dockerignore else None
    listed = _fake_junction(monkeypatch, junction)
    opened = _hash_reads(monkeypatch, junction)

    before = await storage._compute_hash_for_path_md5(str(root), "context", dockerignore)
    (junction / "marker.txt").write_bytes(b"changed outside the context")
    after = await storage._compute_hash_for_path_md5(str(root), "context", dockerignore)

    assert before == after
    assert opened == []
    assert listed == []


def test_declared_source_that_is_a_junction_is_followed(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    # Following the source the caller named is intended; only entries below it are left out.
    _root, junction = _context(tmp_path, dockerignore=False)
    _ = _fake_junction(monkeypatch, junction)
    storage, store = _sync_storage()
    captured: list[bytes] = []
    store.put.side_effect = lambda _key, chunks, **_kwargs: captured.append(b"".join(chunks))

    storage._upload_as_tar("org/hash/context.tar", str(junction), "dep")

    assert _archive_names(captured[0]) == ["dep", "dep/marker.txt"]


@pytest.mark.parametrize("with_symlink", [False, True])
def test_walk_archives_what_the_recursive_add_archives(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch, with_symlink: bool
) -> None:
    # Off Windows a source without rules goes through tarfile's recursive add; on Windows through the
    # walk that can leave junctions out. With no junction both give the same archive.
    root, _junction = _context(tmp_path, dockerignore=False)
    (root / "empty").mkdir()
    if with_symlink:
        if sys.platform == "win32":
            pytest.skip("creating a symbolic link needs a privilege on Windows")
        os.symlink("app.py", root / "link.py")
    storage, store = _sync_storage()
    captured: list[bytes] = []
    store.put.side_effect = lambda _key, chunks, **_kwargs: captured.append(b"".join(chunks))

    monkeypatch.setattr(dockerignore_module, "_REPARSE_POINTS", False)
    storage._upload_as_tar("org/hash/context.tar", str(root), "context")
    monkeypatch.setattr(dockerignore_module, "_REPARSE_POINTS", True)
    storage._upload_as_tar("org/hash/context.tar", str(root), "context")

    assert captured[0] == captured[1]


@pytest.mark.skipif(sys.platform == "win32", reason="creating a symbolic link needs a privilege on Windows")
def test_symbolic_link_is_still_archived_as_a_link(tmp_path: Path) -> None:
    root, _junction = _context(tmp_path, dockerignore=False)
    os.symlink(root / "app.py", root / "link.py")
    storage, store = _sync_storage()
    captured: list[bytes] = []
    store.put.side_effect = lambda _key, chunks, **_kwargs: captured.append(b"".join(chunks))

    storage._upload_as_tar("org/hash/context.tar", str(root), "context")

    with tarfile.open(fileobj=io.BytesIO(captured[0])) as archive:
        member = archive.getmember("context/link.py")
    assert member.issym()
