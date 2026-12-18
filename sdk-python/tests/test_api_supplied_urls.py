# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""URLs the API returns are used over https only, and no credentialed request follows a redirect."""

from __future__ import annotations

import asyncio
from typing import cast
from unittest.mock import AsyncMock, MagicMock, patch

import pytest

from daytona._utils.api_supplied_url import (
    REDIRECT_NOT_FOLLOWED_MESSAGE,
    REFUSED_BUILD_LOGS_URL_MESSAGE,
    REFUSED_TOOLBOX_URL_MESSAGE,
    api_supplied_url_allowed,
    build_logs_follow_url,
)
from daytona._utils.stream import process_streaming_response
from daytona.common.errors import DaytonaError
from daytona_api_client import SandboxState

from .conftest import RecordingHttpServer, make_sandbox_dto

API_KEY = "test-key-not-a-secret"
HTTPS_API = "https://app.daytona.example/api"
PUBLIC_HTTP = "http://192.0.2.1/toolbox"


@pytest.mark.parametrize(
    ("url", "api_url", "expected"),
    [
        ("https://proxy.app.daytona.io/toolbox", HTTPS_API, True),
        ("HTTPS://proxy.example/toolbox", HTTPS_API, True),
        ("https://bücher.example/toolbox", HTTPS_API, True),
        ("https://www.bücher.de/p", HTTPS_API, True),
        ("https://sub.例え.jp/p", HTTPS_API, True),
        ("https://storage.пример.рф/p", HTTPS_API, True),
        ("https://例え。jp/p", HTTPS_API, True),
        ("https://例え．jp/p", HTTPS_API, True),
        ("http://www.bücher.de/p", "http://api.internal", True),
        ("https://xn--bcher-kva.example/toolbox", HTTPS_API, True),
        ("http://bücher.example/toolbox", HTTPS_API, False),
        ("http://127.0.0.1:4000/toolbox", HTTPS_API, True),
        ("http://localhost:4000/toolbox", HTTPS_API, True),
        ("http://LOCALHOST/toolbox", HTTPS_API, True),
        ("http://[::1]:4000/toolbox", HTTPS_API, True),
        ("http://192.0.2.1/toolbox", "http://api.internal:3000/api", True),
        ("http://192.0.2.1/toolbox", HTTPS_API, False),
        ("http://192.0.2.1/toolbox", None, False),
        ("http://127.1/toolbox", HTTPS_API, False),
        ("http://localhost.example.com/toolbox", HTTPS_API, False),
        ("http://127.0.0.1@192.0.2.1/toolbox", HTTPS_API, False),
        # A backslash makes URL parsers disagree on the host.
        ("http://127.0.0.2:4000\\@127.0.0.1/toolbox", HTTPS_API, False),
        ("http://evil.example\\@127.0.0.1/toolbox", HTTPS_API, False),
        ("http://evil.example\\@127.0.0.1/toolbox", "http://api.internal", False),
        ("http://127.0.0.1\\@evil.example/toolbox", HTTPS_API, False),
        ("https://evil.example\\@proxy.example/toolbox", HTTPS_API, False),
        ("http://127.0.0.1:4000/tool\\box", HTTPS_API, False),
        ("ws://proxy.example/toolbox", HTTPS_API, False),
        ("ftp://proxy.example/toolbox", HTTPS_API, False),
        (" https://proxy.example/toolbox", HTTPS_API, False),
        ("https://proxy.example/tool\nbox", HTTPS_API, False),
        ("https:///toolbox", HTTPS_API, False),
        ("https://user@/toolbox", HTTPS_API, False),
        ("https://:443/toolbox", HTTPS_API, False),
        ("http:/toolbox", "http://api.internal", False),
        ("https://proxy.example/tool\tbox", HTTPS_API, False),
        ("https://proxy.example/tool\x7fbox", HTTPS_API, False),
        ("https://proxy.example/toolbox ", HTTPS_API, False),
        ("/toolbox", HTTPS_API, False),
        ("", HTTPS_API, False),
    ],
)
def test_api_supplied_url_allowed(url: str, api_url: str | None, expected: bool) -> None:
    assert api_supplied_url_allowed(url, api_url) is expected


