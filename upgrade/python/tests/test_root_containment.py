# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Files outside the selected root stay read-only, whatever names them."""

from __future__ import annotations

import errno
import sys
from pathlib import Path

import pytest
from test_explicit_dotenv_preflight import CLIENT

from daytona_upgrade.cli import main
from daytona_upgrade.writes import write_outputs

MARKER = "outside-root-marker"
OUTSIDE = {
    "file.py": f"# {MARKER}\nfrom daytona import Daytona\nclient = Daytona()\nclient.create()\n",
    "pyproject.toml": f'[project]\nname = "{MARKER}"\nversion = "1"\ndependencies = ["daytona==0.224.0"]\n',
    "requirements.txt": f"daytona==0.224.0  # {MARKER}\n",
}


def _project(tmp_path: Path) -> tuple[Path, Path]:
    root = tmp_path / "project"
    outside = tmp_path / "outside"
    root.mkdir()
    outside.mkdir()
    (root / "app.py").write_text(CLIENT)
    (root / "requirements.txt").write_text("daytona==0.224.0\n")
    for name, source in OUTSIDE.items():
        (outside / name).write_text(source)
    return root, outside


def _reference(kind: str, root: Path, outside: Path, name: str) -> str:
    """Name the outside file from inside the root, as the given input would."""
    if kind == "relative":
        return f"../outside/{name}"
    if kind == "absolute":
        return str(outside / name)
    if kind == "file-symlink":
        (root / "vendor").mkdir()
        (root / "vendor" / name).symlink_to(outside / name)
        return f"vendor/{name}"
    (root / "linked").symlink_to(outside, target_is_directory=True)
    return f"linked/{name}"


def _snapshot(root: Path, outside: Path) -> dict[str, object]:
    return {
        "outside": {path.name: path.read_bytes() for path in outside.iterdir()},
        "links": {
            path.name: str(path.readlink())
            for path in root.rglob("*")
            if path.is_symlink()
        },
    }


POSIX_SYMLINKS = pytest.mark.skipif(
    sys.platform == "win32", reason="Requires POSIX symlinks"
)


@pytest.mark.parametrize("name", sorted(OUTSIDE))
@pytest.mark.parametrize(
    "kind",
    [
        "relative",
        "absolute",
        pytest.param("file-symlink", marks=POSIX_SYMLINKS),
        pytest.param("directory-symlink", marks=POSIX_SYMLINKS),
    ],
)
@pytest.mark.parametrize("selector", ["dotenv", "include"])
def test_leaves_files_outside_the_root_unchanged(
    tmp_path: Path,
    capsys: pytest.CaptureFixture[str],
    selector: str,
    kind: str,
    name: str,
) -> None:
    # Given a project whose Compose selection names a file outside its root.
    root, outside = _project(tmp_path)
    reference = _reference(kind, root, outside, name)
    if selector == "dotenv":
        (root / ".env").write_text(f"COMPOSE_FILE={reference}\n")
    else:
        (root / "compose.yaml").write_text(
            f"include:\n  - path: {reference}\nservices: {{app: {{image: app}}}}\n"
        )
    before = _snapshot(root, outside)
    capsys.readouterr()
    # When the tool previews and then applies the migration.
    for flags in (["--print"], ["--dry"], ["--force", "--yes"]):
        status = main([str(root), *flags])
        output = capsys.readouterr()
        # Then no outside content or path is printed and no outside file is written.
        assert status == 0, output
        assert MARKER not in output.out + output.err
        for shown in (reference, f"../outside/{name}"):
            assert shown not in output.out + output.err
        assert _snapshot(root, outside) == before
    # And the project's own files are still migrated.
    assert (root / "app.py").read_text() != CLIENT
    assert "daytona==0.224.0" not in (root / "requirements.txt").read_text()


@pytest.mark.parametrize("symlink", [False, pytest.param(True, marks=POSIX_SYMLINKS)])
def test_refuses_to_write_outside_the_root(tmp_path: Path, symlink: bool) -> None:
    # Given a write target outside the root, directly or through a symlink.
    root = tmp_path / "project"
    root.mkdir()
    target = tmp_path / "outside.py"
    target.write_bytes(b"original")
    path = target
    if symlink:
        path = root / "link.py"
        path.symlink_to(target)
    inside = root / "app.py"
    inside.write_bytes(b"original")
    # When the write step receives it.
    with pytest.raises(PermissionError) as caught:
        write_outputs([(inside, b"updated"), (path, b"updated")], root)
    # Then nothing is written and the symlink stays a symlink.
    assert caught.value.errno == errno.EPERM
    assert target.read_bytes() == b"original"
    assert inside.read_bytes() == b"original"
    assert path.is_symlink() == symlink
    assert sorted(item.name for item in root.iterdir()) == sorted(
        ["app.py", *(["link.py"] if symlink else [])]
    )
