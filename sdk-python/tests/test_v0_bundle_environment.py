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
import time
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
    pytest.importorskip("obstore", reason="the v0 object store's dependency comes with the v0-sdk extra")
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
        assert (
            "        with object_store_env() as build_store:\n            self.store: S3Store = build_store(\n"
            in text
        )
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


class _Recorder:
    """Stands in for ``S3Store``: records its arguments and the environment."""

    def __init__(self) -> None:
        self.calls: list[tuple[dict[str, object], dict[str, str]]] = []

    def __call__(self, *args: object, **kwargs: object) -> object:
        if args == ("probe",):
            raise AssertionError("probes go to the real store")
        self.calls.append((kwargs, dict(os.environ)))
        return object()


@pytest.fixture
def recorder(environment: ModuleType, monkeypatch: pytest.MonkeyPatch) -> _Recorder:
    real = environment.S3Store
    record = _Recorder()

    def store(*args: object, **kwargs: object) -> object:
        return real(*args, **kwargs) if args == ("probe",) else record(**kwargs)

    monkeypatch.setattr(environment, "S3Store", store)
    return record


def _build(environment: ModuleType) -> object:
    with environment.object_store_env() as build_store:
        return build_store(bucket="builds", endpoint="https://storage.example", region="us-east-1")


def test_object_store_env_never_writes_the_environment_for_settings_it_can_replace(
    environment: ModuleType,
    monkeypatch: pytest.MonkeyPatch,
    environ_writes: list[str],
    recorder: _Recorder,
) -> None:
    _clear_aws(monkeypatch)
    for name in environment._HARMLESS | set(environment._NEUTRAL_VALUES):
        monkeypatch.setenv(name, "x")
    monkeypatch.setenv("AWS_LAMBDA_FUNCTION_NAME", "x")
    monkeypatch.setenv("AWS_USE_FIPS_ENDPOINT", "true")  # an AWS SDK setting obstore does not read
    before = dict(os.environ)
    environ_writes.clear()
    _build(environment)
    assert environ_writes == []
    ((kwargs, during),) = recorder.calls
    assert during == before == dict(os.environ)
    known = {name for name in environment._NEUTRAL_VALUES if environment._is_store_setting(name)}
    assert "AWS_SKIP_SIGNATURE" in known
    expected = {
        name.lower(): environment._NEUTRAL_VALUES[name] or "https://storage.example" for name in known
    }
    assert kwargs == {
        "bucket": "builds",
        "endpoint": "https://storage.example",
        "region": "us-east-1",
        **expected,
    }


def test_object_store_env_hides_only_the_settings_it_cannot_replace(
    environment: ModuleType, monkeypatch: pytest.MonkeyPatch, recorder: _Recorder
) -> None:
    _clear_aws(monkeypatch)
    monkeypatch.setenv("AWS_SERVER_SIDE_ENCRYPTION", "AES256")
    monkeypatch.setenv("AWS_CHECKSUM_ALGORITHM", "sha256")
    monkeypatch.setenv("AWS_COPY_IF_NOT_EXISTS", "header:x-amz-copy:true")
    monkeypatch.setenv("AWS_SKIP_SIGNATURE", "true")
    monkeypatch.setenv("AWS_ACCESS_KEY_ID", "env-key")
    monkeypatch.setenv("HTTPS_PROXY", "http://proxy")
    before = dict(os.environ)
    _build(environment)
    ((kwargs, during),) = recorder.calls
    hidden = environment._NO_DEFAULT
    assert hidden == {"AWS_SERVER_SIDE_ENCRYPTION", "AWS_CHECKSUM_ALGORITHM", "AWS_COPY_IF_NOT_EXISTS"}
    assert during == {k: v for k, v in before.items() if k not in hidden}
    assert kwargs["aws_skip_signature"] == "false"
    assert dict(os.environ) == before


def test_a_setting_the_caller_passes_is_neither_defaulted_nor_hidden(
    environment: ModuleType, monkeypatch: pytest.MonkeyPatch, recorder: _Recorder
) -> None:
    """The caller's own argument replaces the variable already: adding the
    default as well would pass the setting twice."""
    _clear_aws(monkeypatch)
    monkeypatch.setenv("AWS_SKIP_SIGNATURE", "false")
    monkeypatch.setenv("AWS_SERVER_SIDE_ENCRYPTION", "AES256")
    with environment.object_store_env() as build_store:
        build_store(bucket="builds", skip_signature=True, config={"aws_server_side_encryption": "aws:kms"})
    ((kwargs, during),) = recorder.calls
    assert kwargs == {
        "bucket": "builds",
        "skip_signature": True,
        "config": {"aws_server_side_encryption": "aws:kms"},
    }
    assert during["AWS_SERVER_SIDE_ENCRYPTION"] == "AES256"


