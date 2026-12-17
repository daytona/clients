# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Sandbox MCP connection details for agent frameworks."""

from __future__ import annotations

from dataclasses import dataclass, field
from datetime import datetime
from typing import Mapping, Optional, Protocol, Sequence

from ._transport import AsyncTransport
from .errors import create_error
from .types import SandboxAccessToken


@dataclass(frozen=True, slots=True, kw_only=True)
class McpEndpoint:
    """Connection details containing a short-lived bearer; do not share headers.

    Call ``sandbox.mcp.endpoint()`` again before ``expires_at`` for a longer run.
    Configure the agent framework's tool-approval policy and use
    ``recommended_timeout_seconds`` as its client timeout.
    """

    url: str = field(repr=False)
    headers: Mapping[str, str] = field(repr=False)
    expires_at: datetime
    recommended_timeout_seconds: int = 660

    def __post_init__(self) -> None:
        object.__setattr__(self, "headers", dict(self.headers))


class _McpSandbox(Protocol):
    """What the service uses of its AsyncSandbox, which builds it; named
    here because .sandbox imports this module before it defines that class."""

    def _require_toolbox(self) -> AsyncTransport: ...

    async def create_access_token(
        self,
        *,
        operations: Optional[Sequence[str]] = None,
        ports: Optional[Sequence[int]] = None,
        ttl_seconds: Optional[int] = None,
    ) -> SandboxAccessToken: ...


class AsyncSandboxMcpService:
    """Create sandbox-scoped MCP connections for an agent framework."""

    def __init__(self, _sandbox: _McpSandbox) -> None:
        self._sandbox = _sandbox

    async def endpoint(self, *, ttl_seconds: int | None = None) -> McpEndpoint:
        """Mint a Sandbox MCP endpoint, optionally valid for up to 3,600 seconds.

        With no lifetime, the deployment's default applies (normally one hour).
        The sandbox's region must serve the Sandbox MCP at its toolbox URL
        plus ``/mcp``; a region without it answers 403 or 404. Explicit ``toolbox:exec`` and ``toolbox:fs`` operations
        select all eight tools, without granting private preview ports or the
        bare ``toolbox`` wildcard. A token's operations decide which tools the
        agent sees; mint a token with either operation for a narrower agent.

        Call this again before ``expires_at`` for a longer run. Agent frameworks
        should set a tool-approval policy and the recommended 660-second client
        timeout; annotations alone do not enforce approval.
        """
        if ttl_seconds is not None and (type(ttl_seconds) is not int or not 0 < ttl_seconds <= 3600):
            raise create_error(
                "ttl_seconds must be a positive whole number of seconds, at most 3600; "
                "ask for a new endpoint for a longer run",
                400,
                "BAD_REQUEST",
                "SDK",
            )
        toolbox = self._sandbox._require_toolbox()
        # The endpoint is the toolbox URL's: one the client refuses is refused
        # here too, before a token is minted.
        toolbox.check_base_url()
        base_url = toolbox.base_url
        if base_url is None:
            raise create_error("sandbox handle has no toolbox URL", 400, "BAD_REQUEST", "SDK")
        # /mcp is appended to the path, which a query or fragment would follow.
        if "?" in base_url or "#" in base_url:
            raise create_error(
                "sandbox toolbox URL has a query or fragment, so it has no MCP endpoint",
                400,
                "BAD_REQUEST",
                "SDK",
            )
        token = await self._sandbox.create_access_token(
            operations=["toolbox:exec", "toolbox:fs"], ports=[], ttl_seconds=ttl_seconds
        )
        return McpEndpoint(
            url=f"{base_url}/mcp",
            headers={"Authorization": f"Bearer {token.access_token}"},
            expires_at=token.expires_at,
        )
