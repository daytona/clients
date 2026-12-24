# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Git is started from an installed location, never from the project or the working directory."""

from __future__ import annotations

import json
import os
import subprocess
import sys
from pathlib import Path

import pytest

from daytona_upgrade.safety import GitSafety, git_program, git_safety

WINDOWS = os.name == "nt"
PROGRAM = "git.exe" if WINDOWS else "git"
MISSING = "Git is not installed; review the changes and keep a backup."


def plant_git(directory: Path, marker: Path) -> None:
    """Write a file named like Git into ``directory``.

    On Linux and macOS it is a script that records in ``marker`` that it ran.
    On Windows it is not a valid program: starting it fails, so the end-to-end
    tests check what the installed Git answered instead.
    """
    directory.mkdir(parents=True, exist_ok=True)
    program = directory / PROGRAM
    if WINDOWS:
        program.write_text("not a program\n")
        return
    program.write_text(f'#!/bin/sh\necho ran >> "{marker}"\nexit 1\n')
    program.chmod(0o755)


def link_directory(link: Path, target: Path) -> None:
    """Link a directory: a junction on Windows, which needs no privilege."""
    if WINDOWS:
        subprocess.run(
            ["cmd", "/c", "mklink", "/J", str(link), str(target)],
            check=True,
            capture_output=True,
        )
    else:
        link.symlink_to(target, target_is_directory=True)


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
    inside = list(
        dict.fromkeys(
            [
                project / "node_modules" / ".bin",
                checkout / "node_modules" / ".bin",
                project / ".venv" / "bin",
            ]
        )
    )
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
    env = {**os.environ, "PATH": str(tools)}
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