def test_a_setting_the_caller_passes_builds_a_real_store(
    environment: ModuleType, monkeypatch: pytest.MonkeyPatch
) -> None:
    _clear_aws(monkeypatch)
    monkeypatch.setenv("AWS_SKIP_SIGNATURE", "false")
    with environment.object_store_env() as build_store:
        store = build_store(bucket="builds", region="us-east-1", skip_signature=True)
    assert store.config["skip_signature"] in (True, "true")


def test_object_store_env_hides_the_s3_endpoint_of_a_build_without_an_endpoint(
    environment: ModuleType, monkeypatch: pytest.MonkeyPatch, recorder: _Recorder
) -> None:
    if not environment._is_store_setting("AWS_ENDPOINT_URL_S3"):
        pytest.skip("this obstore release does not read AWS_ENDPOINT_URL_S3")
    _clear_aws(monkeypatch)
    monkeypatch.setenv("AWS_ENDPOINT_URL_S3", "http://elsewhere")
    with environment.object_store_env() as build_store:
        build_store(bucket="builds", region="us-east-1")
    ((kwargs, during),) = recorder.calls
    assert "aws_endpoint_url_s3" not in kwargs
    assert "AWS_ENDPOINT_URL_S3" not in during
    assert os.environ["AWS_ENDPOINT_URL_S3"] == "http://elsewhere"


# Every S3 setting name the object store's parser accepts in an obstore the
# v0-sdk extra allows (0.8 to 0.12), plus AWS_USE_DUALSTACK_ENDPOINT, which the
# underlying store added after them. Checked against the installed release
# by test_the_setting_inventory_matches_the_installed_obstore.
S3_SETTINGS = [
    "AWS_ACCESS_KEY_ID",
    "AWS_ALLOW_HTTP",
    "AWS_ALLOW_INVALID_CERTIFICATES",
    "AWS_BUCKET",
    "AWS_BUCKET_NAME",
    "AWS_CHECKSUM_ALGORITHM",
    "AWS_CONDITIONAL_PUT",
    "AWS_CONNECT_TIMEOUT",
    "AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE",
    "AWS_CONTAINER_CREDENTIALS_FULL_URI",
    "AWS_CONTAINER_CREDENTIALS_RELATIVE_URI",
    "AWS_COPY_IF_NOT_EXISTS",
    "AWS_DEFAULT_CONTENT_TYPE",
    "AWS_DEFAULT_REGION",
    "AWS_DISABLE_BULK_DELETE",
    "AWS_DISABLE_SYSTEM_CERTIFICATES",
    "AWS_DISABLE_TAGGING",
    "AWS_ENDPOINT",
    "AWS_ENDPOINT_URL",
    "AWS_ENDPOINT_URL_S3",
    "AWS_ENDPOINT_URL_STS",
    "AWS_HTTP1_ONLY",
    "AWS_HTTP2_KEEP_ALIVE_INTERVAL",
    "AWS_HTTP2_KEEP_ALIVE_TIMEOUT",
    "AWS_HTTP2_KEEP_ALIVE_WHILE_IDLE",
    "AWS_HTTP2_MAX_FRAME_SIZE",
    "AWS_HTTP2_ONLY",
    "AWS_IMDSV1_FALLBACK",
    "AWS_METADATA_ENDPOINT",
    "AWS_POOL_IDLE_TIMEOUT",
    "AWS_POOL_MAX_IDLE_PER_HOST",
    "AWS_PROXY_CA_CERTIFICATE",
    "AWS_PROXY_EXCLUDES",
    "AWS_PROXY_URL",
    "AWS_RANDOMIZE_ADDRESSES",
    "AWS_READ_TIMEOUT",
    "AWS_REGION",
    "AWS_REQUEST_PAYER",
    "AWS_ROLE_ARN",
    "AWS_ROLE_SESSION_NAME",
    "AWS_S3_EXPRESS",
    "AWS_SECRET_ACCESS_KEY",
    "AWS_SERVER_SIDE_ENCRYPTION",
    "AWS_SESSION_TOKEN",
    "AWS_SKIP_SIGNATURE",
    "AWS_SSE_BUCKET_KEY_ENABLED",
    "AWS_SSE_CUSTOMER_KEY_BASE64",
    "AWS_SSE_KMS_KEY_ID",
    "AWS_TIMEOUT",
    "AWS_TOKEN",
    "AWS_UNSIGNED_PAYLOAD",
    "AWS_USE_DUALSTACK_ENDPOINT",
    "AWS_USER_AGENT",
    "AWS_VIRTUAL_HOSTED_STYLE_REQUEST",
    "AWS_WEB_IDENTITY_TOKEN_FILE",
]


