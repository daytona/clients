# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

from __future__ import annotations

import re
import warnings
from collections.abc import Mapping
from typing import TypeGuard

_CREDENTIAL_NAME = re.compile(
    r"(?:^|[^a-z0-9])(?:KEY|SECRET|TOKEN|PASSWORD|PASSWD|PASSPHRASE|PASS|PWD|"
    + r"CREDENTIALS?|AUTH|AUTHORIZATION|COOKIE)(?:$|[^a-z0-9])|"
    + r"(?:APIKEY|ACCESSKEY|SECRETKEY|PRIVATEKEY|SIGNINGKEY|ENCRYPTIONKEY|MASTERKEY|SSHKEY|"
    + r"PASSWORD|PASSWD|PASSPHRASE|SECRET|TOKEN|CREDENTIALS?|AUTH|AUTHORIZATION)$",
    re.IGNORECASE | re.ASCII,
)
_METADATA_NAME = re.compile(
    r"[^a-z0-9](?:ID|NAME|TYPE|METHOD|SCHEME|TTL|PATH|FILE|FILENAME|DIR|DIRECTORY|URL|URI|"
    + r"ENDPOINT|HOST|DOMAIN|PORT|COUNT|LENGTH|SIZE|LIMIT|ENABLED|DISABLED|REQUIRED|PRESENT|"
    + r"EXISTS|FORMAT|ALGORITHM|VERSION|EXPIRY|EXPIRES|DURATION|TIMEOUT|PREFIX|SUFFIX|REF|"
    + r"REFERENCE|ARN|POLICY|SECURE|HTTPONLY|SAMESITE)$",
    re.IGNORECASE | re.ASCII,
)
_PUBLIC_NAME = re.compile(r"(?:PUBLIC|PUBLISHABLE)[^a-z0-9]*KEY$", re.IGNORECASE | re.ASCII)
_SIGNATURE_NAME = re.compile(r"(?:^|[^a-z0-9])(?:SIG|SIGNATURE)(?:$|[^a-z0-9])", re.IGNORECASE | re.ASCII)
_CREDENTIAL_VALUE = re.compile(
    r"(?:sk-|gh[pousr]_|github_pat_|glpat-|npm_|[sr]k_(?:live|test)_|"
    + r"xox[bpars]-|xapp-|AIza|ya29\.)[a-zA-Z0-9_.-]{20,}|"
    + r"(?:AKIA|ASIA)[A-Z0-9]{16}|"
    + r"(?:dtn_|dtno_|dtnv_)(?:[a-f0-9]{32}|[a-f0-9]{64})|"
    + r"dtni_[a-zA-Z0-9_-]{43}|"
    + r"eyJ[a-zA-Z0-9_-]{5,}\.[a-zA-Z0-9_-]{8,}\.[a-zA-Z0-9_-]{8,}"
)
_PRIVATE_KEY_FRAMES = tuple(
    (f"-----BEGIN {label}-----", f"-----END {label}-----")
    for label in (
        "PRIVATE KEY",
        "RSA PRIVATE KEY",
        "EC PRIVATE KEY",
        "DSA PRIVATE KEY",
        "OPENSSH PRIVATE KEY",
        "ENCRYPTED PRIVATE KEY",
        "PGP PRIVATE KEY BLOCK",
    )
)
_NON_WHITESPACE = re.compile(r"\S")
_URL_SCHEME = re.compile(r"[a-zA-Z][a-zA-Z0-9+.-]*://")
_LEGACY_PREFIXES = ("sk-ant-", "sk-or-v1-")
_DUMMY_VALUES = frozenset({"test", "dummy", "placeholder", "your-api-key", "your_api_key", "changeme"})
_MAX_DUMMY_LENGTH = max(map(len, _DUMMY_VALUES))
_WARNING = (
    "A sandbox environment variable may contain a raw API key, token, password, or other secret. "
    "Raw environment values are readable by sandbox code and may be persisted. "
    "Prefer a Daytona Secret with an allowed host for supported HTTPS-header authentication; "
    "otherwise keep credentials outside the sandbox or use short-lived, scoped credentials. "
    "https://www.daytona.io/docs/en/secrets/"
)


def _is_exempt(value: str) -> bool:
    return (
        not value
        or value.startswith(("dtn_secret_", "dtns_", "rlps_"))
        or (len(value) <= _MAX_DUMMY_LENGTH and value.lower() in _DUMMY_VALUES)
    )


def _is_credential_name(name: str) -> bool:
    return (
        _METADATA_NAME.search(name) is None
        and _PUBLIC_NAME.search(name) is None
        and _CREDENTIAL_NAME.search(name) is not None
    )


def _is_credential_value(value: str) -> bool:
    for prefix in _LEGACY_PREFIXES:
        if value.startswith(prefix) and len(value) > len(prefix):
            return True
    if _CREDENTIAL_VALUE.fullmatch(value) is not None:
        return True
    if "-----BEGIN " in value:
        for opening, closing in _PRIVATE_KEY_FRAMES:
            start = value.find(opening)
            while start >= 0:
                content_start = start + len(opening)
                end = value.find(closing, content_start)
                if end < 0:
                    break
                if _NON_WHITESPACE.search(value, content_start, end) is not None:
                    return True
                start = value.find(opening, end + len(closing))
    return False


def _is_credential_url(value: str, authority_start: int) -> bool:
    authority_end = len(value)
    for delimiter in "/?#":
        index = value.find(delimiter, authority_start)
        if index >= 0:
            authority_end = min(authority_end, index)
    at = value.rfind("@", authority_start, authority_end)
    if at >= 0:
        colon = value.find(":", authority_start, at)
        candidate = value[colon + 1 if colon >= 0 else authority_start : at].strip()
        if not _is_exempt(candidate):
            return True

    query = value.find("?", authority_end)
    fragment = value.find("#", authority_end)
    if query < 0 or 0 <= fragment < query:
        return False
    query_end = fragment if fragment >= 0 else len(value)
    start = query + 1
    while start < query_end:
        end = value.find("&", start, query_end)
        if end < 0:
            end = query_end
        equals = value.find("=", start, end)
        if equals >= 0:
            candidate = value[equals + 1 : end].strip()
            if not _is_exempt(candidate):
                name = value[start:equals]
                if (
                    _is_credential_name(name)
                    or _SIGNATURE_NAME.search(name) is not None
                    or _is_credential_value(candidate)
                ):
                    return True
        start = end + 1
    return False


def _is_raw_credential(name: str, value: str) -> bool:
    if _is_exempt(value):
        return False
    if _is_credential_value(value):
        return True
    url = _URL_SCHEME.match(value)
    if url is not None:
        return _is_credential_url(value, url.end())
    if value.startswith(("/", "./", "../", "~/", "\\", ".\\", "..\\", "~\\")):
        return False
    if len(value) >= 3 and value[0].isascii() and value[0].isalpha() and value[1] == ":" and value[2] in "/\\":
        return False
    return _is_credential_name(name)


def _is_mapping(value: object) -> TypeGuard[Mapping[object, object]]:
    return isinstance(value, Mapping)


def warn_raw_credentials(env: object) -> None:
    # Some interpreter/PTY entry points defer input validation to the server.
    # Inspect structured string entries only, without changing those contracts.
    # Render a static SDK source line: a caller's source can contain literal credentials.
    if not _is_mapping(env):
        return
    for name, value in env.items():
        if not isinstance(name, str) or not isinstance(value, str):
            continue
        if _is_raw_credential(name, value.strip()):
            warnings.warn(_WARNING, UserWarning)
            return
