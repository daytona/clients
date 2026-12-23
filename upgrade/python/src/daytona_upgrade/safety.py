# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Read-only Git safety inspection, including environments without Git."""

from __future__ import annotations

import os
import subprocess
from dataclasses import dataclass
from pathlib import Path
from typing import Final

NON_REPOSITORY: Final = "Not a Git repository; review the changes and keep a backup."
_MISSING_GIT: Final = "Git is not installed; review the changes and keep a backup."
SKIPPED_GIT: Final = (
    "Git was found only inside the project, its Git checkout or the current "
    "directory, which the tool does not run. Put an installed Git on PATH, or "
    "run with --force."
)
_REPOSITORY_ENV: Final = frozenset(
    {
        "GIT_DIR",
        "GIT_WORK_TREE",
        "GIT_INDEX_FILE",
        "GIT_OBJECT_DIRECTORY",
        "GIT_ALTERNATE_OBJECT_DIRECTORIES",
        "GIT_COMMON_DIR",
        "GIT_CEILING_DIRECTORIES",
    }
)


def _directory_key(directory: Path) -> str:
    try:
        path = os.path.realpath(directory)
    except (OSError, ValueError):
        path = os.path.abspath(directory)
    return os.path.normcase(path)


def _within(key: str, tree: str) -> bool:
    return key == tree or key.startswith(
        tree if tree.endswith(os.sep) else tree + os.sep
    )


def _project_trees(project: Path) -> set[str]:
    """Return the project and the Git checkout that holds it (closest ``.git`` at or above it)."""
    trees = {_directory_key(project)}
    start = Path(os.path.abspath(project))
    for directory in (start, *start.parents):
        if (directory / ".git").exists():
            trees.add(_directory_key(directory))
            break
    return trees


def _skipped(key: str, cwd: str | None, trees: set[str]) -> bool:
    return key == cwd or any(_within(key, tree) for tree in trees)


def _git_lookup(project: Path) -> tuple[str | None, bool]:
    """Return the installed Git and whether a skipped PATH entry holds a ``git``."""
    windows = os.name == "nt"
    trees = _project_trees(project)
    try:
        cwd: str | None = _directory_key(Path.cwd())
    except OSError:
        cwd = None
    raw = os.environ.get("PATH")
    if raw is None:
        raw = "" if windows else "/usr/bin:/bin"
    entries = [
        entry.replace('"', "") if windows else entry for entry in raw.split(os.pathsep)
    ]
    if windows:
        listed = [
            extension.strip().lower()
            for extension in os.environ.get("PATHEXT", ".COM;.EXE;.BAT;.CMD").split(";")
        ]
        extensions = list(
            dict.fromkeys(
                extension for extension in listed if extension in {".com", ".exe"}
            )
        ) or [".com", ".exe"]
    else:
        extensions = [""]
    fallback: str | None = None
    skipped_git = False
    for entry in entries:
        directory = Path(entry)
        allowed = (
            bool(entry)
            and directory.is_absolute()
            and not _skipped(_directory_key(directory), cwd, trees)
        )
        for extension in extensions:
            candidate = directory / f"git{extension}"
            try:
                if not candidate.is_file():
                    continue
            except (OSError, ValueError):
                continue
            if not allowed:
                skipped_git = True
            elif windows or os.access(candidate, os.X_OK):
                return str(candidate), skipped_git
            else:
                fallback = fallback or str(candidate)
    return fallback, skipped_git


def git_program(project: Path) -> str | None:
    """Return the installed Git as an absolute path, or ``None`` when PATH has none.

    Git is never started by its bare name: Windows looks a bare name up in the
    working directory before PATH, so a ``git.exe`` shipped in the project would
    run instead. Only absolute PATH entries are searched (on Windows with the
    PATHEXT extensions a program can be started with directly, ``.com`` and
    ``.exe``). Entries naming the working directory are skipped, and so are
    entries inside the project or the Git checkout that holds it, such as an
    activated virtual environment. A regular file that is not executable is
    returned only when no executable one exists, so starting it reports why it
    cannot run.
    """
    return _git_lookup(project)[0]


@dataclass(frozen=True)
class GitSafety:
    """A dirty tree or a Git found only where it is not run refuses writes.

    An unavailable repository requires a note.
    """

    dirty: bool = False
    note: str = ""
    skipped_git: bool = False


def git_safety(root: Path) -> GitSafety:
    """Inspect Git without changing the tree or requiring Git to be installed."""
    directory = root.parent if root.is_file() else root
    env = {
        key: value for key, value in os.environ.items() if key not in _REPOSITORY_ENV
    }
    env.update(LC_ALL="C", LANG="C")
    git, skipped_git = _git_lookup(directory)
    if git is None:
        return (
            GitSafety(skipped_git=True) if skipped_git else GitSafety(note=_MISSING_GIT)
        )
    try:
        check = subprocess.run(
            [git, "-C", str(directory), "rev-parse", "--is-inside-work-tree"],
            capture_output=True,
            text=True,
            env=env,
            check=False,
        )
    except FileNotFoundError:
        return GitSafety(note=_MISSING_GIT)
    if check.returncode:
        if "not a git repository" in check.stderr:
            return GitSafety(note=NON_REPOSITORY)
        raise OSError(check.stderr.strip() or "Unable to inspect Git working tree")
    status = subprocess.run(
        [
            git,
            "-C",
            str(directory),
            "status",
            "--porcelain",
            "--untracked-files=normal",
        ],
        capture_output=True,
        text=True,
        env=env,
        check=False,
    )
    if status.returncode:
        raise OSError(status.stderr.strip())
    return GitSafety(dirty=bool(status.stdout))


def _dirty(root: Path) -> bool:
    """Retain the existing boolean inspection helper for callers."""
    return git_safety(root).dirty