def test_build_logs_url_refused_without_naming_it() -> None:
    with pytest.raises(DaytonaError) as error:
        _ = build_logs_follow_url("http://192.0.2.1/logs", HTTPS_API)
    assert str(error.value) == REFUSED_BUILD_LOGS_URL_MESSAGE
    assert "192.0.2.1" not in str(error.value)


def test_build_logs_url_accepted() -> None:
    assert build_logs_follow_url("https://proxy.example/logs", HTTPS_API) == "https://proxy.example/logs?follow=true"
    assert build_logs_follow_url("http://127.0.0.1:9/logs", HTTPS_API) == "http://127.0.0.1:9/logs?follow=true"
    assert build_logs_follow_url("http://192.0.2.1/logs", "http://api.internal") == "http://192.0.2.1/logs?follow=true"


@pytest.fixture
def second_server():
    server = RecordingHttpServer()
    server.start()
    try:
        yield server
    finally:
        server.stop()


def _redirect(server: RecordingHttpServer, location: str) -> None:
    server.status = 302
    server.response_headers = {"Location": location}


def test_build_log_stream_does_not_follow_redirect(
    recording_http_server: RecordingHttpServer, second_server: RecordingHttpServer
) -> None:
    _redirect(recording_http_server, f"{second_server.url}/elsewhere")

    with pytest.raises(DaytonaError, match="redirect"):
        asyncio.run(
            process_streaming_response(
                url=f"{recording_http_server.url}/logs?follow=true",
                headers={"Authorization": f"Bearer {API_KEY}"},
                on_chunk=lambda _chunk: None,
                should_terminate=lambda: True,
            )
        )

    assert len(recording_http_server.requests) == 1
    assert second_server.requests == []


def test_build_log_stream_reads_loopback_url_with_credential(recording_http_server: RecordingHttpServer) -> None:
    recording_http_server.response_body = b"line one\n"
    chunks: list[str] = []

    asyncio.run(
        process_streaming_response(
            url=build_logs_follow_url(f"{recording_http_server.url}/logs", HTTPS_API),
            headers={"Authorization": f"Bearer {API_KEY}"},
            on_chunk=chunks.append,
            should_terminate=lambda: True,
        )
    )

    assert "".join(chunks) == "line one\n"
    [request] = recording_http_server.requests
    assert request.path == "/logs?follow=true"
    assert request.headers["authorization"] == f"Bearer {API_KEY}"


class TestCreateRefusesBuildLogsUrl:
    def test_sync(self, env_with_api_key: None) -> None:
        from daytona import CreateSandboxFromImageParams, Daytona

        daytona = Daytona()
        daytona._sandbox_api.create_sandbox = MagicMock(return_value=make_sandbox_dto(state=SandboxState.PENDING_BUILD))
        daytona._sandbox_api.get_sandbox = MagicMock(
            return_value=make_sandbox_dto(state=SandboxState.BUILDING_SNAPSHOT)
        )
        daytona._sandbox_api.get_build_logs_url = MagicMock(return_value=MagicMock(url="http://192.0.2.1/logs"))

        with (
            patch("daytona._sync.daytona.process_streaming_response") as stream,
            patch("daytona._sync.daytona.time.sleep"),
        ):
            with pytest.raises(
                DaytonaError, match="build logs URL the API returned is not a usable https URL"
            ) as error:
                _ = daytona.create(CreateSandboxFromImageParams(image="python:3.12"), on_snapshot_create_logs=print)
        stream.assert_not_called()
        # Refused before the build wait, naming the sandbox that now exists.
        daytona._sandbox_api.get_sandbox.assert_not_called()
        assert "Sandbox test-sandbox-id was created" in str(error.value)
        assert "192.0.2.1" not in str(error.value)

    async def test_async(self, env_with_api_key: None) -> None:
        from daytona import AsyncDaytona, CreateSandboxFromImageParams

        daytona = AsyncDaytona()
        daytona._sandbox_api.create_sandbox = AsyncMock(return_value=make_sandbox_dto(state=SandboxState.PENDING_BUILD))
        daytona._sandbox_api.get_sandbox = AsyncMock(
            return_value=make_sandbox_dto(state=SandboxState.BUILDING_SNAPSHOT)
        )
        daytona._sandbox_api.get_build_logs_url = AsyncMock(return_value=MagicMock(url="http://192.0.2.1/logs"))

        with (
            patch("daytona._async.daytona.process_streaming_response", new=AsyncMock()) as stream,
            patch("daytona._async.daytona.asyncio.sleep", new=AsyncMock()),
        ):
            with pytest.raises(
                DaytonaError, match="build logs URL the API returned is not a usable https URL"
            ) as error:
                _ = await daytona.create(
                    CreateSandboxFromImageParams(image="python:3.12"), on_snapshot_create_logs=print
                )
        stream.assert_not_called()
        daytona._sandbox_api.get_sandbox.assert_not_called()
        assert "Sandbox test-sandbox-id was created" in str(error.value)
        await daytona.close()