# The obstore release whose parser first accepts a name of S3_SETTINGS (every
# other name is accepted from 0.8.0, the extra's floor); None: no release up
# to 0.12 accepts it.
SETTING_SINCE: dict[str, tuple[int, ...] | None] = {
    "AWS_ENDPOINT_URL_STS": (0, 9, 0),
    "AWS_ROLE_ARN": (0, 9, 0),
    "AWS_ROLE_SESSION_NAME": (0, 9, 0),
    "AWS_WEB_IDENTITY_TOKEN_FILE": (0, 9, 0),
    "AWS_DISABLE_BULK_DELETE": (0, 11, 0),
    "AWS_DISABLE_SYSTEM_CERTIFICATES": (0, 11, 0),
    "AWS_ENDPOINT_URL_S3": (0, 11, 0),
    "AWS_READ_TIMEOUT": (0, 11, 0),
    "AWS_USE_DUALSTACK_ENDPOINT": None,
}


def _declared_settings() -> set[str]:
    """The S3 and HTTP client settings the installed obstore declares in its
    type stubs, as environment variable names."""
    import ast

    import obstore

    stubs = Path(obstore.__file__).parent / "_store"
    names: set[str] = set()
    for file, cls in (("_aws.pyi", "S3Config"), ("_client.pyi", "ClientConfig")):
        tree = ast.parse((stubs / file).read_text())
        (node,) = [n for n in tree.body if isinstance(n, ast.ClassDef) and n.name == cls]
        for item in node.body:
            if isinstance(item, ast.AnnAssign) and isinstance(item.target, ast.Name):
                key = item.target.id.upper()
                names.add(key if key.startswith("AWS_") else f"AWS_{key}")
    return names


def test_the_setting_inventory_matches_the_installed_obstore(environment: ModuleType) -> None:
    """obstore publishes no list of the keys its parser accepts, and its type
    stubs leave some out, so the inventory is held to the installed release
    two ways: each name is accepted exactly from the release that added it,
    and every setting the release declares and accepts is in the inventory.
    A store setting outside the inventory is hidden at run time anyway."""
    from importlib.metadata import version

    installed = tuple(int(part) for part in version("obstore").split(".")[:3])
    expected = {
        name
        for name in S3_SETTINGS
        if (since := SETTING_SINCE.get(name, (0, 8, 0))) is not None and installed >= since
    }
    assert {name for name in S3_SETTINGS if environment._is_store_setting(name)} == expected
    assert set(SETTING_SINCE) <= set(S3_SETTINGS)
    declared = _declared_settings()
    assert "AWS_SKIP_SIGNATURE" in declared
    assert sorted(n for n in declared - set(S3_SETTINGS) if environment._is_store_setting(n)) == []


def test_every_store_setting_is_replaced_ignored_or_hidden_by_name(environment: ModuleType) -> None:
    """Each S3 setting is in exactly one group, so a setting the code reads is
    never left to the environment by accident."""
    groups = [environment._HARMLESS, set(environment._NEUTRAL_VALUES), environment._NO_DEFAULT]
    assert [name for name in S3_SETTINGS if sum(name in group for group in groups) != 1] == []
    assert not environment._NO_DEFAULT & (environment._HARMLESS | set(environment._NEUTRAL_VALUES))


def test_object_store_env_hides_a_store_setting_it_does_not_know(
    environment: ModuleType, monkeypatch: pytest.MonkeyPatch, recorder: _Recorder
) -> None:
    """A variable the installed obstore reads but this module has no entry for
    (one a later release adds) is hidden: here, one of the known names with
    its entry taken away."""
    _clear_aws(monkeypatch)
    monkeypatch.setattr(environment, "_HARMLESS", environment._HARMLESS - {"AWS_ALLOW_HTTP"})
    monkeypatch.setenv("AWS_ALLOW_HTTP", "true")
    _build(environment)
    ((_, during),) = recorder.calls
    assert "AWS_ALLOW_HTTP" not in during
    assert os.environ["AWS_ALLOW_HTTP"] == "true"


def test_object_store_env_puts_the_settings_back_after_an_error(
    environment: ModuleType, monkeypatch: pytest.MonkeyPatch
) -> None:
    monkeypatch.setenv("AWS_SERVER_SIDE_ENCRYPTION", "AES256")
    before = dict(os.environ)

    def failing(*args: object, **kwargs: object) -> object:
        assert "AWS_SERVER_SIDE_ENCRYPTION" not in os.environ
        raise RuntimeError("boom")

    monkeypatch.setattr(environment, "S3Store", failing)
    monkeypatch.setattr(environment, "_is_store_setting", lambda _name: True)
    with pytest.raises(RuntimeError, match="boom"):
        _build(environment)
    assert dict(os.environ) == before


