# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

from __future__ import annotations

import asyncio
import base64
import inspect
import json
import warnings

import pytest
from aiohttp import web

from daytona import AsyncDaytona, Daytona
from daytona.common.daytona import CreateSandboxFromSnapshotParams, DaytonaConfig
from daytona.common.errors import DaytonaError, DaytonaValidationError
from daytona.common.process import CodeRunParams
from daytona.common.pty import PTY_EXIT_CONTROL_SUBPROTOCOL

from .conftest import make_sandbox_dto
from .test_stream import _LogWebSocketServer

_WARNING = (
    "A sandbox environment variable may contain a raw API key, token, password, or other secret. "
    "Raw environment values are readable by sandbox code and may be persisted. "
    "Prefer a Daytona Secret with an allowed host for supported HTTPS-header authentication; "
    "otherwise keep credentials outside the sandbox or use short-lived, scoped credentials. "
    "https://www.daytona.io/docs/en/secrets/"
)
_ANTHROPIC = "sk" + "-ant-" + "synthetic-example"
_OPENROUTER = "sk" + "-or-v1-" + "synthetic-example"
_CUSTOM_NAME = "sk" + "-ant-" + "synthetic-variable-name"
_TOKEN_SUFFIX = "synthetic" * 3
_OPENAI = "sk" + "-" + _TOKEN_SUFFIX
_JWT = ".".join(
    base64.urlsafe_b64encode(part).decode().rstrip("=")
    for part in (b'{"alg":"none"}', b'{"sub":"synthetic"}', b"synthetic-signature")
)
_PRIVATE_PEM = "\n".join(("-----BEGIN " + "PRIVATE KEY-----", "synthetic-material", "-----END " + "PRIVATE KEY-----"))
_EMPTY_PRIVATE_PEM = "\n".join(("-----BEGIN " + "PRIVATE KEY-----", " \t", "-----END " + "PRIVATE KEY-----"))
_UNMATCHED_PRIVATE_PEM = ("-----BEGIN " + "PRIVATE KEY-----\n") * 1500 + "-----END " + "RSA PRIVATE KEY-----"
_CASES = [
    ("ANTHROPIC_API_KEY", "opaque-example", True),
    ("anthropic_auth_token", "opaque-example", True),
    ("Claude_Code_OAuth_Token", _JWT, True),
    ("OPENROUTER_API_KEY", "opaque-example", True),
    (_CUSTOM_NAME, " \t" + _ANTHROPIC + "\n", True),
    ("CUSTOM", _OPENROUTER, True),
    ("CUSTOM", "sk" + "-ant-", False),
    ("CUSTOM", "sk" + "-or-v1-", False),
    ("CUSTOM", "opaque-example", False),
    ("OTHER_ANTHROPIC_API_KEY", "opaque-example", True),
    *[
        (name, "opaque-example", True)
        for name in (
            "OPENAI_API_KEY",
            "ACME_API_KEY",
            "GITHUB_TOKEN",
            "AWS_SECRET_ACCESS_KEY",
            "AWS_SESSION_TOKEN",
            "DATABASE_PASSWORD",
            "DATABASE_PASS",
            "DB_PWD",
            "CLIENT_SECRET",
            "JWT_SIGNING_KEY",
            "ENCRYPTION_KEY",
            "SESSION_COOKIE",
            "CREDENTIAL",
            "CREDENTIALS",
            "AUTH",
            "AUTHORIZATION",
            "API_KEY_PRIMARY",
            "SECRET_VALUE",
            "myApiKey",
            "myClientSecret",
            "service.password",
            "service-token",
            "service key",
            "serviceéKEY",
        )
    ],
    *[
        (name, "ordinary-value", False)
        for name in (
            "LOG_LEVEL",
            "MONKEY",
            "KEYBOARD_LAYOUT",
            "TOKENIZERS_PARALLELISM",
            "MAX_TOKENS",
            "TOKEN_COUNT",
            "TOKEN_TTL",
            "SECRET_NAME",
            "API_KEY_ENABLED",
            "CLIENT_ID",
            "PUBLIC_KEY",
            "SSH_PUBLIC_KEY",
            "STRIPE_PUBLISHABLE_KEY",
            "myPublicKey",
            "PUBLIC-KEY",
            "PUBLISHABLE.KEY",
            "GOOGLE_APPLICATION_CREDENTIALS_FILE",
            "TOKEN_PATH",
            "TOKEN_REF",
            "TOKEN_REFERENCE",
            "TOKEN_ARN",
            "TOKEN_POLICY",
            "COOKIE_SECURE",
            "COOKIE_HTTPONLY",
            "COOKIE_SAMESITE",
            "TOKEN_EXPIRY",
            "TOKEN_TIMEOUT",
            "TOKEN_ALGORITHM",
            "TOKEN_VERSION",
        )
    ],
    *[
        ("CUSTOM", prefix + _TOKEN_SUFFIX, True)
        for prefix in (
            "sk" + "-",
            "gh" + "p_",
            "gh" + "o_",
            "gh" + "u_",
            "gh" + "s_",
            "gh" + "r_",
            "github" + "_pat_",
            "glpat" + "-",
            "npm" + "_",
            "sk" + "_live_",
            "sk" + "_test_",
            "rk" + "_live_",
            "rk" + "_test_",
            "xox" + "b-",
            "xox" + "p-",
            "xox" + "a-",
            "xox" + "r-",
            "xox" + "s-",
            "xapp" + "-",
            "AI" + "za",
            "ya29" + ".",
        )
    ],
    ("CUSTOM", "AK" + "IA" + "A1" * 8, True),
    ("CUSTOM", "AS" + "IA" + "B2" * 8, True),
    ("CUSTOM", "dtn" + "_" + "ab" * 16, True),
    ("CUSTOM", "dtno" + "_" + "cd" * 32, True),
    ("CUSTOM", "dtnv" + "_" + "ef" * 16, True),
    ("CUSTOM", "dtni" + "_" + "a" * 43, True),
    ("PUBLIC_KEY", _OPENAI, True),
    ("TOKEN_FILE", _JWT, True),
    ("CUSTOM", _JWT, True),
    ("CUSTOM", _JWT + ".extra", False),
    ("CUSTOM", ".".join((_JWT.split(".")[0], "short", "signature")), False),
    ("CUSTOM", "sk" + "-" + "a" * 19, False),
    ("CUSTOM", "sk" + "-" + "a" * 20, True),
    ("CUSTOM", "sk" + "-" + "a" * 20 + "+", False),
    ("CUSTOM", "SK" + "-" + _TOKEN_SUFFIX, False),
    ("CUSTOM", "AK" + "IA" + "A" * 15, False),
    ("CUSTOM", "AK" + "IA" + "A" * 17, False),
    ("CUSTOM", "dtn" + "_" + "AB" * 16, False),
    ("CUSTOM", "dtni" + "_" + "a" * 42, False),
    ("CUSTOM", "pk" + "_live_" + _TOKEN_SUFFIX, False),
    ("CUSTOM", "pk" + "_test_" + _TOKEN_SUFFIX, False),
    *[
        ("PUBLIC_KEY", "\n".join((f"-----BEGIN {label}-----", "synthetic", f"-----END {label}-----")), True)
        for label in (
            "PRIVATE KEY",
            "RSA PRIVATE KEY",
            "EC PRIVATE KEY",
            "DSA PRIVATE KEY",
            "OPENSSH PRIVATE KEY",
            "ENCRYPTED PRIVATE KEY",
            "PGP PRIVATE KEY BLOCK",
        )
    ],
    ("TOKEN_FILE", json.dumps({"private_key": _PRIVATE_PEM}), True),
    *[
        ("CUSTOM", "\n".join((f"-----BEGIN {label}-----", "synthetic", f"-----END {label}-----")), False)
        for label in ("PUBLIC KEY", "RSA PUBLIC KEY", "CERTIFICATE")
    ],
    ("CUSTOM", "-----BEGIN " + "PRIVATE KEY-----", False),
    ("CUSTOM", _EMPTY_PRIVATE_PEM, False),
    ("CUSTOM", _EMPTY_PRIVATE_PEM + "\n" + _PRIVATE_PEM, True),
    ("CUSTOM", _EMPTY_PRIVATE_PEM * 500, False),
    ("CUSTOM", _UNMATCHED_PRIVATE_PEM, False),
    ("CUSTOM", "-----BEGIN " + "PRIVATE KEY-----\nsynthetic\n-----END " + "RSA PRIVATE KEY-----", False),
    *[
        ("DATABASE_URL", url, True)
        for url in (
            "postgresql://user:opaque-example@db.invalid/database",
            "mysql://user:opaque-example@db.invalid:3306/database",
            "redis://:opaque-example@cache.invalid:6379/0",
            "https://user:opaque-example@example.com/path",
            "hTtPs://opaque-example@example.com/path",
            "https://user:opaque%ZZ@example.com/path",
            "https://user:pass@word@example.com/path",
            "https://example.com/?api_key=opaque-example",
            "https://example.com/?token=opaque-example",
            "https://example.com/?PASSWORD=opaque-example",
            "https://example.com/?key=opaque-example",
            "https://example.com/?X-Amz-Signature=opaque-example",
            "https://example.com/?sig=opaque-example",
            "https://example.com/?ordinary=value&myClientSecret=opaque-example#fragment",
            "https://example.com/?token=%ZZ",
            "https://example.com/?" + "ordinary=value&flag&" * 1500 + "token=opaque-example",
            f"https://example.com/?ordinary={_OPENAI}",
            f"https://example.com/?public_key={_JWT}",
            f"https://example.com/?ordinary={_PRIVATE_PEM}",
        )
    ],
    *[
        ("API_KEY", url, False)
        for url in (
            "postgresql://db.invalid/database",
            "https://example.com:8443/path?ordinary=value",
            "https://user:@example.com/path",
            "https://@example.com/path",
            "https://example.com/?token=&key",
            "https://example.com/?api_key_enabled=true&token_ttl=60&public_key=ordinary",
            "https://example.com/?ordinary=a=b&monkey=ordinary",
            "https://example.com/#token=opaque-example",
            "https://example.com/#fragment?token=opaque-example",
            "https://example.com/?next=https://user:opaque-example@other.example.com",
            "https://example.com/?" + "ordinary=value&flag&" * 1500,
            f"https://example.com/capability/{_OPENAI}",
        )
    ],
    *[
        ("DATABASE_URL", url, False)
        for reference in ("dtn_secret_example", "dtns_example", "rlps_example", "DUMMY")
        for url in (
            f"mysql://user:{reference}@db.invalid/database",
            f"https://{reference}@example.com/path",
            f"https://example.com/?token={reference}",
        )
    ],
    ("ANTHROPIC_API_KEY", "", False),
    ("ANTHROPIC_API_KEY", " \t\n", False),
    *[
        ("ANTHROPIC_API_KEY", value, False)
        for value in (
            "test",
            "DUMMY",
            "placeholder",
            "your-api-key",
            "your_api_key",
            "ChangeMe",
            "http://example.com/key",
            "https://example.com/key",
            "HTTP://example.com/key",
            "hTtP://example.com/key",
            "HTTPS://example.com/key",
            "hTtPs://example.com/key",
            r"\\server\share\token",
            r"\token",
            r".\token",
            r"..\token",
            r"~\token",
            "/credentials/key",
            "./key",
            "../key",
            "~/key",
            "C:/credentials/key",
            "z:\\credentials\\key",
            " dtn_secret_example ",
            "dtns_example",
            "rlps_example",
        )
    ],
]


