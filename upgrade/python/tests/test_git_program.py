# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Git is started from an installed location, never from the project or the working directory."""

from __future__ import annotations

import json
import os
import shutil
import subprocess
import sys
from pathlib import Path

import pytest

from daytona_upgrade.safety import GitSafety, git_program, git_safety

WINDOWS = os.name == "nt"
PROGRAM = "git.exe" if WINDOWS else "git"
MISSING = "Git is not installed; review the changes and keep a backup."


def _node() -> str:
    node = shutil.which("node")
    if node is None:
        pytest.skip("the Windows stand-in for Git is a copy of Node.js")
    return node


def node_as(destination: Path) -> None:
    """Place a copy of Node.js under another name: a hard link where possible."""
    try:
        os.link(_node(), destination)
    except OSError:
        shutil.copyfile(_node(), destination)


def plant_git(directory: Path, marker: Path) -> None:
    """Write a program named like Git that records that it ran.

    On Windows it is a copy of Node.js that loads a preload script from
    NODE_OPTIONS (``marker_environment``), which acts only when the running
    executable is named git.
    """
    directory.mkdir(parents=True, exist_ok=True)
    if WINDOWS:
        node_as(directory / PROGRAM)
        return
    program = directory / PROGRAM
    program.write_text(f'#!/bin/sh\necho ran >> "{marker}"\nexit 1\n')
    program.chmod(0o755)


def marker_environment(marker: Path, scratch: Path) -> dict[str, str]:
    if not WINDOWS:
        return {}
    preload = scratch / "git-marker.cjs"
    preload.write_text(
        "const path = require('node:path');\n"
        "if (path.basename(process.execPath).toLowerCase().startsWith('git')) {\n"
        f"  require('node:fs').appendFileSync({json.dumps(str(marker))}, 'ran\\n');\n"
        "  process.exit(1);\n"
        "}\n"
    )
    # NODE_OPTIONS reads a backslash in a quoted value as an escape.
    return {"NODE_OPTIONS": f'--require "{preload.as_posix()}"'}


