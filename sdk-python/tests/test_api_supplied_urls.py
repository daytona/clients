# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""URLs the API returns (the toolbox proxy URL, the pre-signed file and MCP
URLs built on it, build-context part URLs) are used over https only, with
plain http for a loopback host or under a plain http API URL. Same cases as the
TypeScript and Go twins."""

from __future__ import annotations

import httpx
import pytest
import respx
from _handles import lazy_sandbox
from test_core import _sandbox_detail_payload

from daytona import AsyncDaytona, Daytona, DaytonaConfig
from daytona.v2._context_upload import upload_build_context
from daytona.v2._core import api_supplied_url_allowed
from daytona.v2._transport import AsyncTransport
from daytona.v2.errors import BadRequestError

_HTTPS_API = "https://api.invalid"
_PUBLIC = "192.0.2.1"
_KEY = "test-" + "api-key"
_SIGNATURE = "sig-" + "value"


@pytest.mark.parametrize(
    ("url", "api_url", "allowed"),
    [
        (f"https://{_PUBLIC}/proxy", _HTTPS_API, True),
        ("https://storage.invalid:8443/part?sig=1", _HTTPS_API, True),
        (f"http://{_PUBLIC}/proxy", _HTTPS_API, False),
        (f"HTTP://{_PUBLIC}/proxy", _HTTPS_API, False),
        ("http://127.0.0.1:8080/proxy", _HTTPS_API, True),
        ("http://localhost/proxy", _HTTPS_API, True),
        ("http://LOCALHOST:1/proxy", _HTTPS_API, True),
        ("http://[::1]:9/proxy", _HTTPS_API, True),
        (f"http://127.0.0.1@{_PUBLIC}/proxy", _HTTPS_API, False),
        ("http://localhost.invalid/proxy", _HTTPS_API, False),
        (f"http://{_PUBLIC}/proxy", "http://api.internal:3000", True),
        (f"ftp://{_PUBLIC}/proxy", "http://api.internal", False),
        ("ws://127.0.0.1/proxy", _HTTPS_API, False),
        # Checked exactly as given: surrounding spaces, control characters and
        # a missing host are refused, whatever the scheme.
        ("https://storage.invalid/part ", _HTTPS_API, False),
        (" https://storage.invalid/part", _HTTPS_API, False),
        ("https://storage.invalid/part\t", _HTTPS_API, False),
        ("\thttps://storage.invalid/part", _HTTPS_API, False),
        ("https://storage.invalid/pa\nrt", _HTTPS_API, False),
        ("https://storage.invalid/part\x7f", _HTTPS_API, False),
        ("https://", _HTTPS_API, False),
        ("https:///part", _HTTPS_API, False),
        ("http:/part", "http://api.internal", False),
        ("https://user@/part", _HTTPS_API, False),
        ("https://:443/part", _HTTPS_API, False),
        # A backslash anywhere: URL parsers disagree on the host of such a URL.
        ("http://127.0.0.2:4000\\@127.0.0.1/proxy", _HTTPS_API, False),
        ("http://evil.invalid\\@127.0.0.1/proxy", _HTTPS_API, False),
        ("http://evil.invalid\\@127.0.0.1/proxy", "http://api.internal", False),
        (f"http://127.0.0.1\\@{_PUBLIC}/proxy", _HTTPS_API, False),
        ("https://evil.invalid\\@storage.invalid/part", _HTTPS_API, False),
        ("http://127.0.0.1:4000/pro\\xy", _HTTPS_API, False),
        ("https://storage.invalid/part?sig=a\\b", _HTTPS_API, False),
    ],
)
def test_api_supplied_url_rule(url: str, api_url: str, allowed: bool) -> None:
    assert api_supplied_url_allowed(url, api_url) is allowed


@pytest.mark.parametrize(
    ("url", "allowed"),
    [
        # httpx, which sends the request, must read the host urllib.parse read.
        # Only Python has two parsers to hold together, so these cases are not
        # in the TypeScript and Go tables.
        ("https://storage\u3002invalid/part", False),
        ("https://storage\uff0einvalid/part", False),
        ("https://storage<x.invalid/part", False),
        # The same host in its IDNA form, or with other letter case, agrees.
        ("https://b\u00fccher.invalid/part", True),
        ("https://xn--bcher-kva.invalid/part", True),
        ("https://XN--BCHER-KVA.invalid/part", True),
        ("http://[::1]:9/proxy", True),
        ("https://[::FFFF:7F00:1]:9/proxy", True),
    ],
)
def test_api_supplied_url_host_must_be_the_host_httpx_sends_to(url: str, allowed: bool) -> None:
    assert api_supplied_url_allowed(url, _HTTPS_API) is allowed


def _detail(toolbox_proxy_url: str) -> dict[str, object]:
    return _sandbox_detail_payload("sbx", "running", toolbox_proxy_url=toolbox_proxy_url)


def _mock_sign_and_mint() -> tuple[respx.Route, respx.Route]:
    sign = respx.post(f"{_HTTPS_API}/sandboxes/sbx/files/sign").respond(
        200, json={"signature": _SIGNATURE, "expires_at": "2030-01-01T00:00:00Z"}
    )
    mint = respx.post(f"{_HTTPS_API}/sandboxes/sbx/access-token").respond(
        200,
        json={
            "access_token": "test-" + "sandbox-token",
            "token_type": "Bearer",
            "expires_at": "2030-01-01T00:00:00Z",
            "operations": ["toolbox:exec", "toolbox:fs"],
            "ports": [],
        },
    )
    return sign, mint


# The refusal messages, written out: the TypeScript and Go tests hold the same text.
_TOOLBOX_REFUSAL = (
    "the toolbox URL the API returned for this sandbox is not a usable https URL; plain http is "
    "accepted only for a loopback host or when the client's API URL uses http"
)
_PART_REFUSAL = (
    "build context upload response has a part URL that is not a usable https URL; plain http is "
    "accepted only for a loopback host or when the client's API URL uses http"
)


def _assert_refusal(error: BaseException, message: str = _TOOLBOX_REFUSAL) -> None:
    assert isinstance(error, BadRequestError)
    assert error.status_code == 400 and error.code == "BAD_REQUEST" and error.source == "SDK"
    assert str(error) == message
    assert _PUBLIC not in str(error) and _KEY not in str(error)


@pytest.mark.anyio
async def test_plain_http_toolbox_url_from_an_https_api_is_refused_before_any_request(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # Given an https API that returns a plain http toolbox URL for a public host.
    monkeypatch.setenv("DAYTONA_V2_API_URL", _HTTPS_API)
    with respx.mock(assert_all_called=False) as router:
        router.get(f"{_HTTPS_API}/sandboxes/sbx").respond(200, json=_detail(f"http://{_PUBLIC}/proxy"))
        sign, mint = _mock_sign_and_mint()
        public = router.route(host=_PUBLIC).respond(200, json={})
        async with AsyncDaytona(DaytonaConfig(api_key=_KEY)) as client:
            # When the handle is read and its toolbox, signed URLs and MCP endpoint are used.
            sandbox = await client.v2.get("sbx")
            failures: list[BaseException] = []
            for call in (
                lambda: sandbox.fs.read_text("/a"),
                lambda: sandbox.fs.presigned_download_url("/a"),
                lambda: sandbox.mcp.endpoint(),
            ):
                with pytest.raises(BadRequestError) as caught:
                    await call()
                failures.append(caught.value)

        # Then each is refused naming neither the URL nor a credential, the
        # handle's metadata stays readable, and nothing reached the toolbox host,
        # the signing route or the token mint.
        for failure in failures:
            _assert_refusal(failure)
        assert sandbox.id == "sbx" and sandbox.state == "started"
        assert public.call_count == 0 and sign.call_count == 0 and mint.call_count == 0


@pytest.mark.anyio
@pytest.mark.parametrize("path", ["fork", "refresh"])
async def test_plain_http_toolbox_url_adopted_by_a_handle_is_refused_before_any_request(
    monkeypatch: pytest.MonkeyPatch, path: str
) -> None:
    # Given an https API whose fork response, or whose read of a handle built
    # from an id alone, names a plain http toolbox URL for a public host.
    monkeypatch.setenv("DAYTONA_V2_API_URL", _HTTPS_API)
    with respx.mock(assert_all_called=False) as router:
        router.post(f"{_HTTPS_API}/sandboxes/src/fork").respond(
            202, json={"id": "sbx", "status": "creating", "toolbox_proxy_url": f"http://{_PUBLIC}/proxy"}
        )
        router.get(f"{_HTTPS_API}/sandboxes/sbx").respond(200, json=_detail(f"http://{_PUBLIC}/proxy"))
        sign, mint = _mock_sign_and_mint()
        public = router.route(host=_PUBLIC).respond(200, json={})
        async with AsyncDaytona(DaytonaConfig(api_key=_KEY)) as client:
            if path == "fork":
                sandbox = await lazy_sandbox(client.v2, "src").fork(wait_seconds=0)
            else:
                sandbox = lazy_sandbox(client.v2, "sbx")
                await sandbox.refresh_data()
            # When the toolbox, a signed URL and the MCP endpoint are used.
            failures: list[BaseException] = []
            for call in (
                lambda: sandbox.fs.read_text("/a"),
                lambda: sandbox.fs.presigned_download_url("/a"),
                lambda: sandbox.mcp.endpoint(),
            ):
                with pytest.raises(BadRequestError) as caught:
                    await call()
                failures.append(caught.value)

        # Then each is refused and nothing reached the toolbox host, the
        # signing route or the token mint.
        for failure in failures:
            _assert_refusal(failure)
        assert sandbox.id == "sbx"
        assert public.call_count == 0 and sign.call_count == 0 and mint.call_count == 0


_BACKSLASH_TOOLBOX = f"http://{_PUBLIC}:4000\\@127.0.0.1:4000/proxy"


@pytest.mark.anyio
async def test_toolbox_url_with_a_backslash_is_refused_before_any_request(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # Given an https API whose toolbox URL holds a backslash before a loopback
    # host, which another URL parser reads as a public host.
    monkeypatch.setenv("DAYTONA_V2_API_URL", _HTTPS_API)
    with respx.mock(assert_all_called=False) as router:
        router.get(f"{_HTTPS_API}/sandboxes/sbx").respond(200, json=_detail(_BACKSLASH_TOOLBOX))
        sign, mint = _mock_sign_and_mint()
        loopback = router.route(host="127.0.0.1").respond(200, json=[])
        public = router.route(host=_PUBLIC).respond(200, json=[])
        async with AsyncDaytona(DaytonaConfig(api_key=_KEY)) as client:
            sandbox = await client.v2.get("sbx")
            failures: list[BaseException] = []
            for call in (lambda: sandbox.fs.read_text("/a"), lambda: sandbox.fs.presigned_download_url("/a")):
                with pytest.raises(BadRequestError) as caught:
                    await call()
                failures.append(caught.value)

    # Then each use is refused and nothing was sent anywhere but the API.
    for failure in failures:
        assert isinstance(failure, BadRequestError)
        assert str(failure) == _TOOLBOX_REFUSAL
    assert loopback.call_count == 0 and public.call_count == 0
    assert sign.call_count == 0 and mint.call_count == 0


def test_toolbox_url_with_a_backslash_is_refused_by_the_sync_client(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("DAYTONA_V2_API_URL", _HTTPS_API)
    with respx.mock(assert_all_called=False) as router:
        router.get(f"{_HTTPS_API}/sandboxes/sbx").respond(200, json=_detail(_BACKSLASH_TOOLBOX))
        loopback = router.route(host="127.0.0.1").respond(200, json=[])
        with Daytona(DaytonaConfig(api_key=_KEY)) as client:
            sandbox = client.v2.get("sbx")
            with pytest.raises(BadRequestError) as caught:
                sandbox.fs.read_text("/a")
    assert str(caught.value) == _TOOLBOX_REFUSAL
    assert loopback.call_count == 0


def test_plain_http_toolbox_url_is_refused_by_the_sync_client(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("DAYTONA_V2_API_URL", _HTTPS_API)
    with respx.mock(assert_all_called=False) as router:
        router.get(f"{_HTTPS_API}/sandboxes/sbx").respond(200, json=_detail(f"http://{_PUBLIC}/proxy"))
        public = router.route(host=_PUBLIC).respond(200, json={})
        with Daytona(DaytonaConfig(api_key=_KEY)) as client:
            sandbox = client.v2.get("sbx")
            with pytest.raises(BadRequestError) as caught:
                sandbox.fs.read_text("/a")
        _assert_refusal(caught.value)
        assert public.call_count == 0


@pytest.mark.anyio
@pytest.mark.parametrize(
    ("api_url", "toolbox_proxy_url", "toolbox_url", "link"),
    [
        (_HTTPS_API, f"https://{_PUBLIC}/proxy", None, f"https://{_PUBLIC}/proxy/sbx/files/download"),
        (_HTTPS_API, "http://127.0.0.1:9/proxy", None, "http://127.0.0.1:9/proxy/sbx/files/download"),
        ("http://api.invalid", f"http://{_PUBLIC}/proxy", None, f"http://{_PUBLIC}/proxy/sbx/files/download"),
        # A caller's own toolbox_url is used as given.
        (
            _HTTPS_API,
            f"https://{_PUBLIC}/proxy",
            f"http://{_PUBLIC}/sandboxes/sbx",
            f"http://{_PUBLIC}/sandboxes/sbx/files/download",
        ),
    ],
)
async def test_accepted_toolbox_urls_sign_links(
    monkeypatch: pytest.MonkeyPatch, api_url: str, toolbox_proxy_url: str, toolbox_url: str | None, link: str
) -> None:
    monkeypatch.setenv("DAYTONA_V2_API_URL", api_url)
    with respx.mock(assert_all_called=False) as router:
        router.get(f"{api_url}/sandboxes/sbx").respond(200, json=_detail(toolbox_proxy_url))
        sign = router.post(f"{api_url}/sandboxes/sbx/files/sign").respond(
            200, json={"signature": _SIGNATURE, "expires_at": "2030-01-01T00:00:00Z"}
        )
        async with AsyncDaytona(DaytonaConfig(api_key=_KEY)) as client:
            sandbox = await client.v2.get("sbx", toolbox_url=toolbox_url)
            url = await sandbox.fs.presigned_download_url("/a")
    assert url.startswith(f"{link}?")
    assert sign.call_count == 1


def _declaration(request: httpx.Request, part_url: str) -> httpx.Response:
    return httpx.Response(
        201,
        json={
            "id": "upload-1",
            "state": "uploading",
            "region_id": "region-c",
            "parts": [{"part_number": 1, "bytes": 3, "url": part_url}],
        },
    )


@pytest.mark.anyio
async def test_plain_http_part_url_from_an_https_api_is_refused_before_any_part() -> None:
    part_url = f"http://{_PUBLIC}/part/1?{_SIGNATURE}"
    with respx.mock(assert_all_called=False) as router:
        declare = router.post(f"{_HTTPS_API}/build-contexts").mock(
            side_effect=lambda request: _declaration(request, part_url)
        )
        public = router.route(host=_PUBLIC).respond(200)
        transport = AsyncTransport(_HTTPS_API, _KEY)
        try:
            with pytest.raises(BadRequestError) as caught:
                await upload_build_context(transport, b"abc", dockerfile="Dockerfile", region=None)
        finally:
            await transport.close()
    _assert_refusal(caught.value, _PART_REFUSAL)
    assert _SIGNATURE not in str(caught.value)
    assert declare.call_count == 1 and public.call_count == 0


@pytest.mark.anyio
@pytest.mark.parametrize(
    "part_url", ["http://127.0.0.1:9/part/1", "https://storage.invalid/part/1", "http://[::1]:9/part/1"]
)
async def test_loopback_http_and_https_part_urls_are_uploaded(part_url: str) -> None:
    with respx.mock(assert_all_called=False) as router:
        router.post(f"{_HTTPS_API}/build-contexts").mock(
            side_effect=lambda request: _declaration(request, part_url)
        )
        put = router.put(part_url).respond(200)
        complete = router.post(f"{_HTTPS_API}/build-contexts/upload-1/complete").respond(
            200, json={"id": "upload-1", "state": "ready", "region_id": "region-c", "parts": []}
        )
        transport = AsyncTransport(_HTTPS_API, _KEY)
        try:
            assert await upload_build_context(transport, b"abc", dockerfile="Dockerfile", region=None) == (
                "upload-1",
                "region-c",
            )
        finally:
            await transport.close()
    assert put.call_count == 1 and complete.call_count == 1
    assert put.calls[0].request.content == b"abc"