def test_object_store_env_keeps_a_value_set_meanwhile(
    environment: ModuleType, monkeypatch: pytest.MonkeyPatch
) -> None:
    monkeypatch.setenv("AWS_SERVER_SIDE_ENCRYPTION", "AES256")

    def store(*args: object, **kwargs: object) -> object:
        os.environ["AWS_SERVER_SIDE_ENCRYPTION"] = "aws:kms"
        return object()

    monkeypatch.setattr(environment, "S3Store", store)
    monkeypatch.setattr(environment, "_is_store_setting", lambda _name: True)
    _build(environment)
    assert os.environ["AWS_SERVER_SIDE_ENCRYPTION"] == "aws:kms"


class _ObservedLock:
    """Wraps the module's lock and reports a caller that has to wait for it."""

    def __init__(self, inner: threading.Lock) -> None:
        self.inner = inner
        self.waiting = threading.Event()

    def __enter__(self) -> None:
        if not self.inner.acquire(blocking=False):
            self.waiting.set()
            self.inner.acquire()

    def __exit__(self, *_exc: object) -> None:
        self.inner.release()


def test_a_second_build_waits_until_the_first_has_put_the_settings_back(
    environment: ModuleType, monkeypatch: pytest.MonkeyPatch
) -> None:
    """While one build is inside the store constructor, another build waits
    for the lock before it reads the environment: started meanwhile, it would
    find nothing to hide and could see the first put the setting back."""
    monkeypatch.setenv("AWS_SERVER_SIDE_ENCRYPTION", "AES256")
    monkeypatch.setattr(environment, "_is_store_setting", lambda _name: True)
    lock = _ObservedLock(environment._LOCK)
    monkeypatch.setattr(environment, "_LOCK", lock)
    first_inside, release_first, second_inside = threading.Event(), threading.Event(), threading.Event()
    seen: list[str | None] = []
    errors: list[BaseException] = []

    def store(*args: object, **kwargs: object) -> object:
        seen.append(os.environ.get("AWS_SERVER_SIDE_ENCRYPTION"))
        if len(seen) == 1:
            first_inside.set()
            assert release_first.wait(10)
        else:
            second_inside.set()
        return object()

    monkeypatch.setattr(environment, "S3Store", store)

    def build() -> None:
        try:
            _build(environment)
        except BaseException as error:
            errors.append(error)

    first, second = threading.Thread(target=build), threading.Thread(target=build)
    first.start()
    try:
        assert first_inside.wait(10)
        second.start()
        deadline = time.monotonic() + 10
        while not (lock.waiting.is_set() or second_inside.is_set()) and time.monotonic() < deadline:
            time.sleep(0.001)
        waited_for_the_lock = lock.waiting.is_set()
        entered_meanwhile = second_inside.is_set()
    finally:
        release_first.set()
        first.join(10)
        second.join(10)
    assert errors == []
    assert (waited_for_the_lock, entered_meanwhile) == (True, False)
    assert seen == [None, None]
    assert os.environ["AWS_SERVER_SIDE_ENCRYPTION"] == "AES256"


def test_concurrent_builds_never_hide_another_variable(
    environment: ModuleType, monkeypatch: pytest.MonkeyPatch
) -> None:
    """Many builds at once lose no variable, and a thread that is not building
    keeps seeing every variable that is not a hidden setting."""
    monkeypatch.setenv("AWS_SERVER_SIDE_ENCRYPTION", "AES256")
    monkeypatch.setenv("DAYTONA_BUNDLE_CANARY", "1")
    monkeypatch.setattr(environment, "_is_store_setting", lambda _name: True)
    before = dict(os.environ)
    leaked: list[str] = []

    def store(*args: object, **kwargs: object) -> object:
        if "AWS_SERVER_SIDE_ENCRYPTION" in os.environ:
            leaked.append(threading.current_thread().name)
        return object()

    monkeypatch.setattr(environment, "S3Store", store)
    missing = 0
    done = threading.Event()
    barrier = threading.Barrier(4)

    def build() -> None:
        barrier.wait()
        for _ in range(200):
            _build(environment)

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


def test_store_settings_are_recognised_by_the_installed_obstore(environment: ModuleType) -> None:
    assert environment._is_store_setting("AWS_SKIP_SIGNATURE")
    assert environment._is_store_setting("AWS_SERVER_SIDE_ENCRYPTION")
    assert not environment._is_store_setting("AWS_USE_FIPS_ENDPOINT")
    for variable in [*environment._NOT_STORE_SETTINGS, "AWS_LAMBDA_FUNCTION_NAME", "AWS_XRAY_DAEMON_ADDRESS"]:
        assert not environment._is_store_setting(variable), variable
