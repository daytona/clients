# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

from __future__ import annotations

import base64
import inspect
import json
import warnings
from collections.abc import Callable

import anyio
import httpx
import pytest
import respx
from _handles import lazy_sandbox

from daytona import AsyncDaytona, Daytona, DaytonaConfig
from daytona.v2 import BadRequestError, ImageBuilder
from daytona.v2.daytona import AsyncDaytona as AsyncDaytonaV2
from daytona.v2.types import DaytonaConfig as DaytonaConfigV2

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
_TOOLBOX = "http://toolbox.invalid"
_TOKEN_SUFFIX = "synthetic" * 3
_OPENAI = "sk" + "-" + _TOKEN_SUFFIX
_JWT = ".".join(
    base64.urlsafe_b64encode(part).decode().rstrip("=")
    for part in (b'{"alg":"none"}', b'{"sub":"synthetic"}', b"synthetic-signature")
)
_PRIVATE_PEM = "\n".join(
    ("-----BEGIN " + "PRIVATE KEY-----", "synthetic-material", "-----END " + "PRIVATE KEY-----")
)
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


async def _call(operation: Callable[[], object]) -> object:
    value = await anyio.to_thread.run_sync(operation)
    return await value if inspect.isawaitable(value) else value


def _client(sync: bool) -> Daytona | AsyncDaytona:
    config = DaytonaConfig(api_key="key")
    return Daytona(config) if sync else AsyncDaytona(config)


