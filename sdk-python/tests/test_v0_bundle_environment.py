# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""The bundle step that builds v0's object store under `object_store_env()`.

Runs on a v0-shaped tree and on scripts/bundle_v0_python_environment.py
directly, so it needs no bundle; tests/test_v0_bundle.py drives the real
bundled object storage.
"""

from __future__ import annotations

import importlib.util
import os
import sys
import threading
from collections.abc import Iterator
from pathlib import Path
from types import ModuleType

import pytest
from _repo import _repo_scripts

V0_ENVIRONMENT = """import os
from contextlib import contextmanager
from copy import deepcopy


@contextmanager
def isolated_env(temp_env=None):
    old_env = deepcopy(os.environ)
    os.environ.clear()
    try:
        yield
    finally:
        os.environ.clear()
        os.environ.update(old_env)
"""

V0_OBJECT_STORAGE = """from obstore.store import S3Store

from .._utils.environment import isolated_env


class ObjectStorage:
    def __init__(self, endpoint_url, bucket_name):
        with isolated_env():
            self.store: S3Store = S3Store(
                bucket=bucket_name,
                endpoint=endpoint_url,
            )
"""


def _bundler() -> ModuleType:
    sys.path.insert(0, str(_repo_scripts()))
    try:
        import bundle_v0_python
    finally:
        sys.path.pop(0)
    return bundle_v0_python


@pytest.fixture
def environment() -> ModuleType:
    path = _repo_scripts() / "bundle_v0_python_environment.py"
    spec = importlib.util.spec_from_file_location("_v0_object_store_env_probe", path)
    assert spec is not None and spec.loader is not None
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def _v0_tree(root: Path) -> None:
    (root / "_utils").mkdir(parents=True)
    (root / "_utils" / "environment.py").write_text(V0_ENVIRONMENT)
    for flavour in ("_sync", "_async"):
        (root / flavour).mkdir()
        (root / flavour / "object_storage.py").write_text(V0_OBJECT_STORAGE)


def test_the_bundle_builds_the_object_store_under_object_store_env(tmp_path: Path) -> None:
    bundler = _bundler()
    _v0_tree(tmp_path)
    assert bundler._scope_object_store_env(tmp_path) == [
        "_sync/object_storage.py",
        "_async/object_storage.py",
    ]
    for flavour in ("_sync", "_async"):
        text = (tmp_path / flavour / "object_storage.py").read_text()
        assert "from .._utils.environment import object_store_env\n" in text
        assert "        with object_store_env():\n            self.store: S3Store = S3Store(\n" in text
        assert "isolated_env" not in text
    installed = (tmp_path / "_utils" / "environment.py").read_text()
    assert installed == bundler.ENVIRONMENT_MODULE.read_text()
    assert "def object_store_env(" in installed


@pytest.mark.parametrize(
    ("relative", "old", "new"),
    [
        ("_async/object_storage.py", "        with isolated_env():\n", "        with isolated_env(None):\n"),
        ("_sync/object_storage.py", "from .._utils.environment import isolated_env\n", ""),
        ("_utils/environment.py", "def isolated_env(", "def scrubbed_env("),
    ],
)
def test_the_object_store_rewrite_refuses_a_changed_v0_release(
    tmp_path: Path, relative: str, old: str, new: str
) -> None:
    bundler = _bundler()
    _v0_tree(tmp_path)
    path = tmp_path / relative
    path.write_text(path.read_text().replace(old, new))
    before = {p: p.read_text() for p in tmp_path.rglob("*.py")}
    with pytest.raises(SystemExit, match="object store construction changed"):
        bundler._scope_object_store_env(tmp_path)
    assert {p: p.read_text() for p in tmp_path.rglob("*.py")} == before


def test_the_object_store_rewrite_refuses_another_use_of_isolated_env(tmp_path: Path) -> None:
    bundler = _bundler()
    _v0_tree(tmp_path)
    (tmp_path / "_sync" / "volume.py").write_text("from .._utils.environment import isolated_env\n")
    before = {p: p.read_text() for p in tmp_path.rglob("*.py")}
    with pytest.raises(SystemExit, match=r"isolated_env is still used in \['_sync/volume.py'\]"):
        bundler._scope_object_store_env(tmp_path)
    assert {p: p.read_text() for p in tmp_path.rglob("*.py")} == before


@pytest.fixture
def environ_writes(monkeypatch: pytest.MonkeyPatch) -> Iterator[list[str]]:
    writes: list[str] = []
    environ_type = type(os.environ)
    original_set, original_del = environ_type.__setitem__, environ_type.__delitem__

    def record_set(self: object, key: str, value: str) -> None:
        writes.append(f"set {key}")
        original_set(self, key, value)  # type: ignore[arg-type]

    def record_del(self: object, key: str) -> None:
        writes.append(f"del {key}")
        original_del(self, key)  # type: ignore[arg-type]

    monkeypatch.setattr(environ_type, "__setitem__", record_set)
    monkeypatch.setattr(environ_type, "__delitem__", record_del)
    yield writes


def _clear_aws(monkeypatch: pytest.MonkeyPatch) -> None:
    for name in [n for n in os.environ if n.startswith("AWS_")]:
        monkeypatch.delenv(name)


def test_object_store_env_changes_nothing_without_store_settings(
    environment: ModuleType, monkeypatch: pytest.MonkeyPatch, environ_writes: list[str]
) -> None:
    _clear_aws(monkeypatch)
    for name in environment._HARMLESS:
        monkeypatch.setenv(name, "x")
    monkeypatch.setenv("AWS_LAMBDA_FUNCTION_NAME", "x")
    monkeypatch.setenv("AWS_XRAY_DAEMON_ADDRESS", "x")
    before = dict(os.environ)
    environ_writes.clear()
    with environment.object_store_env():
        inside = dict(os.environ)
    assert environ_writes == []
    assert inside == before == dict(os.environ)


def test_object_store_env_hides_only_the_store_settings(
    environment: ModuleType, monkeypatch: pytest.MonkeyPatch
) -> None:
    _clear_aws(monkeypatch)
    monkeypatch.setenv("AWS_SKIP_SIGNATURE", "true")
    monkeypatch.setenv("AWS_ENDPOINT_URL_S3", "http://elsewhere")
    monkeypatch.setenv("AWS_FUTURE_SETTING", "1")
    monkeypatch.setenv("AWS_ACCESS_KEY_ID", "env-key")
    monkeypatch.setenv("HTTPS_PROXY", "http://proxy")
    before = dict(os.environ)
    with environment.object_store_env():
        inside = dict(os.environ)
    hidden = {"AWS_SKIP_SIGNATURE", "AWS_ENDPOINT_URL_S3", "AWS_FUTURE_SETTING"}
    assert inside == {k: v for k, v in before.items() if k not in hidden}
    assert dict(os.environ) == before


def test_object_store_env_puts_the_settings_back_after_an_error(
    environment: ModuleType, monkeypatch: pytest.MonkeyPatch
) -> None:
    monkeypatch.setenv("AWS_SKIP_SIGNATURE", "true")
    before = dict(os.environ)
    with pytest.raises(RuntimeError, match="boom"), environment.object_store_env():
        assert "AWS_SKIP_SIGNATURE" not in os.environ
        raise RuntimeError("boom")
    assert dict(os.environ) == before


def test_object_store_env_keeps_a_value_set_meanwhile(
    environment: ModuleType, monkeypatch: pytest.MonkeyPatch
) -> None:
    monkeypatch.setenv("AWS_SKIP_SIGNATURE", "true")
    with environment.object_store_env():
        os.environ["AWS_SKIP_SIGNATURE"] = "false"
    assert os.environ["AWS_SKIP_SIGNATURE"] == "false"


def test_a_second_entry_waits_until_the_first_has_put_the_settings_back(
    environment: ModuleType, monkeypatch: pytest.MonkeyPatch
) -> None:
    """While one thread is inside, another cannot enter: it would find nothing
    to hide and then see the first thread put the settings back mid-build."""
    monkeypatch.setenv("AWS_SKIP_SIGNATURE", "true")
    before = dict(os.environ)
    first_inside, release_first, second_inside = threading.Event(), threading.Event(), threading.Event()
    seen_by_second: list[str | None] = []
    errors: list[BaseException] = []

    def first() -> None:
        try:
            with environment.object_store_env():
                first_inside.set()
                release_first.wait(10)
        except BaseException as error:
            errors.append(error)

    def second() -> None:
        try:
            first_inside.wait(10)
            with environment.object_store_env():
                second_inside.set()
                seen_by_second.append(os.environ.get("AWS_SKIP_SIGNATURE"))
                release_first.wait(10)
                seen_by_second.append(os.environ.get("AWS_SKIP_SIGNATURE"))
        except BaseException as error:
            errors.append(error)

    threads = [threading.Thread(target=first), threading.Thread(target=second)]
    for thread in threads:
        thread.start()
    try:
        assert first_inside.wait(10)
        entered_early = second_inside.wait(0.3)
    finally:
        release_first.set()
        for thread in threads:
            thread.join(10)
    assert errors == []
    assert not entered_early, "a second thread entered object_store_env() while the first was inside"
    assert seen_by_second == [None, None]
    assert dict(os.environ) == before


def test_concurrent_entries_never_hide_another_variable(
    environment: ModuleType, monkeypatch: pytest.MonkeyPatch
) -> None:
    """Many threads entering at once lose no variable, and a thread that is
    not building keeps seeing every variable that is not a store setting."""
    monkeypatch.setenv("AWS_SKIP_SIGNATURE", "true")
    monkeypatch.setenv("DAYTONA_BUNDLE_CANARY", "1")
    before = dict(os.environ)
    missing = 0
    leaked: list[str] = []
    done = threading.Event()
    barrier = threading.Barrier(4)

    def build() -> None:
        barrier.wait()
        for _ in range(200):
            with environment.object_store_env():
                if "AWS_SKIP_SIGNATURE" in os.environ:
                    leaked.append(threading.current_thread().name)

    def watch() -> None:
        nonlocal missing
        while not done.is_set():
            missing += os.environ.get("DAYTONA_BUNDLE_CANARY") != "1"

    watcher = threading.Thread(target=watch)
    builders = [threading.Thread(target=build) for _ in range(4)]
    watcher.start()
    for thread in builders:
        thread.start()
    for thread in builders:
        thread.join()
    done.set()
    watcher.join()
    assert (missing, leaked) == (0, [])
    assert dict(os.environ) == before
