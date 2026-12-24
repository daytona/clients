# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Read-only Git safety inspection, including environments without Git."""

from __future__ import annotations

import os
import subprocess
from contextvars import ContextVar
from dataclasses import dataclass
from pathlib import Path
from typing import Final

NON_REPOSITORY: Final = "Not a Git repository; review the changes and keep a backup."
_MISSING_GIT: Final = "Git is not installed; review the changes and keep a backup."
SKIPPED_GIT: Final = (
    "Git was found only in PATH entries the tool does not run Git from (the "
    "project, its Git checkout, the current directory, or a node_modules, .venv "
    "or venv directory). Put an installed Git on PATH, or run with --force."
)
_TOOL_DIRECTORIES: Final = ("node_modules", ".venv", "venv")
# The project path as the caller wrote it: the CLI resolves its root, and the
# written form's directories are skipped too, as the TypeScript tool does.
WRITTEN_ROOT: ContextVar[Path | None] = ContextVar("written_root", default=None)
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


def _path_keys(path: Path | str) -> set[str]:
    """Return a path as written (made absolute) and with its links resolved."""
    lexical = os.path.abspath(path)
    try:
        real = os.path.realpath(lexical)
    except (OSError, ValueError):
        real = lexical
    return {os.path.normcase(lexical), os.path.normcase(real)}


def _within(key: str, tree: str) -> bool:
    return key == tree or key.startswith(
        tree if tree.endswith(os.sep) else tree + os.sep
    )


def _checkout_of(path: Path) -> Path | None:
    """Return the closest directory at or above ``path`` with a ``.git``."""
    return next(
        (
            directory
            for directory in (path, *path.parents)
            if (directory / ".git").exists()
        ),
        None,
    )


def _skipped_trees(project: Path, cwd: str | None) -> set[str]:
    """Return the directories whose programs never run as Git.

    They are the project, the Git checkout that holds it (the closest directory
    at or above the project with a ``.git``), and the ``node_modules``,
    ``.venv`` and ``venv`` directories of the project, the working directory and
    every directory above them, which npx adds to PATH as
    ``node_modules/.bin`` and a Python virtual environment as ``bin`` or
    ``Scripts``. Each is taken through the path as written and with links
    resolved, and stored in both forms.
    """
    project_keys = _path_keys(project)
    written = WRITTEN_ROOT.get()
    if written is not None:
        real = os.path.normcase(os.path.realpath(project))
        for alias in (written, written.parent):
            if os.path.normcase(os.path.realpath(alias)) == real:
                project_keys |= _path_keys(alias)
    found: list[Path] = [Path(key) for key in project_keys]
    for key in project_keys:
        checkout = _checkout_of(Path(key))
        if checkout is not None:
            found.append(checkout)
    starts = {*project_keys, *(_path_keys(cwd) if cwd is not None else ())}
    for key in starts:
        path = Path(key)
        for directory in (path, *path.parents):
            found.extend(directory / name for name in _TOOL_DIRECTORIES)
    return {tree for directory in found for tree in _path_keys(directory)}


def _git_lookup(project: Path) -> tuple[str | None, bool]:
    """Return the installed Git and whether a skipped PATH entry holds a ``git``."""
    windows = os.name == "nt"
    try:
        cwd: str | None = os.getcwd()
    except OSError:
        cwd = None
    cwd_keys = _path_keys(cwd) if cwd is not None else set()
    trees = _skipped_trees(project, cwd)

    def outside(keys: set[str]) -> bool:
        # Both the written and the resolved form must be outside: a link in the
        # project can point anywhere, and a link elsewhere can point into it.
        return not any(
            key in cwd_keys or any(_within(key, tree) for tree in trees) for key in keys
        )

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
        allowed = bool(entry) and directory.is_absolute() and outside(_path_keys(entry))
        for extension in extensions:
            candidate = directory / f"git{extension}"
            try:
                if not candidate.is_file():
                    continue
            except (OSError, ValueError):
                continue
            target = {os.path.dirname(key) for key in _path_keys(candidate)}
            if not allowed or not outside(target):
                skipped_git = True
            elif windows or os.access(candidate, os.X_OK):
                return str(candidate), skipped_git
            else:
                fallback = fallback or str(candidate)
    # A Git that only a skipped entry holds wins over one that cannot be
    # executed, so the caller refuses the write.
    return (None if skipped_git else fallback), skipped_git


def git_program(project: Path) -> str | None:
    """Return the installed Git as an absolute path, or ``None`` when PATH has none.

    Git is never started by its bare name: Windows looks a bare name up in the
    working directory before PATH, so a ``git.exe`` shipped in the project would
    run instead. Only absolute PATH entries are searched (on Windows with the
    PATHEXT extensions a program can be started with directly, ``.com`` and
    ``.exe``), and entries in ``_skipped_trees`` or naming the working directory
    are skipped, by their written and their resolved path. A regular file that
    is not executable is returned only when no executable or skipped one exists,
    so starting it reports why it cannot run.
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