@pytest.fixture(autouse=True)
def _no_legacy_endpoint_warning(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.delenv("DAYTONA_API_URL", raising=False)


@pytest.mark.anyio
@pytest.mark.parametrize("sync", [False, True], ids=["async", "sync"])
async def test_create_warns_only_for_likely_raw_credentials(sync: bool, respx_mock: respx.MockRouter) -> None:
    route = respx_mock.post("http://api.invalid/sandboxes").respond(
        201, json={"id": "sbx", "status": "running"}
    )
    root = _client(sync)
    try:
        for case_index, (name, value, expected) in enumerate(_CASES, start=1):
            env = {name: value}
            original = dict(env)
            with warnings.catch_warnings(record=True) as caught:
                warnings.simplefilter("always", UserWarning)
                sandbox = await _call(
                    lambda env=env, name=name: root.v2.create(
                        "image", env=env, secrets=[name], wait_seconds=0
                    )
                )
            assert sandbox.id == "sbx", case_index
            assert [str(item.message) for item in caught] == ([_WARNING] if expected else []), case_index
            assert all(item.category is UserWarning for item in caught), case_index
            assert env == original, case_index
            assert json.loads(route.calls.last.request.content)["env"] == original, case_index
            assert len(respx_mock.calls) == case_index
    finally:
        await _call(root.close)
    assert len(respx_mock.calls) == len(_CASES)


_OPERATIONS = [
    "update",
    "start",
    "run",
    "exec",
    "session",
    "pty",
    "context",
    "interpreter",
    "isolated",
    "run_code",
]


async def _operate(sandbox, operation: str, env: dict[str, str]) -> object:
    if operation == "update":
        return await _call(lambda: sandbox.update_env(env))
    if operation == "start":
        return await _call(lambda: sandbox.process.start("true", env=env))
    if operation == "run":
        return await _call(lambda: sandbox.process.run("true", env=env))
    if operation == "exec":
        return await _call(lambda: sandbox.exec("true", env=env))
    if operation == "session":
        return await _call(lambda: sandbox.process.create_session(env=env))
    if operation == "pty":
        return await _call(lambda: sandbox.pty.start(env=env))
    if operation == "context":
        return await _call(lambda: sandbox.interpreter.create_context(language="python", env=env))
    if operation == "run_code":
        return await _call(lambda: sandbox.run_code("pass", env=env))
    return await _call(lambda: sandbox.interpreter.run("pass", env=env, isolated=operation == "isolated"))


@pytest.mark.anyio
@pytest.mark.parametrize("sync", [False, True], ids=["async", "sync"])
@pytest.mark.parametrize("operation", _OPERATIONS)
async def test_each_environment_operation_warns_once_without_changing_values(
    sync: bool, operation: str, respx_mock: respx.MockRouter
) -> None:
    logs = {"frames": [], "nextCursor": "0", "eof": True, "truncatedHead": False}

    def process_response(request: httpx.Request) -> httpx.Response:
        body = json.loads(request.content)
        return httpx.Response(
            201,
            json={
                "id": "process",
                "kind": body["kind"],
                "state": "terminal",
                "cwd": "/",
                "stdin": "closed",
                "keepLogs": "on_exit_ttl",
                "truncatedHead": False,
                "createdAt": "2026-01-01T00:00:00Z",
                "reason": "exited",
                "exitCode": 0,
                "logs": logs,
            },
        )

    respx_mock.post(f"{_TOOLBOX}/processes").mock(side_effect=process_response)
    respx_mock.get(f"{_TOOLBOX}/processes/process/wait").respond(
        200, json={"reason": "exited", "exitCode": 0}
    )
    respx_mock.get(f"{_TOOLBOX}/processes/process/logs").respond(200, json=logs)
    respx_mock.post(f"{_TOOLBOX}/sessions").respond(201, json={"id": "context", "kernel": "python"})
    respx_mock.delete(f"{_TOOLBOX}/sessions/context").respond(204)
    respx_mock.post(f"{_TOOLBOX}/env").respond(204)
    env = {_CUSTOM_NAME: _ANTHROPIC, "OPENROUTER_API_KEY": _OPENROUTER, "ORDINARY": "unchanged"}
    original = dict(env)
    root = _client(sync)
    try:
        sandbox = await _call(
            lambda: lazy_sandbox(root.v2, "sbx", toolbox_url=_TOOLBOX, access_token="token")
        )
        for _ in range(2):
            with warnings.catch_warnings(record=True) as caught:
                warnings.simplefilter("always", UserWarning)
                result = await _operate(sandbox, operation, env)
            assert [str(item.message) for item in caught] == [_WARNING]
            assert all(item.category is UserWarning for item in caught)
            if operation in ("run", "exec"):
                assert result.exit_code == 0
            if operation in ("interpreter", "isolated", "run_code"):
                assert result.process.exit_code == 0
    finally:
        await _call(root.close)
    sent_envs = [
        json.loads(call.request.content)["env"]
        for call in respx_mock.calls
        if call.request.method == "POST" and "env" in json.loads(call.request.content)
    ]
    expected = {"TERM": "xterm-256color", **original} if operation == "pty" else original
    assert sent_envs == [expected, expected]
    assert env == original


@pytest.fixture
def _ready_image_build(respx_mock: respx.MockRouter) -> None:
    respx_mock.post("http://api.invalid/images").respond(202, json={"id": "img_built", "status": "pending"})
    respx_mock.get("http://api.invalid/images/img_built").respond(
        200,
        json={
            "id": "img_built",
            "name": None,
            "status": "ready",
            "anonymous": True,
            "class": "linux",
            "region_id": "region",
            "region_ids": ["region"],
            "created_at": "2026-01-01T00:00:00Z",
            "updated_at": "2026-01-01T00:00:00Z",
            "retention": "idle",
            "origin": "dockerfile",
            "format_version": 2,
            "format_outdated": False,
            "platform": False,
            "default": False,
            "deprecated": False,
        },
    )


@pytest.mark.anyio
@pytest.mark.parametrize("sync", [False, True], ids=["async", "sync"])
async def test_create_build_warns_once_after_validation(
    sync: bool, respx_mock: respx.MockRouter, _ready_image_build: None
) -> None:
    respx_mock.post("http://api.invalid/sandboxes").respond(201, json={"id": "sbx", "status": "running"})
    root = _client(sync)
    try:
        with warnings.catch_warnings(record=True) as caught:
            warnings.simplefilter("always", UserWarning)
            sandbox = await _call(
                lambda: root.v2.create_from_build(
                    ImageBuilder.from_dockerfile("FROM alpine"),
                    env={"ANTHROPIC_API_KEY": _ANTHROPIC},
                    wait_seconds=0,
                )
            )
        assert sandbox.id == "sbx"
        assert [str(item.message) for item in caught] == [_WARNING]
    finally:
        await _call(root.close)
    assert len(respx_mock.calls) == 3


@pytest.mark.anyio
@pytest.mark.parametrize("sync", [False, True], ids=["async", "sync"])
async def test_validation_precedes_warnings_and_warning_filters_work(
    sync: bool, respx_mock: respx.MockRouter
) -> None:
    root = _client(sync)
    env = {"ANTHROPIC_API_KEY": _ANTHROPIC}
    try:
        sandbox = await _call(
            lambda: lazy_sandbox(root.v2, "sbx", toolbox_url=_TOOLBOX, access_token="token")
        )
        with warnings.catch_warnings(record=True) as caught:
            warnings.simplefilter("always", UserWarning)
            with pytest.raises(BadRequestError):
                await _call(lambda: root.v2.create("image", env={**env, "BAD": 7}, wait_seconds=0))
            with pytest.raises(BadRequestError):
                await _call(lambda: sandbox.update_env(env, unset="not-a-sequence"))
            with pytest.raises(BadRequestError):
                await _call(lambda: sandbox.process.start("true", env={**env, "BAD": 7}))
        assert caught == []
        with warnings.catch_warnings():
            warnings.simplefilter("error", UserWarning)
            with pytest.raises(UserWarning, match="raw API key"):
                await _call(lambda: root.v2.create("image", env=env, wait_seconds=0))
    finally:
        await _call(root.close)
    assert not respx_mock.calls


@pytest.mark.anyio
@pytest.mark.parametrize("sync", [False, True], ids=["async", "sync"])
async def test_macos_create_preserves_raw_env_and_warns(sync: bool, respx_mock: respx.MockRouter) -> None:
    route = respx_mock.post("http://api.invalid/sandboxes/macos").respond(
        201, json={"id": "mac", "status": "running"}
    )
    env = {"ANTHROPIC_AUTH_TOKEN": _ANTHROPIC, "OPENROUTER_API_KEY": _OPENROUTER}
    root = _client(sync)
    try:
        with warnings.catch_warnings(record=True) as caught:
            warnings.simplefilter("always", UserWarning)
            sandbox = await _call(lambda: root.v2.create_macos("mac-image", env=env, wait_seconds=0))
        assert sandbox.id == "mac"
        assert [str(item.message) for item in caught] == [_WARNING]
    finally:
        await _call(root.close)
    assert json.loads(route.calls.last.request.content)["env"] == env
    assert len(respx_mock.calls) == 1


@pytest.mark.anyio
@pytest.mark.parametrize("sync", [False, True], ids=["async", "sync"])
async def test_command_source_and_ambient_credentials_are_not_scanned(
    sync: bool, respx_mock: respx.MockRouter, monkeypatch: pytest.MonkeyPatch
) -> None:
    monkeypatch.setenv("ANTHROPIC_API_KEY", _ANTHROPIC)
    respx_mock.post(f"{_TOOLBOX}/processes").respond(
        201,
        json={
            "id": "process",
            "kind": "exec",
            "state": "running",
            "cwd": "/",
            "stdin": "closed",
            "keepLogs": "on_exit_ttl",
            "truncatedHead": False,
            "createdAt": "2026-01-01T00:00:00Z",
        },
    )
    root = _client(sync)
    try:
        sandbox = await _call(
            lambda: lazy_sandbox(root.v2, "sbx", toolbox_url=_TOOLBOX, access_token="token")
        )
        with warnings.catch_warnings(record=True) as caught:
            warnings.simplefilter("always", UserWarning)
            handle = await _call(lambda: sandbox.process.start(_ANTHROPIC, env={"ORDINARY": "unchanged"}))
        assert handle.id == "process"
        assert caught == []
    finally:
        await _call(root.close)
    assert len(respx_mock.calls) == 1


@pytest.mark.anyio
@pytest.mark.parametrize("sync", [False, True], ids=["async", "sync"])
async def test_rendered_warning_never_discloses_literal_caller_input(
    sync: bool, respx_mock: respx.MockRouter
) -> None:
    respx_mock.post(f"{_TOOLBOX}/env").respond(204)
    root = _client(sync)
    try:
        sandbox = await _call(
            lambda: lazy_sandbox(root.v2, "sbx", toolbox_url=_TOOLBOX, access_token="token")
        )
        with warnings.catch_warnings(record=True) as caught:
            warnings.simplefilter("always", UserWarning)
            if sync:
                await _call(lambda: sandbox.update_env({"private_name": "sk" + "-ant-" + "render-test"}))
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
        await _call(root.close)
    assert len(respx_mock.calls) == 1


@pytest.mark.anyio
async def test_create_from_build_preserves_create_override(
    respx_mock: respx.MockRouter, _ready_image_build: None
) -> None:
    class PolicyClient(AsyncDaytonaV2):
        async def create(self, image=None, /, **options):
            labels = {**(options.pop("labels", None) or {}), "policy": "applied"}
            return await super().create(image, labels=labels, **options)

    route = respx_mock.post("http://api.invalid/sandboxes").respond(
        201, json={"id": "sbx", "status": "running"}
    )
    async with PolicyClient(DaytonaConfigV2(api_key="key")) as client:
        with warnings.catch_warnings(record=True) as caught:
            warnings.simplefilter("always", UserWarning)
            sandbox = await client.create_from_build(
                ImageBuilder.from_dockerfile("FROM alpine"),
                env={"ANTHROPIC_API_KEY": _ANTHROPIC},
                labels={"caller": "kept"},
                wait_seconds=0,
            )
        assert sandbox.id == "sbx"
        assert [str(item.message) for item in caught] == [_WARNING]
    assert json.loads(route.calls.last.request.content)["labels"] == {"caller": "kept", "policy": "applied"}
    assert len(respx_mock.calls) == 3
