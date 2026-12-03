# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

# frozen_string_literal: true

module Daytona
  module RawCredentialWarning
    MESSAGE = 'A sandbox environment variable may contain a raw API key, token, password, or other secret. ' \
              'Raw environment values are readable by sandbox code and may be persisted. ' \
              'Prefer a Daytona Secret with an allowed host for supported HTTPS-header authentication; ' \
              'otherwise keep credentials outside the sandbox or use short-lived, scoped credentials. ' \
              'https://www.daytona.io/docs/en/secrets/'
    PREFIXES = %w[sk-ant- sk-or-v1-].freeze
    DUMMY_VALUES = %w[test dummy placeholder your-api-key your_api_key changeme].freeze
    CREDENTIAL_NAME = /
      (?:\A|[^a-z0-9])
      (?:key|secret|token|password|passwd|passphrase|pass|pwd|credentials?|auth|authorization|cookie)
      (?:\z|[^a-z0-9])
      |(?:apikey|accesskey|secretkey|privatekey|signingkey|encryptionkey|masterkey|sshkey|password|passwd|
      passphrase|secret|token|credentials?|auth|authorization)\z
    /ix
    METADATA_NAME = /
      (?:[^a-z0-9](?:id|name|type|method|scheme|ttl|path|file|filename|dir|directory|url|uri|endpoint|host|domain|
      port|count|length|size|limit|enabled|disabled|required|present|exists|format|algorithm|version|expiry|expires|
      duration|timeout|prefix|suffix|ref|reference|arn|policy|secure|httponly|samesite)
      |(?:public|publishable)[^a-z0-9]*key)\z
    /ix
    OPAQUE_CREDENTIAL = /
      \A(?:sk-|gh[pousr]_|github_pat_|glpat-|npm_|[sr]k_(?:live|test)_|xox[bpars]-|xapp-|AIza|ya29\.)
      [A-Za-z0-9_.-]{20,}\z
    /x
    CLOUD_CREDENTIAL = /\A(?:AKIA|ASIA)[A-Z0-9]{16}\z/
    DAYTONA_CREDENTIAL = /\A(?:(?:dtn|dtno|dtnv)_(?:[a-f0-9]{32}|[a-f0-9]{64})|dtni_[A-Za-z0-9_-]{43})\z/
    JWT_CREDENTIAL = /\AeyJ[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\z/
    PRIVATE_KEY = ['PRIVATE KEY', 'RSA PRIVATE KEY', 'EC PRIVATE KEY', 'DSA PRIVATE KEY',
                   'OPENSSH PRIVATE KEY', 'ENCRYPTED PRIVATE KEY', 'PGP PRIVATE KEY BLOCK'].map do |label|
      ["-----BEGIN #{label}-----".freeze, "-----END #{label}-----".freeze].freeze
    end.freeze
    URL_SCHEME = %r{\A[A-Za-z][A-Za-z0-9+.-]*://}
    SIGNATURE_NAME = /(?:\A|[^a-z0-9])sig(?:nature)?(?:\z|[^a-z0-9])/i

    def self.warn(env)
      return unless env.is_a?(Hash) && env.any? { |name, value| suspicious?(name, value) }

      Kernel.warn(MESSAGE)
    end

    def self.suspicious?(name, value)
      return false unless value.is_a?(String)

      value = value.strip
      return false if exempt?(value)
      return true if recognizable_credential?(value)
      return url_credential?(value) if value.match?(URL_SCHEME)

      !noncredential?(value) && credential_name?(name)
    end

    def self.exempt?(value)
      value.empty? || value.start_with?('dtn_secret_', 'dtns_', 'rlps_') ||
        DUMMY_VALUES.any? { |dummy| value.casecmp?(dummy) }
    end

    def self.credential_name?(name)
      name = name.to_s
      !name.match?(METADATA_NAME) && name.match?(CREDENTIAL_NAME)
    end

    def self.recognizable_credential?(value)
      prefixed_credential?(value) || value.match?(OPAQUE_CREDENTIAL) || value.match?(CLOUD_CREDENTIAL) ||
        value.match?(DAYTONA_CREDENTIAL) || value.match?(JWT_CREDENTIAL) ||
        PRIVATE_KEY.any? { |opening, closing| private_key_frame?(value, opening, closing) }
    end

    def self.prefixed_credential?(value)
      PREFIXES.any? { |prefix| value.start_with?(prefix) && value.length > prefix.length }
    end

    def self.private_key_frame?(value, opening, closing)
      cursor = 0
      while (start = value.index(opening, cursor))
        start += opening.length
        finish = value.index(closing, start)
        return false unless finish
        return true if value.index(/\S/, start) < finish

        cursor = finish + closing.length
      end
      false
    end

    def self.url_credential?(value)
      url_userinfo_credential?(value) || url_query_credential?(value)
    end

    def self.url_userinfo_credential?(value)
      start = value.index('://') + 3
      authority_end = value.index(%r{[/?#]}, start) || value.length
      at = value.rindex('@', authority_end - 1)
      return false unless at && at >= start

      colon = value.index(':', start)
      start = colon + 1 if colon && colon < at
      !exempt?(value[start...at].strip)
    end

    def self.url_query_credential?(value)
      cursor = value.index('?')
      fragment = value.index('#') || value.length
      return false unless cursor && cursor < fragment

      while cursor < fragment
        finish = value.index(/[&#]/, cursor + 1) || fragment
        return true if query_component_credential?(value, cursor + 1, finish)

        cursor = finish
      end
      false
    end

    def self.query_component_credential?(value, start, finish)
      component = value[start...finish]
      separator = component.index('=')
      return false unless separator

      candidate = component[(separator + 1)..].strip
      return false if exempt?(candidate)
      return true if recognizable_credential?(candidate)

      name = component[...separator]
      credential_name?(name) || name.match?(SIGNATURE_NAME)
    end

    def self.noncredential?(value)
      value.start_with?('/', './', '../', '~/', '\\', '.\\', '..\\', '~\\') || value.match?(%r{\A[A-Za-z]:[/\\]})
    end
    private_class_method :suspicious?, :prefixed_credential?, :noncredential?, :exempt?, :credential_name?,
                         :recognizable_credential?, :url_credential?, :url_userinfo_credential?,
                         :url_query_credential?, :query_component_credential?, :private_key_frame?
  end
  private_constant :RawCredentialWarning
end
