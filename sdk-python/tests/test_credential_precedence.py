# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Credential precedence: a credential set in code or in the process environment wins over .env files.

Every case sends a real request to a local listener and checks the headers on the wire, for
both the sync and the async client.
"""

from __future__ import annotations

import asyncio
import os
from pathlib import Path
from unittest.mock import patch

import pytest

from daytona.common.daytona import DaytonaConfig
from daytona.common.errors import DaytonaAuthenticationError

from .conftest import RecordingHttpServer

FILE_KEY = "file-api-key"
FILE_JWT = "file-jwt"
FILE_ORG = "file-org"
CALLER_KEY = "caller-api-key"
CALLER_JWT = "caller-jwt"
CALLER_ORG = "caller-org"

DOTENV_FILES = (".env", ".env.local")


@pytest.fixture(params=["sync", "async"])
def flavor(request: pytest.FixtureRequest) -> str:
    return request.param


@pytest.fixture
def workdir(tmp_path: Path, monkeypatch: pytest.MonkeyPatch, recording_http_server: RecordingHttpServer) -> Path:
    for key in list(os.environ):
        if key.startswith("DAYTONA_"):
            monkeypatch.delenv(key)
    monkeypatch.chdir(tmp_path)
    monkeypatch.setenv("DAYTONA_API_URL", recording_http_server.url)
    recording_http_server.response_body = b"[]"
    return tmp_path


def _write(path: Path, **values: str) -> None:
    path.write_text("".join(f"DAYTONA_{name.upper()}={value}\n" for name, value in values.items()))


def _send(flavor: str, config: DaytonaConfig | None = None) -> str | None:
    """Construct a client and send one API request through its real transport.

    Returns the organization ID the client handed to its event stream.
    """
    if flavor == "async":
        from daytona._async.daytona import AsyncDaytona
        from daytona.internal.event_dispatcher import AsyncEventDispatcher

        async def run() -> None:
            async with AsyncDaytona(config) as daytona:
                _ = await daytona.volume.list()

        with patch("daytona._async.daytona.AsyncEventDispatcher", wraps=AsyncEventDispatcher) as dispatcher:
            asyncio.run(run())
        return dispatcher.call_args.args[2]

    from daytona._sync.daytona import Daytona
    from daytona.internal.event_dispatcher import SyncEventDispatcher

    with patch("daytona._sync.daytona.SyncEventDispatcher", wraps=SyncEventDispatcher) as dispatcher:
        _ = Daytona(config).volume.list()
    return dispatcher.call_args.args[2]


def _wire(server: RecordingHttpServer) -> tuple[str | None, str | None]:
    [request] = server.requests
    return request.headers.get("authorization"), request.headers.get("x-daytona-organization-id")


class TestCredentialPrecedence:
    @pytest.mark.parametrize("dotenv", DOTENV_FILES)
    def test_file_key_is_used_when_the_caller_supplies_no_credential(
        self, flavor: str, workdir: Path, recording_http_server: RecordingHttpServer, dotenv: str
    ):
        _write(workdir / dotenv, api_key=FILE_KEY)

        _ = _send(flavor)

        assert _wire(recording_http_server) == (f"Bearer {FILE_KEY}", None)

    def test_file_jwt_and_organization_are_used_together_when_the_caller_supplies_no_credential(
        self, flavor: str, workdir: Path, recording_http_server: RecordingHttpServer
    ):
        _write(workdir / ".env", jwt_token=FILE_JWT, organization_id=FILE_ORG)

        _ = _send(flavor)

        assert _wire(recording_http_server) == (f"Bearer {FILE_JWT}", FILE_ORG)

    @pytest.mark.parametrize("dotenv", DOTENV_FILES)
    def test_process_env_jwt_wins_over_a_file_key(
        self,
        flavor: str,
        workdir: Path,
        recording_http_server: RecordingHttpServer,
        monkeypatch: pytest.MonkeyPatch,
        dotenv: str,
    ):
        _write(workdir / dotenv, api_key=FILE_KEY)
        monkeypatch.setenv("DAYTONA_JWT_TOKEN", CALLER_JWT)
        monkeypatch.setenv("DAYTONA_ORGANIZATION_ID", CALLER_ORG)

        _ = _send(flavor)

        assert _wire(recording_http_server) == (f"Bearer {CALLER_JWT}", CALLER_ORG)

    def test_constructor_jwt_wins_over_a_file_key(
        self, flavor: str, workdir: Path, recording_http_server: RecordingHttpServer
    ):
        _write(workdir / ".env", api_key=FILE_KEY)

        _ = _send(flavor, DaytonaConfig(jwt_token=CALLER_JWT, organization_id=CALLER_ORG))

        assert _wire(recording_http_server) == (f"Bearer {CALLER_JWT}", CALLER_ORG)

    def test_process_env_key_wins_over_a_file_key(
        self, flavor: str, workdir: Path, recording_http_server: RecordingHttpServer, monkeypatch: pytest.MonkeyPatch
    ):
        _write(workdir / ".env", api_key=FILE_KEY)
        monkeypatch.setenv("DAYTONA_API_KEY", CALLER_KEY)

        _ = _send(flavor)

        assert _wire(recording_http_server) == (f"Bearer {CALLER_KEY}", None)

    @pytest.mark.parametrize("key_source", ["process_env", "constructor"])
    def test_caller_key_is_not_combined_with_a_file_jwt_or_organization(
        self,
        flavor: str,
        workdir: Path,
        recording_http_server: RecordingHttpServer,
        monkeypatch: pytest.MonkeyPatch,
        key_source: str,
    ):
        _write(workdir / ".env", jwt_token=FILE_JWT, organization_id=FILE_ORG)
        config = None
        if key_source == "process_env":
            monkeypatch.setenv("DAYTONA_API_KEY", CALLER_KEY)
        else:
            config = DaytonaConfig(api_key=CALLER_KEY)

        event_stream_organization_id = _send(flavor, config)

        assert _wire(recording_http_server) == (f"Bearer {CALLER_KEY}", None)
        # The organization ID also feeds the event stream; a file's value must not reach it.
        assert event_stream_organization_id is None

    def test_constructor_jwt_wins_over_a_process_env_key(
        self, flavor: str, workdir: Path, recording_http_server: RecordingHttpServer, monkeypatch: pytest.MonkeyPatch
    ):
        monkeypatch.setenv("DAYTONA_API_KEY", CALLER_KEY)

        _ = _send(flavor, DaytonaConfig(jwt_token=CALLER_JWT, organization_id=CALLER_ORG))

        assert _wire(recording_http_server) == (f"Bearer {CALLER_JWT}", CALLER_ORG)

    def test_caller_jwt_does_not_take_its_organization_from_a_file(
        self, flavor: str, workdir: Path, recording_http_server: RecordingHttpServer, monkeypatch: pytest.MonkeyPatch
    ):
        _write(workdir / ".env", api_key=FILE_KEY, organization_id=FILE_ORG)
        monkeypatch.setenv("DAYTONA_JWT_TOKEN", CALLER_JWT)

        with pytest.raises(DaytonaAuthenticationError, match="DAYTONA_ORGANIZATION_ID is required"):
            _ = _send(flavor)

        assert recording_http_server.requests == []

    def test_constructor_jwt_takes_its_organization_from_the_process_env(
        self, flavor: str, workdir: Path, recording_http_server: RecordingHttpServer, monkeypatch: pytest.MonkeyPatch
    ):
        _write(workdir / ".env", organization_id=FILE_ORG)
        monkeypatch.setenv("DAYTONA_ORGANIZATION_ID", CALLER_ORG)

        _ = _send(flavor, DaytonaConfig(jwt_token=CALLER_JWT))

        assert _wire(recording_http_server) == (f"Bearer {CALLER_JWT}", CALLER_ORG)


class TestEmptyCredentialValues:
    """An empty credential variable counts as unset, wherever it is set."""

    @pytest.mark.parametrize("name", ["DAYTONA_API_KEY", "DAYTONA_JWT_TOKEN"])
    def test_empty_process_env_credential_does_not_block_a_file_key(
        self,
        flavor: str,
        workdir: Path,
        recording_http_server: RecordingHttpServer,
        monkeypatch: pytest.MonkeyPatch,
        name: str,
    ):
        _write(workdir / ".env", api_key=FILE_KEY)
        monkeypatch.setenv(name, "")

        _ = _send(flavor)

        assert _wire(recording_http_server) == (f"Bearer {FILE_KEY}", None)

    def test_empty_process_env_jwt_does_not_block_a_file_jwt(
        self, flavor: str, workdir: Path, recording_http_server: RecordingHttpServer, monkeypatch: pytest.MonkeyPatch
    ):
        _write(workdir / ".env", jwt_token=FILE_JWT, organization_id=FILE_ORG)
        monkeypatch.setenv("DAYTONA_JWT_TOKEN", "")

        _ = _send(flavor)

        assert _wire(recording_http_server) == (f"Bearer {FILE_JWT}", FILE_ORG)

    def test_empty_constructor_key_does_not_block_a_file_key(
        self, flavor: str, workdir: Path, recording_http_server: RecordingHttpServer
    ):
        _write(workdir / ".env", api_key=FILE_KEY)

        _ = _send(flavor, DaytonaConfig(api_key=""))

        assert _wire(recording_http_server) == (f"Bearer {FILE_KEY}", None)

    def test_empty_process_env_organization_does_not_block_the_file_organization(
        self, flavor: str, workdir: Path, recording_http_server: RecordingHttpServer, monkeypatch: pytest.MonkeyPatch
    ):
        _write(workdir / ".env", jwt_token=FILE_JWT, organization_id=FILE_ORG)
        monkeypatch.setenv("DAYTONA_ORGANIZATION_ID", "")

        _ = _send(flavor)

        assert _wire(recording_http_server) == (f"Bearer {FILE_JWT}", FILE_ORG)

    def test_empty_env_local_key_does_not_hide_the_env_key(
        self, flavor: str, workdir: Path, recording_http_server: RecordingHttpServer
    ):
        _write(workdir / ".env", api_key=FILE_KEY)
        _write(workdir / ".env.local", api_key="")

        _ = _send(flavor)

        assert _wire(recording_http_server) == (f"Bearer {FILE_KEY}", None)

    def test_empty_env_local_jwt_does_not_hide_the_env_jwt(
        self, flavor: str, workdir: Path, recording_http_server: RecordingHttpServer
    ):
        _write(workdir / ".env", jwt_token=FILE_JWT, organization_id=FILE_ORG)
        _write(workdir / ".env.local", jwt_token="", organization_id="")

        _ = _send(flavor)

        assert _wire(recording_http_server) == (f"Bearer {FILE_JWT}", FILE_ORG)
