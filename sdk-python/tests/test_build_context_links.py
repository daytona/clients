# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""``.dockerignore`` rules apply to a COPY source reached through a linked directory.

A source is matched by its path with the links in its parent directories resolved, as well as by
the path it is written with, and left out of the archive and the hash when either is excluded. A
link that is itself the source, or an entry of a walked directory, stays a link.
"""

from __future__ import annotations

import io
import os
import shutil
import sys
import tarfile
import tempfile
from pathlib import Path
from unittest.mock import MagicMock, patch

import pytest

from daytona.common.image import Image

pytestmark = pytest.mark.skipif(sys.platform == "win32", reason="creating symlinks needs privileges on Windows")

_MARKER = "EXCLUDED-MARKER"


def _write(path: Path, content: str) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(content, encoding="utf-8")


def _issue_tree(root: Path) -> Path:
    """Excluded files, kept files and the links ``alias_root -> .`` and ``alias_sec -> secrets``."""
    context = root / "ctx"
    _write(context / ".dockerignore", ".env\n.git\n*.pem\ncreds/\n**/secrets\n")
    _write(context / ".env", f"{_MARKER} env")
    _write(context / "prod.pem", f"{_MARKER} pem")
    _write(context / "creds" / "key.txt", f"{_MARKER} creds")
    _write(context / ".git" / "config", f"{_MARKER} git")
    _write(context / "secrets" / "token.txt", f"{_MARKER} token")
    _write(context / "app.py", "kept app")
    _write(context / ".kept", "kept dotfile")
    (context / "alias_root").symlink_to(".", target_is_directory=True)
    (context / "alias_sec").symlink_to("secrets", target_is_directory=True)
    _write(root / "outside" / "x.txt", "outside")
    (context / "alias_out").symlink_to("../outside", target_is_directory=True)
    return context


def _glob_tree(root: Path, rules: str, linked: bool) -> Path:
    """A subdirectory ``services/foo/assets`` that is a link to the context root, or a plain one."""
    context = root / "ctx"
    _write(context / ".dockerignore", rules)
    _write(context / "prod.pem", f"{_MARKER} pem")
    _write(context / "creds" / "key.txt", f"{_MARKER} creds")
    _write(context / "app.py", "kept app")
    if linked:
        (context / "services" / "foo").mkdir(parents=True)
        (context / "services" / "foo" / "assets").symlink_to("../..", target_is_directory=True)
    else:
        _write(context / "services" / "foo" / "assets" / "logo.svg", "kept logo")
    return context


def _workspace_tree(root: Path, rules: str) -> Path:
    """An npm workspace: ``node_modules/app -> ../packages/app``."""
    context = root / "ctx"
    _write(context / ".dockerignore", rules)
    _write(context / "packages" / "app" / ".env", f"{_MARKER} env")
    _write(context / "packages" / "app" / "index.js", "kept index")
    (context / "node_modules").mkdir()
    (context / "node_modules" / "app").symlink_to("../packages/app", target_is_directory=True)
    return context


class _Built:
    def __init__(self, members: dict[str, tarfile.TarInfo], contents: dict[str, str], hashes: list[str]):
        self.members = members
        self.contents = contents
        self.hashes = hashes

    def leaked(self) -> list[str]:
        return [name for name, content in self.contents.items() if _MARKER in content]


def _build(image: Image) -> _Built:
    """Archive and hash every context source of ``image`` as a snapshot build uploads it."""
    from daytona._sync.object_storage import ObjectStorage

    with patch("daytona._sync.object_storage.S3Store") as store_cls:
        store = MagicMock()
        store_cls.return_value = store
        storage = ObjectStorage("https://s3.example", "key", "secret", "token", bucket_name="b", region="r")
    captured: list[bytes] = []
    store.put.side_effect = lambda _key, chunks, **_kwargs: captured.append(b"".join(chunks))

    members: dict[str, tarfile.TarInfo] = {}
    contents: dict[str, str] = {}
    hashes: list[str] = []
    for context in image._context_list:  # pylint: disable=protected-access
        hashes.append(
            storage._compute_hash_for_path_md5(  # pylint: disable=protected-access
                context.source_path, context.archive_path, context.dockerignore_path
            )
        )
        storage._upload_as_tar(  # pylint: disable=protected-access
            "org/hash/context.tar", context.source_path, context.archive_path, context.dockerignore_path
        )
    for archive in captured:
        with tarfile.open(fileobj=io.BytesIO(archive)) as tar:
            for member in tar.getmembers():
                members[member.name] = member
                extracted = tar.extractfile(member) if member.isfile() else None
                if extracted is not None:
                    contents[member.name] = extracted.read().decode()
    return _Built(members, contents, hashes)


def _images(context: Path, source: str, strict: bool) -> list[Image]:
    dockerfile = context / "Dockerfile"
    dockerfile.write_text(f"FROM alpine\nCOPY {source} /app/\n", encoding="utf-8")
    return [
        Image.from_dockerfile(dockerfile, strict_context=strict),
        Image.debian_slim("3.12").dockerfile_commands(
            [f"COPY {source} /app/"], context_dir=str(context), strict_context=strict
        ),
    ]


def _build_source(context: Path, source: str, strict: bool) -> list[_Built]:
    return [_build(image) for image in _images(context, source, strict)]


@pytest.mark.parametrize("strict", [False, True])
@pytest.mark.parametrize(
    "source",
    [
        "alias_root/.env",
        "alias_root/prod.pem",
        "alias_root/creds",
        "alias_root/.git",
        "alias_root/.*",
        "alias_sec/token.txt",
    ],
)
def test_source_through_a_linked_directory_is_matched_by_its_resolved_path(
    tmp_path: Path, source: str, strict: bool
) -> None:
    context = _issue_tree(tmp_path)

    for built in _build_source(context, source, strict):
        assert built.leaked() == []


@pytest.mark.parametrize("strict", [False, True])
def test_excluded_source_through_a_link_is_not_hashed(tmp_path: Path, strict: bool) -> None:
    context = _issue_tree(tmp_path)
    before = [built.hashes for built in _build_source(context, "alias_root/.env", strict)]

    _write(context / ".env", f"{_MARKER} changed")

    assert [built.hashes for built in _build_source(context, "alias_root/.env", strict)] == before


@pytest.mark.parametrize("strict", [False, True])
def test_kept_files_through_a_link_are_unchanged(tmp_path: Path, strict: bool) -> None:
    context = _issue_tree(tmp_path)

    for built in _build_source(context, "alias_root/app.py", strict):
        assert list(built.contents.values()) == ["kept app"]
    for built in _build_source(context, "alias_root/.*", strict):
        assert built.leaked() == []
        assert "kept dotfile" in built.contents.values()


@pytest.mark.parametrize("strict", [False, True])
@pytest.mark.parametrize("source", [".env", "prod.pem", "creds", ".git", "secrets/token.txt"])
def test_direct_copy_of_an_excluded_path_archives_nothing(tmp_path: Path, source: str, strict: bool) -> None:
    context = _issue_tree(tmp_path)

    for built in _build_source(context, source, strict):
        assert not built.members


@pytest.mark.parametrize("strict", [False, True])
@pytest.mark.parametrize("source", [".", "alias_root", "alias_sec/"])
def test_links_stay_link_entries(tmp_path: Path, source: str, strict: bool) -> None:
    context = _issue_tree(tmp_path)

    for built in _build_source(context, source, strict):
        assert built.leaked() == []
        links = [name for name, member in built.members.items() if member.issym()]
        expected = ["alias_root", "alias_sec"] if source == "." else [source.rstrip("/")]
        for link in expected:
            assert any(name.rstrip("/").endswith(link) for name in links), link


def test_source_resolving_outside_the_context_is_refused_when_strict(tmp_path: Path) -> None:
    context = _issue_tree(tmp_path)

    with pytest.raises(Exception, match="outside the build context"):
        _images(context, "alias_out/x.txt", strict=True)


@pytest.mark.parametrize("rules", ["packages/app/.env\n", "packages/*/.env\n", "node_modules\n", "**/.env\n"])
def test_workspace_link_is_matched_by_either_name(tmp_path: Path, rules: str) -> None:
    context = _workspace_tree(tmp_path, rules)

    for strict in (False, True):
        for built in _build_source(context, "node_modules/app/.env", strict):
            assert built.leaked() == []
    for built in _build_source(context, "packages/app/index.js", strict=False):
        assert list(built.contents.values()) == ["kept index"]


@pytest.mark.parametrize("strict", [False, True])
@pytest.mark.parametrize(
    ("case", "rules", "linked", "source"),
    [
        ("G0", "*.pem\ncreds/\n", False, "services/foo/assets/*"),
        ("G1", "*.pem\ncreds/\n", True, "services/foo/assets/*"),
        ("G2", "**/*.pem\n**/creds\n", True, "services/foo/assets/*"),
        ("G3", "*.pem\ncreds/\n", True, "services/foo/assets"),
        ("G4", "*.pem\ncreds/\n", True, "services/foo/"),
    ],
)
def test_glob_below_a_directory_linked_to_the_root(
    tmp_path: Path, case: str, rules: str, linked: bool, source: str, strict: bool
) -> None:
    context = _glob_tree(tmp_path, rules, linked)

    for built in _build_source(context, source, strict):
        assert built.leaked() == [], case
        if case in ("G3", "G4"):
            assert [name for name, member in built.members.items() if member.issym()], case
        if case in ("G1", "G2"):
            assert "kept app" in built.contents.values()
        if case == "G0":
            assert "kept logo" in built.contents.values()


def test_relative_keeps_a_context_reached_through_a_link(tmp_path: Path) -> None:
    from daytona._utils.dockerignore import DockerIgnore

    real = tmp_path / "real"
    _write(real / ".dockerignore", ".env\n")
    _write(real / ".env", "env")
    linked = tmp_path / "linked"
    linked.symlink_to(real, target_is_directory=True)
    dockerignore = DockerIgnore.load(str(linked / ".dockerignore"))
    assert dockerignore is not None

    assert dockerignore.relative(str(linked)) == "."
    assert dockerignore.relative(str(linked / ".env")) == ".env"
    assert dockerignore.relative(os.path.join(str(linked), "alias", "..", ".env")) == ".env"


@pytest.fixture(name="case_insensitive_dir")
def _case_insensitive_dir(tmp_path: Path):
    """A directory whose entries are found in any case: the temp directory on macOS and Windows,
    or one under CASE_INSENSITIVE_TEST_DIR (for example a tmpfs mounted with casefold)."""
    candidates = [tmp_path]
    base = os.environ.get("CASE_INSENSITIVE_TEST_DIR")
    scratch = Path(tempfile.mkdtemp(prefix="py-", dir=base)) if base else None
    if scratch is not None:
        candidates.insert(0, scratch)
    try:
        for candidate in candidates:
            probe = candidate / "probe"
            probe.write_text("", encoding="utf-8")
            found = (candidate / "PROBE").exists()
            probe.unlink()
            if found:
                yield candidate
                return
        pytest.skip("no case-insensitive directory available")
    finally:
        if scratch is not None:
            shutil.rmtree(scratch, ignore_errors=True)


@pytest.mark.parametrize("strict", [False, True])
@pytest.mark.parametrize("source", [".ENV", "SECRETS/token.txt", "SECRETS", "Secrets/Token.txt"])
def test_source_written_in_another_case_is_matched_by_its_on_disk_name(
    case_insensitive_dir: Path, source: str, strict: bool
) -> None:
    context = case_insensitive_dir / "ctx"
    _write(context / ".dockerignore", ".env\nsecrets/\n")
    _write(context / ".env", f"{_MARKER} env")
    _write(context / "secrets" / "token.txt", f"{_MARKER} token")

    for built in _build_source(context, source, strict):
        assert not built.members


@pytest.mark.parametrize("strict", [False, True])
@pytest.mark.parametrize("source", ["rel_upper/token.txt", "abs_alias/.env", "abs_alias/secrets"])
@pytest.mark.parametrize("written", ["Proj", "proj"])
def test_link_that_spells_the_context_in_another_case_is_matched_inside_it(
    case_insensitive_dir: Path, source: str, written: str, strict: bool
) -> None:
    context = case_insensitive_dir / "Proj"
    _write(context / ".dockerignore", ".env\nsecrets/\n")
    _write(context / ".env", f"{_MARKER} env")
    _write(context / "secrets" / "token.txt", f"{_MARKER} token")
    _write(context / "app.py", "kept app")
    (context / "rel_upper").symlink_to("../PROJ/secrets", target_is_directory=True)
    (context / "abs_alias").symlink_to(case_insensitive_dir / "PROJ", target_is_directory=True)

    # The link resolves inside the context, so strict context checks accept it.
    for built in _build_source(case_insensitive_dir / written, source, strict):
        assert not built.members
    for built in _build_source(case_insensitive_dir / written, "abs_alias/app.py", strict):
        assert "kept app" in built.contents.values()


def _with_file_id(monkeypatch: pytest.MonkeyPatch, file_id: int) -> None:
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
    _with_file_id(monkeypatch, file_id)

    assert not dockerignore_module.is_within_by_same_file(str(outside / "x"), str(context))
    # The paths themselves still decide.
    assert dockerignore_module.is_within_by_same_file(str(context / "sub" / "x"), str(context))


def test_unusable_file_id_refuses_an_outside_source_in_strict_mode(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    context = tmp_path / "ctx"
    _write(context / "app.py", "kept app")
    _write(tmp_path / "outside" / "x.txt", "outside")
    (context / "out").symlink_to("../outside", target_is_directory=True)
    _with_file_id(monkeypatch, 0)

    with pytest.raises(Exception, match="outside the build context"):
        _images(context, "out/x.txt", strict=True)


def test_file_id_rules() -> None:
    from daytona._utils.dockerignore import _is_known_file_id  # pyright: ignore[reportPrivateUsage]

    assert not _is_known_file_id(0, windows=False)
    assert _is_known_file_id(2**64 - 1, windows=False)
    assert not _is_known_file_id(2**64 - 1, windows=True)
    assert not _is_known_file_id(2**128 - 1, windows=True)
    assert _is_known_file_id(42, windows=True)


@pytest.mark.parametrize("strict", [False, True])
@pytest.mark.parametrize("source", ["SECRETS", "SECRETS/token.txt", "Secrets/Token.txt"])
def test_on_disk_spelling_is_found_when_file_ids_are_unusable(
    case_insensitive_dir: Path, monkeypatch: pytest.MonkeyPatch, source: str, strict: bool
) -> None:
    context = case_insensitive_dir / "ctx"
    _write(context / ".dockerignore", "secrets/\n")
    _write(context / "secrets" / "token.txt", f"{_MARKER} token")
    _write(context / "app.py", "kept app")
    _with_file_id(monkeypatch, 0)

    for built in _build_source(context, source, strict):
        assert not built.members
