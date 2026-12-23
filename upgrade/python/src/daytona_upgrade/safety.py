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


def git_program(project: Path) -> str | None:
    """Return the installed Git as an absolute path, or ``None`` when PATH has none.

    Git is never started by its bare name: Windows looks a bare name up in the
    working directory before PATH, so a ``git.exe`` shipped in the project would
    run instead. Only absolute PATH entries are searched (on Windows with the
    PATHEXT extensions a program can be started with directly, ``.com`` and
    ``.exe``), and entries naming the project directory or the working directory
    are skipped. A regular file that is not executable is returned only when no
    executable one exists, so starting it reports why it cannot run.
    """
    windows = os.name == "nt"
    excluded = {_directory_key(project)}
    try:
        excluded.add(_directory_key(Path.cwd()))
    except OSError:
        pass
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
    for entry in entries:
        directory = Path(entry)
        if (
            not entry
            or not directory.is_absolute()
            or _directory_key(directory) in excluded
        ):
            continue
        for extension in extensions:
            candidate = directory / f"git{extension}"
            try:
                if not candidate.is_file():
                    continue
            except (OSError, ValueError):
                continue
            if windows or os.access(candidate, os.X_OK):
                return str(candidate)
            fallback = fallback or str(candidate)
    return fallback


@dataclass(frozen=True)
class GitSafety:
    """A dirty tree refuses writes; an unavailable repository requires a note."""

    dirty: bool = False
    note: str = ""


def git_safety(root: Path) -> GitSafety:
    """Inspect Git without changing the tree or requiring Git to be installed."""
    directory = root.parent if root.is_file() else root
    env = {
        key: value for key, value in os.environ.items() if key not in _REPOSITORY_ENV
    }
    env.update(LC_ALL="C", LANG="C")
    git = git_program(directory)
    if git is None:
        return GitSafety(note=_MISSING_GIT)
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
