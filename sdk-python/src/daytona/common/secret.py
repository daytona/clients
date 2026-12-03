# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

from __future__ import annotations

from pydantic import BaseModel

from daytona_api_client import ListSecretsResponse as ListSecretsResponseDto
from daytona_api_client import Secret as SecretDto
from daytona_api_client_async import Secret as AsyncSecretDto


class Secret(SecretDto):
    """Represents an organization-scoped Daytona Secret.

    The plaintext ``value`` is write-only and is never returned by the API. When a Secret is
    referenced from a Sandbox, the injected environment variable holds the opaque ``placeholder``
    token, not the real value. Substitution applies only to HTTPS request headers sent to
    allowed ``hosts``. Send the literal placeholder. For HTTP Basic authentication, Base64-encode
    ``username:password`` with the literal placeholder in either field, then send
    ``Authorization: Basic <encoded credentials>``. Standard and URL-safe Base64, with or without
    padding, are accepted. The proxy decodes the credentials, substitutes placeholders, and
    re-encodes them using the same Base64 variant.

    Secrets created with omitted or empty ``hosts`` permit any HTTPS destination. Set a narrow
    list of exact provider hostnames for every Secret. Allowed hosts do not limit API actions or charges.

    Substitution does not apply to bodies, query strings, SSH, native database or raw TCP
    traffic, WebSocket messages, local signing, or inbound verification.

    Attributes:
        id (str): Unique identifier for the Secret.
        name (str): Name of the Secret (unique within the organization).
        description (str | None): Optional description of the Secret.
        placeholder (str): Opaque token injected as the env var value in Sandboxes.
        hosts (list[str]): Hosts the Secret value may be sent to; an empty list is unrestricted.
        created_at (datetime): Date and time when the Secret was created.
        updated_at (datetime): Date and time when the Secret was last updated.
    """

    @classmethod
    def from_dto(cls, dto: SecretDto | AsyncSecretDto) -> "Secret":
        return cls.model_validate(dto.model_dump())


class ListSecretsResponse(ListSecretsResponseDto):
    """Represents a paginated list of Daytona Secrets.

    Attributes:
        items (list[Secret]): List of Secret instances in the current page.
        total (int): Total number of Secrets matching the filters.
        next_cursor (str | None): Cursor for the next page of results, or ``None``
            when there are no more pages.
    """


class CreateSecretParams(BaseModel):
    """Parameters for creating a new Secret.

    Provision Secrets from a trusted host or the dashboard. Keep Daytona client credentials
    on the trusted host, not in the Sandbox. See ``Secret`` for supported transports.

    Attributes:
        name (str): Name of the Secret. Must match ``^[a-zA-Z_][a-zA-Z0-9_-]*$`` and be unique
            within the organization.
        value (str): The plaintext Secret value. Stored encrypted and never returned by the API.
        description (str | None): Optional description of the Secret.
        hosts (list[str] | None): Hosts the Secret value may be sent to. Entries are hostnames
            (``api.example.com``), ``*.`` wildcards (``*.example.com``), or ``*`` (any host); ports
            are not supported. Omitted or empty hosts permit any HTTPS destination. Set a narrow
            list of exact provider hostnames.
    """

    name: str
    value: str
    description: str | None = None
    hosts: list[str] | None = None


class UpdateSecretParams(BaseModel):
    """Parameters for updating an existing Secret. Omitted fields are left unchanged.

    Attributes:
        value (str | None): Replaces the stored Secret value when present.
        description (str | None): Optional description of the Secret.
        hosts (list[str] | None): Hosts the Secret value may be sent to. Same constraints as
            :class:`CreateSecretParams.hosts`. Omit to leave unchanged; an empty list removes host restrictions.
    """

    value: str | None = None
    description: str | None = None
    hosts: list[str] | None = None