def test_git_program_skips_project_relative_and_empty_entries(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    # Given programs named Git in the project, in a relative entry and in an installed location.
    project, installed = tmp_path / "project", tmp_path / "installed"
    for directory in (project, project / "bin", installed):
        plant_git(directory, tmp_path / "marker")
    monkeypatch.chdir(project)
    entries = [str(project), "", ".", "bin", str(installed)]
    monkeypatch.setenv("PATH", os.pathsep.join(entries))
    # When resolving Git for the project.
    git = git_program(project)
    # Then only the installed location is used.
    assert git == str(installed / PROGRAM)


@pytest.mark.parametrize("target", ["project", "subdirectory"])
def test_git_program_skips_absolute_entries_inside_project_or_checkout(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch, target: str
) -> None:
    # Given a checkout whose node_modules/.bin and .venv directories hold Git,
    # listed in PATH by absolute path, as npx and an activated environment do.
    checkout, installed = tmp_path / "checkout", tmp_path / "installed"
    (checkout / ".git").mkdir(parents=True)
    project = checkout if target == "project" else checkout / "packages" / "app"
    inside = [
        project / "node_modules" / ".bin",
        checkout / "node_modules" / ".bin",
        project / ".venv" / "bin",
    ]
    for directory in (*inside, installed):
        plant_git(directory, tmp_path / "marker")
    monkeypatch.setenv("PATH", os.pathsep.join([*map(str, inside), str(installed)]))
    # When resolving Git for the project.
    git = git_program(project)
    # Then only the location outside the checkout is used.
    assert git == str(installed / PROGRAM)


def test_git_program_skips_working_directory(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    # Given a program named Git in the working directory, listed in PATH by its absolute path.
    project, elsewhere = tmp_path / "project", tmp_path / "elsewhere"
    project.mkdir()
    plant_git(elsewhere, tmp_path / "marker")
    monkeypatch.chdir(elsewhere)
    monkeypatch.setenv("PATH", str(elsewhere))
    # When resolving Git for a project in another directory.
    safety = git_safety(project)
    # Then it is not run, and a write is refused rather than noted as missing Git.
    assert git_program(project) is None
    assert safety.skipped_git
    assert not safety.note


def test_git_safety_keeps_missing_note_when_no_entry_holds_git(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    # Given PATH entries, skipped or not, none of which holds Git.
    project, empty = tmp_path / "project", tmp_path / "empty"
    project.mkdir()
    empty.mkdir()
    monkeypatch.chdir(project)
    monkeypatch.setenv("PATH", os.pathsep.join([str(project), ".", "", str(empty)]))
    # When inspecting the project.
    safety = git_safety(project)
    # Then the existing note applies.
    assert safety == GitSafety(note=MISSING)


@pytest.mark.parametrize("force", [False, True])
def test_cli_refuses_write_when_git_is_only_inside_project(
    tmp_path: Path, force: bool
) -> None:
    # Given Git only in the project's .venv/bin, listed by absolute path.
    project, marker = tmp_path / "project", tmp_path / "marker"
    project.mkdir()
    (project / "requirements.txt").write_text("daytona==0.224.0\n")
    app = project / "app.py"
    app.write_text("from daytona import Daytona\nDaytona().create()\n")
    tools = project / ".venv" / "bin"
    plant_git(tools, marker)
    env = {**os.environ, "PATH": str(tools), **marker_environment(marker, tmp_path)}
    # When running a writing migration.
    result = subprocess.run(
        [sys.executable, "-m", "daytona_upgrade", str(project), "--json", "--yes"]
        + (["--force"] if force else []),
        cwd=tmp_path,
        env=env,
        text=True,
        capture_output=True,
        check=False,
    )
    # Then it never runs; without --force the write is refused and nothing changes.
    assert not marker.exists()
    if force:
        assert result.returncode == 0, result.stderr
        assert "Daytona().v0.create()" in app.read_text()
    else:
        assert result.returncode == 2, result.stderr
        assert json.loads(result.stdout)["refused"]["reason"] == "git-in-project"
        assert app.read_text() == "from daytona import Daytona\nDaytona().create()\n"


@pytest.mark.skipif(WINDOWS, reason="POSIX execute permission")
def test_git_program_prefers_later_executable_over_unexecutable_file(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    # Given an earlier PATH entry whose git cannot be executed.
    blocked, installed = tmp_path / "blocked", tmp_path / "installed"
    blocked.mkdir()
    (blocked / "git").write_text("#!/bin/sh\nexit 0\n")
    (blocked / "git").chmod(0o644)
    plant_git(installed, tmp_path / "marker")
    monkeypatch.setenv("PATH", os.pathsep.join([str(blocked), str(installed)]))
    # When resolving Git.
    git = git_program(tmp_path / "project")
    # Then the executable one is used, as a bare-name lookup would.
    assert git == str(installed / "git")


@pytest.mark.skipif(not WINDOWS, reason="Windows PATH and PATHEXT rules")
def test_git_program_reads_quoted_entries_and_pathext_order(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    # Given an entry without a drive, a quoted entry and a PATHEXT that lists .EXE first.
    rooted, installed = tmp_path / "rooted", tmp_path / "installed"
    for directory in (rooted, installed):
        directory.mkdir()
    node_as(rooted / "git.exe")
    node_as(installed / "git.com")
    node_as(installed / "git.exe")
    monkeypatch.setenv("PATH", f'{str(rooted)[2:]};"{installed}"')
    monkeypatch.setenv("PATHEXT", ".BAT;.EXE;.COM")
    # When resolving Git.
    git = git_program(tmp_path / "project")
    # Then the drive-less entry is skipped and .exe wins.
    assert git is not None
    assert os.path.normcase(git) == os.path.normcase(str(installed / "git.exe"))


@pytest.mark.parametrize("path_lists_them", [True, False])
@pytest.mark.parametrize("start", ["inside", "outside"])
@pytest.mark.parametrize("mode", ["write", "--dry", "--force"])
def test_git_calls_never_start_program_from_project_or_working_directory(
    tmp_path: Path, mode: str, start: str, path_lists_them: bool
) -> None:
    # Given a repository with untracked SDK code and programs named Git in the
    # project, in bin/ and in the working directory.
    project, elsewhere = tmp_path / "project", tmp_path / "elsewhere"
    marker = tmp_path / "marker"
    project.mkdir()
    subprocess.run(["git", "init", "-q", str(project)], check=True)
    (project / "requirements.txt").write_text("daytona==0.224.0\n")
    (project / "app.py").write_text("from daytona import Daytona\nDaytona().create()\n")
    npx_bin = project / "node_modules" / ".bin"
    for directory in (project, project / "bin", npx_bin, elsewhere, elsewhere / "bin"):
        plant_git(directory, marker)
    cwd = project if start == "inside" else elsewhere
    listed = (
        list(dict.fromkeys([str(project), str(cwd), str(npx_bin)]))
        if path_lists_them
        else []
    )
    path = os.pathsep.join([*listed, "", ".", "bin", os.environ.get("PATH", "")])
    flags = {"write": ["--yes"], "--dry": ["--dry"], "--force": ["--force", "--yes"]}
    env = {**os.environ, "PATH": path, **marker_environment(marker, tmp_path)}
    # When running the tool.
    result = subprocess.run(
        [
            sys.executable,
            "-m",
            "daytona_upgrade",
            "." if start == "inside" else str(project),
            "--json",
            *flags[mode],
        ],
        cwd=cwd,
        env=env,
        text=True,
        capture_output=True,
        check=False,
    )
    # Then the installed Git answered: a write is refused for the untracked
    # files, the other modes proceed.
    assert not marker.exists(), (
        "a program from the project or the working directory ran as Git"
    )
    assert result.returncode == (2 if mode == "write" else 0), result.stderr
    if mode == "write":
        assert json.loads(result.stdout)["refused"]["reason"] == "dirty-tree"