class _EnvironmentServer(_LogWebSocketServer):
    def __init__(self) -> None:
        super().__init__([])
        self.requests: list[dict[str, object]] = []

    @property
    def url(self) -> str:
        return f"http://127.0.0.1:{self.port}"

    def _run(self) -> None:
        asyncio.set_event_loop(self._loop)
        app = web.Application()
        app.router.add_route("*", "/{tail:.*}", self._handle)
        self._runner = web.AppRunner(app)
        self._loop.run_until_complete(self._runner.setup())
        site = web.TCPSite(self._runner, "127.0.0.1", 0)
        self._loop.run_until_complete(site.start())
        self.port = self._runner.addresses[0][1]
        self._ready.set()
        self._loop.run_forever()

    async def _handle(self, request: web.Request) -> web.StreamResponse:
        if request.headers.get("Upgrade", "").lower() == "websocket":
            ws = web.WebSocketResponse(protocols=(PTY_EXIT_CONTROL_SUBPROTOCOL,))
            await ws.prepare(request)
            if "/pty/" in request.path:
                protocols = request.headers.get("Sec-WebSocket-Protocol", "").split(",")
                token = next(item.strip() for item in protocols if item.strip().startswith("X-Daytona-Pty-Envs~"))
                encoded = token.split("~", 1)[1]
                env = json.loads(base64.urlsafe_b64decode(encoded + "=" * (-len(encoded) % 4)))
                self.requests.append({"envs": env})
                await ws.send_json({"type": "control", "status": "connected"})
                async for _ in ws:
                    pass
            else:
                self.requests.append(await ws.receive_json())
                await ws.send_json({"type": "stdout", "text": "ok"})
                await ws.close()
            return ws
        body = await request.json()
        self.requests.append(body)
        if "labels" in body:
            return web.json_response(make_sandbox_dto(toolbox_proxy_url=self.url).to_dict())
        if "command" in body or "code" in body:
            return web.json_response({"result": "ok", "exitCode": 0})
        return web.Response(status=204)


