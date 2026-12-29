# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""The INSTALLED package type-checks for users: it ships `py.typed`, the root
error classes type the fields both namespaces set, and removed root names are
errors. mypy runs from a scratch directory against this interpreter's
site-packages (no MYPYPATH, no `src` on the path), as a user's mypy would."""

from __future__ import annotations

import os
import re
import sys
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parents[1]
mypy_api = pytest.importorskip("mypy.api")


def _mypy(tmp_path: Path, monkeypatch: pytest.MonkeyPatch, source: str) -> tuple[str, int]:
    monkeypatch.chdir(tmp_path)
    monkeypatch.delenv("MYPYPATH", raising=False)
    snippet = tmp_path / "user_code.py"
    snippet.write_text(source)
    stdout, stderr, status = mypy_api.run(
        [
            "--strict",
            "--no-incremental",
            "--python-executable",
            sys.executable,
            "--python-version",
            "3.10",
            "--config-file",
            os.devnull,
            str(snippet),
        ]
    )
    return stdout + stderr, status


def test_the_installed_package_ships_py_typed() -> None:
    import daytona

    assert (Path(daytona.__file__).parent / "py.typed").is_file()


def test_the_readme_error_example_type_checks_against_the_installed_package(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    readme = (ROOT / "README.md").read_text()
    block = next(
        b
        for b in re.findall(r"```python\n(.*?)```", readme, re.DOTALL)
        if "except daytona.DaytonaNotFoundError" in b
    )
    source = (
        "from daytona import Daytona\n\nd = Daytona()\n"
        + block
        + "\n\ndef handle(e: daytona.DaytonaError) -> str:\n"
        "    status: int | None = e.status_code\n"
        "    code: str | None = e.code\n"
        "    source: str | None = e.source\n"
        "    return f'{e.message} {status} {code} {source}'\n"
    )
    output, status = _mypy(tmp_path, monkeypatch, source)
    assert status == 0, output


def test_removed_root_names_are_type_errors_for_users(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    output, status = _mypy(tmp_path, monkeypatch, "from daytona import Sandbox\n\nprint(Sandbox)\n")
    assert status == 1, output
    assert 'Module "daytona" has no attribute "Sandbox"' in output


def test_v2_imports_type_check_under_strict(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    """The README's `from daytona.v2 import …` path passes mypy --strict
    (no_implicit_reexport needs a statically readable __all__)."""
    output, status = _mypy(
        tmp_path,
        monkeypatch,
        "from daytona.v2 import AsyncSandbox, ImageBuilder, NotFoundError, Sandbox\n"
        "def use(s: Sandbox, a: AsyncSandbox, b: ImageBuilder, e: NotFoundError) -> None: ...\n",
    )
    assert status == 0, output


def test_volume_surfaces_type_check_for_users(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    output, status = _mypy(
        tmp_path,
        monkeypatch,
        "from daytona import Daytona\n"
        "from daytona.v2 import VolumeMount, VolumesService, SandboxVolumesService\n"
        "d = Daytona()\n"
        "service: VolumesService = d.v2.volumes\n"
        "d.v2.create('python:3.12', volumes=[VolumeMount(volume_id='vol', mount_path='/mnt/data', subpath='proj')])\n"
        "pull: SandboxVolumesService = d.v2.get('sbx').volumes\n",
    )
    assert status == 0, output


def test_the_builder_sandbox_option_type_checks_for_users(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    source = (
        "from daytona import AsyncDaytona, Daytona\n"
        "from daytona.v2 import BuilderSandboxOptions\n"
        "async def build(d: AsyncDaytona, region: str | None) -> None:\n"
        "    options: BuilderSandboxOptions = {'region': 'eu'}\n"
        "    await d.v2.images.build_from_context('.', builder_sandbox=options)\n"
        "    await d.v2.images.pull('a', builder_sandbox={'region': region})\n"
        "def pull(d: Daytona) -> None:\n"
        "    d.v2.images.pull('a', builder_sandbox={})\n"
    )
    output, status = _mypy(tmp_path, monkeypatch, source)
    assert status == 0, output
    for refused in ("{'region_id': 'eu'}", "{'region': 5}", "'eu'"):
        call = f"    d.v2.images.pull('a', builder_sandbox={refused})\n"
        output, status = _mypy(tmp_path, monkeypatch, source + call)
        assert status == 1 and 'expected "BuilderSandboxOptions | None"' in output, output


def test_sync_calls_keep_their_types_under_strict(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    """The generated sync twins name the async modules' types; under
    no_implicit_reexport they must import each from where it is defined, or
    every sync result reads as Any and a typo type-checks."""
    output, _ = _mypy(
        tmp_path,
        monkeypatch,
        "from daytona import Daytona\n"
        "d = Daytona()\n"
        "sb = d.v2.get('sbx')\n"
        "reveal_type(sb.process.run('true'))\n"
        "reveal_type(sb.exec('true'))\n"
        "reveal_type(sb.process.start('sleep 1'))\n"
        "reveal_type(sb.process.create_session())\n"
        "reveal_type(sb.fs.list('/'))\n"
        "reveal_type(sb.git.status('/repo'))\n"
        "reveal_type(sb.run_code('1'))\n"
        "reveal_type(d.v2.list())\n"
        "reveal_type(d.v2.images)\n"
        "print(sb.process.run('true').exit_codee)\n",
    )
    revealed = re.findall(r'Revealed type is "([^"]+)"', output)
    assert revealed == [
        "daytona.v2.types.ProcessResult",
        "daytona.v2.types.ProcessResult",
        "daytona.v2._sync.process.ProcessHandle",
        "daytona.v2._sync.session.Session",
        "daytona.v2.types.ListResult[daytona.v2.types.FileInfo]",
        "daytona.v2.types.GitStatus",
        "daytona.v2.types.InterpreterResult",
        "daytona.v2.types.ListResult[daytona.v2._sync.sandbox.Sandbox]",
        "daytona.v2._sync.services.ImagesService",
    ], output
    assert '"ProcessResult" has no attribute "exit_codee"' in output, output


def test_a_moved_public_type_keeps_its_old_import_path_for_type_checkers(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    """``ComputerUseResolution`` now lives in ``daytona.v2.desktop``; the
    module that defined it before still exports it to type checkers, whose
    no_implicit_reexport rule ignores a plain import."""
    output, status = _mypy(
        tmp_path,
        monkeypatch,
        "from daytona.v2 import ComputerUseResolution as Root\n"
        "from daytona.v2.computer_use_types import ComputerUseResolution as Old\n"
        "from daytona.v2.desktop import ComputerUseResolution as New\n"
        "import daytona.v2.computer_use_types as types_module\n"
        "old: Old = New(width=1280, height=720)\n"
        "root: Root = old\n"
        "attribute: types_module.ComputerUseResolution = root\n",
    )
    assert status == 0, output
