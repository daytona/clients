# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

# frozen_string_literal: true

require 'time'
require 'timeout'
require_relative 'utils/file_url_signing'

module Daytona
  # A single point-in-time sample of historical Sandbox resource usage.
  SandboxMetrics = Data.define(
    :cpu_count, :cpu_used_pct, :disk_total, :disk_used,
    :mem_total, :mem_used, :mem_cache, :timestamp
  )

  class Sandbox # rubocop:disable Metrics/ClassLength
    include Instrumentation

    DEFAULT_TIMEOUT = 60

    # Pass as a timeout to wait without a limit.
    NO_TIMEOUT = 0

    SANDBOX_METRIC_FIELD_BY_NAME = {
      'daytona.sandbox.cpu.utilization' => :cpu_used_pct,
      'daytona.sandbox.cpu.limit' => :cpu_count,
      'daytona.sandbox.memory.usage' => :mem_used,
      'daytona.sandbox.memory.limit' => :mem_total,
      'daytona.sandbox.memory.cache' => :mem_cache,
      'daytona.sandbox.filesystem.usage' => :disk_used,
      'daytona.sandbox.filesystem.total' => :disk_total
    }.freeze

    SANDBOX_METRIC_NAMES = SANDBOX_METRIC_FIELD_BY_NAME.keys.freeze

    # @return [String] The ID of the sandbox
    attr_reader :id

    # @return [String] The organization ID of the sandbox
    attr_reader :organization_id

    # @return [String] The snapshot used for the sandbox
    attr_reader :snapshot

    # @return [String] The user associated with the project
    attr_reader :user

    # @return [Hash<String, String>, nil] Environment variables for the sandbox.
    #   Not returned by list results; call #refresh on each item to populate.
    attr_reader :env

    # @return [Hash<String, String>] Labels for the sandbox
    attr_reader :labels

    # @return [Boolean] Whether the sandbox http preview is public
    attr_reader :public

    # @return [Boolean, nil] Whether to block all network access for the sandbox.
    #   Not returned by list results; call #refresh on each item to populate.
    attr_reader :network_block_all

    # @return [Boolean, nil] Whether the sandbox exposes KVM (/dev/kvm) to its guest.
    #   Not returned by list results; call #refresh on each item to populate.
    attr_reader :kvm

    # @return [String, nil] Comma-separated list of allowed CIDR network addresses for the sandbox.
    #   Not returned by list results; call #refresh on each item to populate.
    attr_reader :network_allow_list

    # @return [String, nil] Comma-separated list of allowed domains for the sandbox.
    #   Not returned by list results; call #refresh on each item to populate.
    attr_reader :domain_allow_list

    # @return [String, nil] Outbound proxy URL to route the sandbox HTTP(S) traffic through.
    #   Not returned by list results; call #refresh on each item to populate.
    attr_reader :outbound_proxy_url

    # @return [String, nil] OpenTelemetry endpoint override for the sandbox.
    #   Not returned by list results; call #refresh on each item to populate.
    attr_reader :otel_endpoint_override

    # @return [String] The target environment for the sandbox
    attr_reader :target

    # @return [Float] The CPU quota for the sandbox
    attr_reader :cpu

    # @return [Float] The GPU quota for the sandbox
    attr_reader :gpu

    # @return [Boolean] Whether this is a spot GPU sandbox. Spot sandboxes may be instantly terminated
    #   to free capacity for on-demand GPU sandboxes.
    attr_reader :spot

    # @return [String, nil] When the sandbox was evicted by spot preemption
    attr_reader :spot_evicted_at

    # @return [String, nil] When the sandbox timed out waiting in the queue for a runner
    attr_reader :queue_timed_out_at

    # @return [String, nil] The GPU type assigned to the sandbox
    attr_reader :gpu_type

    # @return [Float] The memory quota for the sandbox
    attr_reader :memory

    # @return [Float] The disk quota for the sandbox
    attr_reader :disk

    # @return [DaytonaApiClient::SandboxState] The state of the sandbox
    attr_reader :state

    # @return [DaytonaApiClient::SandboxDesiredState] The desired state of the sandbox
    attr_reader :desired_state

    # @return [String] The error reason of the sandbox
    attr_reader :error_reason

    # @return [String] The state of the backup
    attr_reader :backup_state

    # @return [String, nil] The creation timestamp of the last backup.
    #   Not returned by list results; call #refresh on each item to populate.
    attr_reader :backup_created_at

    # @return [Float] Auto-stop interval in minutes (0 means disabled)
    attr_reader :auto_stop_interval

    # @return [Float] Auto-pause interval in minutes (0 means disabled)
    attr_reader :auto_pause_interval

    # @return [Float] Auto-archive interval in minutes
    attr_reader :auto_archive_interval

    # @return [Float] Auto-delete interval in minutes
    # (negative value means disabled, 0 means delete immediately upon stopping)
    attr_reader :auto_delete_interval

    # @return [Array<DaytonaApiClient::SandboxVolume>, nil] Volumes attached to the sandbox.
    #   Not returned by list results; call #refresh on each item to populate.
    attr_reader :volumes

    # @return [DaytonaApiClient::BuildInfo, nil] Build information for the sandbox if it was
    #   created from a dynamic build.
    #   Not returned by list results; call #refresh on each item to populate.
    attr_reader :build_info

    # @return [String, nil] When the sandbox will be automatically destroyed (nil if no TTL is set)
    attr_reader :auto_destroy_at

    # @return [Integer, nil] Minutes the sandbox may wait for runner assignment before the API auto-destroys it
    attr_reader :queue_timeout

    # @return [String] The creation timestamp of the sandbox
    attr_reader :created_at

    # @return [String] The last update timestamp of the sandbox
    attr_reader :updated_at

    # @return [String] The last activity timestamp of the sandbox
    attr_reader :last_activity_at

    # @return [String, nil] The class of the sandbox (e.g. "linux-vm", "container")
    attr_reader :sandbox_class

    # @return [String, nil] ID of the warm pool this sandbox waits in; set only while it is an unclaimed member
    attr_reader :warm_pool_id

    # @return [String] The version of the daemon running in the sandbox
    attr_reader :daemon_version

    # @return [String] The toolbox proxy URL used to reach the sandbox's toolbox API
    attr_reader :toolbox_proxy_url

    # @return [Daytona::Config]
    attr_reader :config

    # @return [DaytonaApiClient::SandboxApi]
    attr_reader :sandbox_api

    # @return [Daytona::Process]
    attr_reader :process

    # @return [Daytona::SandboxNodes] Rank-ordered node handles. A gang head includes all ranks. A direct worker lookup includes only that worker.
    attr_reader :nodes
    # @return [Integer] Number of nodes reported by the last refresh
    attr_reader :node_count
    # @return [Integer, nil] Current topology generation
    attr_reader :topology_generation
    # @return [Boolean, nil] Whether the API reports a degraded gang
    attr_reader :degraded

    # @return [Daytona::FileSystem]
    attr_reader :fs

    # @return [Daytona::Git]
    attr_reader :git

    # @return [Daytona::ComputerUse]
    attr_reader :computer_use

    # @return [Daytona::CodeInterpreter]
    attr_reader :code_interpreter

    # Internal — obtain sandboxes via Daytona::Daytona#create, Daytona::Daytona#get,
    # or Daytona::Daytona#list rather than constructing directly.
    #
    # @params config [Daytona::Config]
    # @params sandbox_api [DaytonaApiClient::SandboxApi]
    # @params sandbox_dto [DaytonaApiClient::Sandbox, DaytonaApiClient::SandboxListItem]
    # @params otel_state [Daytona::OtelState, nil]
    def initialize(sandbox_dto:, config:, sandbox_api:, subscription_manager:, otel_state: nil, analytics_api_url_provider: nil) # rubocop:disable Metrics/MethodLength
      @state_waiters = []
      @waiter_mutex = Mutex.new
      # State events received; handlers run on the event connection's thread. Guarded by @waiter_mutex.
      @state_event_count = 0
      process_response(sandbox_dto)
      @config = config
      @sandbox_api = sandbox_api
      @otel_state = otel_state
      @analytics_api_url_provider = analytics_api_url_provider
      @subscription_manager = subscription_manager
      @signing_key = nil
      @signing_key_fetched_at = 0

      # Create toolbox API clients with dynamic configuration
      @toolbox_api_config = build_toolbox_api_config
      toolbox_api_config = @toolbox_api_config

      # Helper to create API client with authentication header
      create_authenticated_client = lambda do
        client = DaytonaToolboxApiClient::ApiClient.new(toolbox_api_config)
        client.default_headers['Authorization'] = "Bearer #{config.api_key || config.jwt_token}"
        client.default_headers['X-Daytona-Source'] = 'sdk-ruby'
        client.default_headers['X-Daytona-SDK-Version'] = Sdk::VERSION
        client.default_headers['X-Daytona-Organization-ID'] = config.organization_id if config.jwt_auth?
        client.user_agent = "sdk-ruby/#{Sdk::VERSION}"
        client
      end

      process_api = DaytonaToolboxApiClient::ProcessApi.new(create_authenticated_client.call)
      fs_api = DaytonaToolboxApiClient::FileSystemApi.new(create_authenticated_client.call)
      git_api = DaytonaToolboxApiClient::GitApi.new(create_authenticated_client.call)
      lsp_api = DaytonaToolboxApiClient::LspApi.new(create_authenticated_client.call)
      computer_use_api = DaytonaToolboxApiClient::ComputerUseApi.new(create_authenticated_client.call)
      interpreter_api = DaytonaToolboxApiClient::InterpreterApi.new(create_authenticated_client.call)
      info_api = DaytonaToolboxApiClient::InfoApi.new(create_authenticated_client.call)
      server_api = DaytonaToolboxApiClient::ServerApi.new(create_authenticated_client.call)
      system_api = DaytonaToolboxApiClient::SystemApi.new(create_authenticated_client.call)

      @process = Process.new(
        sandbox_id: id,
        toolbox_api: process_api,
        get_preview_link: proc { |port| preview_url(port) },
        language: (labels || {}).fetch(CODE_TOOLBOX_LANGUAGE_LABEL, 'python'),
        otel_state:
      )
      @fs = FileSystem.new(sandbox_id: id, toolbox_api: fs_api, otel_state:)
      @git = Git.new(sandbox_id: id, toolbox_api: git_api, otel_state:)
      @computer_use = ComputerUse.new(sandbox_id: id, toolbox_api: computer_use_api, otel_state:)
      @code_interpreter = CodeInterpreter.new(
        sandbox_id: id,
        toolbox_api: interpreter_api,
        get_preview_link: proc { |port| preview_url(port) },
        otel_state:
      )
      @lsp_api = lsp_api
      @info_api = info_api
      @server_api = server_api
      @system_api = system_api
      @nodes = SandboxNodes.new(self)
      @nodes.send(:update, sandbox_dto)
    end

    # Archives the sandbox, making it inactive and preserving its state. When sandboxes are
    # archived, the entire filesystem state is moved to cost-effective object storage, making it
    # possible to keep sandboxes available for an extended period. The tradeoff between archived
    # and stopped states is that starting an archived sandbox takes more time, depending on its size.
    # Sandbox must be stopped before archiving.
    #
    # @return [void]
    def archive
      apply_operation_response(sandbox_api.archive_sandbox(id))
    end

    # Sets the auto-archive interval for the Sandbox.
    # The Sandbox will automatically archive after being continuously stopped for the specified interval.
    #
    # @param interval [Integer]
    # @return [Integer]
    # @raise [Daytona:Sdk::Error]
    def auto_archive_interval=(interval)
      raise Sdk::Error, 'Auto-archive interval must be a non-negative integer' if interval.negative?

      sandbox_api.set_auto_archive_interval(id, interval)
      @auto_archive_interval = interval
    end

    # Sets the auto-delete interval for the Sandbox.
    # The Sandbox will automatically delete after being continuously stopped for the specified interval.
    #
    # @param interval [Integer]
    # @return [Integer]
    # @raise [Daytona:Sdk::Error]
    def auto_delete_interval=(interval)
      sandbox_api.set_auto_delete_interval(id, interval)
      @auto_delete_interval = interval
    end

    # Updates outbound network policy on the runner (block all, restore access, or CIDR allow list),
    # and/or replaces or removes the Sandbox's outbound proxy URL.
    #
    # @param network_block_all [Boolean, nil]
    # @param network_allow_list [String, nil]
    # @param domain_allow_list [String, nil]
    # @param outbound_proxy_url [String, nil] New outbound proxy URL for a Sandbox created with one, for
    #   example to rotate its credentials. An empty string removes the proxy, and the Sandbox then egresses
    #   directly; removal is permanent for the Sandbox, so to switch proxies pass the new URL instead. A proxy
    #   cannot be added to a Sandbox created without one. On supported runners a running Sandbox switches
    #   without a restart; otherwise, and for a stopped or archived Sandbox, the new URL is used from the next
    #   start. Can be combined with the other settings; such a call is not atomic: if it fails, the other
    #   settings may or may not have been applied. Retrying the same call is safe. A blank (whitespace-only) value is refused. While
    #   the runner applies the new URL, other changes to the Sandbox may be refused with a conflict; retry them.
    # @return [void]
    # @raise [Daytona::Sdk::Error]
    #
    # @example Rotate the proxy credentials
    #   sandbox.update_network_settings(outbound_proxy_url: 'http://user:new-pass@proxy.example.com:3128')
    def update_network_settings(network_block_all: nil, network_allow_list: nil, domain_allow_list: nil,
                                outbound_proxy_url: nil)
      if [network_block_all, network_allow_list, domain_allow_list, outbound_proxy_url].all?(&:nil?)
        raise Sdk::Error,
              'At least one of network_block_all, network_allow_list, domain_allow_list or outbound_proxy_url ' \
              'must be provided'
      end

      body = DaytonaApiClient::UpdateSandboxNetworkSettings.new(
        network_block_all:,
        network_allow_list:,
        domain_allow_list:,
        outbound_proxy_url:
      )
      data = sandbox_api.update_network_settings(id, body)
      @network_block_all = data.network_block_all
      @network_allow_list = data.network_allow_list
      @domain_allow_list = data.domain_allow_list
      @outbound_proxy_url = data.outbound_proxy_url
    end

    # Replaces the set of organization vault secrets mounted in the Sandbox. Pass an empty
    # hash to detach all secrets. The Sandbox receives placeholders, substituted only in HTTPS
    # request headers to allowed hosts. Secrets created with omitted or empty `hosts` permit any
    # HTTPS destination. Set a narrow list of exact provider hostnames for every Secret. See
    # `Daytona::Secret` for supported transports and restrictions. Provision Secrets from a trusted
    # host or the dashboard before mounting their names.
    #
    # Live environment updates are best-effort. If the runner cannot apply an update, restart
    # the Sandbox to apply the persisted changes.
    # New environment variables are only visible to processes spawned after the update; a Sandbox
    # created without any secrets must be restarted for newly attached secrets to work.
    #
    # @param secrets [Hash<String, String>] Mapping of environment variable name to
    #   organization vault secret name. Every referenced Secret name must already exist in the organization.
    # @return [void]
    # @raise [Daytona::Sdk::Error]
    #
    # @example
    #   sandbox.update_secrets({ 'ANTHROPIC_API_KEY' => 'anthropic-prod' })
    def update_secrets(secrets)
      body = DaytonaApiClient::UpdateSandboxSecrets.new(
        secrets: secrets.map { |env_var, secret_name| { env_var.to_s => secret_name.to_s } }
      )
      data = sandbox_api.update_sandbox_secrets(id, body)
      process_response(data)
    end

    # Sets whether the Sandbox's preview URLs are publicly accessible.
    # When public, preview URLs (see #preview_url) can be opened without a preview token or API key.
    # When private, every preview request must authenticate.
    #
    # @param is_public [Boolean]
    # @return [Boolean]
    # @raise [Daytona::Sdk::Error]
    #
    # @example
    #   sandbox.public = true
    def public=(is_public)
      sandbox_api.update_public_status(id, is_public)
      @public = is_public
    end

    # Sets the auto-stop interval for the Sandbox.
    # The Sandbox will automatically stop after being idle (no new events) for the specified interval.
    # Events include any state changes or interactions with the Sandbox through the SDK.
    # Interactions using Sandbox Previews are not included.
    #
    # @param interval [Integer]
    # @return [Integer]
    # @raise [Daytona:Sdk::Error]
    def auto_stop_interval=(interval)
      raise Sdk::Error, 'Auto-stop interval must be a non-negative integer' if interval.negative?

      sandbox_api.set_autostop_interval(id, interval)
      @auto_stop_interval = interval
    end

    # Sets the auto-pause interval for the Sandbox.
    # The Sandbox will automatically pause after being idle (no new events) for the specified interval.
    # Events include any state changes or interactions with the Sandbox through the SDK.
    # Interactions using Sandbox Previews are not included.
    #
    # @param interval [Integer]
    # @return [Integer]
    # @raise [Daytona:Sdk::Error]
    def auto_pause_interval=(interval)
      raise Sdk::Error, 'Auto-pause interval must be a non-negative integer' if interval.negative?

      sandbox_api.set_auto_pause_interval(id, interval)
      @auto_pause_interval = interval
    end

    # Sets the TTL (time to live) for the Sandbox.
    # The TTL is re-anchored from the current time. When it elapses the Sandbox is destroyed,
    # regardless of its current state. Use 0 to disable.
    #
    # @param minutes [Integer]
    # @return [void]
    # @raise [Daytona::Sdk::Error]
    def ttl_minutes=(minutes)
      raise Sdk::Error, 'TTL must be a non-negative integer' if minutes.negative?

      sandbox_api.set_ttl(id, minutes)
    end

    # Creates an SSH access token for the sandbox.
    #
    # @param expires_in_minutes [Integer] TThe number of minutes the SSH access token will be valid for
    # @return [DaytonaApiClient::SshAccessDto]
    def create_ssh_access(expires_in_minutes)
      sandbox_api.create_ssh_access(id, { expires_in_minutes: })
    end

    # Requests deletion of the Sandbox and returns without waiting for it to be destroyed, unless +wait+ is true.
    #
    # By default returns as soon as the deletion request is accepted, so the Sandbox can
    # still be returned by +get+ and +list+ for a short time. Pass +wait: true+ to block
    # until the Sandbox reaches the +destroyed+ state.
    #
    # @param timeout [Numeric] Maximum wait time in seconds (defaults to 60 s).
    #   Only meaningful when +wait+ is true.
    # @param wait [Boolean] When +true+, block until the Sandbox is destroyed.
    # @return [void]
    #
    # @example
    #   daytona = Daytona::Daytona.new
    #   sandbox = daytona.create
    #   # ... use sandbox ...
    #   sandbox.delete # Returns once the deletion request is accepted
    #   # Or, to return once the Sandbox is destroyed:
    #   # sandbox.delete(wait: true)
    def delete(timeout = DEFAULT_TIMEOUT, wait: false) # rubocop:disable Metrics/MethodLength
      return delete_and_wait(timeout) if wait

      begin
        sandbox_dto = sandbox_api.delete_sandbox(id)
      rescue DaytonaApiClient::ApiError => e
        raise unless e.code == 404

        return apply_state(DaytonaApiClient::SandboxState::DESTROYED)
      end
      return process_response(sandbox_dto) if fresh_state?(sandbox_dto)

      # Older servers return no sandbox.
      begin
        refresh
      rescue DaytonaApiClient::ApiError => e
        raise unless e.code == 404

        apply_state(DaytonaApiClient::SandboxState::DESTROYED)
      end
    end

    # Gets the user's home directory path for the logged in user inside the Sandbox.
    #
    # @return [String] The absolute path to the Sandbox user's home directory for the logged in user
    #
    # @example
    #   user_home_dir = sandbox.get_user_home_dir
    #   puts "Sandbox user home: #{user_home_dir}"
    def get_user_home_dir
      @info_api.get_user_home_dir.dir
    rescue *Sdk::API_ERROR_CLASSES => e
      raise Sdk.wrap_error(e, 'Failed to get user home directory')
    end

    # Gets the working directory path inside the Sandbox.
    #
    # @return [String] The absolute path to the Sandbox working directory. Uses the WORKDIR specified
    #   in the Dockerfile if present, or falling back to the user's home directory if not.
    #
    # @example
    #   work_dir = sandbox.get_work_dir
    #   puts "Sandbox working directory: #{work_dir}"
    def get_work_dir
      @info_api.get_work_dir.dir
    rescue *Sdk::API_ERROR_CLASSES => e
      raise Sdk.wrap_error(e, 'Failed to get working directory path')
    end

    # Updates the Sandbox daemon's process environment. Newly spawned processes, sessions
    # and PTYs inherit the change; already-running processes keep their existing environment.
    #
    # @param env [Hash<String, String>, nil] Env vars to set in the daemon's process environment
    # @param unset [Array<String>, nil] Environment variable names to remove
    # @return [void]
    # @raise [Daytona::Sdk::Error]
    #
    # @example
    #   sandbox.update_env(env: { 'FOO' => 'bar' }, unset: ['OLD_VAR'])
    def update_env(env: nil, unset: nil)
      @server_api.update_env(DaytonaToolboxApiClient::UpdateEnvRequest.new(set: env, unset:))
      nil
    rescue StandardError => e
      raise Sdk::Error, "Failed to update environment: #{e.message}"
    end

    # Gets the most recent resource usage sample directly from the Sandbox daemon.
    #
    # Unlike #get_metrics, which returns aggregated historical samples, this returns the
    # single current reading without going through the telemetry backend, so it is the
    # reliable call for the current CPU, memory and disk usage of a running Sandbox.
    #
    # @return [Daytona::SandboxMetrics]
    #
    # @example
    #   m = sandbox.get_metrics_latest
    #   puts "CPU used: #{m.cpu_used_pct}%"
    def get_metrics_latest
      sandbox_metrics_from_system_metrics(@system_api.get_system_metrics)
    rescue StandardError => e
      raise Sdk::Error, "Failed to get system metrics: #{e.message}"
    end

    # Gets historical time-series resource usage metrics for the Sandbox.
    #
    # When the deployment runs a dedicated Analytics API, metrics are fetched from it
    # directly; otherwise they are fetched through the control-plane telemetry proxy.
    # For the current usage of a running Sandbox, use #get_metrics_latest, which reads
    # the live sample from the Sandbox daemon and does not go through the Analytics API.
    #
    # Raises Sdk::NotFoundError when the Sandbox was not found, for example because it
    # has been deleted (retrying does not help); Sdk::RateLimitError when the request was
    # rate limited, for example its access check on a burst of first calls across many
    # Sandboxes (retry after the delay in the Retry-After header, error.headers); and
    # Sdk::AuthenticationError when the API key or token was not accepted.
    #
    # @param start_time [Time, nil] Start of the range. Defaults to the Sandbox creation time.
    # @param end_time [Time, nil] End of the range. Defaults to the current time.
    # @return [Array<Daytona::SandboxMetrics>] Time-ordered usage samples.
    #
    # @example
    #   sandbox.get_metrics.each { |m| puts "#{m.timestamp}: #{m.cpu_used_pct}%" }
    def get_metrics(start_time = nil, end_time = nil) # rubocop:disable Metrics/MethodLength
      from, to = metrics_range(start_time, end_time)
      analytics_api_url = fetch_analytics_api_url
      if analytics_api_url && !analytics_api_url.empty?
        pivot_sandbox_metric_points(fetch_analytics_metrics(analytics_api_url, from, to))
      else
        pivot_sandbox_metrics(fetch_proxy_metrics(from, to))
      end
    rescue *Sdk::API_ERROR_CLASSES => e
      raise Sdk.wrap_error(e, 'Failed to get sandbox metrics')
    rescue StandardError => e
      raise Sdk::Error, "Failed to get sandbox metrics: #{e.message}"
    end

    # Sets labels for the Sandbox.
    #
    # @param labels [Hash<String, String>]
    # @return [Hash<String, String>]
    def labels=(labels)
      @labels = sandbox_api.replace_labels(id, DaytonaApiClient::SandboxLabels.build_from_hash(labels:)).labels
    end

    # Retrieves the preview link for the sandbox at the specified port. If the port is closed,
    # it will be opened automatically. For private sandboxes, a token is included to grant access
    # to the URL.
    #
    # For a private sandbox, requests to the URL must authenticate, otherwise they are answered
    # with 401 Unauthorized. Send the returned token in the X-Daytona-Preview-Token header, or
    # send your Daytona API key as `Authorization: Bearer <api key>`. To get a URL that works
    # without extra headers (for example to open it in a browser or share it), use
    # [`create_signed_preview_url`](#create_signed_preview_url) instead. Public sandboxes need no credentials.
    #
    # @param port [Integer]
    # @return [DaytonaApiClient::PortPreviewUrl]
    #
    # @example
    #   preview = sandbox.preview_url(3000)
    #   uri = URI(preview.url)
    #   request = Net::HTTP::Get.new(uri)
    #   request['X-Daytona-Preview-Token'] = preview.token
    #   response = Net::HTTP.start(uri.host, uri.port, use_ssl: true) { |http| http.request(request) }
    def preview_url(port)
      sandbox_api.get_port_preview_url(id, port)
    end

    # Creates a pre-signed URL for downloading a file from the Sandbox.
    #
    # The URL works with any HTTP client without auth headers and stays valid across
    # sandbox restarts (downloads succeed only while the sandbox is running). The signing
    # key is cached locally for up to 15 seconds; if the key was rotated from another
    # client, URLs may be rejected until the cache refreshes.
    #
    # @param path [String] Path to the file in the Sandbox.
    # @param ttl_seconds [Integer, nil] How long the URL stays valid, in seconds.
    #   Defaults to 3600. Zero or negative means the URL never expires.
    # @return [String] Pre-signed download URL.
    # @raise [Daytona::Sdk::Error] if the signing key cannot be fetched.
    #
    # @example
    #   url = sandbox.download_url('/home/user/report.pdf')
    #   # curl "$url" -o report.pdf
    def download_url(path, ttl_seconds: nil)
      ApiSuppliedUrl.ensure_toolbox_url_allowed!(@toolbox_proxy_url, @config&.api_url)
      Utils::FileUrlSigning.build_signed_file_url(
        @toolbox_proxy_url,
        id,
        '/files/download',
        'GET',
        path,
        ensure_signing_key,
        ttl_seconds
      )
    end

    # Creates a pre-signed URL for uploading a file to the Sandbox.
    #
    # Send a POST request with the file as multipart/form-data. The URL works with any
    # HTTP client without auth headers. The signing key is cached locally for up to
    # 15 seconds; if the key was rotated from another client, URLs may be rejected
    # until the cache refreshes.
    #
    # @param path [String] Destination path for the uploaded file in the Sandbox.
    # @param ttl_seconds [Integer, nil] How long the URL stays valid, in seconds.
    #   Defaults to 3600. Zero or negative means the URL never expires.
    # @return [String] Pre-signed upload URL.
    # @raise [Daytona::Sdk::Error] if the signing key cannot be fetched.
    #
    # @example
    #   url = sandbox.upload_url('/home/user/data.bin')
    #   # curl -X POST -F "file=@local.bin" "$url"
    def upload_url(path, ttl_seconds: nil)
      ApiSuppliedUrl.ensure_toolbox_url_allowed!(@toolbox_proxy_url, @config&.api_url)
      Utils::FileUrlSigning.build_signed_file_url(
        @toolbox_proxy_url,
        id,
        '/files/upload-v2',
        'POST',
        path,
        ensure_signing_key,
        ttl_seconds
      )
    end

    # Rotates the sandbox signing key, invalidating all previously signed URLs.
    #
    # @return [void]
    # @raise [DaytonaApiClient::ApiError] if the signing key rotation request fails.
    #
    # @example
    #   sandbox.rotate_signing_key
    #   puts 'All previously signed URLs are now invalid.'
    def rotate_signing_key
      @signing_key = @sandbox_api.rotate_signing_key(id)
      @signing_key_fetched_at = Time.now.to_f
      nil
    end

    # Creates a signed preview URL for the sandbox at the specified port.
    #
    # The access token is embedded in the returned URL, so it can be used without any headers,
    # for example in a browser or by another service. The URL stops working when it expires or
    # when it is expired with [`expire_signed_preview_url`](#expire_signed_preview_url).
    #
    # @param port [Integer] The port to open the preview link on
    # @param expires_in_seconds [Integer, nil] The number of seconds the signed preview URL
    #   will be valid for. Defaults to 60 seconds; set a longer value for links that need to
    #   stay usable, e.g. 3600 for one hour.
    # @return [DaytonaApiClient::SignedPortPreviewUrl] The signed preview URL response object
    #
    # @example
    #   signed_url = sandbox.create_signed_preview_url(3000, 120)
    #   puts "Signed URL: #{signed_url.url}"
    #   puts "Token: #{signed_url.token}"
    def create_signed_preview_url(port, expires_in_seconds = nil)
      sandbox_api.get_signed_port_preview_url(id, port, { expires_in_seconds: })
    end

    # Expires a signed preview URL for the sandbox at the specified port.
    #
    # @param port [Integer] The port to expire the signed preview URL on
    # @param token [String] The token to expire
    # @return [void]
    #
    # @example
    #   sandbox.expire_signed_preview_url(3000, "token-value")
    def expire_signed_preview_url(port, token)
      sandbox_api.expire_signed_port_preview_url(id, port, token)
    end

    # Refresh the Sandbox data from the API.
    #
    # @return [void]
    def refresh
      process_response(sandbox_api.get_sandbox(id))
    end

    # Refreshes the sandbox activity to reset the timer for automated lifecycle management actions.
    #
    # This method updates the sandbox's last activity timestamp without changing its state.
    # It is useful for keeping long-running sessions alive while there is still user activity.
    #
    # @return [void]
    #
    # @example
    #   sandbox.refresh_activity
    def refresh_activity
      sandbox_api.update_last_activity(id)
      nil
    rescue *Sdk::API_ERROR_CLASSES => e
      raise Sdk.wrap_error(e, 'Failed to refresh sandbox activity')
    end

    # Revokes an SSH access token for the sandbox.
    #
    # @param token [String]
    # @return [void]
    def revoke_ssh_access(token)
      sandbox_api.revoke_ssh_access(id, token:)
    end

    # Starts the Sandbox and waits for it to be ready.
    #
    # Resuming a Windows or Linux VM Sandbox can take minutes, longer than the default 60 seconds.
    # Pass a longer timeout for VM Sandboxes.
    #
    # @param timeout [Numeric] Maximum wait time in seconds (defaults to 60 s).
    # @return [void]
    #
    # @example
    #   sandbox.start(300)  # VM Sandboxes can take minutes to resume
    def start(timeout = DEFAULT_TIMEOUT)
      with_timeout(
        timeout:,
        message: "Sandbox #{id} failed to become ready within the #{timeout} seconds timeout period",
        setup: proc { process_response(sandbox_api.start_sandbox(id)) }
      ) { |deadline| wait_for_start(deadline) }
    end

    # Recovers the Sandbox from a recoverable error and waits for it to be ready.
    #
    # @param timeout [Numeric] Maximum wait time in seconds (defaults to 60 s).
    # @return [void]
    #
    # @example
    #   sandbox = daytona.get('my-sandbox-id')
    #   sandbox.recover(timeout: 40)  # Wait up to 40 seconds
    #   puts 'Sandbox recovered successfully'
    def recover(timeout = DEFAULT_TIMEOUT)
      with_timeout(
        timeout:,
        message: "Sandbox #{id} failed to recover within the #{timeout} seconds timeout period",
        setup: proc { process_response(sandbox_api.recover_sandbox(id)) }
      ) { |deadline| wait_for_start(deadline) }
    rescue *Sdk::API_ERROR_CLASSES => e
      raise Sdk.wrap_error(e, 'Failed to recover sandbox')
    end

    # Stops the Sandbox and waits for it to be stopped.
    #
    # @param timeout [Numeric] Maximum wait time in seconds (defaults to 60 s).
    # @param force [Boolean] If true, uses SIGKILL instead of SIGTERM (defaults to false).
    # @return [void]
    def stop(timeout = DEFAULT_TIMEOUT, force: false)
      with_operation_subscription do |subscription|
        with_timeout(
          timeout:,
          message: "Sandbox #{id} failed to become stopped within the #{timeout} seconds timeout period",
          setup: proc { apply_operation_response(sandbox_api.stop_sandbox(id, { force: force })) }
        ) { |deadline| wait_for_stop(deadline, subscription:) }
      end
    end

    # Resizes the Sandbox resources.
    #
    # Changes the CPU, memory, or disk allocation. Resizing a started sandbox accepts
    # only CPU and memory increases. Disk resize requires a stopped sandbox; disk can
    # only grow. GPU is not resizable — to change GPU, create a new sandbox.
    #
    # @param resources [Daytona::Resources] New resource configuration (cpu, memory, disk only)
    # @param timeout [Numeric] Maximum wait time in seconds (defaults to 60 s)
    # @return [void]
    # @raise [Sdk::Error] If resources.gpu or resources.gpu_type is set
    #
    # @example Resize a started sandbox (CPU and memory can be increased)
    #   sandbox.resize(Daytona::Resources.new(cpu: 4, memory: 8))
    #
    # @example Resize a stopped sandbox (CPU, memory, and disk can be changed)
    #   sandbox.stop
    #   sandbox.resize(Daytona::Resources.new(cpu: 2, memory: 4, disk: 30))
    def resize(resources, timeout = DEFAULT_TIMEOUT)
      raise Sdk::Error, 'Resources must not be nil' if resources.nil?

      resources.validate_scalar! if resources.is_a?(Resources)
      if resources.gpu || resources.gpu_type
        raise Sdk::Error,
              'Resize does not support changes to gpu or gpu_type — to change GPU, create a new sandbox'
      end

      resize_request = DaytonaApiClient::ResizeSandbox.new(resources.to_h.slice(:cpu, :memory, :disk).compact)

      with_operation_subscription do |subscription|
        with_timeout(
          timeout:,
          message: "Sandbox #{id} failed to resize within the #{timeout} seconds timeout period",
          setup: proc { apply_operation_response(sandbox_api.resize_sandbox(id, resize_request)) }
        ) do |deadline|
          # Under the resize deadline, but recorded as the wait_for_resize_complete call that it replaces.
          instrument_as(:wait_for_resize_complete, component: 'Sandbox') { wait_for_resize(deadline, subscription:) }
        end
      end
    end

    # Waits for the Sandbox resize operation to complete.
    # Polls the Sandbox status until the state is no longer 'resizing'.
    #
    # @param timeout [Numeric] Maximum wait time in seconds (defaults to 60 s)
    # @return [void]
    def wait_for_resize_complete(timeout = DEFAULT_TIMEOUT)
      with_timeout(
        timeout:,
        message: "Sandbox #{id} resize did not complete within the #{timeout} seconds timeout period",
        setup: nil
      ) { |deadline| wait_for_resize(deadline) }
    end

    # Creates a new Language Server Protocol (LSP) server instance.
    # The LSP server provides language-specific features like code completion,
    # diagnostics, and more.
    #
    # @param language_id [Symbol] The language server type (e.g., Daytona::LspServer::Language::PYTHON)
    # @param path_to_project [String] Path to the project root directory. Relative paths are resolved
    #                      based on the sandbox working directory.
    # @return [Daytona::LspServer]
    def create_lsp_server(language_id:, path_to_project:)
      LspServer.new(language_id:, path_to_project:, toolbox_api: @lsp_api, sandbox_id: id, otel_state:)
    end

    #  Validates an SSH access token for the sandbox.
    #
    # @param token [String]
    # @return [DaytonaApiClient::SshAccessValidationDto]
    def validate_ssh_access(token)
      sandbox_api.validate_ssh_access(token)
    end

    # Waits for the Sandbox to reach the 'started' state. Polls the Sandbox status until it
    # reaches the 'started' state or encounters an error.
    #
    # @param timeout [Numeric] Maximum wait time in seconds (defaults to 60 s).
    # @return [void]
    def wait_for_sandbox_start(timeout = DEFAULT_TIMEOUT)
      with_timeout(
        timeout:,
        message: "Sandbox #{id} failed to start within the #{timeout} seconds timeout period",
        setup: nil
      ) { |deadline| wait_for_start(deadline) }
    end

    # Waits for the Sandbox to reach the 'stopped' state. Polls the Sandbox status until it
    # reaches the 'stopped' state or encounters an error.
    # Treats destroyed as stopped to cover ephemeral sandboxes that are automatically deleted after stopping.
    #
    # @param timeout [Numeric] Maximum wait time in seconds (defaults to 60 s).
    # @return [void]
    def wait_for_sandbox_stop(timeout = DEFAULT_TIMEOUT)
      with_timeout(
        timeout:,
        message: "Sandbox #{id} failed to stop within the #{timeout} seconds timeout period",
        setup: nil
      ) { |deadline| wait_for_stop(deadline) }
    end

    # Forks the Sandbox, creating a new Sandbox with an identical filesystem.
    # The forked Sandbox is a copy-on-write clone of the original. It starts
    # with the same disk contents but operates independently from that point on.
    #
    # @param name [String, nil] Optional name for the forked Sandbox
    # @param timeout [Numeric] Maximum wait time in seconds (defaults to 60 s)
    # @return [Daytona::Sandbox] The forked Sandbox
    def fork(name: nil, timeout: DEFAULT_TIMEOUT) # rubocop:disable Metrics/MethodLength
      forked_dto = nil
      with_timeout(
        timeout:,
        message: "Sandbox #{id} fork failed to become ready within the #{timeout} seconds timeout period",
        setup: proc {
          forked_dto = sandbox_api.fork_sandbox(id, DaytonaApiClient::ForkSandbox.new(name:))
        }
      ) do |deadline|
        forked = Sandbox.new(
          sandbox_dto: forked_dto,
          config:,
          sandbox_api:,
          subscription_manager: @subscription_manager,
          otel_state:,
          analytics_api_url_provider: @analytics_api_url_provider
        )
        # Under the fork deadline, but recorded as the wait_for_sandbox_start call that it replaces.
        instrument_as(:wait_for_sandbox_start, component: 'Sandbox') do
          forked.wait_for_start_after_fork(deadline, fresh: fresh_fork_response?(forked_dto))
        end
        return forked
      end
    end

    # Creates a snapshot from the current state of the Sandbox.
    #
    # The snapshot captures the Sandbox's filesystem and can be used to create new Sandboxes.
    # With +include_memory+, it also captures the Sandbox's memory.
    # The Sandbox will temporarily enter a 'snapshotting' state and return to its previous state when complete.
    #
    # Memory snapshots require a running Windows or Linux VM Sandbox without a GPU.
    # Container Sandboxes do not support memory snapshots. For a filesystem-only snapshot
    # (the default), a VM Sandbox generally has to be stopped first.
    #
    # @param name [String] Name for the new snapshot
    # @param timeout [Numeric] Maximum wait time in seconds (defaults to 60 s)
    # @param include_memory [Boolean] Whether to also capture the Sandbox's memory (defaults to false)
    # @return [void]
    #
    # @example Filesystem only
    #   sandbox.create_snapshot(name: 'my-snapshot')
    #
    # @example Running VM Sandbox, with memory
    #   sandbox.create_snapshot(name: 'my-vm-snapshot', timeout: 300, include_memory: true)
    def create_snapshot(name:, timeout: DEFAULT_TIMEOUT, include_memory: false)
      with_timeout(
        timeout:,
        message: "Sandbox #{id} snapshot failed within the #{timeout} seconds timeout period",
        setup: proc {
          request = DaytonaApiClient::CreateSandboxSnapshot.new(name:, include_memory:)
          process_response(sandbox_api.create_sandbox_snapshot(id, request))
        }
      ) { |deadline| wait_for_snapshot_complete(deadline) }
    end

    # Deprecated: Use +fork+ instead. This method will be removed in a future version.
    #
    # @deprecated Use {#fork} instead. This method will be removed in a future version.
    def experimental_fork(name: nil, timeout: DEFAULT_TIMEOUT)
      warn('[DEPRECATION] `experimental_fork` is deprecated. Use `fork` instead.', uplevel: 1)
      fork(name:, timeout:)
    end

    # Deprecated: Use +create_snapshot+ instead. This method will be removed in a future version.
    #
    # @deprecated Use {#create_snapshot} instead. This method will be removed in a future version.
    def experimental_create_snapshot(name:, timeout: DEFAULT_TIMEOUT)
      warn('[DEPRECATION] `experimental_create_snapshot` is deprecated. Use `create_snapshot` instead.', uplevel: 1)
      create_snapshot(name:, timeout:)
    end

    # Pauses the Sandbox, freezing all running processes.
    # Completes when the Sandbox has left the +pausing+ state (paused, stopped,
    # archived, etc.); error states still raise.
    #
    # @param timeout [Numeric] Maximum wait time in seconds (defaults to 60 s)
    # @return [void]
    def pause(timeout: DEFAULT_TIMEOUT)
      error_states = [DaytonaApiClient::SandboxState::ERROR, DaytonaApiClient::SandboxState::BUILD_FAILED]
      exclude = [DaytonaApiClient::SandboxState::PAUSING] + error_states
      target_states = DaytonaApiClient::SandboxState.all_vars.reject { |s| exclude.include?(s) }

      with_operation_subscription do |subscription|
        with_timeout(
          timeout:,
          message: "Sandbox #{id} failed to pause within the #{timeout} seconds timeout period",
          setup: proc { apply_operation_response(sandbox_api.pause_sandbox(id)) }
        ) { |deadline| wait_for_state(target_states:, error_states:, deadline:, subscription:) }
      end
    end

    instrument :archive, :auto_archive_interval=, :auto_delete_interval=, :auto_pause_interval=, :auto_stop_interval=,
               :ttl_minutes=, :public=,
               :update_network_settings, :update_secrets, :update_env,
               :create_ssh_access, :delete, :get_user_home_dir, :get_work_dir, :get_metrics, :get_metrics_latest,
               :labels=,
               :preview_url, :download_url, :upload_url, :rotate_signing_key,
               :create_signed_preview_url, :expire_signed_preview_url,
               :refresh, :refresh_activity, :revoke_ssh_access, :start, :recover, :stop,
               :create_lsp_server, :validate_ssh_access, :wait_for_sandbox_start,
               :wait_for_sandbox_stop, :resize, :wait_for_resize_complete,
               :fork, :create_snapshot, :pause,
               component: 'Sandbox'

    protected

    # Waits for the 'started' state until +deadline+ (nil waits without a limit). Protected so that #fork
    # can wait for the forked Sandbox under its own deadline.
    #
    # @param deadline [WaitDeadline, nil]
    # @param subscription [Hash, nil] See #wait_for_state
    # @return [void]
    def wait_for_start(deadline, subscription: nil)
      wait_for_state(
        target_states: [DaytonaApiClient::SandboxState::STARTED],
        error_states: [DaytonaApiClient::SandboxState::ERROR, DaytonaApiClient::SandboxState::BUILD_FAILED],
        deadline:,
        subscription:
      )
    end

    # #wait_for_start for a Sandbox just returned by #fork. The fork endpoint returns before the fork starts,
    # so a subscription taken now sees the transition and the wait can skip its first read.
    #
    # @param deadline [WaitDeadline, nil]
    # @param fresh [Boolean] Whether the fork response carried a state; without one the wait reads first
    # @return [void]
    def wait_for_start_after_fork(deadline, fresh:)
      return if state.to_s == DaytonaApiClient::SandboxState::STARTED.to_s

      with_operation_subscription do |subscription|
        subscription[:live] = false unless fresh
        wait_for_start(deadline, subscription:)
      end
    end

    private

    def pivot_sandbox_metrics(series)
      buckets = {}
      Array(series).each do |s|
        Array(s.data_points).each { |point| add_metric_point(buckets, s.metric_name, point.timestamp, point.value) }
      end
      build_sandbox_metrics(buckets)
    end

    def add_metric_point(buckets, name, timestamp, value)
      field = SANDBOX_METRIC_FIELD_BY_NAME[name]
      return if field.nil? || timestamp.nil? || timestamp.to_s.empty? || value.nil?

      (buckets[timestamp] ||= {})[field] = value
    end

    def build_sandbox_metrics(buckets)
      buckets.keys.sort.map { |ts| build_sandbox_metric(ts, buckets[ts]) }
    end

    def build_sandbox_metric(timestamp, values)
      SandboxMetrics.new(
        cpu_count: values.fetch(:cpu_count, 0).to_i,
        cpu_used_pct: values.fetch(:cpu_used_pct, 0).to_f,
        disk_total: values.fetch(:disk_total, 0).to_i,
        disk_used: values.fetch(:disk_used, 0).to_i,
        mem_total: values.fetch(:mem_total, 0).to_i,
        mem_used: values.fetch(:mem_used, 0).to_i,
        mem_cache: values.fetch(:mem_cache, 0).to_i,
        timestamp: Time.parse(timestamp)
      )
    end

    def pivot_sandbox_metric_points(points)
      buckets = {}
      Array(points).each { |point| add_metric_point(buckets, point.metric_name, point.timestamp, point.value) }
      build_sandbox_metrics(buckets)
    end

    def sandbox_metrics_from_system_metrics(system_metrics)
      values = SANDBOX_METRIC_FIELD_BY_NAME.values.to_h { |field| [field, system_metrics.send(field)] }
      build_sandbox_metric(system_metrics.timestamp || Time.now.iso8601, values)
    end

    def metrics_range(start_time, end_time)
      to = end_time || Time.now
      from = start_time || (created_at ? Time.parse(created_at) : to)
      [from, to]
    end

    def fetch_analytics_api_url
      return @analytics_api_url_provider.call if @analytics_api_url_provider

      DaytonaApiClient::ConfigApi.new(sandbox_api.api_client).config_controller_get_config.analytics_api_url
    end

    def fetch_proxy_metrics(from, to)
      sandbox_api.get_sandbox_metrics(id, from, to, metric_names: SANDBOX_METRIC_NAMES).series
    end

    def fetch_analytics_metrics(analytics_api_url, from, to)
      analytics_telemetry_api(analytics_api_url).organization_organization_id_sandbox_sandbox_id_telemetry_metrics_get(
        organization_id, id, from.utc.iso8601, to.utc.iso8601, metric_names: SANDBOX_METRIC_NAMES.join(',')
      )
    end

    def analytics_telemetry_api(analytics_api_url) # rubocop:disable Metrics/AbcSize
      ApiSuppliedUrl.ensure_analytics_url_allowed!(analytics_api_url, @config&.api_url)
      uri = URI(analytics_api_url)
      config = DaytonaAnalyticsApiClient::Configuration.new
      config.scheme = uri.scheme
      config.host = uri.authority
      config.base_path = uri.path
      config.api_key['Authorization'] = sandbox_api.api_client.config.access_token_getter&.call
      config.api_key_prefix['Authorization'] = 'Bearer'
      DaytonaAnalyticsApiClient::TelemetryApi.new(DaytonaAnalyticsApiClient::ApiClient.new(config))
    end

    # @return [Daytona::OtelState, nil]
    attr_reader :otel_state

    # Build toolbox API configuration with dynamic base URL from preview link
    # @return [DaytonaToolboxApiClient::Configuration]
    def build_toolbox_api_config
      ApiSuppliedUrl::ToolboxConfiguration.new.configure do |cfg|
        if @toolbox_proxy_url.nil? || @toolbox_proxy_url.empty?
          proxy_response = @sandbox_api.get_toolbox_proxy_url(id)
          @toolbox_proxy_url = proxy_response&.url || ''
        end

        apply_toolbox_url(cfg)
        cfg
      end
    end

    def update_toolbox_base_url
      return unless @toolbox_api_config && @toolbox_proxy_url

      apply_toolbox_url(@toolbox_api_config)
    end

    # Points cfg at this Sandbox's toolbox. A toolbox URL that is not https (plain http only for a
    # loopback host or under an http API URL) fails every toolbox request before it is sent; the
    # Sandbox's metadata stays usable.
    #
    # @param cfg [Daytona::ApiSuppliedUrl::ToolboxConfiguration]
    # @return [void]
    def apply_toolbox_url(cfg)
      cfg.toolbox_url_refused = !toolbox_url_allowed?
      return if cfg.toolbox_url_refused

      proxy_url = @toolbox_proxy_url
      proxy_url += '/' unless proxy_url.end_with?('/')
      uri = URI("#{proxy_url}#{id}")

      cfg.scheme = uri.scheme
      cfg.host = uri.authority # Includes hostname:port
      cfg.base_path = uri.path.empty? ? '/' : uri.path
    end

    # @return [Boolean]
    def toolbox_url_allowed?
      ApiSuppliedUrl.allowed?(@toolbox_proxy_url, @config&.api_url)
    end

    def ensure_signing_key
      key = @signing_key
      if key.nil? || (Time.now.to_f - @signing_key_fetched_at) > 15
        key = @sandbox_api.get_sandbox_signing_key(id)
        @signing_key = key
        @signing_key_fetched_at = Time.now.to_f
      end
      key
    end

    # @params sandbox_dto [DaytonaApiClient::Sandbox, DaytonaApiClient::SandboxListItem]
    # @return [void]
    def process_response(sandbox_dto) # rubocop:disable Metrics/MethodLength, Metrics/AbcSize
      return if sandbox_dto.nil?

      new_state = sandbox_dto.state
      @node_count ||= 1

      # Fields shared by both DaytonaApiClient::Sandbox and DaytonaApiClient::SandboxListItem.
      @id = sandbox_dto.id
      @organization_id = sandbox_dto.organization_id
      @snapshot = sandbox_dto.snapshot
      @user = sandbox_dto.user
      @labels = sandbox_dto.labels
      @public = sandbox_dto.public
      @target = sandbox_dto.target
      @cpu = sandbox_dto.cpu
      @gpu = sandbox_dto.gpu
      @spot = sandbox_dto.spot || false
      @spot_evicted_at = sandbox_dto.spot_evicted_at
      @queue_timed_out_at = sandbox_dto.queue_timed_out_at
      @gpu_type = sandbox_dto.gpu_type
      @memory = sandbox_dto.memory
      @disk = sandbox_dto.disk
      @desired_state = sandbox_dto.desired_state
      @error_reason = sandbox_dto.error_reason
      @backup_state = sandbox_dto.backup_state
      @auto_stop_interval = sandbox_dto.auto_stop_interval
      @auto_pause_interval = sandbox_dto.auto_pause_interval
      @auto_archive_interval = sandbox_dto.auto_archive_interval
      @auto_delete_interval = sandbox_dto.auto_delete_interval
      @auto_destroy_at = sandbox_dto.auto_destroy_at
      @queue_timeout = sandbox_dto.queue_timeout
      @created_at = sandbox_dto.created_at
      @updated_at = sandbox_dto.updated_at
      @last_activity_at = sandbox_dto.last_activity_at
      @sandbox_class = sandbox_dto.sandbox_class
      @warm_pool_id = sandbox_dto.warm_pool_id
      @daemon_version = sandbox_dto.daemon_version

      new_proxy_url = sandbox_dto.toolbox_proxy_url
      if new_proxy_url && !new_proxy_url.empty? && new_proxy_url != @toolbox_proxy_url
        @toolbox_proxy_url = new_proxy_url
        update_toolbox_base_url
      end

      # Fields only present on the full DaytonaApiClient::Sandbox DTO (not returned by list
      # results; call #refresh on each item to populate them).
      if sandbox_dto.is_a?(DaytonaApiClient::Sandbox)
        @env = sandbox_dto.env
        @network_block_all = sandbox_dto.network_block_all
        @kvm = sandbox_dto.kvm
        @network_allow_list = sandbox_dto.network_allow_list
        @domain_allow_list = sandbox_dto.domain_allow_list
        @outbound_proxy_url = sandbox_dto.outbound_proxy_url
        @otel_endpoint_override = sandbox_dto.otel_endpoint_override
        @volumes = sandbox_dto.volumes
        @build_info = sandbox_dto.build_info
        @backup_created_at = sandbox_dto.backup_created_at
        @node_count = sandbox_dto.node_count unless sandbox_dto.node_count.nil?
        @topology_generation = sandbox_dto.topology_generation unless sandbox_dto.topology_generation.nil?
        @degraded = sandbox_dto.degraded unless sandbox_dto.degraded.nil?
        @nodes&.send(:update, sandbox_dto)
      end

      apply_state(new_state)
    end

    def apply_state(new_state)
      return if new_state.to_s == @state.to_s

      @state = new_state

      @waiter_mutex.synchronize do
        @state_waiters.each do |waiter|
          waiter[:notify].call(new_state.to_s) if waiter[:matches].call(new_state.to_s)
        end
      end
    end

    # Monitors block not to exceed max execution time.
    #
    # Timeout.timeout alone does not bound the block: its exception is lost when it arrives while
    # a request is inside libcurl, and the block then runs without a limit. So the block also gets
    # the deadline to check itself (see #wait_for_state).
    #
    # @param setup [#call, Nil] Optional setup block
    # @param timeout [Numeric] Maximum wait time in seconds (defaults to 60 s)
    # @param message [String] Error message
    # @yieldparam deadline [WaitDeadline, nil] When the block must give up; nil when there is no timeout
    # @return [void]
    # @raise [Daytona::Sdk::Error]
    def with_timeout(message:, setup:, timeout: DEFAULT_TIMEOUT)
      effective = setup ? timeout_left_after(setup, timeout:, message:) : timeout

      deadline = WaitDeadline.after(effective, message) if effective.positive?
      Timeout.timeout(effective, Sdk::TimeoutError, message) { yield deadline }
    end

    # Runs +setup+ and returns what is left of +timeout+ after it.
    #
    # @param setup [#call]
    # @param timeout [Numeric] Sandbox::NO_TIMEOUT stays as is
    # @param message [String] Message of the Sdk::TimeoutError raised when setup used up the whole timeout
    # @return [Numeric]
    # @raise [Daytona::Sdk::TimeoutError]
    def timeout_left_after(setup, timeout:, message:)
      start_at = ::Process.clock_gettime(::Process::CLOCK_MONOTONIC)
      setup.call

      remaining = timeout - (::Process.clock_gettime(::Process::CLOCK_MONOTONIC) - start_at)
      raise Sdk::TimeoutError, message if timeout.positive? && remaining <= 0

      [NO_TIMEOUT, remaining].max
    end

    # Waits for the Sandbox to reach one of the target states via WebSocket events
    # with periodic polling safety net.
    #
    # The Sandbox is subscribed to its state events only for the duration of the wait, and unsubscribed on
    # every exit.
    #
    # @param target_states [Array<DaytonaApiClient::SandboxState>] States that indicate success.
    # @param error_states [Array<DaytonaApiClient::SandboxState>] States that indicate failure.
    # @param safe_refresh [Boolean] If true, use refresh_data_safe for polling (swallows transient errors).
    # @param deadline [WaitDeadline, nil] Raise Sdk::TimeoutError with its message once it passes; nil waits
    #   without a limit.
    # @param subscription [Hash, nil] Taken by #with_operation_subscription; the wait releases it on
    #   every exit. nil subscribes here.
    # @return [void]
    # @raise [Daytona::Sdk::Error]
    def wait_for_state(target_states:, error_states:, safe_refresh: false, deadline: nil, subscription: nil)
      owned = subscription || { id: nil }
      # The wait runs inside Timeout.timeout, whose exception can arrive at any point. Taking and releasing the
      # subscription defers it, so it can never land halfway and leak the subscription; only the polling can
      # be interrupted.
      Thread.handle_interrupt(Object => :never) do
        # Already there: nothing to wait for, so no subscription (and no event connection) is needed.
        return if target_states.map(&:to_s).include?(state.to_s)

        owned[:id] = subscribe_to_state_events unless subscription
        Thread.handle_interrupt(Object => :immediate) do
          poll_for_state(target_states:, error_states:, safe_refresh:, deadline:, subscription: owned)
        end
      ensure
        release_state_subscription(owned)
      end
    end

    # Takes the state subscription of the wait that follows an operation on this Sandbox: before the
    # operation's request, or right after it for a new Sandbox (fork). Every later state change arrives as an
    # event, so the wait can skip its first read. Released when the block exits, if the wait has not released
    # it already.
    #
    # @yieldparam subscription [Hash] { id:, live:, connection_epoch:, state_events: } for #wait_for_state
    def with_operation_subscription
      subscription = { id: nil, live: false, connection_epoch: nil, state_events: nil }
      Thread.handle_interrupt(Object => :never) do
        # Snapshot before subscribing: an event delivered once the subscription exists may apply its state
        # after the operation's response, so it must change the count. Likewise a reconnect from then on
        # must change the epoch.
        subscription[:state_events] = @waiter_mutex.synchronize { @state_event_count }
        subscription[:connection_epoch] = @subscription_manager&.connection_epoch
        subscription[:id] = subscribe_to_state_events
        subscription[:live] = !subscription[:id].nil? && @subscription_manager.event_backed?(id)
        Thread.handle_interrupt(Object => :immediate) { yield subscription }
      ensure
        release_state_subscription(subscription)
      end
    end

    # @param subscription [Hash] { id: String, nil }
    def release_state_subscription(subscription)
      unsubscribe_from_state_events(subscription[:id])
      subscription[:id] = nil
    end

    # The body of #wait_for_state. Polls immediately (unless #skip_first_read? says the operation's response
    # stands in for that read), then at the interval #next_poll_interval picks, re-evaluated after every poll.
    #
    # @param subscription [Hash] { id: String, nil } The wait's event subscription, renewed after every poll
    def poll_for_state(target_states:, error_states:, safe_refresh:, deadline:, subscription:) # rubocop:disable Metrics/MethodLength,Metrics/CyclomaticComplexity,Metrics/PerceivedComplexity,Metrics/AbcSize
      target_strings = target_states.map(&:to_s)
      error_strings = error_states.map(&:to_s)
      started_at = ::Process.clock_gettime(::Process::CLOCK_MONOTONIC)
      fast_poll_interval = INITIAL_POLL_INTERVAL
      poll_interval = INITIAL_POLL_INTERVAL
      backoff = { interval: FALLBACK_POLL_INTERVAL }

      mutex = Mutex.new
      state_changed = ConditionVariable.new
      result_state = nil
      # The error reason that came with result_state; a refresh still in flight may replace error_reason after.
      result_reason = nil
      # Whether result_state came from an event, which may carry no reason.
      result_from_event = false
      # Set when the server rejects this Sandbox's subscription: no events will come, so read now.
      read_now = false

      waiter = {
        matches: lambda do |new_state|
          target_strings.include?(new_state) || error_strings.include?(new_state)
        end,
        notify: lambda do |new_state|
          mutex.synchronize do
            next if result_state

            result_state = new_state
            result_reason = error_reason
            result_from_event = true
            state_changed.signal
          end
        end,
        read_now: lambda do
          mutex.synchronize do
            read_now = true
            state_changed.signal
          end
        end
      }

      state_event_count = @waiter_mutex.synchronize do
        @state_waiters << waiter

        current_state = state.to_s
        result_state = current_state if target_strings.include?(current_state)
        @state_event_count
      end

      begin
        first_poll = true
        if !result_state && skip_first_read?(subscription, state_event_count, target_strings:, error_strings:)
          first_poll = false
          raise_destroyed_lifecycle_error_if_needed(target_strings)
          mutex.synchronize do
            current = state.to_s
            if !result_state && error_strings.include?(current)
              result_state = current
              result_reason = error_reason
            end
          end
          poll_interval = next_poll_interval(subscription:, fast_poll_interval:, backoff:)
        end

        until mutex.synchronize { result_state }
          unless first_poll
            should_refresh = mutex.synchronize do
              next false if result_state

              wait_seconds = deadline ? deadline.remaining.clamp(0, poll_interval) : poll_interval
              state_changed.wait(mutex, wait_seconds) unless read_now
              read_now = false
              result_state.nil?
            end
            next unless should_refresh
          end
          first_poll = false

          raise Sdk::TimeoutError, deadline.message if deadline&.expired?

          retry_after = poll_with_backoff do
            poll_refresh(safe: safe_refresh, http_timeout: deadline&.remaining, deadline:, raise_retryable: true)
          end
          # A rejection that arrived during this read needs no read of its own: this one covers it, and the next
          # interval, chosen below, is the fallback.
          mutex.synchronize { read_now = false }
          # A retryable failure confirms nothing about the cached state, even if the operation returned an error state.
          raise_destroyed_lifecycle_error_if_needed(target_strings) unless retry_after

          mutex.synchronize do
            next if result_state || retry_after

            current = state.to_s
            if target_strings.include?(current) || error_strings.include?(current)
              result_state = current
              result_reason = error_reason
            end
          end

          fast_poll_interval = next_fast_poll_interval(current_interval: fast_poll_interval, started_at:)
          renew_state_subscription(subscription)
          poll_interval = next_poll_interval(subscription:, fast_poll_interval:, backoff:, retry_after:)
        end

        if result_state && error_strings.include?(result_state)
          result_reason = read_error_reason if result_from_event && result_reason.nil?
          raise Sdk::Error,
                "Sandbox #{id} entered error state: #{result_state}, error reason: #{result_reason}"
        end
      rescue Sdk::TimeoutError => e
        begin
          poll_refresh(safe: safe_refresh, http_timeout: deadline && FINAL_REFRESH_TIMEOUT)
        rescue StandardError
          raise e
        end

        raise_destroyed_lifecycle_error_if_needed(target_strings)
        current = state.to_s
        return if target_strings.include?(current)

        if error_strings.include?(current)
          raise Sdk::Error,
                "Sandbox #{id} entered error state: #{current}, error reason: #{error_reason}"
        end

        raise e
      ensure
        @waiter_mutex.synchronize do
          @state_waiters.delete(waiter)
        end
      end
    end

    # #refresh_data_safe, telling whether the cached state is now current.
    #
    # @return [Boolean] true when the refresh succeeded or found the Sandbox gone (destroyed)
    def refresh_after_subscribing
      refresh
      true
    rescue DaytonaApiClient::ApiError => e
      return false unless e.code == 404

      apply_state(DaytonaApiClient::SandboxState::DESTROYED)
      true
    rescue StandardError
      false
    end

    # @param api [DaytonaApiClient::SandboxApi] sandbox_api, or a copy of it with an HTTP timeout
    # @param raise_retryable [Boolean] Propagate retryable poll errors so the wait can back off
    def refresh_data_safe(api = sandbox_api, raise_retryable: false)
      refresh_through(api)
    rescue DaytonaApiClient::ApiError => e
      raise if raise_retryable && RETRYABLE_POLL_STATUSES.include?(e.code)

      apply_state(DaytonaApiClient::SandboxState::DESTROYED) if e.code == 404
    rescue StandardError # rubocop:disable Lint/SuppressedException
    end

    # Does what #refresh does, recorded as #refresh, but through +api+.
    #
    # @param api [DaytonaApiClient::SandboxApi] sandbox_api, or a copy of it with an HTTP timeout
    # @return [void]
    def refresh_through(api)
      return refresh if api.equal?(sandbox_api)

      instrument_as(:refresh, component: 'Sandbox') do
        process_response(api.get_sandbox(id))
      end
    end

    # Refreshes the Sandbox data for #wait_for_state.
    #
    # @param safe [Boolean] Swallow errors as #refresh_data_safe does, a timed out request included
    # @param http_timeout [Numeric, nil] Most seconds the request may take; nil leaves the API client's timeout
    # @param deadline [WaitDeadline, nil] Deadline that http_timeout is the time left on, if any
    # @param raise_retryable [Boolean] Propagate retryable poll errors even when +safe+
    # @return [void]
    # @raise [Daytona::Sdk::TimeoutError] If safe is false and the request times out at the deadline
    def poll_refresh(safe:, http_timeout:, deadline: nil, raise_retryable: false)
      api = http_timeout ? sandbox_api_with_timeout(http_timeout) : sandbox_api
      safe ? refresh_data_safe(api, raise_retryable:) : refresh_through(api)
    rescue DaytonaApiClient::ApiError => e
      raise unless deadline && deadline_timed_out?(e, http_timeout)

      raise Sdk::TimeoutError, deadline.message
    end

    # @param error [DaytonaApiClient::ApiError]
    # @param http_timeout [Numeric]
    # @return [Boolean] Whether +error+ is the request timing out after +http_timeout+, not after a shorter
    #   timeout of the API client
    def deadline_timed_out?(error, http_timeout)
      # The generated client raises this, without a status code, when the request times out.
      return false unless error.code.nil? && error.message == 'Connection timed out'

      client_timeout = sandbox_api.api_client.config.timeout
      client_timeout.nil? || !client_timeout.positive? || client_timeout >= http_timeout
    end

    # A copy of sandbox_api whose requests time out after +timeout+ seconds, or sooner when its API client
    # already has a shorter timeout. Headers and settings changed on the API client still apply.
    #
    # @param timeout [Numeric] HTTP timeout in seconds, raised to 1 ms since 0 means no timeout
    # @return [DaytonaApiClient::SandboxApi]
    def sandbox_api_with_timeout(timeout)
      client = sandbox_api.api_client
      config = client.config.dup.tap do |c|
        c.timeout = [[timeout, MIN_HTTP_TIMEOUT].max, c.timeout].compact.select(&:positive?).min
      end
      DaytonaApiClient::SandboxApi.new(client.dup.tap { |copy| copy.config = config })
    end

    def raise_destroyed_lifecycle_error_if_needed(target_strings)
      return unless state.to_s == DaytonaApiClient::SandboxState::DESTROYED.to_s
      return if target_strings.include?(DaytonaApiClient::SandboxState::DESTROYED.to_s)

      raise Sdk::QueueTimeoutError, queue_timeout_message if queue_timed_out_at
      return unless spot_evicted_at

      raise Sdk::SpotEvictedError,
            "Sandbox #{id} was evicted by spot preemption at #{spot_evicted_at}"
    end

    def queue_timeout_message
      waited = if queue_timeout.nil?
                 ''
               else
                 " #{queue_timeout} #{queue_timeout == 1 ? 'minute' : 'minutes'}"
               end
      "Sandbox #{id} was destroyed after waiting#{waited} for a runner (queue timed out at #{queue_timed_out_at})"
    end

    # @return [String, nil] The subscription id; nil when events are unavailable (polling-only mode, closed
    #   client)
    def subscribe_to_state_events
      @subscription_manager&.subscribe(resource_id: id, handler: method(:handle_event), events: STATE_EVENTS)
    end

    def unsubscribe_from_state_events(sub_id)
      @subscription_manager.unsubscribe(sub_id) if sub_id
    end

    # Keeps a wait's subscription alive, subscribing again (new id) if it expired meanwhile. Not interruptible
    # (see #wait_for_state), so the new id always reaches +subscription+ and is released.
    #
    # @param subscription [Hash] { id: String, nil }
    def renew_state_subscription(subscription)
      return unless subscription[:id]

      Thread.handle_interrupt(Object => :never) do
        subscription[:id] = subscribe_to_state_events unless @subscription_manager.refresh(subscription[:id])
      end
    end

    # @param subscription [Hash] { id: String, nil }
    # @param fast_poll_interval [Float] The polling-only cadence, used as is when the wait holds no subscription
    # @return [Float] Seconds until the next poll
    # @param retry_after [Float, nil] nil unless the poll failed with a retryable status; then the seconds Retry-After asks
    #   for (0 without one)
    def next_poll_interval(subscription:, fast_poll_interval:, backoff: { interval: FALLBACK_POLL_INTERVAL },
                           retry_after: nil)
      fallback = backoff[:interval]
      mode = poll_mode(subscription)
      delay = mode_poll_interval(mode, fast_poll_interval, backoff)
      return delay unless retry_after

      retry_poll_interval(mode, delay, fallback, backoff, retry_after)
    end

    # @return [Symbol] :unsubscribed, :event_backed or :fallback (subscribed, but no events come)
    def poll_mode(subscription)
      return :unsubscribed unless subscription[:id]

      @subscription_manager.event_backed?(id) ? :event_backed : :fallback
    end

    # The interval of +mode+: the fast cadence without a subscription; 5 s while event-backed, which restarts
    # the backoff; otherwise the fallback backoff, which then grows.
    def mode_poll_interval(mode, fast_poll_interval, backoff)
      case mode
      when :unsubscribed then fast_poll_interval
      when :event_backed
        backoff[:interval] = FALLBACK_POLL_INTERVAL
        jittered(EVENT_BACKED_POLL_INTERVAL)
      else
        interval = backoff[:interval]
        backoff[:interval] = grown_fallback(interval)
        jittered(interval)
      end
    end

    # After a 429, 502, 503 or 504, in any mode: no sooner than the mode's interval, the fallback interval or
    # Retry-After, and the fallback backoff advances one step, so repeated failures back off even without a
    # subscription. When Retry-After decides, it gets up to 20 % more, so waits that got the same header do not
    # retry together.
    def retry_poll_interval(mode, delay, fallback, backoff, retry_after)
      delay = [delay, jittered(fallback)].max unless mode == :fallback
      backoff[:interval] = grown_fallback(fallback)
      return delay unless retry_after > delay

      retry_after * (1 + (POLL_JITTER * poll_jitter_random))
    end

    def grown_fallback(interval) = [interval * FALLBACK_POLL_GROWTH, FALLBACK_POLL_MAX_INTERVAL].min

    # @param interval [Float]
    # @return [Float] +interval+ with up to POLL_JITTER either way
    def jittered(interval) = interval * (1 + (POLL_JITTER * ((2 * poll_jitter_random) - 1)))

    # Rate limits and transient gateway errors trigger backoff instead of ending the wait.
    #
    # @return [Float, nil] nil on success; otherwise the seconds Retry-After asks for (0 without one)
    def poll_with_backoff
      yield
      nil
    rescue DaytonaApiClient::ApiError => e
      raise unless RETRYABLE_POLL_STATUSES.include?(e.code)

      retry_after_seconds(e.response_headers)
    end

    # @param headers [Hash, nil]
    # @return [Float] The delay a Retry-After header asks for (whole seconds or an HTTP date), at most
    #   MAX_RETRY_AFTER; 0 when absent, negative or unparseable
    def retry_after_seconds(headers)
      text = Array(headers&.find { |name, _| name.to_s.casecmp?('retry-after') }&.last).first.to_s.strip
      seconds = if text.match?(/\A\d+\z/) then text.to_f
                elsif text.empty? then 0.0
                else Time.httpdate(text) - Time.now
                end
      seconds.clamp(0.0, MAX_RETRY_AFTER)
    rescue ArgumentError
      0.0
    end

    # @return [Float] Uniform in [0, 1); stubbed in specs
    def poll_jitter_random = rand

    # Whether the operation's response (or the refresh standing in for it) can replace a wait's first read:
    # the subscription was live when taken, events can still arrive and the connection was not re-established
    # since (a reconnect loses the events emitted while the socket was down), no state event arrived since (it
    # may be newer than the response that overwrote it), and the response does not fail the wait (read again
    # at once, so it fails as fast as before).
    #
    # @param subscription [Hash] { id:, live:, connection_epoch:, state_events: }; a wait's own subscription
    #   has no :live
    # @param state_event_count [Integer] The Sandbox's state-event count when the wait started
    # @param target_strings [Array<String>]
    # @param error_strings [Array<String>]
    # @return [Boolean]
    def skip_first_read?(subscription, state_event_count, target_strings:, error_strings:)
      current = state.to_s
      return false if error_strings.include?(current)
      return false if current == DaytonaApiClient::SandboxState::DESTROYED.to_s && !target_strings.include?(current)

      subscription[:live] == true && events_reached_wait?(subscription) &&
        subscription[:state_events] == state_event_count
    end

    # @param subscription [Hash] { id:, connection_epoch: }
    # @return [Boolean] Whether every state event since +subscription+ was taken has reached this Sandbox:
    #   it is held, the server serves this Sandbox, the connection is up and has not been re-established
    #   meanwhile
    def events_reached_wait?(subscription)
      !subscription[:id].nil? && @subscription_manager.event_backed?(id) &&
        @subscription_manager.connection_epoch == subscription[:connection_epoch] &&
        # An expired subscription went nowhere in the gap; the wait renews it after its first read.
        @subscription_manager.refresh(subscription[:id])
    end

    # Older servers return no sandbox from an operation, or one without a state; only then is a refresh
    # needed.
    #
    # @param sandbox_dto [DaytonaApiClient::Sandbox, nil]
    # @return [void]
    def apply_operation_response(sandbox_dto)
      fresh_state?(sandbox_dto) ? process_response(sandbox_dto) : refresh
    end

    # A fork response whose toolbox proxy URL is missing (older servers) is not fresh: building the forked
    # Sandbox fetched it, which widened the gap before the forked Sandbox's subscription.
    #
    # @param forked_dto [DaytonaApiClient::Sandbox, nil]
    # @return [Boolean]
    def fresh_fork_response?(forked_dto)
      fresh_state?(forked_dto) && !forked_dto.toolbox_proxy_url.to_s.empty?
    end

    # @param sandbox_dto [DaytonaApiClient::Sandbox, nil]
    # @return [Boolean] Whether an operation's response carries the Sandbox's state after the operation
    def fresh_state?(sandbox_dto)
      !sandbox_dto.nil? && !sandbox_dto.state.to_s.empty?
    end

    # A wait ended on an error state from an event that carried no reason: read it once before failing.
    #
    # @return [String, nil]
    def read_error_reason
      refresh_data_safe
      error_reason
    end

    # The server rejected this Sandbox's subscription: the running waits read now and poll from then on.
    def wake_waits_to_read
      @waiter_mutex.synchronize { @state_waiters.each { |waiter| waiter[:read_now].call } }
      nil
    end

    # Accepts both the full and the slim state payload: { sandbox: { id, state, ... }, oldState, newState }.
    def handle_event(event_name, data)
      return wake_waits_to_read if event_name == EventDispatcher::SUBSCRIPTION_REJECTED_EVENT

      apply_state_event(data)
    end

    # @param data [Object] A state event payload
    def apply_state_event(data)
      return unless data.is_a?(Hash)

      raw = data['sandbox'] || data
      return unless raw.is_a?(Hash)

      new_state = raw['state'] || data['newState']
      return unless new_state

      @waiter_mutex.synchronize { @state_event_count += 1 }
      # Set before the state: a wait that ends on an error state reports this reason.
      apply_event_error_reason(data)
      apply_state(new_state)
    rescue StandardError
      nil
    end

    # The event omits errorReason when the sandbox has none, so an event with a sandbox object clears it then.
    #
    # @param data [Hash] A state event payload
    def apply_event_error_reason(data)
      sandbox = data['sandbox']
      @error_reason = sandbox['errorReason'] if sandbox.is_a?(Hash)
    end

    def next_fast_poll_interval(current_interval:, started_at:)
      elapsed = ::Process.clock_gettime(::Process::CLOCK_MONOTONIC) - started_at
      return current_interval if elapsed <= POLL_BACKOFF_DELAY

      [current_interval * BACKOFF_MULTIPLIER, MAX_POLL_INTERVAL].min
    end

    STATE_EVENTS = ['sandbox.state.updated'].freeze
    private_constant :STATE_EVENTS

    INITIAL_POLL_INTERVAL = 0.1
    private_constant :INITIAL_POLL_INTERVAL

    MAX_POLL_INTERVAL = 1.0
    private_constant :MAX_POLL_INTERVAL

    # State events drive event-backed waits; polling is only a safety net.
    EVENT_BACKED_POLL_INTERVAL = 5.0
    private_constant :EVENT_BACKED_POLL_INTERVAL

    # A subscribed wait without events (connection down, or the subscription rejected by the server, including
    # past its per-socket limit) starts at 1 s and backs off, so many such waits do not spend the request budget.
    FALLBACK_POLL_INTERVAL = 1.0
    private_constant :FALLBACK_POLL_INTERVAL

    FALLBACK_POLL_GROWTH = 1.5
    private_constant :FALLBACK_POLL_GROWTH

    FALLBACK_POLL_MAX_INTERVAL = 10.0
    private_constant :FALLBACK_POLL_MAX_INTERVAL

    RETRYABLE_POLL_STATUSES = [429, 502, 503, 504].freeze
    private_constant :RETRYABLE_POLL_STATUSES

    # A longer Retry-After is capped: the wait's own timeout still decides.
    MAX_RETRY_AFTER = 60.0
    private_constant :MAX_RETRY_AFTER

    # Spreads safety-net polls of concurrent waits apart.
    POLL_JITTER = 0.2
    private_constant :POLL_JITTER

    BACKOFF_MULTIPLIER = 1.1
    private_constant :BACKOFF_MULTIPLIER

    POLL_BACKOFF_DELAY = 5.0
    private_constant :POLL_BACKOFF_DELAY

    # Most seconds the refresh after a state wait timed out may take.
    FINAL_REFRESH_TIMEOUT = 5.0
    private_constant :FINAL_REFRESH_TIMEOUT

    # Shortest HTTP timeout, as 0 means no timeout.
    MIN_HTTP_TIMEOUT = 0.001
    private_constant :MIN_HTTP_TIMEOUT

    # When a #with_timeout block must give up, on the monotonic clock, and the message to give up with.
    WaitDeadline = Struct.new(:at, :message) do
      def self.after(seconds, message) = new(::Process.clock_gettime(::Process::CLOCK_MONOTONIC) + seconds, message)

      def remaining = at - ::Process.clock_gettime(::Process::CLOCK_MONOTONIC)

      def expired? = remaining <= 0
    end
    private_constant :WaitDeadline

    def wait_for_stop(deadline, subscription: nil)
      wait_for_state(
        target_states: [DaytonaApiClient::SandboxState::STOPPED, DaytonaApiClient::SandboxState::DESTROYED],
        error_states: [DaytonaApiClient::SandboxState::ERROR, DaytonaApiClient::SandboxState::BUILD_FAILED],
        deadline:,
        subscription:
      )
    end

    def wait_for_resize(deadline, subscription: nil)
      error_states = [DaytonaApiClient::SandboxState::ERROR, DaytonaApiClient::SandboxState::BUILD_FAILED]
      exclude = [DaytonaApiClient::SandboxState::RESIZING] + error_states
      target_states = DaytonaApiClient::SandboxState.all_vars.reject { |s| exclude.include?(s) }

      wait_for_state(target_states:, error_states:, deadline:, subscription:)
    end

    # #delete with +wait: true+.
    #
    # @param timeout [Numeric]
    # @return [void]
    def delete_and_wait(timeout) # rubocop:disable Metrics/MethodLength
      with_operation_subscription do |subscription|
        begin
          sandbox_dto = sandbox_api.delete_sandbox(id)
          if fresh_state?(sandbox_dto)
            process_response(sandbox_dto)
          elsif !refresh_after_subscribing
            # Older servers return no sandbox; without a successful refresh the cached state is stale.
            subscription[:live] = false
          end
        rescue DaytonaApiClient::ApiError => e
          raise unless e.code == 404

          apply_state(DaytonaApiClient::SandboxState::DESTROYED)
        end

        with_timeout(
          timeout:,
          message: "Sandbox #{id} failed to be destroyed within the #{timeout} seconds timeout period",
          setup: nil
        ) do |deadline|
          wait_for_state(
            target_states: [DaytonaApiClient::SandboxState::DESTROYED],
            error_states: [DaytonaApiClient::SandboxState::ERROR, DaytonaApiClient::SandboxState::BUILD_FAILED],
            safe_refresh: true,
            deadline:,
            subscription:
          )
        end
      end
    end

    def wait_for_snapshot_complete(deadline)
      error_states = [DaytonaApiClient::SandboxState::ERROR, DaytonaApiClient::SandboxState::BUILD_FAILED]
      exclude = [DaytonaApiClient::SandboxState::SNAPSHOTTING] + error_states
      target_states = DaytonaApiClient::SandboxState.all_vars.reject { |s| exclude.include?(s) }

      wait_for_state(target_states:, error_states:, deadline:)
    end
  end
end