async def _resolve(value: object) -> object:
    return await value if inspect.isawaitable(value) else value


def _client(sync: bool, url: str) -> Daytona | AsyncDaytona:
    config = DaytonaConfig(api_key="key", api_url=url, target="us", otel_enabled=False, use_deprecated_polling=True)
    with pytest.warns(DeprecationWarning, match="Polling-only mode"):
        return Daytona(config) if sync else AsyncDaytona(config)


async def _close(client: Daytona | AsyncDaytona) -> None:
    if isinstance(client, AsyncDaytona):
        await client.close()
    else:
        client._subscription_manager.shutdown()
        client._toolbox_api_client.rest_client.pool_manager.clear()
        client._api_client.rest_client.pool_manager.clear()
        client._http_client.close()


@pytest.fixture(autouse=True)
def _isolated_client_environment(monkeypatch: pytest.MonkeyPatch, tmp_path) -> None:
    monkeypatch.chdir(tmp_path)
    monkeypatch.setenv("DAYTONA_OTEL_ENABLED", "false")
    monkeypatch.setenv("DAYTONA_EXPERIMENTAL_OTEL_ENABLED", "false")


@pytest.mark.asyncio
@pytest.mark.parametrize("sync", [False, True], ids=["async", "sync"])
async def test_create_warns_only_for_likely_raw_credentials(sync: bool) -> None:
    with _EnvironmentServer() as server:
        client = _client(sync, server.url)
        try:
            for case_index, (name, value, expected) in enumerate(_CASES, start=1):
                env = {name: value}
                original = dict(env)
                params = CreateSandboxFromSnapshotParams(env_vars=env, secrets={name: "attached-example"})
                with warnings.catch_warnings(record=True) as caught:
                    warnings.simplefilter("always", UserWarning)
                    sandbox = await _resolve(client.create(params))
                assert sandbox.id == "test-sandbox-id", case_index
                assert [str(item.message) for item in caught] == ([_WARNING] if expected else []), case_index
                assert all(item.category is UserWarning for item in caught), case_index
                assert env == original, case_index
                assert len(server.requests) == case_index
                assert server.requests[-1]["env"] == original, case_index
        finally:
            await _close(client)
    assert len(server.requests) == len(_CASES)