def _sandbox_api(api_url: str = HTTPS_API) -> MagicMock:
    api = MagicMock()
    api.api_client.configuration.host = api_url
    api.get_sandbox_signing_key.return_value = "signing-key"
    return api


def _sync_sandbox(toolbox_proxy_url: str, api_url: str = HTTPS_API):
    from daytona._sync.sandbox import Sandbox
    from daytona_toolbox_api_client import ApiClient, Configuration

    toolbox = ApiClient(Configuration(host=""))
    toolbox.default_headers["Authorization"] = f"Bearer {API_KEY}"
    manager = MagicMock()
    manager.is_event_backed.return_value = False
    return Sandbox(
        make_sandbox_dto(toolbox_proxy_url=toolbox_proxy_url),
        toolbox,
        _sandbox_api(api_url),
        "python",
        subscription_manager=manager,
        http_client=MagicMock(),
    )


def _async_sandbox(toolbox_proxy_url: str, api_url: str = HTTPS_API):
    from daytona._async.sandbox import AsyncSandbox
    from daytona_toolbox_api_client_async import ApiClient, Configuration

    toolbox = ApiClient(Configuration(host=""))
    toolbox.default_headers["Authorization"] = f"Bearer {API_KEY}"
    manager = MagicMock()
    manager.is_event_backed.return_value = False
    api = _sandbox_api(api_url)
    api.get_sandbox_signing_key = AsyncMock(return_value="signing-key")
    return (
        AsyncSandbox(
            make_sandbox_dto(toolbox_proxy_url=toolbox_proxy_url), toolbox, api, "python", subscription_manager=manager
        ),
        toolbox,
    )


def _assert_refused(error: BaseException) -> None:
    message = str(error)
    assert REFUSED_TOOLBOX_URL_MESSAGE in message
    assert "192.0.2.1" not in message
    assert API_KEY not in message


class TestSyncToolboxUrl:
    def test_refuses_plain_http_for_public_host(self) -> None:
        sandbox = _sync_sandbox(PUBLIC_HTTP)
        # The handle and its metadata stay usable.
        assert sandbox.id == "test-sandbox-id"
        for call in (
            lambda: sandbox.fs.list_files("/"),
            lambda: sandbox.process.get_session("session"),
            lambda: sandbox.download_url("/file.txt"),
            lambda: sandbox.nodes[0].fs.list_files("/"),
        ):
            with pytest.raises(DaytonaError) as error:
                _ = call()
            _assert_refused(error.value)
        # Refused before the signing key is requested.
        cast(
            MagicMock, sandbox._sandbox_api.get_sandbox_signing_key
        ).assert_not_called()  # pyright: ignore[reportPrivateUsage]

    def test_sends_to_loopback_with_credential(self, recording_http_server: RecordingHttpServer) -> None:
        recording_http_server.response_body = b"[]"
        sandbox = _sync_sandbox(f"{recording_http_server.url}/toolbox")

        assert sandbox.fs.list_files("/") == []

        [request] = recording_http_server.requests
        assert request.path.startswith("/toolbox/test-sandbox-id/files")
        assert request.headers["authorization"] == f"Bearer {API_KEY}"

    def test_https_and_http_api_are_accepted(self) -> None:
        assert _sync_sandbox("https://proxy.example/toolbox").download_url("/f").startswith("https://proxy.example/")
        assert _sync_sandbox(PUBLIC_HTTP, "http://api.internal/api").download_url("/f").startswith(PUBLIC_HTTP)

    def test_refuses_url_changed_to_plain_http_on_refresh(self, recording_http_server: RecordingHttpServer) -> None:
        recording_http_server.response_body = b"[]"
        sandbox = _sync_sandbox(f"{recording_http_server.url}/toolbox")
        _ = sandbox.fs.list_files("/")

        sandbox._Sandbox__process_sandbox_dto(
            make_sandbox_dto(toolbox_proxy_url=PUBLIC_HTTP)
        )  # pyright: ignore[reportAttributeAccessIssue]

        with pytest.raises(DaytonaError) as error:
            _ = sandbox.fs.list_files("/")
        _assert_refused(error.value)
        assert len(recording_http_server.requests) == 1

    def test_does_not_follow_redirect(
        self, recording_http_server: RecordingHttpServer, second_server: RecordingHttpServer
    ) -> None:
        second_server.response_body = b"[]"
        _redirect(recording_http_server, f"{second_server.url}/elsewhere")

        with pytest.raises(DaytonaError):
            _ = _sync_sandbox(f"{recording_http_server.url}/toolbox").fs.list_files("/")

        assert len(recording_http_server.requests) == 1
        assert second_server.requests == []


