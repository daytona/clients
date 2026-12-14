# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Build v0's object store without letting the process's AWS settings in.

scripts/bundle-v0.sh installs this file as ``daytona/v0/_utils/environment.py``
in place of v0's own module, whose context manager cleared and restored all of
``os.environ`` around the store's construction with no lock: concurrent image
builds could leave the process with an empty environment, and every other
thread saw an empty one while a build held it.

The object store (``obstore.store.S3Store``) starts from every ``AWS_*``
variable of the process environment, and the bundled v0 SDK builds it with an
explicit bucket, endpoint, region and static credentials. Variables those
values override, or that only take part in credential discovery (which static
credentials skip), cannot change the store: with only those set, nothing is
changed. Any other ``AWS_*`` variable (``AWS_SKIP_SIGNATURE``,
``AWS_ENDPOINT_URL_S3``, the encryption settings, ...) is removed for the
construction and put back afterwards, under one process-wide lock, so builds
never interleave their changes and other threads keep every variable that is
not one of those.

Variables other than ``AWS_*`` stay visible, so the store's HTTP client uses
the process's proxy settings (``HTTP_PROXY`` / ``HTTPS_PROXY`` / ``NO_PROXY``),
as the 0.x client's API requests already do.
"""

from __future__ import annotations

import os
import threading
from collections.abc import Iterator
from contextlib import contextmanager

# AWS_* variables a store built with an explicit bucket, endpoint, region and
# static credentials ignores: the explicit arguments override them...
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
_HARMLESS = _OVERRIDDEN | _CREDENTIAL_DISCOVERY | _NOT_STORE_SETTINGS

# One lock for the process: the sync and the async object storage both take it.
_LOCK = threading.Lock()


def _store_settings() -> list[str]:
    """The AWS_* variables now set that could change the store."""
    # list(os.environ) copies the keys in one step, safe against other threads.
    return [
        name
        for name in list(os.environ)
        if name.startswith("AWS_")
        and name not in _HARMLESS
        and not name.startswith(_NOT_STORE_SETTING_PREFIXES)
    ]


@contextmanager
def object_store_env() -> Iterator[None]:
    """Hide the AWS_* variables that could change an object store built inside.

    Changes nothing when none is set. Otherwise those variables are removed
    for the duration and put back afterwards, unless another thread set one
    meanwhile (its value is kept). Every other variable stays visible.
    """
    with _LOCK:
        hidden: dict[str, str] = {}
        for name in _store_settings():
            value = os.environ.pop(name, None)
            if value is not None:
                hidden[name] = value
        try:
            yield
        finally:
            for name, value in hidden.items():
                os.environ.setdefault(name, value)