def test_git_program_skips_entry_that_a_directory_link_places_in_project(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    # Given a PATH entry that links into the project.
    project, installed = tmp_path / "project", tmp_path / "installed"
    plant_git(project / "tools", tmp_path / "marker")
    plant_git(installed, tmp_path / "marker")
    link_directory(tmp_path / "linked", project / "tools")
    monkeypatch.setenv(
        "PATH", os.pathsep.join([str(tmp_path / "linked"), str(installed)])
    )
    # When resolving Git for the project.
    git = git_program(project)
    # Then only the installed location is used.
    assert git == str(installed / PROGRAM)


@pytest.mark.skipif(WINDOWS, reason="file links need a privilege on Windows")
def test_git_program_skips_git_that_a_file_link_places_in_project(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    # Given an entry outside the project whose git links into the project.
    project, installed = tmp_path / "project", tmp_path / "installed"
    plant_git(project / "tools", tmp_path / "marker")
    plant_git(installed, tmp_path / "marker")
    (tmp_path / "shims").mkdir()
    (tmp_path / "shims" / "git").symlink_to(project / "tools" / "git")
    entries = [tmp_path / "shims", installed]
    monkeypatch.setenv("PATH", os.pathsep.join(map(str, entries)))
    # When resolving Git for the project.
    git = git_program(project)
    # Then only the installed location is used.
    assert git == str(installed / PROGRAM)


def test_git_program_finds_checkout_through_real_path_of_linked_project(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    # Given a link to a package of a checkout, and Git in another directory of it.
    checkout, installed = tmp_path / "repo", tmp_path / "installed"
    (checkout / ".git").mkdir(parents=True)
    (checkout / "packages" / "app").mkdir(parents=True)
    plant_git(checkout / "tools", tmp_path / "marker")
    plant_git(installed, tmp_path / "marker")
    link_directory(tmp_path / "app", checkout / "packages" / "app")
    monkeypatch.setenv(
        "PATH", os.pathsep.join([str(checkout / "tools"), str(installed)])
    )
    # When resolving Git for the project by its linked path.
    git = git_program(tmp_path / "app")
    # Then the checkout's Git is skipped.
    assert git == str(installed / PROGRAM)


def test_git_program_skips_entry_naming_target_of_linked_tool_directory(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    # Given node_modules and .venv directories of the project that link
    # elsewhere, and PATH naming their targets.
    project, installed = tmp_path / "project", tmp_path / "installed"
    project.mkdir()
    entries = [tmp_path / "modules" / ".bin", tmp_path / "environment" / "bin"]
    for directory in (*entries, installed):
        plant_git(directory, tmp_path / "marker")
    link_directory(project / "node_modules", tmp_path / "modules")
    link_directory(project / ".venv", tmp_path / "environment")
    monkeypatch.setenv("PATH", os.pathsep.join(map(str, [*entries, installed])))
    # When resolving Git for the project.
    git = git_program(project)
    # Then only the installed location is used.
    assert git == str(installed / PROGRAM)


def test_cli_never_runs_git_next_to_written_project_link(tmp_path: Path) -> None:
    # Given a repository reached through links/app, and Git in
    # links/node_modules/.bin, listed by absolute path.
    base = Path(os.path.realpath(tmp_path))
    real, marker = base / "real" / "app", base / "marker"
    real.mkdir(parents=True)
    subprocess.run(["git", "init", "-q", str(real)], check=True)
    (real / "requirements.txt").write_text("daytona==0.224.0\n")
    (real / "app.py").write_text("from daytona import Daytona\nDaytona().create()\n")
    (base / "links").mkdir()
    link_directory(base / "links" / "app", real)
    tools = base / "links" / "node_modules" / ".bin"
    plant_git(tools, marker)
    (base / "elsewhere").mkdir()
    path = os.pathsep.join([str(tools), os.environ.get("PATH", "")])
    # When running a writing migration on the written link path.
    result = subprocess.run(
        [sys.executable, "-m", "daytona_upgrade", str(base / "links" / "app")]
        + ["--json", "--yes"],
        cwd=base / "elsewhere",
        env={**os.environ, "PATH": path},
        text=True,
        capture_output=True,
        check=False,
    )
    # Then the installed Git answered: the untracked files refuse the write.
    assert not marker.exists(), "a program next to the link ran as Git"
    assert result.returncode == 2, result.stderr
    assert json.loads(result.stdout)["refused"]["reason"] == "dirty-tree"


def test_git_program_skips_venv_of_directory_above_project(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    # Given Git in the venv of a directory above a project that has no .git.
    base = Path(os.path.realpath(tmp_path))
    project, installed = base / "packages" / "app", base / "installed"
    project.mkdir(parents=True)
    environment = [base / "venv" / "bin", base / "venv" / "Scripts"]
    for directory in (*environment, installed):
        plant_git(directory, base / "marker")
    monkeypatch.setenv("PATH", os.pathsep.join(map(str, [*environment, installed])))
    # When resolving Git for the project.
    git = git_program(project)
    # Then only the installed location is used.
    assert git == str(installed / PROGRAM)


@pytest.mark.skipif(WINDOWS, reason="POSIX execute permission")
def test_git_safety_refuses_rather_than_unexecutable_git_when_skipped_entry_holds_one(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    # Given an allowed entry whose git cannot be executed, and Git in the
    # project's node_modules/.bin.
    project, blocked = tmp_path / "project", tmp_path / "blocked"
    blocked.mkdir()
    (blocked / "git").write_text("#!/bin/sh\nexit 0\n")
    (blocked / "git").chmod(0o644)
    npx_bin = project / "node_modules" / ".bin"
    plant_git(npx_bin, tmp_path / "marker")
    monkeypatch.setenv("PATH", os.pathsep.join([str(blocked), str(npx_bin)]))
    # When inspecting the project.
    safety = git_safety(project)
    # Then the write is refused instead of failing to start Git.
    assert git_program(project) is None
    assert safety.skipped_git


@pytest.mark.parametrize("start", ["inside", "root"])
def test_project_outside_checkout_never_runs_git_from_tool_directories_above(
    tmp_path: Path, start: str
) -> None:
    # Given a copy of a repository without .git, Git in its root node_modules/.bin
    # and .venv, and PATH as npx (and an activated environment) build it: the
    # node_modules/.bin of the working directory and every directory above it.
    repository = Path(os.path.realpath(tmp_path)) / "repository"
    marker = repository / "marker"
    project = repository / "packages" / "app"
    project.mkdir(parents=True)
    (project / "requirements.txt").write_text("daytona==0.224.0\n")
    (project / "app.py").write_text("from daytona import Daytona\nDaytona().create()\n")
    venv_bin = repository / ".venv" / "bin"
    for directory in (repository / "node_modules" / ".bin", venv_bin):
        plant_git(directory, marker)
    cwd = project if start == "inside" else repository
    npx = [
        directory / "node_modules" / ".bin"
        for directory in (cwd, *cwd.parents)
        if directory == repository or repository in directory.parents
    ]
    path = os.pathsep.join([*map(str, npx), str(venv_bin), os.environ.get("PATH", "")])
    # When running a writing migration.
    result = subprocess.run(
        [
            sys.executable,
            "-m",
            "daytona_upgrade",
            "." if start == "inside" else str(project),
            "--json",
            "--yes",
        ],
        cwd=cwd,
        env={**os.environ, "PATH": path},
        text=True,
        capture_output=True,
        check=False,
    )
    # Then the installed Git answered that this is no repository, and the write
    # went ahead with that note.
    assert not marker.exists(), "a program from node_modules/.bin or .venv ran as Git"
    assert result.returncode == 0, result.stderr
    assert (
        "Not a Git repository; review the changes and keep a backup."
        in json.loads(result.stdout)["nextSteps"]
    )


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
    for program in (rooted / "git.exe", installed / "git.com", installed / "git.exe"):
        program.write_text("not a program\n")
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
    # project, in bin/ and in the working directory. The project sits under a
    # directory named deploy: only an answer from the installed Git keeps
    # values.yaml from counting as deployment configuration, whose custom URL
    # would refuse the run, so the result shows which Git answered even where a
    # planted program cannot record that it ran.
    project, elsewhere = tmp_path / "deploy" / "project", tmp_path / "elsewhere"
    marker = tmp_path / "marker"
    project.mkdir(parents=True)
    subprocess.run(["git", "init", "-q", str(project)], check=True)
    (project / "requirements.txt").write_text("daytona==0.224.0\n")
    (project / "app.py").write_text("from daytona import Daytona\nDaytona().create()\n")
    (project / "values.yaml").write_text(
        "DAYTONA_API_URL: https://daytona.internal.example/api\n"
    )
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
    env = {**os.environ, "PATH": path}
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
    report = json.loads(result.stdout)
    if mode == "write":
        assert report["refused"]["reason"] == "dirty-tree"
    else:
        assert "refused" not in report, report["refused"]