BACKSLASH_TOOLBOX = "http://192.0.2.1\\@127.0.0.1:4000/toolbox"


def test_sync_refuses_a_backslash_toolbox_url() -> None:
    sandbox = _sync_sandbox(BACKSLASH_TOOLBOX)
    for call in (lambda: sandbox.fs.list_files("/"), lambda: sandbox.download_url("/file.txt")):
        with pytest.raises(DaytonaError) as error:
            _ = call()
        _assert_refused(error.value)


async def test_async_refuses_a_backslash_toolbox_url() -> None:
    sandbox, toolbox = _async_sandbox(BACKSLASH_TOOLBOX)
    try:
        for call in (lambda: sandbox.fs.list_files("/"), lambda: sandbox.download_url("/file.txt")):
            with pytest.raises(DaytonaError) as error:
                _ = await call()
            _assert_refused(error.value)
    finally:
        await toolbox.close()


def test_build_logs_url_with_a_backslash_is_refused() -> None:
    with pytest.raises(DaytonaError, match="build logs URL"):
        _ = build_logs_follow_url("http://192.0.2.1\\@127.0.0.1:4000/logs", HTTPS_API)


class TestAsyncToolboxUrl:
    async def test_refuses_plain_http_for_public_host(self) -> None:
        sandbox, toolbox = _async_sandbox(PUBLIC_HTTP)
        try:
            assert sandbox.id == "test-sandbox-id"
            for call in (
                lambda: sandbox.fs.list_files("/"),
                lambda: sandbox.process.get_session("session"),
                lambda: sandbox.download_url("/file.txt"),
            ):
                with pytest.raises(DaytonaError) as error:
                    _ = await call()
                _assert_refused(error.value)
            cast(
                AsyncMock, sandbox._sandbox_api.get_sandbox_signing_key
            ).assert_not_awaited()  # pyright: ignore[reportPrivateUsage]
        finally:
            await toolbox.close()

    async def test_sends_to_loopback_with_credential(self, recording_http_server: RecordingHttpServer) -> None:
        recording_http_server.response_body = b"[]"
        sandbox, toolbox = _async_sandbox(f"{recording_http_server.url}/toolbox")
        try:
            assert await sandbox.fs.list_files("/") == []
        finally:
            await toolbox.close()

        [request] = recording_http_server.requests
        assert request.path.startswith("/toolbox/test-sandbox-id/files")
        assert request.headers["authorization"] == f"Bearer {API_KEY}"

    async def test_https_and_http_api_are_accepted(self) -> None:
        for url, api_url in (("https://proxy.example/toolbox", HTTPS_API), (PUBLIC_HTTP, "http://api.internal/api")):
            sandbox, toolbox = _async_sandbox(url, api_url)
            try:
                assert (await sandbox.download_url("/f")).startswith(url)
            finally:
                await toolbox.close()

    async def test_does_not_follow_redirect(
        self, recording_http_server: RecordingHttpServer, second_server: RecordingHttpServer
    ) -> None:
        second_server.response_body = b"[]"
        _redirect(recording_http_server, f"{second_server.url}/elsewhere")
        sandbox, toolbox = _async_sandbox(f"{recording_http_server.url}/toolbox")
        try:
            with pytest.raises(DaytonaError):
                _ = await sandbox.fs.list_files("/")
        finally:
            await toolbox.close()

        assert len(recording_http_server.requests) == 1
        assert second_server.requests == []


