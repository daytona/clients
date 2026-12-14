# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Build v0's object store without letting the process's AWS settings in.

scripts/bundle-v0.sh installs this file as ``daytona/v0/_utils/environment.py``
in place of v0's own module, whose context manager cleared and restored all of
``os.environ`` around the store's construction with no lock: concurrent image
builds could leave the process with an empty environment, and every other
thread saw an empty one while a build held it.

The object store (``obstore.store.S3Store``) starts from every ``AWS_*``
variable of the process environment that names one of its settings, then
applies the arguments it is given. Each such variable is handled without
writing ``os.environ``:

- the bucket, endpoint, region, static credentials, client options and retry
  settings the bundled v0 SDK passes replace the matching variables, and so
  does any other setting the caller passes;
- the credential-discovery variables are ignored with static credentials, and
  the encryption details only apply with ``AWS_SERVER_SIDE_ENCRYPTION``;
- every other setting with a default value (``AWS_SKIP_SIGNATURE``,
  ``AWS_ENDPOINT_URL_S3``, ``AWS_CONDITIONAL_PUT``, ...) is passed that value
  explicitly, which replaces the variable, also one whose value would not parse.

Three settings have no default value that can be passed
(``AWS_SERVER_SIDE_ENCRYPTION``, ``AWS_CHECKSUM_ALGORITHM`` and
``AWS_COPY_IF_NOT_EXISTS``), and a setting this module does not know (one a
later obstore adds) cannot be given one either. Only when one of those is set
is it removed from ``os.environ`` while the store is built, and put back
afterwards. The guarantee then:

- only those variables are removed, only for the store's constructor, and
  every other variable stays as it is;
- every store build of the bundled v0 SDK (sync and async) takes one
  process-wide lock, so builds never see each other's changes;
- other code that writes those same variables meanwhile is not coordinated:
  a value it sets is kept, and a variable it deletes is put back.

