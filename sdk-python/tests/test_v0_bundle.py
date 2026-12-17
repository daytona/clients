# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""The bundled v0 namespace (`daytona.v0`) at the pinned 0.x tag.

Skipped in a source checkout, where nothing is bundled; sdk-ci's
`python-v0-bundle` job and the publish job run it after
`scripts/bundle-v0.sh` and `pip install ".[v0-sdk]"`.
"""

from __future__ import annotations

import json
import socket
import threading
from collections.abc import Iterator
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from typing import TYPE_CHECKING

import pytest
from _repo import _repo_file

if TYPE_CHECKING:
    from daytona.v0 import _Daytona  # type: ignore[import-not-found]

v0 = pytest.importorskip("daytona.v0", reason="the v0 namespace is bundled at publish time")


HEADERS: dict[str, dict[str, str]] = {}


@pytest.fixture
def v0_api() -> Iterator[tuple[str, list[tuple[str, str, dict[str, object]]]]]:
    """A local stand-in for the v0 API that records requests and refuses them."""
    seen: list[tuple[str, str, dict[str, object]]] = []

    class Handler(BaseHTTPRequestHandler):
        def _record(self) -> None:
            length = int(self.headers.get("Content-Length") or 0)
            raw = self.rfile.read(length) if length else b""
            seen.append((self.command, self.path, json.loads(raw) if raw else {}))
            HEADERS[self.path] = {k.lower(): v for k, v in self.headers.items()}
            body = json.dumps({"statusCode": 400, "message": "recorded", "error": "Bad Request"}).encode()
            self.send_response(400)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        do_GET = do_POST = _record

        def log_message(self, *_args: object) -> None:
            pass

    server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    try:
        yield f"http://127.0.0.1:{server.server_address[1]}", seen
    finally:
        server.shutdown()
        server.server_close()


def _client(api_url: str, monkeypatch: pytest.MonkeyPatch) -> _Daytona:
    """The root's v0 client (the only way to build one in SDK 2.x), pointed at
    the local stand-in through the non-production DAYTONA_V0_API_URL."""
    from daytona import Daytona, DaytonaConfig

    monkeypatch.setenv("DAYTONA_V0_API_URL", api_url)
    return Daytona(DaytonaConfig(api_key="dtn_test")).v0


def test_a_per_call_target_is_sent_in_the_create_body(
    v0_api: tuple[str, list[tuple[str, str, dict[str, object]]]], monkeypatch: pytest.MonkeyPatch
) -> None:
    api_url, seen = v0_api
    client = _client(api_url, monkeypatch)
    with pytest.raises(v0.DaytonaError):
        client.create(v0.CreateSandboxFromSnapshotParams(target="eu"), timeout=5)
    creates = [body for method, path, body in seen if method == "POST" and path.startswith("/sandbox")]
    assert creates, seen
    assert creates[-1].get("target") == "eu"


def test_v0_reports_the_bundled_release_as_its_sdk_version(
    v0_api: tuple[str, list[tuple[str, str, dict[str, object]]]], monkeypatch: pytest.MonkeyPatch
) -> None:
    """Parity with the TS bundle: X-Daytona-SDK-Version is the bundled v0
    release (not the 2.x distribution's version), and User-Agent carries it."""
    from daytona.v0._bundle import BUNDLED_VERSION  # type: ignore[import-not-found]

    api_url, seen = v0_api
    HEADERS.clear()
    with pytest.raises(v0.DaytonaError):
        _client(api_url, monkeypatch).create(v0.CreateSandboxFromSnapshotParams(), timeout=5)
    path = next(path for method, path, _ in seen if method == "POST" and path.startswith("/sandbox"))
    headers = HEADERS[path]
    assert headers["x-daytona-sdk-version"] == BUNDLED_VERSION
    assert headers.get("user-agent") == f"sdk-python/{BUNDLED_VERSION}"


def test_a_per_call_region_id_is_sent_in_the_snapshot_create_body(
    v0_api: tuple[str, list[tuple[str, str, dict[str, object]]]], monkeypatch: pytest.MonkeyPatch
) -> None:
    api_url, seen = v0_api
    client = _client(api_url, monkeypatch)
    with pytest.raises(v0.DaytonaError):
        client.snapshot.create(
            v0.CreateSnapshotParams(name="snap", image="python:3.12", region_id="eu-region"), timeout=5
        )
    creates = [body for method, path, body in seen if method == "POST" and path.startswith("/snapshots")]
    assert creates, seen
    assert creates[-1].get("regionId") == "eu-region"


def test_the_bundle_is_the_pinned_release() -> None:
    import os

    from daytona.v0._bundle import BUNDLED_FROM  # type: ignore[import-not-found]

    # The publish job passes the tag its gate approved (the pin, or an
    # allow_unpinned_v0 override); otherwise the bundle must be the pin.
    expected = os.environ.get("DAYTONA_V0_EXPECTED_TAG") or (
        (_repo_file("scripts/v0-sdk-version")).read_text().splitlines()[0].strip()
    )
    assert expected == BUNDLED_FROM.rsplit("@", 1)[1]


def test_root_v0_sends_to_daytona_v0_api_url_not_daytona_api_url(
    v0_api: tuple[str, list[tuple[str, str, dict[str, object]]]], monkeypatch: pytest.MonkeyPatch
) -> None:
    """Daytona().v0 builds the real bundled client against DAYTONA_V0_API_URL;
    DAYTONA_API_URL (the 0.x SDK's variable) points somewhere that would fail if used."""
    from daytona import Daytona, DaytonaConfig

    api_url, seen = v0_api
    monkeypatch.setenv("DAYTONA_V0_API_URL", api_url)
    monkeypatch.setenv("DAYTONA_API_URL", "http://v2-only.invalid")
    with pytest.raises(v0.DaytonaError):
        Daytona(DaytonaConfig(api_key="dtn_test")).v0.create(v0.CreateSandboxFromSnapshotParams(), timeout=5)
    assert any(method == "POST" and path.startswith("/sandbox") for method, path, _ in seen), seen


def test_the_root_migration_list_matches_the_bundled_v0_root() -> None:
    # daytona.__getattr__ guides `from daytona import X` for exactly these names;
    # a pin bump that changes the 0.x root must update _v0_root_names.py.
    from daytona._v0_root_names import V0_ROOT_NAMES

    client_names = {"AsyncDaytona", "Daytona", "DaytonaConfig"}
    bundled = set(v0.__all__)
    assert V0_ROOT_NAMES - client_names <= bundled
    assert not client_names & bundled
    assert all(name.endswith("V0") for name in bundled - V0_ROOT_NAMES)


@pytest.mark.parametrize(
    ("name", "root_form"),
    [
        ("Daytona", "Daytona().v0"),
        ("AsyncDaytona", "AsyncDaytona().v0"),
        ("DaytonaConfig", "Daytona(DaytonaConfig(...)).v0"),
        ("DaytonaV0", "Daytona().v0"),
        ("AsyncDaytonaV0", "AsyncDaytona().v0"),
    ],
)
def test_the_v0_client_classes_are_not_exported(name: str, root_form: str) -> None:
    """SDK 2.x builds a v0 client only through the root: the old
    import raises an ImportError naming the root form, in a fresh interpreter
    so no earlier access has cached anything."""
    import subprocess
    import sys

    script = f"try:\n    from daytona.v0 import {name}\nexcept ImportError as error:\n    print(error)\n"
    out = subprocess.run([sys.executable, "-c", script], capture_output=True, text=True, check=True).stdout
    assert out.startswith(f"`daytona.v0.{name}` is not exported"), out
    assert f"`{root_form}`" in out
    assert "stay on SDK 0.x" in out
    with pytest.raises(ImportError, match="is not exported"):
        getattr(v0, name)
    assert name not in dir(v0)


def test_the_root_builds_v0_from_the_private_client_classes(monkeypatch: pytest.MonkeyPatch) -> None:
    from daytona import AsyncDaytona, Daytona, DaytonaConfig

    monkeypatch.delenv("DAYTONA_V0_API_URL", raising=False)
    with Daytona(DaytonaConfig(api_key="dtn_test")) as root:
        assert type(root.v0) is v0._Daytona
        assert type(root.v0).__name__ == "Daytona"
    assert type(AsyncDaytona(DaytonaConfig(api_key="dtn_test")).v0) is v0._AsyncDaytona
    from daytona import AsyncDaytonaV0Client, DaytonaV0Client

    with Daytona(DaytonaConfig(api_key="dtn_test")) as root:
        assert isinstance(root.v0, DaytonaV0Client)
    assert isinstance(AsyncDaytona(DaytonaConfig(api_key="dtn_test")).v0, AsyncDaytonaV0Client)


def test_the_v0_client_types_cannot_build_a_client_with_a_custom_url(monkeypatch: pytest.MonkeyPatch) -> None:
    """A directly built v0 client would read DAYTONA_API_URL (the path
    rejected); the annotation types refuse to build one."""
    from daytona import AsyncDaytonaV0Client, DaytonaV0Client

    monkeypatch.setenv("DAYTONA_API_URL", "https://selfhosted.example.com/api")
    for cls in (DaytonaV0Client, AsyncDaytonaV0Client):
        with pytest.raises(TypeError, match="not a constructor"):
            cls()
    # Everything else stays importable from the namespace.
    from daytona.v0 import CreateSandboxFromSnapshotParams, DaytonaNotFoundError, Sandbox, SandboxV0

    assert SandboxV0 is Sandbox
    assert issubclass(DaytonaNotFoundError, v0.DaytonaError)
    assert CreateSandboxFromSnapshotParams is not None


def test_from_daytona_import_v0_returns_the_bundle() -> None:
    from daytona import v0 as loaded

    assert loaded is v0


def test_volume_mount_is_shared_with_v0_under_version_aliases() -> None:
    # Given VolumeMount in both namespaces, each has a version-suffixed alias.
    from daytona import v2

    assert v0.VolumeMount is not None
    assert "VolumeMount" in v0.__all__
    assert "VolumeMountV0" in v0.__all__
    assert v0.VolumeMountV0 is v0.VolumeMount
    assert v2.VolumeMountV2 is v2.VolumeMount


def test_a_v0_type_import_without_the_extra_names_the_extra() -> None:
    # `from daytona.v0 import Sandbox` is what the migration text tells users to
    # write; without the extra it must name it, like d.v0 does. Run in a fresh
    # interpreter with one of the extra's dependencies made unimportable.
    import subprocess
    import sys

    script = (
        "import sys\n"
        "sys.modules['deprecated'] = None\n"
        "try:\n"
        "    from daytona.v0 import Sandbox\n"
        "except ImportError as error:\n"
        "    print(type(error).__name__, error)\n"
    )
    out = subprocess.run([sys.executable, "-c", script], capture_output=True, text=True, check=True).stdout
    assert 'pip install "daytona[v0-sdk]"' in out
    assert "'deprecated'" in out


@pytest.mark.parametrize("client", ["Daytona", "AsyncDaytona"])
def test_d_v0_without_a_dependency_of_the_extra_prints_the_hint_once(client: str) -> None:
    # Real bundle, one of the extra's dependencies unimportable: the message is
    # the approved hint, not double-prefixed by _load_v0.
    import subprocess
    import sys

    script = (
        "import sys\n"
        "sys.modules['opentelemetry'] = None\n"
        f"from daytona import {client}, DaytonaConfig\n"
        "try:\n"
        f"    {client}(DaytonaConfig(api_key='k')).v0\n"
        "except ImportError as error:\n"
        "    print(error)\n"
    )
    out = subprocess.run([sys.executable, "-c", script], capture_output=True, text=True, check=True).stdout
    assert out.startswith(
        'The v0 namespace needs the "v0-sdk" extra: pip install "daytona[v0-sdk]" (importing the v0 namespace failed on '
    )
    assert "'opentelemetry'" in out
    assert out.count("importing the v0 namespace failed") == 1


def test_the_bundle_carries_v0s_license_and_notice() -> None:
    from pathlib import Path

    root = Path(v0.__file__).parent
    for name in ("LICENSE", "NOTICE"):
        assert (root / name).is_file(), f"daytona/v0/{name} missing from the bundle"


def test_closing_the_root_releases_the_sync_v0_event_socket(
    v0_api: tuple[str, list[tuple[str, str, dict[str, object]]]], monkeypatch: pytest.MonkeyPatch
) -> None:
    """The bundled 0.x sync Daytona has no close(); the root's close() must still
    release its socket.io dispatcher and subscription worker."""
    from daytona import Daytona, DaytonaConfig

    api_url, _ = v0_api
    monkeypatch.setenv("DAYTONA_V0_API_URL", api_url)
    with Daytona(DaytonaConfig(api_key="dtn_test")) as root:
        client = root.v0
        assert not callable(getattr(client, "close", None))
        dispatcher = client._event_dispatcher
        manager = client._subscription_manager
    assert dispatcher._closed is True
    assert dispatcher._sio is None
    assert manager._closed is True


def test_async_v0_reports_the_bundled_release_as_its_sdk_version(
    v0_api: tuple[str, list[tuple[str, str, dict[str, object]]]], monkeypatch: pytest.MonkeyPatch
) -> None:
    """The async 0.x client's version lookup is rewritten too (both _sync and
    _async import importlib.metadata.version)."""
    import asyncio

    from daytona.v0._bundle import BUNDLED_VERSION  # type: ignore[import-not-found]

    api_url, seen = v0_api
    HEADERS.clear()

    from daytona import AsyncDaytona, DaytonaConfig

    monkeypatch.setenv("DAYTONA_V0_API_URL", api_url)

    async def main() -> None:
        async with AsyncDaytona(DaytonaConfig(api_key="dtn_test")) as root:
            with pytest.raises(v0.DaytonaError):
                await root.v0.create(v0.CreateSandboxFromSnapshotParams(), timeout=5)

    asyncio.run(main())
    path = next(path for method, path, _ in seen if method == "POST" and path.startswith("/sandbox"))
    assert HEADERS[path]["x-daytona-sdk-version"] == BUNDLED_VERSION


def test_the_dotenv_warning_names_remedies_that_work_under_the_root(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    """v0's dotenv warning must not tell a root user to pass api_url (the root
    rejects it) or set DAYTONA_API_URL (SDK 2.x, .v0 included, never reads it)."""
    import warnings

    from daytona import Daytona, DaytonaConfig

    (tmp_path / ".env").write_text("DAYTONA_API_URL=http://dotenv.invalid\n")
    monkeypatch.chdir(tmp_path)
    monkeypatch.delenv("DAYTONA_API_URL", raising=False)
    monkeypatch.delenv("DAYTONA_V0_API_URL", raising=False)
    with warnings.catch_warnings(record=True) as caught:
        warnings.simplefilter("always")
        with Daytona(DaytonaConfig(api_key="dtn_test")) as root:
            assert root.v0 is not None
    messages = [str(w.message) for w in caught if "ignored" in str(w.message)]
    assert messages, [str(w.message) for w in caught]
    assert "For a custom API URL, stay on SDK 0.x." in messages[0]
    assert "daytona.v0.Daytona" not in messages[0]
    assert "DAYTONA_V0_API_URL" in messages[0]
    assert "pass `api_url` to `DaytonaConfig`" not in messages[0]


def _v0_headers(
    v0_api: tuple[str, list[tuple[str, str, dict[str, object]]]],
    monkeypatch: pytest.MonkeyPatch,
    config: object = None,
) -> dict[str, str]:
    """The headers of the sandbox create `.v0` sends, built from the root `config`."""
    from daytona import Daytona

    api_url, seen = v0_api
    monkeypatch.setenv("DAYTONA_V0_API_URL", api_url)
    HEADERS.clear()
    with Daytona(config) as root, pytest.raises(v0.DaytonaError):  # type: ignore[arg-type]
        root.v0.create(v0.CreateSandboxFromSnapshotParams(), timeout=5)
    path = next(path for method, path, _ in seen if method == "POST" and path.startswith("/sandbox"))
    return HEADERS[path]


def _clear_credentials(monkeypatch: pytest.MonkeyPatch) -> None:
    for name in ("DAYTONA_API_KEY", "DAYTONA_JWT_TOKEN", "DAYTONA_ORGANIZATION_ID"):
        monkeypatch.delenv(name, raising=False)


def test_a_credential_in_the_environment_wins_over_one_in_dotenv(
    v0_api: tuple[str, list[tuple[str, str, dict[str, object]]]],
    tmp_path: Path,
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    (tmp_path / ".env").write_text(
        "DAYTONA_API_KEY=dtn_from_dotenv\nDAYTONA_ORGANIZATION_ID=org-from-dotenv\n"
    )
    monkeypatch.chdir(tmp_path)
    _clear_credentials(monkeypatch)
    monkeypatch.setenv("DAYTONA_JWT_TOKEN", "jwt-from-env")
    monkeypatch.setenv("DAYTONA_ORGANIZATION_ID", "org-from-env")
    headers = _v0_headers(v0_api, monkeypatch)
    assert headers["authorization"] == "Bearer jwt-from-env"
    assert headers["x-daytona-organization-id"] == "org-from-env"


def test_a_credential_in_the_root_configuration_wins_over_environment_and_dotenv(
    v0_api: tuple[str, list[tuple[str, str, dict[str, object]]]],
    tmp_path: Path,
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    from daytona import DaytonaConfig

    (tmp_path / ".env").write_text("DAYTONA_API_KEY=dtn_from_dotenv\n")
    monkeypatch.chdir(tmp_path)
    _clear_credentials(monkeypatch)
    monkeypatch.setenv("DAYTONA_API_KEY", "dtn_from_env")
    monkeypatch.setenv("DAYTONA_JWT_TOKEN", "jwt-from-env")
    headers = _v0_headers(v0_api, monkeypatch, DaytonaConfig(api_key="dtn_from_config"))
    assert headers["authorization"] == "Bearer dtn_from_config"


def test_an_empty_credential_in_the_environment_falls_through_to_dotenv(
    v0_api: tuple[str, list[tuple[str, str, dict[str, object]]]],
    tmp_path: Path,
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    (tmp_path / ".env").write_text("DAYTONA_API_KEY=dtn_from_dotenv\n")
    monkeypatch.chdir(tmp_path)
    _clear_credentials(monkeypatch)
    monkeypatch.setenv("DAYTONA_API_KEY", "")
    monkeypatch.setenv("DAYTONA_JWT_TOKEN", "")
    assert _v0_headers(v0_api, monkeypatch)["authorization"] == "Bearer dtn_from_dotenv"


def test_an_empty_dotenv_local_value_does_not_hide_dotenv(
    v0_api: tuple[str, list[tuple[str, str, dict[str, object]]]],
    tmp_path: Path,
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    (tmp_path / ".env.local").write_text("DAYTONA_API_KEY=\n")
    (tmp_path / ".env").write_text("DAYTONA_API_KEY=dtn_from_dotenv\n")
    monkeypatch.chdir(tmp_path)
    _clear_credentials(monkeypatch)
    assert _v0_headers(v0_api, monkeypatch)["authorization"] == "Bearer dtn_from_dotenv"


def test_a_dotenv_organization_goes_with_a_dotenv_credential(
    v0_api: tuple[str, list[tuple[str, str, dict[str, object]]]],
    tmp_path: Path,
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    (tmp_path / ".env").write_text(
        "DAYTONA_JWT_TOKEN=jwt-from-dotenv\nDAYTONA_ORGANIZATION_ID=org-from-dotenv\n"
    )
    monkeypatch.chdir(tmp_path)
    _clear_credentials(monkeypatch)
    headers = _v0_headers(v0_api, monkeypatch)
    assert headers["authorization"] == "Bearer jwt-from-dotenv"
    assert headers["x-daytona-organization-id"] == "org-from-dotenv"


def test_a_dotenv_organization_is_not_used_with_a_credential_from_the_environment(
    v0_api: tuple[str, list[tuple[str, str, dict[str, object]]]],
    tmp_path: Path,
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    from daytona import Daytona

    api_url, _ = v0_api
    (tmp_path / ".env").write_text("DAYTONA_ORGANIZATION_ID=org-from-dotenv\n")
    monkeypatch.chdir(tmp_path)
    _clear_credentials(monkeypatch)
    monkeypatch.setenv("DAYTONA_JWT_TOKEN", "jwt-from-env")
    monkeypatch.setenv("DAYTONA_V0_API_URL", api_url)
    with (
        Daytona() as root,
        pytest.raises(v0.DaytonaAuthenticationError, match="DAYTONA_ORGANIZATION_ID is required"),
    ):
        _ = root.v0


_OBJECT_STORAGE = [
    ("daytona.v0._sync.object_storage", "ObjectStorage"),
    ("daytona.v0._async.object_storage", "AsyncObjectStorage"),
]


def _object_storage(module: str, name: str, endpoint: str = "https://s3.us-east-1.amazonaws.com") -> object:
    import importlib

    return getattr(importlib.import_module(module), name)(
        endpoint, "explicit-key", "explicit-secret", "explicit-token", "builds", region="us-east-1"
    )


def _store_environment() -> object:
    import importlib

    return importlib.import_module("daytona.v0._utils.environment")


def _patch_store(monkeypatch: pytest.MonkeyPatch, build: object) -> object:
    """Route the bundle's store construction (not its probes) through
    ``build(real_store, **kwargs)``; returns the bundled environment module."""
    environment = _store_environment()
    real = environment.S3Store  # type: ignore[attr-defined]

    def store(*args: object, **kwargs: object) -> object:
        if args:
            return real(*args, **kwargs)
        return build(real, **kwargs)  # type: ignore[operator]

    monkeypatch.setattr(environment, "S3Store", store)
    return environment


def _plain_http(seen_during: list[dict[str, str]]) -> object:
    """A store builder for the local stand-ins, which speak plain HTTP; it
    records the environment the real constructor ran in."""
    import os

    def build(real: object, **kwargs: object) -> object:
        seen_during.append(dict(os.environ))
        options = dict(kwargs.pop("client_options"))  # type: ignore[call-overload]
        return real(**kwargs, client_options={**options, "allow_http": True})  # type: ignore[operator]

    return build


@pytest.mark.parametrize(("module", "name"), _OBJECT_STORAGE)
def test_concurrent_object_storage_builds_keep_the_environment(
    module: str, name: str, monkeypatch: pytest.MonkeyPatch
) -> None:
    """Building v0's object storage from several threads never empties
    os.environ, neither while the builds run nor afterwards, also when a
    setting has to be hidden while the store is built."""
    import os

    monkeypatch.setenv("DAYTONA_BUNDLE_CANARY", "1")
    monkeypatch.setenv("AWS_SERVER_SIDE_ENCRYPTION", "AES256")
    before = dict(os.environ)
    done = threading.Event()
    missing = 0
    errors: list[BaseException] = []

    def watch() -> None:
        nonlocal missing
        while not done.is_set():
            if os.environ.get("DAYTONA_BUNDLE_CANARY") != "1":
                missing += 1

    def build(barrier: threading.Barrier) -> None:
        try:
            barrier.wait()
            for _ in range(25):
                _object_storage(module, name)
        except BaseException as error:
            errors.append(error)

    barrier = threading.Barrier(4)
    watcher = threading.Thread(target=watch)
    builders = [threading.Thread(target=build, args=(barrier,)) for _ in range(4)]
    watcher.start()
    for thread in builders:
        thread.start()
    for thread in builders:
        thread.join()
    done.set()
    watcher.join()
    assert errors == []
    assert missing == 0, f"another thread saw the environment without its variables {missing} times"
    assert dict(os.environ) == before


@pytest.mark.parametrize(("module", "name"), _OBJECT_STORAGE)
def test_object_storage_never_writes_the_environment_for_settings_it_replaces(
    module: str, name: str, monkeypatch: pytest.MonkeyPatch
) -> None:
    """The store settings with a value to pass instead (unsigned requests,
    another S3 endpoint, client options) and the variables the explicit
    arguments override leave os.environ unwritten."""
    import os

    for variable in [v for v in os.environ if v.startswith("AWS_")]:
        monkeypatch.delenv(variable)
    for variable, value in {
        "AWS_ACCESS_KEY_ID": "env-key",
        "AWS_REGION": "eu-west-9",
        "AWS_PROFILE": "env-profile",
        "AWS_SKIP_SIGNATURE": "true",
        "AWS_ENDPOINT_URL_S3": "http://elsewhere",
        "AWS_PROXY_URL": "http://proxy",
        "AWS_USE_FIPS_ENDPOINT": "true",
    }.items():
        monkeypatch.setenv(variable, value)
    _object_storage(module, name)
    writes: list[str] = []
    environ_type = type(os.environ)
    original_set, original_del = environ_type.__setitem__, environ_type.__delitem__

    def record_set(self: object, key: str, value: str) -> None:
        writes.append(f"set {key}")
        original_set(self, key, value)

    def record_del(self: object, key: str) -> None:
        writes.append(f"del {key}")
        original_del(self, key)

    monkeypatch.setattr(environ_type, "__setitem__", record_set)
    monkeypatch.setattr(environ_type, "__delitem__", record_del)
    _object_storage(module, name)
    monkeypatch.undo()
    assert writes == []


_PROXY_VARIABLES = ("HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY")


def _without_proxies(monkeypatch: pytest.MonkeyPatch) -> None:
    for variable in _PROXY_VARIABLES:
        monkeypatch.delenv(variable, raising=False)
        monkeypatch.delenv(variable.lower(), raising=False)


@pytest.fixture
def fake_s3() -> Iterator[tuple[list[str], list[dict[str, str]]]]:
    """Two local stand-ins for the object store endpoint: each records the
    requests it gets, answers HEAD with 404 (no such object) and accepts PUT."""
    servers: list[ThreadingHTTPServer] = []
    urls: list[str] = []
    seen: list[dict[str, str]] = []

    for index in range(2):

        class Handler(BaseHTTPRequestHandler):
            server_index = index

            def _record(self, status: int) -> None:
                length = int(self.headers.get("Content-Length") or 0)
                if length:
                    self.rfile.read(length)
                seen.append(
                    {"server": str(self.server_index), "method": self.command, "path": self.path}
                    | {k.lower(): v for k, v in self.headers.items()}
                )
                self.send_response(status)
                self.send_header("ETag", '"etag"')
                self.send_header("Content-Length", "0")
                self.end_headers()

            def do_HEAD(self) -> None:
                self._record(404)

            def do_PUT(self) -> None:
                self._record(200)

            def log_message(self, *_args: object) -> None:
                pass

        server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        servers.append(server)
        urls.append(f"http://127.0.0.1:{server.server_address[1]}")
    try:
        yield urls, seen
    finally:
        for server in servers:
            server.shutdown()
            server.server_close()


def _exists(storage: object) -> bool:
    import asyncio

    result = storage._file_exists_in_s3("org/hash/context.tar")  # type: ignore[attr-defined]
    if asyncio.iscoroutine(result):
        result = asyncio.run(result)
    return bool(result)


@pytest.mark.parametrize(("module", "name"), _OBJECT_STORAGE)
def test_object_storage_ignores_the_store_settings_of_the_environment(
    module: str,
    name: str,
    monkeypatch: pytest.MonkeyPatch,
    fake_s3: tuple[list[str], list[dict[str, str]]],
) -> None:
    """No AWS_* variable of the environment changes the store: requests go to
    the explicit endpoint, signed with the explicit credentials and region,
    with no encryption, checksum, requester-pays, user agent or content type
    from the environment, and no value that would fail to parse. Only
    server-side encryption, the checksum algorithm and copy-if-not-exists are
    hidden while the store is built; every other variable stays, and all are
    there afterwards."""
    import os

    (endpoint, other), seen = fake_s3
    _without_proxies(monkeypatch)
    for variable in [v for v in os.environ if v.startswith("AWS_")]:
        monkeypatch.delenv(variable)
    visible = {
        # Replaced by the explicit arguments.
        "AWS_ACCESS_KEY_ID": "env-key",
        "AWS_SECRET_ACCESS_KEY": "env-secret",
        "AWS_SESSION_TOKEN": "env-token",
        "AWS_TOKEN": "env-token",
        "AWS_REGION": "eu-west-9",
        "AWS_DEFAULT_REGION": "eu-west-9",
        "AWS_ENDPOINT": other,
        "AWS_ENDPOINT_URL": other,
        "AWS_BUCKET": "env-bucket",
        "AWS_BUCKET_NAME": "env-bucket",
        # Credential discovery, which static credentials skip.
        "AWS_WEB_IDENTITY_TOKEN_FILE": "/nonexistent/token",
        "AWS_ROLE_ARN": "arn:aws:iam::000000000000:role/env",
        "AWS_ROLE_SESSION_NAME": "env",
        "AWS_ENDPOINT_URL_STS": other,
        "AWS_CONTAINER_CREDENTIALS_RELATIVE_URI": "/env",
        "AWS_CONTAINER_CREDENTIALS_FULL_URI": other,
        "AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE": "/nonexistent/token",
        "AWS_METADATA_ENDPOINT": other,
        "AWS_IMDSV1_FALLBACK": "true",
        # Client options, replaced by the explicit ones.
        "AWS_PROXY_URL": other,
        "AWS_USER_AGENT": "env-agent",
        "AWS_DEFAULT_CONTENT_TYPE": "env/type",
        # Read only with server-side encryption, which is hidden.
        "AWS_SSE_KMS_KEY_ID": "env-kms-key",
        "AWS_SSE_BUCKET_KEY_ENABLED": "true",
        # Given their default value explicitly.
        "AWS_SKIP_SIGNATURE": "true",
        "AWS_UNSIGNED_PAYLOAD": "true",
        "AWS_ENDPOINT_URL_S3": other,
        "AWS_VIRTUAL_HOSTED_STYLE_REQUEST": "true",
        "AWS_REQUEST_PAYER": "true",
        "AWS_CONDITIONAL_PUT": "not-a-mode",
        "AWS_DISABLE_BULK_DELETE": "not-a-boolean",
    }
    hidden = {
        "AWS_SERVER_SIDE_ENCRYPTION": "AES256",
        "AWS_CHECKSUM_ALGORITHM": "sha256",
        "AWS_COPY_IF_NOT_EXISTS": "not-a-mode",
    }
    for variable, value in {**visible, **hidden}.items():
        monkeypatch.setenv(variable, value)
    before = dict(os.environ)
    seen_during: list[dict[str, str]] = []
    _patch_store(monkeypatch, _plain_http(seen_during))
    storage = _object_storage(module, name, endpoint)
    assert _exists(storage) is False
    storage.store.put("org/hash/context.tar", b"context")  # type: ignore[attr-defined]
    assert [(r["server"], r["method"], r["path"]) for r in seen] == [
        ("0", "HEAD", "/builds/org/hash/context.tar"),
        ("0", "PUT", "/builds/org/hash/context.tar"),
    ]
    for request in seen:
        authorization = request.get("authorization", "")
        assert authorization.startswith("AWS4-HMAC-SHA256 Credential=explicit-key/"), authorization
        assert "/us-east-1/s3/aws4_request" in authorization
        assert request.get("x-amz-security-token") == "explicit-token"
        assert request.get("x-amz-content-sha256") != "UNSIGNED-PAYLOAD"
        assert request.get("user-agent", "").startswith("object_store/")
        assert not [
            h for h in request if h.startswith(("x-amz-server-side", "x-amz-checksum", "x-amz-request-payer"))
        ]
    assert seen[1].get("content-type") != "env/type"
    (during,) = seen_during
    assert {k: v for k, v in during.items() if k.startswith("AWS_")} == visible
    assert dict(os.environ) == before


def test_the_variables_left_visible_as_not_store_settings_are_unknown_to_the_store() -> None:
    """The object store reads every AWS_* variable that names one of its
    settings; the ones object_store_env() leaves visible as not being settings
    must stay unknown to the installed release."""
    environment = _store_environment()
    samples = [f"{prefix}FUNCTION_NAME" for prefix in environment._NOT_STORE_SETTING_PREFIXES]  # type: ignore[attr-defined]
    for variable in [*sorted(environment._NOT_STORE_SETTINGS), *samples]:  # type: ignore[attr-defined]
        assert not environment._is_store_setting(variable), variable  # type: ignore[attr-defined]


class _ObservedLock:
    """Wraps the bundle's lock and reports a caller that has to wait for it."""

    def __init__(self, inner: threading.Lock) -> None:
        self.inner = inner
        self.waiting = threading.Event()

    def __enter__(self) -> None:
        if not self.inner.acquire(blocking=False):
            self.waiting.set()
            self.inner.acquire()

    def __exit__(self, *_exc: object) -> None:
        self.inner.release()


@pytest.mark.parametrize(("module", "name"), _OBJECT_STORAGE)
def test_a_second_object_store_waits_until_the_first_is_built(
    module: str, name: str, monkeypatch: pytest.MonkeyPatch
) -> None:
    """While one thread builds a store with a setting hidden, another thread's
    build waits for the lock: started meanwhile, it would find nothing to hide
    and could build its store after the first put the setting back."""
    import os
    import time

    monkeypatch.setenv("AWS_SERVER_SIDE_ENCRYPTION", "AES256")
    first_inside, release_first, second_inside = threading.Event(), threading.Event(), threading.Event()
    constructions: list[str | None] = []
    errors: list[BaseException] = []

    def blocking(real: object, **kwargs: object) -> object:
        constructions.append(os.environ.get("AWS_SERVER_SIDE_ENCRYPTION"))
        if len(constructions) == 1:
            first_inside.set()
            release_first.wait(10)
        else:
            second_inside.set()
        return real(**kwargs)  # type: ignore[operator]

    environment = _patch_store(monkeypatch, blocking)
    lock = _ObservedLock(environment._LOCK)  # type: ignore[attr-defined]
    monkeypatch.setattr(environment, "_LOCK", lock)

    def build() -> None:
        try:
            _object_storage(module, name)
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
        waited_for_the_lock, entered_meanwhile = lock.waiting.is_set(), second_inside.is_set()
    finally:
        release_first.set()
        first.join(10)
        second.join(10)
    assert errors == []
    assert (waited_for_the_lock, entered_meanwhile) == (True, False)
    assert constructions == [None, None]
    assert os.environ["AWS_SERVER_SIDE_ENCRYPTION"] == "AES256"


@pytest.mark.parametrize(("module", "name"), _OBJECT_STORAGE)
@pytest.mark.parametrize("proxy_variable", ["HTTP_PROXY", "http_proxy"])
def test_the_build_context_upload_goes_through_the_environment_proxy(
    module: str,
    name: str,
    proxy_variable: str,
    monkeypatch: pytest.MonkeyPatch,
    fake_s3: tuple[list[str], list[dict[str, str]]],
) -> None:
    """The proxy variables stay visible while the store is built, so the
    upload uses the process's proxy, as the 0.x client's API requests do."""
    (endpoint, proxy), seen = fake_s3
    _without_proxies(monkeypatch)
    monkeypatch.setenv(proxy_variable, proxy)
    _patch_store(monkeypatch, _plain_http([]))
    storage = _object_storage(module, name, endpoint)
    assert _exists(storage) is False
    assert [(r["server"], r["path"]) for r in seen] == [("1", f"{endpoint}/builds/org/hash/context.tar")]


def _listener(log: list[tuple[str, str]], tag: str, reply: bytes) -> tuple[socket.socket, int]:
    """A TCP listener that records the first line each connection sends."""
    server = socket.socket()
    server.bind(("127.0.0.1", 0))
    server.listen(16)

    def accept() -> None:
        while True:
            try:
                connection, _ = server.accept()
            except OSError:
                return
            with connection:
                connection.settimeout(5)
                try:
                    first = connection.recv(4096)
                except OSError:
                    first = b""
                log.append((tag, first.split(b"\r\n", 1)[0].decode("latin-1")))
                if reply:
                    connection.sendall(reply)

    threading.Thread(target=accept, daemon=True).start()
    return server, server.getsockname()[1]


@pytest.mark.parametrize(("module", "name"), _OBJECT_STORAGE)
@pytest.mark.parametrize(
    ("proxy_variables", "through_proxy"),
    [
        ({"HTTPS_PROXY": "{proxy}"}, True),
        ({"https_proxy": "{proxy}"}, True),
        ({"ALL_PROXY": "{proxy}"}, True),
        ({"all_proxy": "{proxy}"}, True),
        ({"HTTPS_PROXY": "{proxy}", "NO_PROXY": "127.0.0.1"}, False),
        ({"https_proxy": "{proxy}", "no_proxy": "127.0.0.1"}, False),
        ({"HTTP_PROXY": "{proxy}"}, False),
    ],
    ids=["HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy", "NO_PROXY", "no_proxy", "HTTP_PROXY-only"],
)
def test_an_https_upload_follows_the_environment_proxy_settings(
    module: str,
    name: str,
    proxy_variables: dict[str, str],
    through_proxy: bool,
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    """For an HTTPS storage endpoint the store tunnels through HTTPS_PROXY (or
    ALL_PROXY), connects directly to a NO_PROXY host, and ignores HTTP_PROXY."""
    log: list[tuple[str, str]] = []
    endpoint_server, endpoint_port = _listener(log, "endpoint", b"")
    proxy_server, proxy_port = _listener(log, "proxy", b"HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n")
    _without_proxies(monkeypatch)
    for variable, value in proxy_variables.items():
        monkeypatch.setenv(variable, value.format(proxy=f"http://127.0.0.1:{proxy_port}"))

    def build_without_retries(real: object, **kwargs: object) -> object:
        kwargs["retry_config"] = {"max_retries": 0}
        return real(**kwargs)  # type: ignore[operator]

    _patch_store(monkeypatch, build_without_retries)
    try:
        storage = _object_storage(module, name, f"https://127.0.0.1:{endpoint_port}")
        with pytest.raises(Exception) as raised:
            _exists(storage)
        assert not isinstance(raised.value, FileNotFoundError)
    finally:
        endpoint_server.close()
        proxy_server.close()
    if through_proxy:
        assert log == [("proxy", f"CONNECT 127.0.0.1:{endpoint_port} HTTP/1.1")]
    else:
        assert [tag for tag, _ in log] == ["endpoint"]


@pytest.mark.parametrize(("module", "name"), _OBJECT_STORAGE)
def test_unparsable_store_settings_in_the_environment_change_nothing(
    module: str,
    name: str,
    monkeypatch: pytest.MonkeyPatch,
    fake_s3: tuple[list[str], list[dict[str, str]]],
) -> None:
    """Every S3 setting the store's parser knows, set to a value it cannot
    parse: the store still builds, and the upload's requests reach the
    explicit endpoint signed with the explicit credentials. A setting the
    store read would fail the construction or a request instead."""
    import os

    from test_v0_bundle_environment import S3_SETTINGS

    (endpoint, _), seen = fake_s3
    _without_proxies(monkeypatch)
    for variable in [v for v in os.environ if v.startswith("AWS_")]:
        monkeypatch.delenv(variable)
    for variable in S3_SETTINGS:
        monkeypatch.setenv(variable, "not-a-value!")
    before = dict(os.environ)
    _patch_store(monkeypatch, _plain_http([]))
    storage = _object_storage(module, name, endpoint)
    assert _exists(storage) is False
    storage.store.put("org/hash/context.tar", b"context")  # type: ignore[attr-defined]
    assert [(r["server"], r["method"]) for r in seen] == [("0", "HEAD"), ("0", "PUT")]
    for request in seen:
        assert request.get("authorization", "").startswith("AWS4-HMAC-SHA256 Credential=explicit-key/")
    assert dict(os.environ) == before
