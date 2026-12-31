# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Rules for URLs the API returns that the SDK then sends the caller's credential to."""

from __future__ import annotations

import re
from typing import Final
from urllib.parse import urlsplit

from urllib3.exceptions import LocationParseError
from urllib3.util import parse_url

from ..common.errors import DaytonaError

# Hosts a plain ``http`` URL from the API may name whatever the API URL is
# (brackets removed, case aside).
_LOOPBACK_HOSTS: Final = frozenset({"localhost", "127.0.0.1", "::1"})
_CONTROL_CHARS: Final = re.compile(r"[\x00-\x1f\x7f]")

REFUSED_TOOLBOX_URL_MESSAGE: Final = (
    "The toolbox URL the API returned for this sandbox is not a usable https URL; plain http is accepted "
    + "only for a loopback host or when the client's API URL uses http"
)
REFUSED_BUILD_LOGS_URL_MESSAGE: Final = (
    "The build logs URL the API returned is not a usable https URL; plain http is accepted "
    + "only for a loopback host or when the client's API URL uses http"
)
REFUSED_ANALYTICS_URL_MESSAGE: Final = (
    "The analytics API URL the API returned is not a usable https URL; plain http is accepted "
    + "only for a loopback host or when the client's API URL uses http"
)
REDIRECT_NOT_FOLLOWED_MESSAGE: Final = "The server answered with a redirect, which the SDK does not follow"


def api_supplied_url_allowed(url: str, api_url: str | None) -> bool:
    """Whether the SDK may send a credential to ``url``, a URL the API returned.

    The URL is checked exactly as given: no ASCII control character, no backslash, no
    leading or trailing space, a host, and ``https``, or plain ``http`` to a loopback host
    (``localhost``, ``127.0.0.1``, ``::1``, as written, case aside, and read alike by
    ``urllib.parse`` and urllib3, which sends the sync requests) or when the client's
    own API URL ``api_url`` is plain ``http``.
    """
    if url != url.strip(" ") or _CONTROL_CHARS.search(url) or "\\" in url:
        return False
    try:
        target = urlsplit(url)
        scheme = target.scheme.lower()
        host = target.hostname
    except ValueError:
        return False
    if not host:
        return False
    if scheme == "https":
        return True
    if scheme != "http":
        return False
    if host in _LOOPBACK_HOSTS and _sent_to(url) == host:
        return True
    try:
        return api_url is not None and urlsplit(api_url).scheme.lower() == "http"
    except ValueError:
        return False


def _sent_to(url: str) -> str | None:
    """The host urllib3 connects to for ``url`` (brackets removed, lowercased), or ``None``.

    Only a loopback host decides whether plain ``http`` is accepted, so only there must the
    host ``urllib.parse`` reads be the one the request goes to.
    """
    try:
        host = parse_url(url).host
    except LocationParseError:
        return None
    return host.strip("[]").lower() if host else None


def api_url_of(api: object) -> str | None:
    """The API URL a generated API object (``SandboxApi``, ``SnapshotsApi``) sends to."""
    host = getattr(getattr(getattr(api, "api_client", None), "configuration", None), "host", None)
    return host if isinstance(host, str) else None


def ensure_toolbox_url_allowed(url: str, api_url: str | None) -> None:
    """Raise :class:`DaytonaError` unless the toolbox URL may be used; the error names no URL."""
    if not api_supplied_url_allowed(url, api_url):
        raise DaytonaError(REFUSED_TOOLBOX_URL_MESSAGE)


def ensure_analytics_url_allowed(url: str, api_url: str | None) -> None:
    """Raise :class:`DaytonaError` unless the analytics API URL may be used; the error names no URL."""
    if not api_supplied_url_allowed(url, api_url):
        raise DaytonaError(REFUSED_ANALYTICS_URL_MESSAGE)


def build_logs_follow_url(url: str, api_url: str | None, sandbox_id: str | None = None) -> str:
    """The follow URL of a build log stream the API returned, or :class:`DaytonaError` if it may not be used.

    When the logs are a sandbox's, the sandbox exists by then: the error names it, so the caller can find
    and delete it.
    """
    if not api_supplied_url_allowed(url, api_url):
        created = (
            f" Sandbox {sandbox_id} was created; use daytona.get('{sandbox_id}') to check on it, "
            + "and pass the returned Sandbox to daytona.delete() to remove it."
            if sandbox_id
            else ""
        )
        raise DaytonaError(REFUSED_BUILD_LOGS_URL_MESSAGE + created)
    return url + "?follow=true"