Variables other than ``AWS_*`` stay visible, so the store's HTTP client uses
the process's proxy settings, as the 0.x client's API requests already do: an
HTTPS endpoint goes through ``HTTPS_PROXY`` (or ``ALL_PROXY``), an HTTP one
through ``HTTP_PROXY``, and a host in ``NO_PROXY`` is reached directly; the
lowercase names work too.
"""

from __future__ import annotations

import os
import threading
from collections.abc import Callable, Iterator
from contextlib import contextmanager
from functools import lru_cache

from obstore.exceptions import UnknownConfigurationKeyError
from obstore.store import S3Store

# AWS_* variables a store built by the v0 SDK ignores: the explicit arguments
# replace them...
_OVERRIDDEN = frozenset(
    {
        "AWS_ACCESS_KEY_ID",
        "AWS_SECRET_ACCESS_KEY",
        "AWS_SESSION_TOKEN",
        "AWS_TOKEN",
        "AWS_REGION",
        "AWS_DEFAULT_REGION",
        "AWS_ENDPOINT",
        "AWS_ENDPOINT_URL",
        "AWS_BUCKET",
        "AWS_BUCKET_NAME",
    }
)
# ...they only take part in credential discovery, which static credentials skip...
_CREDENTIAL_DISCOVERY = frozenset(
    {
        "AWS_WEB_IDENTITY_TOKEN_FILE",
        "AWS_ROLE_ARN",
        "AWS_ROLE_SESSION_NAME",
        "AWS_ENDPOINT_URL_STS",
        "AWS_CONTAINER_CREDENTIALS_RELATIVE_URI",
        "AWS_CONTAINER_CREDENTIALS_FULL_URI",
        "AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE",
        "AWS_METADATA_ENDPOINT",
        "AWS_IMDSV1_FALLBACK",
    }
)
# ...they are HTTP client options, which the explicit `client_options` replace
# as a whole...
_CLIENT_OPTIONS = frozenset(
    {
        "AWS_ALLOW_HTTP",
        "AWS_ALLOW_INVALID_CERTIFICATES",
        "AWS_DISABLE_SYSTEM_CERTIFICATES",
        "AWS_CONNECT_TIMEOUT",
        "AWS_DEFAULT_CONTENT_TYPE",
        "AWS_HTTP1_ONLY",
        "AWS_HTTP2_ONLY",
        "AWS_HTTP2_KEEP_ALIVE_INTERVAL",
        "AWS_HTTP2_KEEP_ALIVE_TIMEOUT",
        "AWS_HTTP2_KEEP_ALIVE_WHILE_IDLE",
        "AWS_HTTP2_MAX_FRAME_SIZE",
        "AWS_POOL_IDLE_TIMEOUT",
        "AWS_POOL_MAX_IDLE_PER_HOST",
        "AWS_PROXY_URL",
        "AWS_PROXY_CA_CERTIFICATE",
        "AWS_PROXY_EXCLUDES",
        "AWS_RANDOMIZE_ADDRESSES",
        "AWS_READ_TIMEOUT",
        "AWS_TIMEOUT",
        "AWS_USER_AGENT",
    }
)
# ...they are encryption details read only with AWS_SERVER_SIDE_ENCRYPTION,
# which is hidden...
_UNUSED = frozenset(
    {
        "AWS_SSE_KMS_KEY_ID",
        "AWS_SSE_BUCKET_KEY_ENABLED",
        "AWS_SSE_CUSTOMER_KEY_BASE64",
    }
)
# ...or the store does not read them at all (other AWS tools do; AWS Lambda
# and X-Ray set the prefixed ones in every function).
_NOT_STORE_SETTINGS = frozenset(
    {
        "AWS_PROFILE",
        "AWS_CONFIG_FILE",
        "AWS_SHARED_CREDENTIALS_FILE",
        "AWS_EXECUTION_ENV",
        "AWS_STS_REGIONAL_ENDPOINTS",
        "AWS_SDK_LOAD_CONFIG",
        "AWS_CA_BUNDLE",
        "AWS_MAX_ATTEMPTS",
        "AWS_RETRY_MODE",
        "AWS_DEFAULT_OUTPUT",
        "AWS_PAGER",
    }
)
_NOT_STORE_SETTING_PREFIXES = ("AWS_LAMBDA_", "AWS_XRAY_")
_HARMLESS = _OVERRIDDEN | _CREDENTIAL_DISCOVERY | _CLIENT_OPTIONS | _UNUSED | _NOT_STORE_SETTINGS

# Settings given their default value explicitly when the variable is set. The
# S3 endpoint is given the explicit endpoint, which it would otherwise replace
# (and is hidden when a build has none).
_NEUTRAL_VALUES: dict[str, str | None] = {
    "AWS_SKIP_SIGNATURE": "false",
    "AWS_UNSIGNED_PAYLOAD": "false",
    "AWS_VIRTUAL_HOSTED_STYLE_REQUEST": "false",
    "AWS_USE_DUALSTACK_ENDPOINT": "false",
    "AWS_S3_EXPRESS": "false",
    "AWS_DISABLE_TAGGING": "false",
    "AWS_REQUEST_PAYER": "false",
    "AWS_CONDITIONAL_PUT": "etag",
    "AWS_DISABLE_BULK_DELETE": "false",
    "AWS_ENDPOINT_URL_S3": None,
}

# Settings with no default value to pass: hidden while the store is built.
# Any store setting in none of these groups (one a later obstore adds) is
# hidden too.
_NO_DEFAULT = frozenset({"AWS_SERVER_SIDE_ENCRYPTION", "AWS_CHECKSUM_ALGORITHM", "AWS_COPY_IF_NOT_EXISTS"})

# One lock for the process: every store build of the sync and the async object
# storage takes it.
_LOCK = threading.Lock()


@lru_cache(maxsize=256)
def _is_store_setting(variable: str) -> bool:
    """Whether the installed obstore reads ``variable`` from the environment."""
    try:
        S3Store("probe", config={variable.lower(): "probe"})
    except UnknownConfigurationKeyError:
        return False
    except Exception:
        # A known setting whose probe value does not parse.
        return True
    return True


def _setting(key: str) -> str:
    """``AWS_SKIP_SIGNATURE``, ``aws_skip_signature`` and ``skip_signature``
    all name one setting."""
    key = key.lower()
    return key[len("aws_") :] if key.startswith("aws_") else key


def _plan(arguments: dict[str, object]) -> tuple[dict[str, str], list[str]]:
    """The explicit defaults to pass, and the variables to hide, for the
    environment as it is now. A setting the caller passes itself replaces
    the variable already, so it gets neither."""
    endpoint = arguments.get("endpoint")
    config = arguments.get("config")
    given = {_setting(key) for key in [*arguments, *(config if isinstance(config, dict) else ())]}
    neutral: dict[str, str] = {}
    hide: list[str] = []
    # list(os.environ) copies the keys in one step, safe against other threads.
    for name in list(os.environ):
        if (
            not name.startswith("AWS_")
            or name in _HARMLESS
            or name.startswith(_NOT_STORE_SETTING_PREFIXES)
            or _setting(name) in given
            or not _is_store_setting(name)
        ):
            continue
        value = _NEUTRAL_VALUES.get(name)
        if value is None and name == "AWS_ENDPOINT_URL_S3" and isinstance(endpoint, str):
            value = endpoint
        if value is None:
            hide.append(name)
        else:
            neutral[name.lower()] = value
    return neutral, hide


def _build_store(**kwargs: object) -> S3Store:
    with _LOCK:
        neutral, hide = _plan(kwargs)
        hidden: dict[str, str] = {}
        for name in hide:
            value = os.environ.pop(name, None)
            if value is not None:
                hidden[name] = value
        try:
            return S3Store(**kwargs, **neutral)
        finally:
            for name, value in hidden.items():
                os.environ.setdefault(name, value)


@contextmanager
def object_store_env() -> Iterator[Callable[..., S3Store]]:
    """Yield the function that builds the object store from the given
    arguments, with the process's AWS settings kept out of it."""
    yield _build_store