async def _operate(sandbox, operation: str, env: dict[str, str]) -> object:
    if operation == "update":
        return await _resolve(sandbox.update_env(env))
    if operation == "exec":
        return await _resolve(sandbox.process.exec("true", env=env))
    if operation == "code_run":
        return await _resolve(sandbox.process.code_run("pass", params=CodeRunParams(env=env)))
    if operation == "interpreter":
        return await _resolve(sandbox.code_interpreter.run_code("pass", envs=env))
    if inspect.iscoroutinefunction(sandbox.process.create_pty_session):
        handle = await sandbox.process.create_pty_session("pty", lambda _data: None, envs=env)
    else:
        handle = sandbox.process.create_pty_session("pty", envs=env)
    try:
        assert handle.session_id == "pty"
    finally:
        await _resolve(handle.disconnect())
    return handle


@pytest.mark.asyncio
@pytest.mark.parametrize("sync", [False, True], ids=["async", "sync"])
@pytest.mark.parametrize("operation", ["update", "exec", "code_run", "interpreter", "pty"])
async def test_each_environment_operation_warns_once_without_changing_values(sync: bool, operation: str) -> None:
    env = {_CUSTOM_NAME: _ANTHROPIC, "OPENROUTER_API_KEY": _OPENROUTER, "ORDINARY": "unchanged"}
    original = dict(env)
    with _EnvironmentServer() as server:
        client = _client(sync, server.url)
        try:
            sandbox = await _resolve(client.create())
            for _ in range(2):
                with warnings.catch_warnings(record=True) as caught:
                    warnings.simplefilter("always", UserWarning)
                    result = await _operate(sandbox, operation, env)
                assert [str(item.message) for item in caught] == [_WARNING]
                assert all(item.category is UserWarning for item in caught)
                if operation in ("exec", "code_run"):
                    assert result.result == "ok"
                    assert result.exit_code == 0
                if operation == "interpreter":
                    assert result.stdout == "ok"
        finally:
            await _close(client)
    key = "set" if operation == "update" else "envs"
    assert [body[key] for body in server.requests[1:]] == [original, original]
    assert env == original


