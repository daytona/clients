# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

from __future__ import annotations

from typing import Final, Sequence, Union

import httpx

from ._core import finite_number, has_surrogate, parse_json_response
from .errors import create_error
from .types import JsonObject, JsonValue, SandboxSecretAttachment, SandboxSecretBinding, SandboxSecretsInfo

_INPUT_FIELD: Final[str] = "secrets"


def serialize_sandbox_secrets_input(
    secrets: Sequence[Union[str, SandboxSecretAttachment]], *, creating: bool = False
) -> JsonObject:
    if not isinstance(secrets, Sequence) or isinstance(secrets, (str, bytes, bytearray)):
        raise create_error("sandbox secrets must be an array of names or attachments", 400, "BAD_REQUEST", "SDK")
    items: list[JsonValue] = []
    for item in secrets:
        if isinstance(item, str):
            if creating and not item:
                raise create_error("sandbox secret names must not be empty", 400, "BAD_REQUEST", "SDK")
            if has_surrogate(item):
                raise create_error(
                    "sandbox secret names must not contain a lone surrogate", 400, "BAD_REQUEST", "SDK"
                )
            items.append(item)
            continue
        if not isinstance(item, dict):
            raise create_error("sandbox secrets must contain names or attachments", 400, "BAD_REQUEST", "SDK")
        if any(key not in ("name", "env") for key in item):
            raise create_error("sandbox secret attachment contains unknown fields", 400, "BAD_REQUEST", "SDK")
        name = item.get("name")
        if not isinstance(name, str):
            raise create_error("sandbox secret attachment name must be a string", 400, "BAD_REQUEST", "SDK")
        if creating and not name:
            raise create_error("sandbox secret names must not be empty", 400, "BAD_REQUEST", "SDK")
        if has_surrogate(name):
            raise create_error(
                "sandbox secret attachment name must not contain a lone surrogate", 400, "BAD_REQUEST", "SDK"
            )
        env = item.get("env")
        if env is not None and not isinstance(env, str):
            raise create_error("sandbox secret attachment env must be a string", 400, "BAD_REQUEST", "SDK")
        attachment: JsonObject = {"name": name}
        # An empty alias is no alias, as in Go, whose empty Env is omitted.
        if env:
            if has_surrogate(env):
                raise create_error(
                    "sandbox secret attachment env must not contain a lone surrogate", 400, "BAD_REQUEST", "SDK"
                )
            attachment["env"] = env
        items.append(attachment)
    return {_INPUT_FIELD: items}


def parse_sandbox_secrets_response(response: httpx.Response) -> SandboxSecretsInfo:
    payload = _expect_response_object(parse_json_response(response.content, what="sandbox secrets response"))
    etag = response.headers.get("etag")
    if not isinstance(etag, str) or not etag:
        raise create_error("sandbox secrets response is missing the ETag header", 400, "BAD_REQUEST", "SDK")
    return SandboxSecretsInfo(
        secrets=tuple(_required_string_list(payload.get("secrets"), field_name="secrets")),
        desired_revision=_required_int(payload.get("desired_revision"), field_name="desired_revision"),
        etag=etag,
        applied_revision=_optional_int(payload.get("applied_revision"), field_name="applied_revision"),
        status=_optional_str(payload.get("status")),
        error=_optional_str(payload.get("error")),
        capture_status=_optional_str(payload.get("capture_status")),
        capture_unresolved_count=_optional_int(
            payload.get("capture_unresolved_count"),
            field_name="capture_unresolved_count",
        ),
        bindings=_bindings(payload.get("bindings")),
    )


def _bindings(value: JsonValue) -> tuple[SandboxSecretBinding, ...]:
    # Optional in the contract: absent (or null, as for the other optional
    # fields) reads as no bindings.
    if value is None:
        return ()
    if not isinstance(value, list):
        raise create_error("bindings must be an array of objects", 400, "BAD_REQUEST", "SDK")
    bindings: list[SandboxSecretBinding] = []
    for index, item in enumerate(value):
        if not isinstance(item, dict):
            raise create_error(f"bindings[{index}] must be an object", 400, "BAD_REQUEST", "SDK")
        name, env = item.get("name"), item.get("env")
        if not isinstance(name, str):
            raise create_error(f"bindings[{index}].name must be a string", 400, "BAD_REQUEST", "SDK")
        if not isinstance(env, str):
            raise create_error(f"bindings[{index}].env must be a string", 400, "BAD_REQUEST", "SDK")
        bindings.append(SandboxSecretBinding(name=name, env=env))
    return tuple(bindings)


def _expect_response_object(value: JsonValue) -> JsonObject:
    if isinstance(value, dict):
        return value
    raise create_error("expected a JSON object response", 400, "BAD_REQUEST", "SDK")


def _required_string_list(value: JsonValue, *, field_name: str) -> list[str]:
    if not isinstance(value, Sequence) or isinstance(value, (str, bytes, bytearray)):
        raise create_error(f"{field_name} must be an array of strings", 400, "BAD_REQUEST", "SDK")
    items: list[str] = []
    for item in value:
        if not isinstance(item, str):
            raise create_error(f"{field_name} must be an array of strings", 400, "BAD_REQUEST", "SDK")
        items.append(item)
    return items


def _required_int(value: JsonValue, *, field_name: str) -> int:
    # What matches TypeScript: an integer too large for a double is refused
    # (its JSON.parse reads it as Infinity, which its integer check refuses).
    # A number written with a zero fraction (`3.0`) is a float here and is
    # refused, as every Python integer check refuses it; TypeScript cannot
    # tell `3.0` from `3`, so only Python refuses it.
    if isinstance(value, int) and finite_number(value):
        return value
    raise create_error(f"{field_name} must be an integer", 400, "BAD_REQUEST", "SDK")


def _optional_int(value: JsonValue, *, field_name: str) -> int | None:
    if value is None:
        return None
    return _required_int(value, field_name=field_name)


def _optional_str(value: JsonValue) -> str | None:
    return value if isinstance(value, str) else None