class TestApiRequestsFollowNoRedirect:
    def test_sync(self, recording_http_server: RecordingHttpServer, second_server: RecordingHttpServer) -> None:
        from daytona import Daytona, DaytonaConfig

        _redirect(recording_http_server, f"{second_server.url}/elsewhere")
        daytona = Daytona(DaytonaConfig(api_key=API_KEY, api_url=f"{recording_http_server.url}/api", target="us"))

        with pytest.raises(DaytonaError):
            _ = daytona.get("sb-1")

        assert len(recording_http_server.requests) == 1
        assert recording_http_server.requests[0].headers["authorization"] == f"Bearer {API_KEY}"
        assert second_server.requests == []

    async def test_async(self, recording_http_server: RecordingHttpServer, second_server: RecordingHttpServer) -> None:
        from daytona import AsyncDaytona, DaytonaConfig

        _redirect(recording_http_server, f"{second_server.url}/elsewhere")
        daytona = AsyncDaytona(DaytonaConfig(api_key=API_KEY, api_url=f"{recording_http_server.url}/api", target="us"))
        try:
            with pytest.raises(DaytonaError):
                _ = await daytona.get("sb-1")
        finally:
            await daytona.close()

        assert len(recording_http_server.requests) == 1
        assert second_server.requests == []


def _connect_and_close(url: str, options: dict[str, object]) -> None:
    import websocket

    try:
        websocket.create_connection(url, timeout=5, **options).close()
    except websocket.WebSocketException:
        pass


class TestEventSocketsFollowNoRedirect:
    def test_sync_client_option_stops_at_a_handshake_redirect(
        self, recording_http_server: RecordingHttpServer, second_server: RecordingHttpServer
    ) -> None:
        _redirect(recording_http_server, f"{second_server.url.replace('http', 'ws')}/socket.io/")
        url = f"{recording_http_server.url.replace('http', 'ws')}/socket.io/"

        # What python-engineio hands websocket-client from the dispatcher's options: it stops at the redirect.
        _connect_and_close(url, {"redirect_limit": 0})
        assert len(recording_http_server.requests) == 1
        assert second_server.requests == []

        # Without the option the handshake goes on to the redirect's target.
        _connect_and_close(url, {})
        assert len(second_server.requests) == 1

    def test_sync_dispatcher_passes_the_options(self, monkeypatch: pytest.MonkeyPatch) -> None:
        from daytona.internal import event_dispatcher

        built: list[dict[str, object]] = []

        class Recorder:
            def __init__(self, **kwargs: object) -> None:
                built.append(kwargs)
                raise RuntimeError("stop after construction")

        monkeypatch.setattr(event_dispatcher.socketio, "Client", Recorder)
        dispatcher = event_dispatcher.SyncEventDispatcher("https://api.example/api", API_KEY)
        with pytest.raises(RuntimeError, match="stop after construction"):
            dispatcher.connect(timeout=1)

        assert built[0]["websocket_extra_options"] == {"redirect_limit": 0}
        # The installed python-engineio takes the option and hands it to websocket-client.
        monkeypatch.undo()
        client = event_dispatcher.socketio.Client(**built[0])
        assert client.eio.websocket_extra_options == {"redirect_limit": 0}

    async def test_async_sessions_refuse_a_handshake_redirect(
        self, recording_http_server: RecordingHttpServer, second_server: RecordingHttpServer
    ) -> None:
        import aiohttp

        from daytona.internal.http_client import refuse_redirects_trace_config

        _redirect(recording_http_server, f"{second_server.url}/socket.io/")

        async with aiohttp.ClientSession(trace_configs=[refuse_redirects_trace_config()]) as session:
            with pytest.raises(DaytonaError, match=REDIRECT_NOT_FOLLOWED_MESSAGE):
                _ = await session.ws_connect(f"{recording_http_server.url}/socket.io/")

        assert len(recording_http_server.requests) == 1
        assert second_server.requests == []