@pytest.mark.asyncio
@pytest.mark.parametrize("sync", [False, True], ids=["async", "sync"])
async def test_validation_precedes_warnings_and_warning_filters_work(sync: bool) -> None:
    env = {"ANTHROPIC_API_KEY": _ANTHROPIC}
    with _EnvironmentServer() as server:
        client = _client(sync, server.url)
        try:
            sandbox = await _resolve(client.create())
            with warnings.catch_warnings(record=True) as caught:
                warnings.simplefilter("always", UserWarning)
                with pytest.raises(DaytonaValidationError):
                    await _resolve(client.create(CreateSandboxFromSnapshotParams(env_vars=env), timeout=-1))
                with pytest.raises(DaytonaError):
                    await _resolve(sandbox.process.exec("true", env={**env, "BAD": 7}))
            assert caught == []
            with warnings.catch_warnings():
                warnings.simplefilter("error", UserWarning)
                with pytest.raises(UserWarning, match="raw API key"):
                    await _resolve(sandbox.update_env(env))
        finally:
            await _close(client)
    assert len(server.requests) == 1


@pytest.mark.asyncio
@pytest.mark.parametrize("sync", [False, True], ids=["async", "sync"])
async def test_command_source_and_ambient_credentials_are_not_scanned(
    sync: bool, monkeypatch: pytest.MonkeyPatch
) -> None:
    monkeypatch.setenv("ANTHROPIC_API_KEY", _ANTHROPIC)
    with _EnvironmentServer() as server:
        client = _client(sync, server.url)
        try:
            sandbox = await _resolve(client.create())
            with warnings.catch_warnings(record=True) as caught:
                warnings.simplefilter("always", UserWarning)
                result = await _resolve(sandbox.process.exec(_ANTHROPIC, env={"ORDINARY": "unchanged"}))
            assert result.result == "ok"
            assert result.exit_code == 0
            assert caught == []
        finally:
            await _close(client)
    assert len(server.requests) == 2


@pytest.mark.asyncio
@pytest.mark.parametrize("sync", [False, True], ids=["async", "sync"])
async def test_rendered_warning_never_discloses_literal_caller_input(sync: bool) -> None:
    with _EnvironmentServer() as server:
        client = _client(sync, server.url)
        try:
            sandbox = await _resolve(client.create())
            with warnings.catch_warnings(record=True) as caught:
                warnings.simplefilter("always", UserWarning)
                if sync:
                    sandbox.update_env({"private_name": "sk" + "-ant-" + "render-test"})
                else:
                    await sandbox.update_env({"private_name": "sk" + "-ant-" + "render-test"})
            assert len(caught) == 1
            diagnostic = warnings.formatwarning(
                caught[0].message, caught[0].category, caught[0].filename, caught[0].lineno
            )
            assert _WARNING in diagnostic
            assert "private_name" not in diagnostic
            assert "render-test" not in diagnostic
        finally:
            await _close(client)
    assert len(server.requests) == 2
