# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

# frozen_string_literal: true

module Daytona
  # Organization-scoped Secret metadata. Sandbox environment variables hold opaque placeholders,
  # not the plaintext value. Substitution applies only to HTTPS request headers to allowed hosts.
  # Send the literal placeholder. For HTTP Basic authentication, Base64-encode `username:password`
  # with the literal placeholder in either field, then send `Authorization: Basic <encoded credentials>`.
  # Standard and URL-safe Base64, with or without padding, are accepted. The proxy decodes the
  # credentials, substitutes placeholders, and re-encodes them using the same Base64 variant.
  #
  # Secrets created with omitted or empty +hosts+ permit any HTTPS destination. Set a narrow
  # list of exact provider hostnames for every Secret. Allowed hosts do not limit API actions or charges.
  #
  # Substitution does not apply to bodies, query strings, SSH, native database or raw TCP traffic,
  # WebSocket messages, local signing, or inbound verification.
  class Secret
    # @return [String]
    attr_reader :id

    # @return [String]
    attr_reader :name

    # @return [String, nil]
    attr_reader :description

    # @return [String] Opaque placeholder token injected as the env var value in Sandboxes. The
    #   placeholder is substituted only in HTTPS request headers to the secret's allowed hosts.
    #   Secrets created with omitted or empty +hosts+ permit any HTTPS destination; set a narrow
    #   list of exact provider hostnames.
    attr_reader :placeholder

    # @return [Array<String>] Allowed hosts this secret may be sent to. Accepts exact hostnames
    #   and `*.` wildcards (no ports); `*` permits any host. An empty list is unrestricted.
    attr_reader :hosts

    # @return [String]
    attr_reader :created_at

    # @return [String]
    attr_reader :updated_at

    # Initialize secret from DTO
    #
    # The plaintext value is write-only and is never returned by the API, so it is not exposed here.
    #
    # @param secret_dto [DaytonaApiClient::Secret]
    def initialize(secret_dto)
      @id = secret_dto.id
      @name = secret_dto.name
      @description = secret_dto.description
      @placeholder = secret_dto.placeholder
      @hosts = secret_dto.hosts
      @created_at = secret_dto.created_at
      @updated_at = secret_dto.updated_at
    end
  end
end
