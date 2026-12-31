# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

from __future__ import annotations

import os
import warnings
from dataclasses import dataclass

from dotenv import dotenv_values


class DaytonaEnvReader:
    """Reads DAYTONA_* env vars on demand without polluting os.environ.

    Parses .env and .env.local once at construction.

    `get` applies the precedence runtime env → .env.local → .env. That precedence must NOT
    be used for values that decide where a credential is sent, because the dotenv files come
    from the working directory; use `get_from_process_env` for those. Credentials are resolved
    with `resolve_credentials`, which never lets a file value replace one the caller set.
    """

    def __init__(self) -> None:
        self._env_local_vars: dict[str, str] = self._load(".env.local")
        self._env_vars: dict[str, str] = self._load(".env")

    def get(self, name: str) -> str | None:
        self._check_name(name)
        # 1. Runtime env
        val = os.environ.get(name)
        if val is not None:
            return val
        # 2. .env.local, 3. .env
        return self.get_from_file(name)

    def get_from_process_env(self, name: str) -> str | None:
        """Read `name` from the process environment only, never from .env / .env.local.

        The dotenv files are read from the current working directory, which is not
        necessarily authored by whoever runs the process. Anything that determines the
        host a credential is sent to must be resolved through this method so that a
        file in the working directory cannot redirect the SDK.
        """
        self._check_name(name)
        return os.environ.get(name)

    def get_from_file(self, name: str) -> str | None:
        """Read `name` from .env.local / .env only, ignoring the process environment."""
        self._check_name(name)
        if name in self._env_local_vars:
            return self._env_local_vars[name]
        return self._env_vars.get(name)

    @staticmethod
    def _check_name(name: str) -> None:
        if not name.startswith("DAYTONA_"):
            raise ValueError(f"DaytonaEnvReader: variable name must start with 'DAYTONA_', got '{name}'")

    @staticmethod
    def _load(path: str) -> dict[str, str]:
        # An empty value counts as unset, so an empty line in .env.local does not hide .env.
        parsed = dotenv_values(path)
        return {k: v for k, v in parsed.items() if k.startswith("DAYTONA_") and v}


@dataclass(frozen=True)
class ResolvedCredentials:
    """The credential a client authenticates with. At most one of `api_key` / `jwt_token` is set."""

    api_key: str | None
    jwt_token: str | None
    organization_id: str | None


def resolve_credentials(
    api_key: str | None,
    jwt_token: str | None,
    organization_id: str | None,
    env_reader: DaytonaEnvReader | None,
) -> ResolvedCredentials:
    """Resolve the credential as one unit from the first source that supplies one.

    Sources, in order: the given arguments (`DaytonaConfig`), the process environment, then
    .env.local / .env. A source supplies a credential when it sets an API key or a JWT; within
    that source the API key is preferred. The dotenv files are consulted only when neither of
    the first two supplies a credential, so a file never replaces a credential set by the
    caller, and the two credential variables are never taken from different sources.

    The organization ID comes from the arguments, then the process environment, and from the
    files only when the credential came from the files too.

    Args:
        api_key: API key passed in code.
        jwt_token: JWT passed in code.
        organization_id: Organization ID passed in code.
        env_reader: Reader for the process environment and dotenv files; `None` restricts
            resolution to the arguments.

    Returns:
        ResolvedCredentials: The credential to authenticate with.
    """
    from_files = False
    if not (api_key or jwt_token) and env_reader is not None:
        api_key = env_reader.get_from_process_env("DAYTONA_API_KEY")
        jwt_token = env_reader.get_from_process_env("DAYTONA_JWT_TOKEN")
        if not (api_key or jwt_token):
            api_key = env_reader.get_from_file("DAYTONA_API_KEY")
            jwt_token = env_reader.get_from_file("DAYTONA_JWT_TOKEN")
            from_files = True

    if not organization_id and env_reader is not None:
        organization_id = env_reader.get_from_process_env("DAYTONA_ORGANIZATION_ID") or (
            env_reader.get_from_file("DAYTONA_ORGANIZATION_ID") if from_files else None
        )

    return ResolvedCredentials(
        api_key=api_key or None,
        jwt_token=None if api_key else (jwt_token or None),
        organization_id=organization_id or None,
    )


def warn_if_dotenv_api_url_ignored(env_reader: DaytonaEnvReader, api_url: str) -> None:
    """Warn when a dotenv file asked for an API endpoint that was not used.

    Staying silent when the file value matches the endpoint in use keeps the documented
    `.env` layout quiet, while a file that would have changed the destination is reported.
    """
    for name in ("DAYTONA_API_URL", "DAYTONA_SERVER_URL"):
        file_value = env_reader.get_from_file(name)
        if file_value and file_value != api_url:
            warnings.warn(
                f"`{name}` set in a .env or .env.local file was ignored:"
                + " the Daytona API endpoint is never read from dotenv files, because the working"
                + f" directory is not always authored by you. Using `{api_url}` instead."
                + f" To change the endpoint, pass `api_url` to `DaytonaConfig` or set `{name}`"
                + " in the environment of the process.",
                UserWarning,
                stacklevel=3,
            )
