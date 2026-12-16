# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

# frozen_string_literal: true

require 'dotenv'

module Daytona
  # Dotenv runs `$(...)` in a value through the shell while parsing, and the working
  # directory is frequently a cloned repository, so parsing `.env` there would execute
  # whatever its author put in it.
  module EnvFile
    # Dotenv::Parser picks its substitutions up from `self.class.substitutions`, and Ruby
    # does not inherit class-level instance variables, so declaring the list here drops
    # command substitution while leaving Dotenv::Parser alone — a host application's own
    # Dotenv.load keeps the behaviour its author chose. `${VAR}` is kept: it reads only
    # keys already parsed or the process environment.
    class Parser < Dotenv::Parser
      @substitutions = [Dotenv::Substitutions::Variable].freeze
    end

    # dotenv 3 returns `ENV.fetch(key, value)` per key unless asked to overwrite, so a key
    # already in the environment comes back as the environment's value and a caller cannot
    # tell the file named it. dotenv 2 has no such keyword — it takes a positional
    # `is_load` that gates `${VAR}` against ENV, and already reports what the file says —
    # so the argument is only passed where it exists. The gemspec allows both.
    PARSER_ACCEPTS_OVERWRITE = Dotenv::Parser.instance_method(:initialize)
                                             .parameters.any? { |kind, name| kind == :key && name == :overwrite }

    # Read with the mode dotenv itself uses, so the accepted format does not narrow: `bom`
    # skips a byte-order mark an editor on Windows may have written, and pinning `utf-8`
    # keeps the file readable under a POSIX locale, where the default external encoding
    # would make one accented byte anywhere — a comment included — raise while it is scanned.
    def self.parse(path)
      verify_suppression!
      text = File.read(path, mode: 'rb:bom|utf-8')
      PARSER_ACCEPTS_OVERWRITE ? Parser.call(text, overwrite: true) : Parser.call(text)
    end

    # The subclass reaches into dotenv's internals rather than a public API, and dotenv has
    # already reorganised them once inside the range the gemspec allows, so confirm the
    # suppression actually holds in the process that relies on it rather than trusting the
    # version pinned in CI. Checked here rather than on load: this is the operation the
    # guard protects, so a lapse stops it, and a gem that never reads a .env still loads.
    # A failure is not memoised, so it is raised again on the next attempt.
    def self.verify_suppression!
      return if @verified

      probe = Parser.call('DAYTONA_PROBE=$(echo substituted)')['DAYTONA_PROBE']
      raise "dotenv command substitution is not suppressed (got #{probe.inspect})" unless
        probe == '$(echo substituted)'

      @verified = true
    end
  end

  class Config
    API_URL = 'https://app.daytona.io/api'

    CREDENTIAL_VARS = %w[DAYTONA_API_KEY DAYTONA_JWT_TOKEN].freeze
    private_constant :CREDENTIAL_VARS

    # API key for authentication with the Daytona API
    #
    # @return [String, nil] Daytona API key
    attr_accessor :api_key

    # JWT token for authentication with the Daytona API
    #
    # @return [String, nil] Daytona JWT token
    attr_accessor :jwt_token

    # URL of the Daytona API
    #
    # @return [String, nil] Daytona API URL
    attr_accessor :api_url

    # Organization ID for authentication with the Daytona API
    #
    # @return [String, nil] Daytona API URL
    attr_accessor :organization_id

    # Default region for Sandboxes and Snapshots. A per-call `target:` (Sandbox create params) or
    # `region_id:` (Snapshot create params) overrides it.
    #
    # @return [String, nil] Daytona target
    attr_accessor :target

    # Enable OpenTelemetry tracing for SDK operations.
    #
    # @return [Boolean, nil]
    attr_accessor :otel_enabled

    # Observe sandbox state by legacy polling instead of WebSocket event streaming.
    # Defaults to false (event streaming). Can also be enabled via the
    # DAYTONA_USE_DEPRECATED_POLLING environment variable.
    #
    # @deprecated Polling-only mode will be removed in a future release;
    #   event streaming is the default and falls back to polling automatically
    #   when WebSockets are unavailable.
    # @return [Boolean]
    attr_accessor :use_deprecated_polling

    # Experimental configuration options
    #
    # @return [Hash, nil] Experimental configuration hash
    attr_accessor :_experimental

    # Initializes a new Daytona::Config object.
    #
    # The credential is resolved as one unit from the first source that supplies an API key or a
    # JWT: these arguments, then the process environment, then .env.local / .env in the working
    # directory. A file credential is used only when neither of the first two supplies one. Within
    # a source the API key is preferred, and only one of api_key / jwt_token is kept.
    #
    # @param api_key [String, nil] Daytona API key. Defaults to ENV['DAYTONA_API_KEY'].
    # @param jwt_token [String, nil] Daytona JWT token. Defaults to ENV['DAYTONA_JWT_TOKEN'].
    # @param api_url [String, nil] Daytona API URL. Defaults to ENV['DAYTONA_API_URL'] or Daytona::Config::API_URL.
    # @param organization_id [String, nil] Daytona organization ID. Defaults to ENV['DAYTONA_ORGANIZATION_ID'];
    #   read from the dotenv files only when the credential came from them too.
    # @param target [String, nil] Default region for Sandboxes and Snapshots; a per-call `target:` / `region_id:`
    #   overrides it. Defaults to ENV['DAYTONA_TARGET'].
    # @param otel_enabled [Boolean, nil] Enable OpenTelemetry tracing for SDK operations.
    # @param use_deprecated_polling [Boolean, nil] Observe sandbox state by legacy polling instead of
    #   WebSocket event streaming. Defaults to false (event streaming). Can also be enabled via the
    #   DAYTONA_USE_DEPRECATED_POLLING environment variable.
    # @param _experimental [Hash, nil] Experimental configuration options.
    def initialize( # rubocop:disable Metrics/ParameterLists
      api_key: nil,
      jwt_token: nil,
      api_url: nil,
      organization_id: nil,
      target: nil,
      otel_enabled: nil,
      use_deprecated_polling: nil,
      _experimental: nil
    )
      @env_reader = daytona_env_reader

      resolve_credentials(api_key:, jwt_token:, organization_id:)
      # Resolved from the process environment only, never from .env / .env.local:
      # the endpoint decides where the credential above is sent.
      @api_url = resolve_api_url(api_url)
      @target = target || @env_reader.call('DAYTONA_TARGET')
      @otel_enabled = otel_enabled
      @_experimental = _experimental
      @use_deprecated_polling = resolve_use_deprecated_polling(use_deprecated_polling)
    end

    # Reads a DAYTONA_-prefixed environment variable: runtime ENV first, then .env.local,
    # then .env. Only names starting with DAYTONA_ are accepted. The credential variables are
    # not resolved this way by the initializer; see #initialize.
    #
    # @param name [String] The environment variable name. Must start with DAYTONA_.
    # @return [String, nil] The value of the environment variable, or nil if not set.
    # @raise [ArgumentError] If name does not start with DAYTONA_.
    def read_env(name)
      @env_reader.call(name)
    end

    # Whether requests authenticate with the JWT, which is when no API key is set.
    # X-Daytona-Organization-ID is sent only then.
    #
    # @return [Boolean]
    def jwt_auth?
      present?(jwt_token) && !present?(api_key)
    end

    private

    # Resolves the credential as one unit by source precedence, so a value from a working-directory
    # file never replaces one the caller set, and the two credential variables never come from
    # different sources.
    def resolve_credentials(api_key:, jwt_token:, organization_id:)
      given = { 'DAYTONA_API_KEY' => api_key, 'DAYTONA_JWT_TOKEN' => jwt_token }
      source = [given, ENV, env_file_vars].find { |vars| CREDENTIAL_VARS.any? { |name| present?(vars[name]) } }
      source ||= given

      @api_key = presence(source['DAYTONA_API_KEY'])
      @jwt_token = @api_key ? nil : presence(source['DAYTONA_JWT_TOKEN'])
      @organization_id = resolve_organization_id(organization_id, from_files: source.equal?(env_file_vars))
    end

    # The organization ID belongs to the JWT, so it is read from the dotenv files only when the
    # credential came from them too.
    def resolve_organization_id(organization_id, from_files:)
      file_value = env_file_vars['DAYTONA_ORGANIZATION_ID'] if from_files
      [organization_id, process_env('DAYTONA_ORGANIZATION_ID'), file_value].find { |value| present?(value) }
    end

    def present?(value)
      !value.nil? && !value.to_s.empty?
    end

    def presence(value)
      present?(value) ? value : nil
    end

    # Resolves the API endpoint without consulting the working directory, then reports a
    # dotenv value that was passed over. Staying silent when the file value matches the
    # endpoint in use keeps the documented .env layout quiet, while a file that would have
    # changed the destination is surfaced.
    def resolve_api_url(api_url)
      resolved = api_url || process_env('DAYTONA_API_URL') || API_URL
      file_value = env_file_vars['DAYTONA_API_URL']
      return resolved if file_value.nil? || file_value.empty? || file_value == resolved

      warn(
        '`DAYTONA_API_URL` set in a .env or .env.local file was ignored: the Daytona API endpoint ' \
        'is never read from dotenv files, because the working directory is not always authored ' \
        "by you. Using `#{resolved}` instead. To change the endpoint, pass `api_url:` to " \
        '`Daytona::Config.new` or set `DAYTONA_API_URL` in the environment of the process.'
      )
      resolved
    end

    # Parses DAYTONA_-prefixed vars out of .env and .env.local in the working directory.
    # These files are not necessarily authored by whoever runs the process, so anything
    # that determines where a credential is sent must not be read from them.
    def env_file_vars
      @env_file_vars ||= parse_dotenv_files
    end

    def parse_dotenv_files
      file_vars = {}
      env_file = File.join(Dir.pwd, '.env')
      file_vars.merge!(daytona_filter(EnvFile.parse(env_file))) if File.exist?(env_file)
      env_local_file = File.join(Dir.pwd, '.env.local')
      file_vars.merge!(daytona_filter(EnvFile.parse(env_local_file))) if File.exist?(env_local_file)
      file_vars
    end

    # Returns a lambda that looks up DAYTONA_-prefixed env vars without writing to ENV.
    # Files are parsed once; lookups check runtime env first, then .env.local, then .env.
    def daytona_env_reader
      file_vars = env_file_vars

      lambda do |name|
        raise ArgumentError, "Variable must start with 'DAYTONA_', got '#{name}'" unless name.start_with?('DAYTONA_')

        ENV.key?(name) ? ENV[name] : file_vars[name]
      end
    end

    # Reads a DAYTONA_-prefixed variable from the process environment only.
    def process_env(name)
      raise ArgumentError, "Variable must start with 'DAYTONA_', got '#{name}'" unless name.start_with?('DAYTONA_')

      ENV.fetch(name, nil)
    end

    # An empty value counts as unset, so an empty line in .env.local does not hide .env.
    def daytona_filter(env_hash)
      env_hash.select { |k, v| k.start_with?('DAYTONA_') && present?(v) }
    end

    def resolve_use_deprecated_polling(use_deprecated_polling)
      return use_deprecated_polling unless use_deprecated_polling.nil?

      @env_reader.call('DAYTONA_USE_DEPRECATED_POLLING') == 'true'
    end
  end
end
