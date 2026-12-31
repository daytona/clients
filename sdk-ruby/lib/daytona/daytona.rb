# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

# frozen_string_literal: true

require 'json'
require 'uri'

module Daytona
  class Daytona
    include Instrumentation

    # @return [Daytona::Config]
    attr_reader :config

    # @return [DaytonaApiClient]
    attr_reader :api_client

    # @return [DaytonaApiClient::SandboxApi]
    attr_reader :sandbox_api

    # @return [Daytona::VolumeService]
    attr_reader :volume

    # @return [Daytona::SecretService]
    attr_reader :secret

    # @return [Daytona::WarmPoolService]
    attr_reader :warm_pool

    # @return [DaytonaApiClient::ObjectStorageApi]
    attr_reader :object_storage_api

    # @return [DaytonaApiClient::SnapshotsApi]
    attr_reader :snapshots_api

    # @return [Daytona::SnapshotService]
    attr_reader :snapshot

    # @param config [Daytona::Config] Configuration options. Defaults to Daytona::Config.new
    def initialize(config = Config.new)
      @config = config
      ensure_access_token_defined

      otel_enabled = config.otel_enabled ||
                     config._experimental&.dig('otel_enabled') ||
                     config.read_env('DAYTONA_OTEL_ENABLED') == 'true' ||
                     config.read_env('DAYTONA_EXPERIMENTAL_OTEL_ENABLED') == 'true'
      @otel_state = (::Daytona.init_otel(Sdk::VERSION) if otel_enabled)

      @api_client = build_api_client
      @sandbox_api = DaytonaApiClient::SandboxApi.new(api_client)
      @config_api = DaytonaApiClient::ConfigApi.new(api_client)
      @analytics_api_url = nil
      @analytics_api_url_fetched = false
      @analytics_api_url_mutex = Mutex.new
      @volume = VolumeService.new(DaytonaApiClient::VolumesApi.new(api_client), otel_state:)
      @secret = SecretService.new(DaytonaApiClient::SecretApi.new(api_client), otel_state:)
      @warm_pool = WarmPoolService.new(DaytonaApiClient::WarmPoolsApi.new(api_client), otel_state:)
      @object_storage_api = DaytonaApiClient::ObjectStorageApi.new(api_client)
      @snapshots_api = DaytonaApiClient::SnapshotsApi.new(api_client)
      @snapshot = SnapshotService.new(
        snapshots_api:,
        object_storage_api:,
        default_region_id: config.target,
        otel_state:,
        api_url: config.api_url
      )
      token = config.api_key || config.jwt_token

      if config.use_deprecated_polling
        warn(
          '[DEPRECATION] Polling-only mode (use_deprecated_polling / DAYTONA_USE_DEPRECATED_POLLING) ' \
          'is deprecated and will be removed in a future release.',
          uplevel: 1
        )
      else
        @event_dispatcher = EventDispatcher.new(
          api_url: config.api_url,
          token: token,
          organization_id: config.organization_id,
          source: SOURCE_RUBY,
          sdk_version: Sdk::VERSION
        )
        # No connection yet: the dispatcher connects in the background when a sandbox wait first
        # subscribes to state events.
      end

      @subscription_manager = EventSubscriptionManager.new(@event_dispatcher)
    end

    # Shuts down OTel providers, flushing any pending telemetry data.
    #
    # @return [void]
    def close
      @subscription_manager&.shutdown
      @subscription_manager = nil
      @event_dispatcher&.disconnect
      @event_dispatcher = nil
      ::Daytona.shutdown_otel(@otel_state)
      @otel_state = nil
    end

    # Creates a sandbox with the specified parameters
    #
    # @param params [Daytona::CreateSandboxFromSnapshotParams, Daytona::CreateSandboxFromImageParams, Nil] Sandbox creation parameters
    # @param timeout [Numeric] Maximum time in seconds to wait for the Sandbox to be created and started
    #   (defaults to 60 s). Sandbox::NO_TIMEOUT (0) means no timeout.
    # @param on_snapshot_create_logs [Proc]
    # @return [Daytona::Sandbox] The created sandbox
    # @raise [Daytona::Sdk::Error] If timeout, auto_stop_interval, auto_pause_interval, auto_archive_interval,
    #   or ttl_minutes is negative, if queue_timeout is not a positive integer, or if auto_stop_interval and
    #   auto_pause_interval are both non-zero
    # @raise [Daytona::Sdk::TimeoutError] If the Sandbox is not started within timeout. When the Sandbox was
    #   already created, the error's sandbox_id names it: it may still be starting, so fetch it with #get
    #   and remove it with #delete. When the create request itself timed out, sandbox_id is nil, but the API
    #   may still have created the Sandbox: find it by its labels with #list (it can take a few seconds to show up)
    # @raise [Daytona::Sdk::QueueTimeoutError] If the API destroyed the Sandbox because it waited longer than
    #   queue_timeout for a runner
    # @raise [Daytona::Sdk::SpotEvictedError] If the Sandbox was destroyed by spot preemption while starting
    def create(params = nil, timeout: Sandbox::DEFAULT_TIMEOUT, on_snapshot_create_logs: nil)
      if params.nil?
        params = CreateSandboxFromSnapshotParams.new(language: CodeLanguage::PYTHON)
      elsif params.language.nil?
        params.language = CodeLanguage::PYTHON
      end

      unless CodeLanguage::ALL.include?(params.language.to_s.to_sym)
        raise ArgumentError,
              "Invalid #{CODE_TOOLBOX_LANGUAGE_LABEL}: #{params.language}. Supported languages: #{CodeLanguage::ALL.join(', ')}"
      end

      _create(params, timeout:, on_snapshot_create_logs:)
    end

    # Requests deletion of a Sandbox and returns without waiting for it to be destroyed, unless +wait+ is true.
    #
    # By default returns as soon as the deletion request is accepted, so the Sandbox can
    # still be returned by +get+ and +list+ for a short time.
    #
    # @param sandbox [Daytona::Sandbox]
    # @param wait [Boolean] When +true+, block until the Sandbox is destroyed.
    # @return [void]
    #
    # @example
    #   daytona = Daytona::Daytona.new
    #   sandbox = daytona.create
    #   # ... use sandbox ...
    #   daytona.delete(sandbox) # Returns once the deletion request is accepted
    #   # Or, to return once the Sandbox is destroyed:
    #   # daytona.delete(sandbox, wait: true)
    def delete(sandbox, wait: false) = sandbox.delete(wait:)

    # Gets a Sandbox by its ID.
    #
    # @param id [String]
    # @return [Daytona::Sandbox]
    # @raise [Daytona::Sdk::Error]
    def get(id)
      sandbox_dto = sandbox_api.get_sandbox(id)
      to_sandbox(sandbox_dto:)
    rescue *Sdk::API_ERROR_CLASSES => e
      raise Sdk.wrap_error(e, "Failed to get sandbox #{id}")
    end

    # Iterates over Sandboxes matching the given query.
    #
    # @param query [Daytona::ListSandboxesQuery, nil] Optional filters, sorting, and per-page size.
    # @return [Enumerator<Daytona::Sandbox>]
    # @raise [Daytona::Sdk::Error]
    #
    # @example
    #   daytona.list(Daytona::ListSandboxesQuery.new(labels: { 'env' => 'dev' })).each do |sandbox|
    #     puts sandbox.id
    #   end
    def list(query = nil)
      q = query || ListSandboxesQuery.new

      Enumerator.new do |yielder|
        cursor = nil
        first_page = true
        while first_page || cursor
          first_page = false
          response = fetch_sandbox_page(q, cursor)
          response.items.each do |sandbox_dto|
            if sandbox_dto.gpu.to_i > SandboxNodes::GPUS_PER_NODE
              begin
                sandbox = get(sandbox_dto.id)
              rescue Sdk::NotFoundError
                next
              end
            else
              sandbox = to_sandbox(sandbox_dto:)
            end
            yielder << sandbox
          end
          cursor = response.next_cursor
          break if cursor.nil? || (cursor.respond_to?(:empty?) && cursor.empty?)
        end
      end
    end

    # Starts a Sandbox and waits for it to be ready.
    #
    # Resuming a Windows or Linux VM Sandbox can take minutes, longer than the default 60 seconds.
    # Pass a longer timeout for VM Sandboxes.
    #
    # @param sandbox [Daytona::Sandbox]
    # @param timeout [Numeric] Maximum wait time in seconds (defaults to 60 s).
    # @return [void]
    #
    # @example
    #   daytona.start(sandbox, 300)  # VM Sandboxes can take minutes to resume
    def start(sandbox, timeout = Sandbox::DEFAULT_TIMEOUT) = sandbox.start(timeout)

    # Stops a Sandbox and waits for it to be stopped.
    #
    # @param sandbox [Daytona::Sandbox]
    # @param timeout [Numeric] Maximum wait time in seconds (defaults to 60 s).
    # @return [void]
    def stop(sandbox, timeout = Sandbox::DEFAULT_TIMEOUT) = sandbox.stop(timeout)

    instrument :create, :delete, :get, :start, :stop, component: 'Daytona'

    private

    # @return [Daytona::OtelState, nil]
    attr_reader :otel_state

    # Resolves the deployment's Analytics API URL via /config, cached (including a nil
    # result) for the client's lifetime. Errors are not cached, so failed lookups retry.
    def analytics_api_url
      @analytics_api_url_mutex.synchronize do
        unless @analytics_api_url_fetched
          @analytics_api_url = @config_api.config_controller_get_config.analytics_api_url
          @analytics_api_url_fetched = true
        end
        @analytics_api_url
      end
    end

    # Fetches a single page of sandboxes. Each call produces one OTel span
    # ("Daytona.list_fetch_page") so that paginated iteration emits N spans
    # for N pages.
    #
    # @param q [Daytona::ListSandboxesQuery]
    # @param cursor [String, nil]
    # @return [DaytonaApiClient::ListSandboxesResponse]
    def fetch_sandbox_page(q, cursor)
      opts = {
        cursor: cursor,
        limit: q.limit,
        id: q.id,
        name: q.name,
        labels: q.labels ? JSON.dump(q.labels) : nil,
        states: q.states,
        snapshots: q.snapshots,
        region_ids: q.targets,
        min_cpu: q.min_cpu,
        max_cpu: q.max_cpu,
        min_memory_gi_b: q.min_memory_gib,
        max_memory_gi_b: q.max_memory_gib,
        min_disk_gi_b: q.min_disk_gib,
        max_disk_gi_b: q.max_disk_gib,
        is_public: q.is_public,
        is_recoverable: q.is_recoverable,
        created_at_after: q.created_at_after,
        created_at_before: q.created_at_before,
        last_event_after: q.last_activity_after,
        last_event_before: q.last_activity_before,
        auto_destroy_at_after: q.auto_destroy_at_after,
        auto_destroy_at_before: q.auto_destroy_at_before,
        sort: q.sort,
        order: q.order
      }.compact

      sandbox_api.list_sandboxes(opts)
    rescue *Sdk::API_ERROR_CLASSES => e
      raise Sdk.wrap_error(e, 'Failed to list sandboxes')
    end

    instrument :fetch_sandbox_page, component: 'Daytona.list'

    # Creates a sandbox with the specified parameters
    #
    # @param params [Daytona::CreateSandboxFromSnapshotParams, Daytona::CreateSandboxFromImageParams] Sandbox creation parameters
    # @param timeout [Numeric] Maximum wait time in seconds. Sandbox::NO_TIMEOUT (0) means no timeout.
    # @param on_snapshot_create_logs [Proc]
    # @return [Daytona::Sandbox] The created sandbox
    # @raise [Daytona::Sdk::Error] If timeout, auto_stop_interval, auto_pause_interval, auto_archive_interval, or ttl_minutes is negative,
    #   if queue_timeout is not a positive integer, or if auto_stop_interval and auto_pause_interval are both non-zero
    def _create(params, timeout:, on_snapshot_create_logs: nil)
      raise Sdk::Error, 'Timeout must be a non-negative number' if timeout.negative?

      start_time = monotonic_now

      raise Sdk::Error, 'auto_stop_interval must be a non-negative integer' if params.auto_stop_interval&.negative?

      raise Sdk::Error, 'auto_pause_interval must be a non-negative integer' if params.auto_pause_interval&.negative?

      if params.auto_stop_interval&.positive? && params.auto_pause_interval&.positive?
        raise Sdk::Error,
              'auto_stop_interval and auto_pause_interval are mutually exclusive. Set at most one of them to a non-zero value'
      end

      if params.auto_pause_interval&.positive? && params.auto_delete_interval&.zero?
        raise Sdk::Error, 'Ephemeral sandboxes cannot have auto-pause enabled. Set auto_pause_interval to 0'
      end

      if params.auto_archive_interval&.negative?
        raise Sdk::Error, 'auto_archive_interval must be a non-negative integer'
      end

      raise Sdk::Error, 'ttl_minutes must be a non-negative integer' if params.ttl_minutes&.negative?

      unless params.queue_timeout.nil? || (params.queue_timeout.is_a?(Integer) && params.queue_timeout >= 1)
        raise Sdk::Error, 'queue_timeout must be a positive integer'
      end

      labels = params.labels&.dup || {}
      labels[CODE_TOOLBOX_LANGUAGE_LABEL] = params.language.to_s if params.language

      create_sandbox = DaytonaApiClient::CreateSandbox.new(
        user: params.os_user,
        env: params.env_vars || {},
        labels: labels,
        public: params.public,
        target: params.target.to_s.empty? ? config.target : params.target,
        auto_stop_interval: params.auto_stop_interval,
        auto_pause_interval: params.auto_pause_interval,
        auto_archive_interval: params.auto_archive_interval,
        auto_delete_interval: params.auto_delete_interval,
        ttl_minutes: params.ttl_minutes,
        queue_timeout: params.queue_timeout,
        volumes: params.volumes,
        secrets: params.secrets&.map { |env_var, secret_name| { env_var.to_s => secret_name.to_s } },
        network_block_all: params.network_block_all,
        kvm: params.kvm,
        network_allow_list: params.network_allow_list,
        domain_allow_list: params.domain_allow_list,
        outbound_proxy_url: params.outbound_proxy_url,
        otel_endpoint_override: params.otel_endpoint_override,
        linked_sandbox: params.linked_sandbox,
        spot: params.spot
      )

      create_sandbox.snapshot = params.snapshot if params.respond_to?(:snapshot)

      if params.respond_to?(:image) && params.image.is_a?(String)
        create_sandbox.build_info = DaytonaApiClient::CreateBuildInfo.new(
          dockerfile_content: Image.base(params.image).dockerfile
        )
      elsif params.respond_to?(:image) && params.image.is_a?(Image)
        create_sandbox.build_info = DaytonaApiClient::CreateBuildInfo.new(
          context_hashes: SnapshotService.process_image_context(object_storage_api, params.image),
          dockerfile_content: params.image.dockerfile
        )
      end

      if params.respond_to?(:resources)
        create_sandbox.cpu = params.resources&.cpu
        create_sandbox.memory = params.resources&.memory
        create_sandbox.disk = params.resources&.disk
        if params.resources.is_a?(Resources)
          create_sandbox.cpu_per_node = params.resources.cpu_per_node unless params.resources.cpu_per_node.nil?
          create_sandbox.memory_per_node = params.resources.memory_per_node unless params.resources.memory_per_node.nil?
          create_sandbox.disk_per_node = params.resources.disk_per_node unless params.resources.disk_per_node.nil?
        end
        create_sandbox.gpu = params.resources&.gpu
        if params.resources&.gpu_type
          create_sandbox.gpu_type =
            params.resources.gpu_type.is_a?(Array) ? params.resources.gpu_type : [params.resources.gpu_type]
        end
      end

      response = request_sandbox_creation(create_sandbox, timeout, start_time)
      sandbox_id = response.id

      if response.state == DaytonaApiClient::SandboxState::PENDING_BUILD && on_snapshot_create_logs
        bounded = bounded_sandbox_api(timeout)
        # Wait for state to change from PENDING_BUILD before fetching logs
        while response.state == DaytonaApiClient::SandboxState::PENDING_BUILD
          raise_if_timed_out(timeout, start_time)
          sleep(timeout.zero? ? 1 : [1, remaining_timeout(timeout, start_time)].min)
          raise_if_timed_out(timeout, start_time)
          left = remaining_timeout(timeout, start_time)
          response = within_timeout(bounded, left, pending_build_message(timeout)) { |api| api.get_sandbox(sandbox_id) }
        end

        destroyed = stream_build_logs(sandbox_id, bounded, timeout, start_time, on_snapshot_create_logs)
        response = destroyed if destroyed
      end

      sandbox = to_sandbox(sandbox_dto: response)

      if sandbox.state != DaytonaApiClient::SandboxState::STARTED
        sandbox.wait_for_sandbox_start(remaining_timeout(timeout, start_time))
      end

      sandbox
    rescue *Sdk::API_ERROR_CLASSES => e
      raise name_created_sandbox(Sdk.wrap_error(e, 'Failed to create sandbox'), sandbox_id, timeout)
    rescue Sdk::TimeoutError => e
      raise name_created_sandbox(e, sandbox_id, timeout)
    end

    # @return [void]
    # @raise [Daytona::Sdk::Error]
    def ensure_access_token_defined
      return if config.api_key

      unless config.jwt_token
        raise Sdk::Error,
              'Authentication credentials not found. Set DAYTONA_API_KEY, or both DAYTONA_JWT_TOKEN and ' \
              'DAYTONA_ORGANIZATION_ID. These can also be provided via Daytona::Config.'
      end
      return if config.organization_id

      raise Sdk::Error,
            'DAYTONA_ORGANIZATION_ID is required when authenticating with DAYTONA_JWT_TOKEN. ' \
            'It can also be provided via Daytona::Config.'
    end

    # @return [DaytonaApiClient::ApiClient]
    def build_api_client
      DaytonaApiClient::ApiClient.new(api_client_config).tap do |client|
        client.default_headers[HEADER_SOURCE] = SOURCE_RUBY
        client.default_headers[HEADER_SDK_VERSION] = Sdk::VERSION
        client.default_headers[HEADER_ORGANIZATION_ID] = config.organization_id if config.jwt_auth?
        client.user_agent = "sdk-ruby/#{Sdk::VERSION}"
      end
    end

    # @return [DaytonaApiClient::Configuration]
    def api_client_config
      DaytonaApiClient::Configuration.new.configure do |api_config|
        uri = URI(config.api_url)
        api_config.scheme = uri.scheme
        api_config.host = uri.authority # Includes hostname:port
        api_config.base_path = uri.path

        api_config.access_token_getter = proc { config.api_key || config.jwt_token }
        api_config
      end
    end

    # @param sandbox_dto [DaytonaApiClient::Sandbox, DaytonaApiClient::SandboxListItem]
    # @return [Daytona::Sandbox]
    def destroyed_by_lifecycle?(sandbox_dto)
      if sandbox_dto.state == DaytonaApiClient::SandboxState::DESTROYED &&
         (sandbox_dto.queue_timed_out_at || sandbox_dto.spot_evicted_at)
        true
      else
        false
      end
    end

    # Streams the build logs of a Sandbox whose build has left the pending state, unless the timeout has run
    # out (the start wait that follows then decides).
    #
    # @param sandbox_id [String]
    # @param bounded [Array] Result of #bounded_sandbox_api
    # @param timeout [Numeric]
    # @param start_time [Float] Reading of #monotonic_now
    # @param on_chunk [Proc]
    # @return [DaytonaApiClient::Sandbox, nil] The Sandbox when starting the stream failed because its lifecycle
    #   destroyed it (queue timeout, spot eviction); nil otherwise
    # @raise [StandardError] The error that starting the stream failed with, in any other case
    def stream_build_logs(sandbox_id, bounded, timeout, start_time, on_chunk) # rubocop:disable Metrics/AbcSize, Metrics/MethodLength
      return if timed_out?(timeout, start_time)

      left = remaining_timeout(timeout, start_time)
      build_logs_response = within_timeout(bounded, left, create_timeout_message(timeout)) do |api|
        api.get_build_logs_url(sandbox_id)
      end
      uri = ApiSuppliedUrl.build_logs_follow_uri(build_logs_response.url, config.api_url, sandbox_id:)

      headers = {}
      sandbox_api.api_client.update_params_for_auth!(headers, nil, ['bearer'])
      Util.stream_async(uri:, headers:, on_chunk:)
      nil
    rescue StandardError => e
      refreshed = begin
        # Bounded on its own, as the timeout may be (almost) used up: it only tells why the request failed.
        within_timeout(bounded, LIFECYCLE_CHECK_TIMEOUT, create_timeout_message(timeout)) do |api|
          api.get_sandbox(sandbox_id)
        end
      rescue StandardError
        raise e
      end
      raise e unless destroyed_by_lifecycle?(refreshed)

      refreshed
    end

    # @param timeout [Numeric]
    # @param start_time [Float] Reading of #monotonic_now
    # @return [Numeric] What is left of timeout since start_time, at least 1 ms; Sandbox::NO_TIMEOUT stays as is
    def remaining_timeout(timeout, start_time)
      return Sandbox::NO_TIMEOUT if timeout.zero?

      [0.001, timeout - (monotonic_now - start_time)].max
    end

    # @param timeout [Numeric]
    # @param start_time [Float] Reading of #monotonic_now
    # @return [void]
    # @raise [Daytona::Sdk::TimeoutError] If timeout has run out since start_time
    def raise_if_timed_out(timeout, start_time)
      return unless timed_out?(timeout, start_time)

      raise Sdk::TimeoutError, pending_build_message(timeout)
    end

    # @param timeout [Numeric] Sandbox::NO_TIMEOUT never runs out
    # @param start_time [Float] Reading of #monotonic_now
    # @return [Boolean] Whether timeout has run out since start_time
    def timed_out?(timeout, start_time) = !timeout.zero? && monotonic_now - start_time >= timeout

    # @param timeout [Numeric]
    # @return [String]
    def pending_build_message(timeout) = "Sandbox build has been pending for more than #{timeout} seconds"

    # @param timeout [Numeric]
    # @return [String]
    def create_timeout_message(timeout)
      "Failed to create and start sandbox within #{timeout} seconds. Operation timed out."
    end

    # Sends the create request with what is left of timeout as its HTTP timeout.
    #
    # @param create_sandbox [DaytonaApiClient::CreateSandbox]
    # @param timeout [Numeric]
    # @param start_time [Float] Reading of #monotonic_now
    # @return [DaytonaApiClient::Sandbox]
    # @raise [Daytona::Sdk::TimeoutError] If timeout runs out before or during the request
    def request_sandbox_creation(create_sandbox, timeout, start_time)
      message = create_timeout_message(timeout)
      # Once timeout has run out (e.g. while uploading the build context), don't create a Sandbox
      # that the TimeoutError could not name.
      raise Sdk::TimeoutError, message unless timeout.zero? || monotonic_now - start_time < timeout

      client = api_client_with_timeout(remaining_timeout(timeout, start_time))
      DaytonaApiClient::SandboxApi.new(client).create_sandbox(create_sandbox)
    rescue DaytonaApiClient::ApiError => e
      raise unless request_timed_out?(e)

      raise Sdk::TimeoutError, message
    end

    # The generated client takes a timeout only from its configuration, so this copies api_client with a
    # configuration that differs only in the timeout. Headers and settings changed on api_client still apply.
    #
    # @param timeout [Numeric] HTTP timeout in seconds. Sandbox::NO_TIMEOUT (0) means no timeout.
    # @return [DaytonaApiClient::ApiClient]
    def api_client_with_timeout(timeout)
      api_client.dup.tap { |client| client.config = api_client.config.dup.tap { |c| c.timeout = timeout } }
    end

    # A copy of sandbox_api for the requests of #_create's build wait, and the configuration that
    # #within_timeout sets their HTTP timeout on. Copied once per wait, not per request.
    #
    # @param timeout [Numeric] Sandbox::NO_TIMEOUT (0) means no timeout
    # @return [Array(DaytonaApiClient::SandboxApi, DaytonaApiClient::Configuration, nil)] The copy and its
    #   configuration; sandbox_api itself and nil when timeout is NO_TIMEOUT
    def bounded_sandbox_api(timeout)
      return [sandbox_api, nil] if timeout.zero?

      config = api_client.config.dup
      [DaytonaApiClient::SandboxApi.new(api_client.dup.tap { |client| client.config = config }), config]
    end

    # Sends a request through +bounded+ (see #bounded_sandbox_api) with +http_timeout+ as its HTTP timeout, or
    # the API client's own timeout when that is shorter. #_create otherwise checks its timeout only between
    # requests, so a request the API never answers would wait past it.
    #
    # @param bounded [Array] Result of #bounded_sandbox_api
    # @param http_timeout [Numeric] Positive number of seconds
    # @param message [String] Message of the Sdk::TimeoutError raised when the request times out after http_timeout
    # @yieldparam api [DaytonaApiClient::SandboxApi]
    # @return [Object] What the block returns
    # @raise [Daytona::Sdk::TimeoutError] If the request times out after http_timeout
    def within_timeout(bounded, http_timeout, message)
      api, config = bounded
      return yield(api) unless config

      config.timeout = [http_timeout, api_client.config.timeout].compact.select(&:positive?).min
      yield api
    rescue DaytonaApiClient::ApiError => e
      raise unless config && config.timeout == http_timeout && request_timed_out?(e)

      raise Sdk::TimeoutError, message
    end

    # @param error [DaytonaApiClient::ApiError]
    # @return [Boolean] Whether +error+ is the generated client's error for a request that timed out
    def request_timed_out?(error) = error.code.nil? && error.message == 'Connection timed out'

    # @return [Float] Seconds on a clock that wall clock changes don't move, for measuring timeouts
    def monotonic_now
      ::Process.clock_gettime(::Process::CLOCK_MONOTONIC)
    end

    # @param error [Daytona::Sdk::Error]
    # @param sandbox_id [String, nil] Id of the created Sandbox, nil if creation failed
    # @param timeout [Numeric]
    # @return [Daytona::Sdk::Error] error as is, or a TimeoutError naming the Sandbox if it had been created
    def name_created_sandbox(error, sandbox_id, timeout)
      return error if sandbox_id.nil? || !error.is_a?(Sdk::TimeoutError) || error.is_a?(Sdk::QueueTimeoutError)

      named = Sdk::TimeoutError.new(
        "Failed to create and start sandbox within #{timeout} seconds. Operation timed out. " \
        "Sandbox #{sandbox_id} was created before the timeout and may still be starting. " \
        "Use daytona.get('#{sandbox_id}') to check on it, and pass the returned Sandbox to daytona.delete() " \
        'to remove it.',
        status_code: error.status_code, code: error.code, source: error.source, headers: error.headers
      )
      named.sandbox_id = sandbox_id
      named
    end

    def to_sandbox(sandbox_dto:)
      Sandbox.new(
        sandbox_dto:,
        config:,
        sandbox_api:,
        otel_state: @otel_state,
        analytics_api_url_provider: method(:analytics_api_url),
        subscription_manager: @subscription_manager
      )
    end

    SOURCE_RUBY = 'sdk-ruby'
    private_constant :SOURCE_RUBY

    HEADER_SOURCE = 'X-Daytona-Source'
    private_constant :HEADER_SOURCE

    HEADER_SDK_VERSION = 'X-Daytona-SDK-Version'
    private_constant :HEADER_SDK_VERSION

    HEADER_ORGANIZATION_ID = 'X-Daytona-Organization-ID'
    private_constant :HEADER_ORGANIZATION_ID

    # Most seconds the read after a failed build logs request may take.
    LIFECYCLE_CHECK_TIMEOUT = 5.0
    private_constant :LIFECYCLE_CHECK_TIMEOUT
  end
end
