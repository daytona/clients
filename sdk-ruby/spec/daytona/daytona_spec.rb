# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

# frozen_string_literal: true

RSpec.describe Daytona::Daytona do
  let(:config) { build_config }
  let(:api_client) do
    double('ApiClient', default_headers: {}, config: DaytonaApiClient::Configuration.new).tap do |client|
      allow(client).to receive(:user_agent=)
      allow(client).to receive(:update_params_for_auth!)
      allow(client).to receive(:dup) { double('ApiClient copy', 'config=': nil) }
    end
  end
  let(:sandbox_api) { instance_double(DaytonaApiClient::SandboxApi) }
  let(:config_api) { instance_double(DaytonaApiClient::ConfigApi) }
  let(:volumes_api) { instance_double(DaytonaApiClient::VolumesApi) }
  let(:secret_api) { instance_double(DaytonaApiClient::SecretApi) }
  let(:object_storage_api) { instance_double(DaytonaApiClient::ObjectStorageApi) }
  let(:snapshots_api) { instance_double(DaytonaApiClient::SnapshotsApi) }
  let(:subscription_manager) do
    instance_double(Daytona::EventSubscriptionManager, shutdown: nil)
  end
  let(:event_dispatcher) do
    instance_double(Daytona::EventDispatcher, ensure_connected: nil, disconnect: nil)
  end
  let(:sandbox_dto) { build_sandbox_dto }
  let(:sandbox) { instance_double(Daytona::Sandbox, id: 'sandbox-123', state: DaytonaApiClient::SandboxState::STARTED) }

  before do
    allow(DaytonaApiClient::ApiClient).to receive(:new).and_return(api_client)
    allow(DaytonaApiClient::SandboxApi).to receive(:new).and_return(sandbox_api)
    allow(DaytonaApiClient::ConfigApi).to receive(:new).and_return(config_api)
    allow(DaytonaApiClient::VolumesApi).to receive(:new).and_return(volumes_api)
    allow(DaytonaApiClient::SecretApi).to receive(:new).and_return(secret_api)
    allow(DaytonaApiClient::ObjectStorageApi).to receive(:new).and_return(object_storage_api)
    allow(DaytonaApiClient::SnapshotsApi).to receive(:new).and_return(snapshots_api)
    allow(Daytona::EventSubscriptionManager).to receive(:new).and_return(subscription_manager)
    allow(Daytona::EventDispatcher).to receive(:new).and_return(event_dispatcher)
    allow(Daytona::Sandbox).to receive(:new).and_return(sandbox)
  end

  describe '#initialize' do
    it 'creates instance with valid api_key config' do
      daytona = described_class.new(config)

      expect(daytona.config).to eq(config)
      expect(daytona.volume).to be_a(Daytona::VolumeService)
      expect(daytona.secret).to be_a(Daytona::SecretService)
      expect(daytona.snapshot).to be_a(Daytona::SnapshotService)
    end

    it 'creates an event dispatcher by default without connecting it' do
      described_class.new(config)

      expect(Daytona::EventDispatcher).to have_received(:new).with(
        api_url: 'https://api.example.com',
        token: 'test-api-key',
        organization_id: nil,
        source: 'sdk-ruby',
        sdk_version: Daytona::Sdk::VERSION
      )
      # The dispatcher connects lazily, when a sandbox wait first subscribes.
      expect(event_dispatcher).not_to have_received(:ensure_connected)
      expect(Daytona::EventSubscriptionManager).to have_received(:new).with(event_dispatcher)
    end

    it 'skips dispatcher when use_deprecated_polling is true' do
      expect do
        described_class.new(build_config(use_deprecated_polling: true))
      end.to output(/DEPRECATION/).to_stderr

      expect(Daytona::EventDispatcher).not_to have_received(:new)
      expect(Daytona::EventSubscriptionManager).to have_received(:new).with(nil)
    end

    it 'skips dispatcher when DAYTONA_USE_DEPRECATED_POLLING env var is set' do
      original = ENV.fetch('DAYTONA_USE_DEPRECATED_POLLING', nil)
      ENV['DAYTONA_USE_DEPRECATED_POLLING'] = 'true'

      expect do
        described_class.new(build_config)
      end.to output(/DEPRECATION/).to_stderr

      expect(Daytona::EventDispatcher).not_to have_received(:new)
    ensure
      original ? ENV['DAYTONA_USE_DEPRECATED_POLLING'] = original : ENV.delete('DAYTONA_USE_DEPRECATED_POLLING')
    end

    it 'creates dispatcher when explicit use_deprecated_polling is false even if ENV is true' do
      original = ENV.fetch('DAYTONA_USE_DEPRECATED_POLLING', nil)
      ENV['DAYTONA_USE_DEPRECATED_POLLING'] = 'true'

      described_class.new(build_config(use_deprecated_polling: false))

      expect(Daytona::EventDispatcher).to have_received(:new)
      expect(event_dispatcher).not_to have_received(:ensure_connected)
    ensure
      original ? ENV['DAYTONA_USE_DEPRECATED_POLLING'] = original : ENV.delete('DAYTONA_USE_DEPRECATED_POLLING')
    end

    it 'emits a deprecation warning when polling mode is active' do
      expect do
        described_class.new(build_config(use_deprecated_polling: true))
      end.to output(
        /Polling-only mode.*use_deprecated_polling.*DAYTONA_USE_DEPRECATED_POLLING.*deprecated/
      ).to_stderr
    end

    it 'configures API client headers and user agent' do
      described_class.new(config)

      expect(api_client.default_headers['X-Daytona-Source']).to eq('sdk-ruby')
      expect(api_client.default_headers['X-Daytona-SDK-Version']).to eq(Daytona::Sdk::VERSION)
      expect(api_client).to have_received(:user_agent=).with("sdk-ruby/#{Daytona::Sdk::VERSION}")
    end

    it 'adds organization header when using a JWT token' do
      jwt_config = Daytona::Config.new(jwt_token: 'jwt', organization_id: 'org-1', api_url: 'https://api.example.com')

      described_class.new(jwt_config)

      expect(api_client.default_headers['X-Daytona-Organization-ID']).to eq('org-1')
    end

    it 'initializes otel when the otel_enabled config option is set' do
      otel_state = double('OtelState')
      otel_config = build_config(otel_enabled: true)
      allow(Daytona).to receive(:init_otel).and_return(otel_state)

      described_class.new(otel_config)

      expect(Daytona).to have_received(:init_otel).with(Daytona::Sdk::VERSION)
    end

    it 'initializes otel when experimental config enables it' do
      otel_state = double('OtelState')
      experimental_config = build_config(_experimental: { 'otel_enabled' => true })
      allow(Daytona).to receive(:init_otel).and_return(otel_state)

      described_class.new(experimental_config)

      expect(Daytona).to have_received(:init_otel).with(Daytona::Sdk::VERSION)
    end

    it 'initializes otel when DAYTONA_OTEL_ENABLED is set' do
      env_config = build_config
      allow(env_config).to receive(:read_env).with('DAYTONA_OTEL_ENABLED').and_return('true')
      allow(env_config).to receive(:read_env).with('DAYTONA_EXPERIMENTAL_OTEL_ENABLED').and_return(nil)
      allow(Daytona).to receive(:init_otel).and_return(double('OtelState'))

      described_class.new(env_config)

      expect(Daytona).to have_received(:init_otel)
    end

    it 'initializes otel when DAYTONA_EXPERIMENTAL_OTEL_ENABLED is set' do
      env_config = build_config
      allow(env_config).to receive(:read_env).with('DAYTONA_OTEL_ENABLED').and_return(nil)
      allow(env_config).to receive(:read_env).with('DAYTONA_EXPERIMENTAL_OTEL_ENABLED').and_return('true')
      allow(Daytona).to receive(:init_otel).and_return(double('OtelState'))

      described_class.new(env_config)

      expect(Daytona).to have_received(:init_otel)
    end

    it 'raises error when no api_key or jwt_token provided' do
      bad_config = Daytona::Config.new(api_key: nil, jwt_token: nil, api_url: 'https://api.example.com')

      expect { described_class.new(bad_config) }
        .to raise_error(Daytona::Sdk::Error, /Authentication credentials not found. Set DAYTONA_API_KEY/)
    end

    it 'raises error when jwt_token without organization_id' do
      bad_config = Daytona::Config.new(jwt_token: 'jwt', organization_id: nil, api_url: 'https://api.example.com')

      expect { described_class.new(bad_config) }
        .to raise_error(Daytona::Sdk::Error, /DAYTONA_ORGANIZATION_ID is required/)
    end
  end

  describe '#create target' do
    before { allow(sandbox_api).to receive(:create_sandbox).and_return(sandbox_dto) }

    it 'lets a snapshot create target override the client target' do
      described_class.new(build_config(target: 'us')).create(Daytona::CreateSandboxFromSnapshotParams.new(target: 'eu'))

      expect(sandbox_api).to have_received(:create_sandbox) { |request| expect(request.target).to eq('eu') }
    end

    it 'lets an image create target override the client target' do
      params = Daytona::CreateSandboxFromImageParams.new(image: 'python:3.12', target: 'eu')
      described_class.new(build_config(target: 'us')).create(params)

      expect(sandbox_api).to have_received(:create_sandbox) { |request| expect(request.target).to eq('eu') }
    end

    it 'falls back to the client target when create omits it' do
      described_class.new(build_config(target: 'us')).create(Daytona::CreateSandboxFromSnapshotParams.new)

      expect(sandbox_api).to have_received(:create_sandbox) { |request| expect(request.target).to eq('us') }
    end

    it 'falls back to the client target when create passes a blank target' do
      described_class.new(build_config(target: 'us')).create(Daytona::CreateSandboxFromSnapshotParams.new(target: ''))

      expect(sandbox_api).to have_received(:create_sandbox) { |request| expect(request.target).to eq('us') }
    end

    it 'omits target when neither the client nor create sets it' do
      described_class.new(build_config(target: nil)).create(Daytona::CreateSandboxFromSnapshotParams.new)

      expect(sandbox_api).to have_received(:create_sandbox) { |request| expect(request.target).to be_nil }
    end
  end

  describe '#create' do
    it 'creates a sandbox with default snapshot params and python language when params are nil' do
      allow(sandbox_api).to receive(:create_sandbox).and_return(sandbox_dto)

      daytona = described_class.new(config)
      result = daytona.create

      expect(result).to eq(sandbox)
      expect(sandbox_api).to have_received(:create_sandbox) do |request|
        expect(request.labels[Daytona::CODE_TOOLBOX_LANGUAGE_LABEL]).to eq('python')
      end
    end

    it 'fills in a default language when params.language is nil' do
      params = Daytona::CreateSandboxFromSnapshotParams.new(snapshot: 'snap-1')
      allow(sandbox_api).to receive(:create_sandbox).and_return(sandbox_dto)

      described_class.new(config).create(params)

      expect(params.language).to eq(:python)
    end

    it 'serializes the secrets hash to an array of single-key hashes' do
      params = Daytona::CreateSandboxFromSnapshotParams.new(
        snapshot: 'snap-1',
        secrets: { 'ANTHROPIC_API_KEY' => 'anthropic-prod', 'DB_URL' => 'db-secret' }
      )
      allow(sandbox_api).to receive(:create_sandbox).and_return(sandbox_dto)

      described_class.new(config).create(params)

      expect(sandbox_api).to have_received(:create_sandbox) do |request|
        expect(request.secrets).to eq(
          [{ 'ANTHROPIC_API_KEY' => 'anthropic-prod' }, { 'DB_URL' => 'db-secret' }]
        )
      end
    end

    it 'passes outbound_proxy_url through to create_sandbox' do
      params = Daytona::CreateSandboxFromSnapshotParams.new(
        snapshot: 'snap-1',
        outbound_proxy_url: 'https://proxy.example'
      )
      allow(sandbox_api).to receive(:create_sandbox).and_return(sandbox_dto)

      described_class.new(config).create(params)

      expect(sandbox_api).to have_received(:create_sandbox) do |request|
        expect(request.outbound_proxy_url).to eq('https://proxy.example')
      end
    end

    it 'passes otel_endpoint_override through to create_sandbox' do
      params = Daytona::CreateSandboxFromSnapshotParams.new(
        snapshot: 'snap-1',
        otel_endpoint_override: 'https://otel-collector.example.com:4318'
      )
      allow(sandbox_api).to receive(:create_sandbox).and_return(sandbox_dto)

      described_class.new(config).create(params)

      expect(sandbox_api).to have_received(:create_sandbox) do |request|
        expect(request.otel_endpoint_override).to eq('https://otel-collector.example.com:4318')
      end
    end

    it 'leaves secrets nil when none are provided' do
      params = Daytona::CreateSandboxFromSnapshotParams.new(snapshot: 'snap-1')
      allow(sandbox_api).to receive(:create_sandbox).and_return(sandbox_dto)

      described_class.new(config).create(params)

      expect(sandbox_api).to have_received(:create_sandbox) do |request|
        expect(request.secrets).to be_nil
      end
    end

    it 'raises on invalid language values' do
      params = Daytona::CreateSandboxFromSnapshotParams.new(snapshot: 'snap-1', language: :ruby)

      expect { described_class.new(config).create(params) }
        .to raise_error(ArgumentError, /Invalid code-toolbox-language: ruby/)
    end

    it 'raises on negative timeout through the private create helper' do
      params = Daytona::CreateSandboxFromSnapshotParams.new(snapshot: 'snap-1', language: :python)

      expect { described_class.new(config).send(:_create, params, timeout: -1) }
        .to raise_error(Daytona::Sdk::Error, /Timeout must be a non-negative number/)
    end

    it 'raises on negative auto stop interval' do
      params = Daytona::CreateSandboxFromSnapshotParams.new(snapshot: 'snap-1', language: :python,
                                                            auto_stop_interval: -1)

      expect { described_class.new(config).create(params) }
        .to raise_error(Daytona::Sdk::Error, /auto_stop_interval must be a non-negative integer/)
    end

    it 'raises on negative auto pause interval' do
      params = Daytona::CreateSandboxFromSnapshotParams.new(snapshot: 'snap-1', language: :python,
                                                            auto_pause_interval: -1)

      expect { described_class.new(config).create(params) }
        .to raise_error(Daytona::Sdk::Error, /auto_pause_interval must be a non-negative integer/)
    end

    it 'raises when both auto_stop_interval and auto_pause_interval are non-zero' do
      params = Daytona::CreateSandboxFromSnapshotParams.new(snapshot: 'snap-1', language: :python,
                                                            auto_stop_interval: 30, auto_pause_interval: 15)

      expect { described_class.new(config).create(params) }
        .to raise_error(Daytona::Sdk::Error,
                        /auto_stop_interval and auto_pause_interval are mutually exclusive/)
    end

    it 'raises when ephemeral sandbox has non-zero auto_pause_interval' do
      params = Daytona::CreateSandboxFromSnapshotParams.new(snapshot: 'snap-1', language: :python,
                                                            ephemeral: true, auto_pause_interval: 60)

      expect { described_class.new(config).create(params) }
        .to raise_error(Daytona::Sdk::Error,
                        /Ephemeral sandboxes cannot have auto-pause enabled/)
    end

    it 'raises on negative auto archive interval' do
      params = Daytona::CreateSandboxFromSnapshotParams.new(snapshot: 'snap-1', language: :python,
                                                            auto_archive_interval: -1)

      expect { described_class.new(config).create(params) }
        .to raise_error(Daytona::Sdk::Error, /auto_archive_interval must be a non-negative integer/)
    end

    it 'raises on negative ttl_minutes' do
      params = Daytona::CreateSandboxFromSnapshotParams.new(snapshot: 'snap-1', language: :python,
                                                            ttl_minutes: -1)

      expect { described_class.new(config).create(params) }
        .to raise_error(Daytona::Sdk::Error, /ttl_minutes must be a non-negative integer/)
    end

    it 'raises on invalid queue_timeout values' do
      [0, -1, 1.5].each do |queue_timeout|
        params = Daytona::CreateSandboxFromSnapshotParams.new(
          snapshot: 'snap-1',
          language: :python,
          queue_timeout: queue_timeout
        )

        expect { described_class.new(config).create(params) }
          .to raise_error(Daytona::Sdk::Error, /queue_timeout must be a positive integer/)
      end
    end

    it 'creates a sandbox from a string image and merges labels' do
      params = Daytona::CreateSandboxFromImageParams.new(
        image: 'ruby:3.4',
        language: :typescript,
        labels: { 'env' => 'test' },
        env_vars: { 'A' => '1' }
      )
      allow(sandbox_api).to receive(:create_sandbox).and_return(sandbox_dto)

      described_class.new(config).create(params)

      expect(sandbox_api).to have_received(:create_sandbox) do |request|
        expect(request.env).to eq({ 'A' => '1' })
        expect(request.labels).to eq({ 'env' => 'test', Daytona::CODE_TOOLBOX_LANGUAGE_LABEL => 'typescript' })
        expect(request.build_info.dockerfile_content).to eq("FROM ruby:3.4\n")
      end
    end

    it 'sends rank-ordered resources separately from scalar resources' do
      params = Daytona::CreateSandboxFromImageParams.new(
        image: 'ruby:3.4', resources: Daytona::Resources.new(gpu: 16, cpu_per_node: [2, 4], memory: 64)
      )
      allow(sandbox_api).to receive(:create_sandbox).and_return(sandbox_dto)

      described_class.new(config).create(params)

      expect(sandbox_api).to have_received(:create_sandbox) do |request|
        expect(request.to_hash).to include(cpuPerNode: [2, 4], memory: 64)
        expect(request.to_hash.keys).not_to include(:cpu, :memoryPerNode, :diskPerNode)
      end
    end

    it 'creates a sandbox from an image object and passes resources and network settings' do
      image = Daytona::Image.base('python:3.12').workdir('/workspace')
      params = Daytona::CreateSandboxFromImageParams.new(
        image: image,
        language: :python,
        resources: Daytona::Resources.new(cpu: 2, memory: 4, disk: 8, gpu: 1),
        network_block_all: true,
        network_allow_list: '10.0.0.0/8'
      )
      allow(Daytona::SnapshotService).to receive(:process_image_context).and_return(['hash-1'])
      allow(sandbox_api).to receive(:create_sandbox).and_return(sandbox_dto)

      described_class.new(config).create(params)

      expect(Daytona::SnapshotService).to have_received(:process_image_context).with(object_storage_api, image)
      expect(sandbox_api).to have_received(:create_sandbox) do |request|
        expect(request.build_info.context_hashes).to eq(['hash-1'])
        expect(request.to_hash.keys).not_to include(:cpuPerNode, :memoryPerNode, :diskPerNode)
        expect(request.cpu).to eq(2)
        expect(request.memory).to eq(4)
        expect(request.disk).to eq(8)
        expect(request.gpu).to eq(1)
        expect(request.network_block_all).to be(true)
        expect(request.network_allow_list).to eq('10.0.0.0/8')
      end
    end

    it 'passes kvm: true to the API client when set' do
      params = Daytona::CreateSandboxFromSnapshotParams.new(
        snapshot: 'snap-1',
        kvm: true
      )
      allow(sandbox_api).to receive(:create_sandbox).and_return(sandbox_dto)

      described_class.new(config).create(params)

      expect(sandbox_api).to have_received(:create_sandbox) do |request|
        expect(request.kvm).to be(true)
      end
    end

    it 'omits kvm from the API request when not set' do
      params = Daytona::CreateSandboxFromSnapshotParams.new(snapshot: 'snap-1')
      allow(sandbox_api).to receive(:create_sandbox).and_return(sandbox_dto)

      described_class.new(config).create(params)

      expect(sandbox_api).to have_received(:create_sandbox) do |request|
        expect(request.kvm).to be_nil
      end
    end

    it 'passes queue_timeout to the API client when set' do
      params = Daytona::CreateSandboxFromSnapshotParams.new(
        snapshot: 'snap-1',
        queue_timeout: 15
      )
      allow(sandbox_api).to receive(:create_sandbox).and_return(sandbox_dto)

      described_class.new(config).create(params)

      expect(sandbox_api).to have_received(:create_sandbox) do |request|
        expect(request.queue_timeout).to eq(15)
      end
    end

    it 'omits queue_timeout from the API request when not set' do
      params = Daytona::CreateSandboxFromSnapshotParams.new(snapshot: 'snap-1')
      allow(sandbox_api).to receive(:create_sandbox).and_return(sandbox_dto)

      described_class.new(config).create(params)

      expect(sandbox_api).to have_received(:create_sandbox) do |request|
        expect(request.queue_timeout).to be_nil
      end
    end

    it 'waits for the sandbox to start when the API returns a non-started state' do
      pending_sandbox = instance_double(Daytona::Sandbox, id: 'sandbox-123', state: 'pending')
      allow(Daytona::Sandbox).to receive(:new).and_return(pending_sandbox)
      allow(pending_sandbox).to receive(:wait_for_sandbox_start)
      allow(sandbox_api).to receive(:create_sandbox).and_return(build_sandbox_dto(state: 'pending'))

      described_class.new(config).create(Daytona::CreateSandboxFromSnapshotParams.new(snapshot: 'snap-1',
                                                                                      language: :python))

      expect(pending_sandbox).to have_received(:wait_for_sandbox_start)
    end

    it 'waits for the sandbox to start within the given timeout' do
      pending_sandbox = instance_double(Daytona::Sandbox, id: 'sandbox-123', state: 'pending')
      allow(Daytona::Sandbox).to receive(:new).and_return(pending_sandbox)
      allow(pending_sandbox).to receive(:wait_for_sandbox_start)
      allow(sandbox_api).to receive(:create_sandbox).and_return(build_sandbox_dto(state: 'pending'))

      described_class.new(config).create(Daytona::CreateSandboxFromSnapshotParams.new(snapshot: 'snap-1'),
                                         timeout: 300)

      expect(pending_sandbox).to have_received(:wait_for_sandbox_start) do |remaining|
        expect(remaining).to be_between(299, 300)
      end
    end

    it 'waits for the sandbox to start without a timeout when timeout is NO_TIMEOUT' do
      pending_sandbox = instance_double(Daytona::Sandbox, id: 'sandbox-123', state: 'pending')
      allow(Daytona::Sandbox).to receive(:new).and_return(pending_sandbox)
      allow(pending_sandbox).to receive(:wait_for_sandbox_start)
      allow(sandbox_api).to receive(:create_sandbox).and_return(build_sandbox_dto(state: 'pending'))

      described_class.new(config).create(Daytona::CreateSandboxFromSnapshotParams.new(snapshot: 'snap-1'),
                                         timeout: Daytona::Sandbox::NO_TIMEOUT)

      expect(pending_sandbox).to have_received(:wait_for_sandbox_start)
        .with(Daytona::Sandbox::NO_TIMEOUT)
    end

    it 'raises when timeout is negative' do
      expect do
        described_class.new(config).create(Daytona::CreateSandboxFromSnapshotParams.new(snapshot: 'snap-1'),
                                           timeout: -1)
      end.to raise_error(Daytona::Sdk::Error, /Timeout must be a non-negative number/)
    end

    context 'when the sandbox does not start' do
      let(:pending_sandbox) { instance_double(Daytona::Sandbox, id: 'sandbox-123', state: 'pending') }
      let(:params) { Daytona::CreateSandboxFromSnapshotParams.new(snapshot: 'snap-1') }

      before do
        allow(Daytona::Sandbox).to receive(:new).and_return(pending_sandbox)
        allow(sandbox_api).to receive(:create_sandbox).and_return(build_sandbox_dto(state: 'pending'))
      end

      it 'raises a start timeout naming the created sandbox' do
        timeout_error = Daytona::Sdk::TimeoutError.new(
          'Sandbox sandbox-123 failed to start within the 59.9 seconds timeout period'
        )
        allow(pending_sandbox).to receive(:wait_for_sandbox_start).and_raise(timeout_error)

        expect { described_class.new(config).create(params) }.to raise_error(Daytona::Sdk::TimeoutError) { |error|
          expect(error.message).to eq(
            'Failed to create and start sandbox within 60 seconds. Operation timed out. Sandbox sandbox-123 ' \
            'was created before the timeout and may still be starting. Use daytona.get(\'sandbox-123\') to ' \
            'check on it, and pass the returned Sandbox to daytona.delete() to remove it.'
          )
          expect(error.sandbox_id).to eq('sandbox-123')
          expect(error.cause).to be(timeout_error)
        }
      end

      it 'raises a queue timeout unchanged' do
        queue_error = Daytona::Sdk::QueueTimeoutError.new('Sandbox sandbox-123 was destroyed after waiting')
        allow(pending_sandbox).to receive(:wait_for_sandbox_start).and_raise(queue_error)

        expect { described_class.new(config).create(params) }.to raise_error(queue_error)
      end

      it 'raises a spot eviction unchanged' do
        evicted_error = Daytona::Sdk::SpotEvictedError.new('Sandbox sandbox-123 was evicted by spot preemption')
        allow(pending_sandbox).to receive(:wait_for_sandbox_start).and_raise(evicted_error)

        expect { described_class.new(config).create(params) }.to raise_error(evicted_error)
      end
    end

    it 'wraps a timed out create request as a TimeoutError' do
      allow(sandbox_api).to receive(:create_sandbox).and_raise(DaytonaApiClient::ApiError.new(code: 504))

      expect do
        described_class.new(config).create(Daytona::CreateSandboxFromSnapshotParams.new(snapshot: 'snap-1'))
      end.to raise_error(Daytona::Sdk::TimeoutError, /Failed to create sandbox/) { |error|
        expect(error.status_code).to eq(504)
        expect(error.sandbox_id).to be_nil
      }
    end

    context 'when sending the create request' do
      let(:daytona) { described_class.new(config) }
      let(:params) { Daytona::CreateSandboxFromSnapshotParams.new(snapshot: 'snap-1') }

      before do
        allow(DaytonaApiClient::ApiClient).to receive(:new).and_call_original
        allow(sandbox_api).to receive(:create_sandbox).and_return(build_sandbox_dto)
      end

      it 'bounds it by what is left of the timeout, keeping the settings of api_client' do
        daytona.api_client.default_headers['X-Custom'] = 'kept'

        daytona.create(params, timeout: 300)

        expect(DaytonaApiClient::SandboxApi).to have_received(:new).with(
          having_attributes(
            config: having_attributes(timeout: be_between(299, 300), host: daytona.api_client.config.host),
            default_headers: include('X-Custom' => 'kept')
          )
        ).once
        expect(daytona.api_client.config.timeout).to eq(0)
      end

      it 'sends it without an HTTP timeout when timeout is NO_TIMEOUT' do
        daytona.create(params, timeout: Daytona::Sandbox::NO_TIMEOUT)

        # Once for sandbox_api, once for the create request.
        expect(DaytonaApiClient::SandboxApi).to have_received(:new)
          .with(having_attributes(config: having_attributes(timeout: 0))).twice
      end
    end

    it 'raises a TimeoutError without a sandbox_id when the create request times out' do
      request_error = DaytonaApiClient::ApiError.new('Connection timed out')
      allow(sandbox_api).to receive(:create_sandbox).and_raise(request_error)

      expect do
        described_class.new(config).create(Daytona::CreateSandboxFromSnapshotParams.new(snapshot: 'snap-1'),
                                           timeout: 5)
      end.to raise_error(
        Daytona::Sdk::TimeoutError, 'Failed to create and start sandbox within 5 seconds. Operation timed out.'
      ) { |error|
        expect(error.sandbox_id).to be_nil
        expect(error.cause).to be(request_error)
      }
    end

    it 'does not send the create request once the timeout has run out' do
      allow(sandbox_api).to receive(:create_sandbox)
      daytona = described_class.new(config)
      allow(Process).to receive(:clock_gettime).and_call_original
      allow(Process).to receive(:clock_gettime).with(Process::CLOCK_MONOTONIC).and_return(0.0, 5.0)

      expect do
        daytona.create(Daytona::CreateSandboxFromSnapshotParams.new(snapshot: 'snap-1'), timeout: 5)
      end.to raise_error(Daytona::Sdk::TimeoutError, /within 5 seconds/) { |error| expect(error.sandbox_id).to be_nil }
      expect(sandbox_api).not_to have_received(:create_sandbox)
    end

    it 'streams build logs for pending builds when a callback is provided' do
      build_response = build_sandbox_dto(id: 'sb-1', state: DaytonaApiClient::SandboxState::PENDING_BUILD)
      started_response = build_sandbox_dto(id: 'sb-1', state: DaytonaApiClient::SandboxState::STARTED)
      build_logs = double('BuildLogsResponse', url: 'https://logs.example.com/build')
      callback = proc { |_chunk| }

      allow(sandbox_api).to receive(:create_sandbox).and_return(build_response)
      allow(sandbox_api).to receive(:get_sandbox).with('sb-1').and_return(started_response)
      allow(sandbox_api).to receive(:get_build_logs_url).with('sb-1').and_return(build_logs)
      allow(sandbox_api).to receive(:api_client).and_return(api_client)
      allow(api_client).to receive(:update_params_for_auth!)
      allow(Daytona::Util).to receive(:stream_async)
      allow_any_instance_of(described_class).to receive(:sleep)

      described_class.new(config).create(
        Daytona::CreateSandboxFromSnapshotParams.new(snapshot: 'snap-1', language: :python),
        on_snapshot_create_logs: callback
      )

      expect(api_client).to have_received(:update_params_for_auth!).with({}, nil, ['bearer'])
      expect(Daytona::Util).to have_received(:stream_async) do |uri:, headers:, on_chunk:|
        expect(uri.to_s).to eq('https://logs.example.com/build?follow=true')
        expect(headers).to eq({})
        expect(on_chunk).to eq(callback)
      end
    end

    context 'when the build stays pending' do
      let(:build_response) { build_sandbox_dto(id: 'sb-1', state: DaytonaApiClient::SandboxState::PENDING_BUILD) }
      let(:started_response) { build_sandbox_dto(id: 'sb-1', state: DaytonaApiClient::SandboxState::STARTED) }
      let(:build_logs) { double('BuildLogsResponse', url: 'https://logs.example.com/build') }
      let(:params) { Daytona::CreateSandboxFromSnapshotParams.new(snapshot: 'snap-1') }
      let(:daytona) { described_class.new(config) }

      before do
        allow(sandbox_api).to receive(:create_sandbox).and_return(build_response)
        # A second poll reports STARTED, so a wrongly timed check ends the loop instead of hanging the spec.
        allow(sandbox_api).to receive(:get_sandbox).with('sb-1').and_return(build_response, started_response)
        allow(sandbox_api).to receive(:get_build_logs_url).with('sb-1').and_return(build_logs)
        allow(sandbox_api).to receive(:api_client).and_return(api_client)
        allow(Daytona::Util).to receive(:stream_async)
        # The clock only moves while create sleeps between polls.
        clock = 0.0
        allow(Process).to receive(:clock_gettime).and_call_original
        allow(Process).to receive(:clock_gettime).with(Process::CLOCK_MONOTONIC) { clock }
        allow_any_instance_of(described_class).to receive(:sleep) { |_daytona, seconds| clock += seconds }
      end

      it 'raises a TimeoutError naming the sandbox once the timeout runs out' do
        expect do
          daytona.create(params, timeout: 1, on_snapshot_create_logs: proc { |_chunk| })
        end.to raise_error(Daytona::Sdk::TimeoutError, /within 1 seconds/) { |error|
          expect(error.sandbox_id).to eq('sb-1')
          expect(error.cause.message).to eq('Sandbox build has been pending for more than 1 seconds')
        }
        # The pause between polls used up the timeout, so no poll is sent.
        expect(sandbox_api).not_to have_received(:get_sandbox)
      end

      it 'keeps waiting when timeout is NO_TIMEOUT' do
        daytona.create(params, timeout: Daytona::Sandbox::NO_TIMEOUT, on_snapshot_create_logs: proc { |_chunk| })

        expect(sandbox_api).to have_received(:get_sandbox).with('sb-1').twice
      end

      it 'does not sleep past the timeout' do
        clock = 0.0
        sleeps = []
        allow(Process).to receive(:clock_gettime).with(Process::CLOCK_MONOTONIC) { clock }
        allow(sandbox_api).to receive(:create_sandbox) do
          clock = 9.5
          build_response
        end
        allow_any_instance_of(described_class).to receive(:sleep) do |_daytona, seconds|
          sleeps << seconds
          clock += seconds
        end

        expect do
          daytona.create(params, timeout: 10, on_snapshot_create_logs: proc { |_chunk| })
        end.to raise_error(Daytona::Sdk::TimeoutError, /within 10 seconds/)
        expect(sleeps).to eq([0.5])
      end

      it 'skips the build logs and returns a started sandbox when the last poll answers after the timeout' do
        clock = 0.0
        allow(Process).to receive(:clock_gettime).with(Process::CLOCK_MONOTONIC) { clock }
        allow(sandbox_api).to receive(:get_sandbox).with('sb-1') do
          clock = 5.0
          started_response
        end

        result = daytona.create(params, timeout: 3, on_snapshot_create_logs: proc { |_chunk| })

        expect(result).to eq(sandbox)
        expect(sandbox_api).not_to have_received(:get_build_logs_url)
        expect(Daytona::Util).not_to have_received(:stream_async)
      end

      context 'with a real API client' do
        let(:clients) { [] }
        let(:poll_timeouts) { [] }

        before do
          allow(DaytonaApiClient::ApiClient).to receive(:new).and_call_original
          allow(DaytonaApiClient::SandboxApi).to receive(:new) do |client|
            clients << client
            sandbox_api
          end
          # The requests go through the last API client copied.
          allow(sandbox_api).to receive(:get_sandbox).with('sb-1') do
            poll_timeouts << clients.last.config.timeout
            poll_timeouts.size == 1 ? build_response : started_response
          end
          allow(sandbox_api).to receive(:get_build_logs_url).with('sb-1') do
            poll_timeouts << clients.last.config.timeout
            build_logs
          end
        end

        it 'bounds each request by what is left of the timeout, copying the API client once' do
          daytona.create(params, timeout: 10, on_snapshot_create_logs: proc { |_chunk| })

          expect(poll_timeouts).to eq([9.0, 8.0, 8.0])
          # sandbox_api, the create request, and the build wait.
          expect(clients.size).to eq(3)
          expect(daytona.api_client.config.timeout).to eq(0)
        end

        it 'keeps a shorter timeout of the API client' do
          daytona.api_client.config.timeout = 2

          daytona.create(params, timeout: 10, on_snapshot_create_logs: proc { |_chunk| })

          expect(poll_timeouts).to eq([2, 2, 2])
        end

        it 'sends the requests through sandbox_api when timeout is NO_TIMEOUT' do
          daytona.create(params, timeout: Daytona::Sandbox::NO_TIMEOUT, on_snapshot_create_logs: proc { |_chunk| })

          expect(poll_timeouts).to eq([0, 0, 0])
          # sandbox_api and the create request only.
          expect(clients.size).to eq(2)
        end

        it 'raises a TimeoutError naming the sandbox when a poll times out at the deadline' do
          request_error = DaytonaApiClient::ApiError.new('Connection timed out')
          allow(sandbox_api).to receive(:get_sandbox).with('sb-1').and_raise(request_error)

          expect do
            daytona.create(params, timeout: 10, on_snapshot_create_logs: proc { |_chunk| })
          end.to raise_error(Daytona::Sdk::TimeoutError, /Sandbox sb-1 was created before the timeout/) { |error|
            expect(error.sandbox_id).to eq('sb-1')
            expect(error.cause.message).to eq('Sandbox build has been pending for more than 10 seconds')
          }
        end

        it 'gives the read after a failed build logs request its own timeout' do
          destroyed_response = build_sandbox_dto(
            id: 'sb-1', state: DaytonaApiClient::SandboxState::DESTROYED,
            queue_timeout: 1, queue_timed_out_at: '2026-09-29T10:00:00Z'
          )
          destroyed_sandbox = instance_double(Daytona::Sandbox, id: 'sb-1',
                                                                state: DaytonaApiClient::SandboxState::DESTROYED)
          allow(sandbox_api).to receive(:get_sandbox).with('sb-1') do
            poll_timeouts << clients.last.config.timeout
            poll_timeouts.size == 1 ? started_response : destroyed_response
          end
          allow(sandbox_api).to receive(:get_build_logs_url).with('sb-1')
                                                            .and_raise(DaytonaApiClient::ApiError.new(code: 404))
          allow(Daytona::Sandbox).to receive(:new).and_return(destroyed_sandbox)
          allow(destroyed_sandbox).to receive(:wait_for_sandbox_start)
                                  .and_raise(Daytona::Sdk::QueueTimeoutError, 'waited for a runner')

          expect do
            daytona.create(params, timeout: 1.5, on_snapshot_create_logs: proc { |_chunk| })
          end.to raise_error(Daytona::Sdk::QueueTimeoutError)
          expect(poll_timeouts).to eq([0.5, 5.0])
        end

        it 'raises the request error when the API client times out under NO_TIMEOUT' do
          daytona.api_client.config.timeout = 2
          allow(sandbox_api).to receive(:get_sandbox).with('sb-1')
                                                     .and_raise(DaytonaApiClient::ApiError.new('Connection timed out'))

          expect do
            daytona.create(params, timeout: Daytona::Sandbox::NO_TIMEOUT, on_snapshot_create_logs: proc { |_chunk| })
          end.to raise_error(Daytona::Sdk::Error, /Failed to create sandbox: Connection timed out/) { |error|
            expect(error).not_to be_a(Daytona::Sdk::TimeoutError)
          }
        end

        it 'raises the request error when the shorter timeout of the API client fires' do
          daytona.api_client.config.timeout = 2
          allow(sandbox_api).to receive(:get_sandbox).with('sb-1')
                                                     .and_raise(DaytonaApiClient::ApiError.new('Connection timed out'))

          expect do
            daytona.create(params, timeout: 10, on_snapshot_create_logs: proc { |_chunk| })
          end.to raise_error(Daytona::Sdk::Error, /Failed to create sandbox: Connection timed out/) { |error|
            expect(error).not_to be_a(Daytona::Sdk::TimeoutError)
          }
        end
      end
    end

    it 'falls through to the start wait when fetching build logs fails for a queue timed out sandbox' do
      build_response = build_sandbox_dto(id: 'sb-1', state: DaytonaApiClient::SandboxState::PENDING_BUILD)
      destroyed_response = build_sandbox_dto(
        id: 'sb-1', state: DaytonaApiClient::SandboxState::DESTROYED,
        queue_timeout: 1, queue_timed_out_at: '2026-09-29T10:00:00Z'
      )
      destroyed_sandbox = instance_double(Daytona::Sandbox, id: 'sb-1', state: DaytonaApiClient::SandboxState::DESTROYED)
      queue_error = Daytona::Sdk::QueueTimeoutError.new('Sandbox sb-1 was destroyed after waiting for a runner')

      allow(sandbox_api).to receive(:create_sandbox).and_return(build_response)
      allow(sandbox_api).to receive(:get_sandbox).with('sb-1').and_return(destroyed_response)
      allow(sandbox_api).to receive(:get_build_logs_url).with('sb-1')
                                                        .and_raise(DaytonaApiClient::ApiError.new(code: 404))
      allow(Daytona::Sandbox).to receive(:new).with(hash_including(sandbox_dto: destroyed_response))
                                              .and_return(destroyed_sandbox)
      allow(destroyed_sandbox).to receive(:wait_for_sandbox_start).and_raise(queue_error)
      allow_any_instance_of(described_class).to receive(:sleep)

      expect do
        described_class.new(config).create(
          Daytona::CreateSandboxFromSnapshotParams.new(snapshot: 'snap-1', language: :python),
          on_snapshot_create_logs: proc { |_chunk| }
        )
      end.to raise_error(Daytona::Sdk::QueueTimeoutError, /waiting for a runner/)
    end

    it 'names the created sandbox when fetching build logs times out' do
      build_response = build_sandbox_dto(id: 'sb-1', state: DaytonaApiClient::SandboxState::PENDING_BUILD)
      building_response = build_sandbox_dto(id: 'sb-1', state: DaytonaApiClient::SandboxState::BUILDING_SNAPSHOT)

      allow(sandbox_api).to receive(:create_sandbox).and_return(build_response)
      allow(sandbox_api).to receive(:get_sandbox).with('sb-1').and_return(building_response)
      allow(sandbox_api).to receive(:get_build_logs_url).with('sb-1')
                                                        .and_raise(DaytonaApiClient::ApiError.new(code: 504))
      allow_any_instance_of(described_class).to receive(:sleep)

      expect do
        described_class.new(config).create(
          Daytona::CreateSandboxFromSnapshotParams.new(snapshot: 'snap-1', language: :python),
          on_snapshot_create_logs: proc { |_chunk| }
        )
      end.to raise_error(Daytona::Sdk::TimeoutError, /Sandbox sb-1 was created before the timeout/) { |error|
        expect(error.sandbox_id).to eq('sb-1')
        expect(error.status_code).to eq(504)
      }
    end

    it 're-raises the build logs error when the sandbox is still alive' do
      build_response = build_sandbox_dto(id: 'sb-1', state: DaytonaApiClient::SandboxState::PENDING_BUILD)
      building_response = build_sandbox_dto(id: 'sb-1', state: DaytonaApiClient::SandboxState::BUILDING_SNAPSHOT)

      allow(sandbox_api).to receive(:create_sandbox).and_return(build_response)
      allow(sandbox_api).to receive(:get_sandbox).with('sb-1').and_return(building_response)
      allow(sandbox_api).to receive(:get_build_logs_url).with('sb-1').and_raise(StandardError, 'stream broke')
      allow_any_instance_of(described_class).to receive(:sleep)

      expect do
        described_class.new(config).create(
          Daytona::CreateSandboxFromSnapshotParams.new(snapshot: 'snap-1', language: :python),
          on_snapshot_create_logs: proc { |_chunk| }
        )
      end.to raise_error(StandardError, 'stream broke')
    end
  end

  describe '#get' do
    it 'returns a Sandbox for the given id' do
      allow(sandbox_api).to receive(:get_sandbox).with('sandbox-123').and_return(sandbox_dto)

      result = described_class.new(config).get('sandbox-123')

      expect(result).to eq(sandbox)
      expect(Daytona::Sandbox).to have_received(:new).with(
        sandbox_dto: sandbox_dto,
        config: config,
        sandbox_api: sandbox_api,
        subscription_manager: subscription_manager,
        otel_state: nil,
        analytics_api_url_provider: kind_of(Method)
      )
    end
  end

  describe '#list' do
    let(:single_page_response) do
      instance_double(
        DaytonaApiClient::ListSandboxesResponse,
        items: [sandbox_dto],
        next_cursor: nil
      )
    end

    it 'returns a lazy Enumerator without performing the API call' do
      # No stub on sandbox_api — if list eagerly fetched, this would raise.
      result = described_class.new(config).list

      expect(result).to be_a(Enumerator)
    end

    it 'skips a deleted gang before creating a subscribed sandbox handle' do
      allow(sandbox_dto).to receive(:gpu).and_return(16)
      allow(sandbox_api).to receive(:list_sandboxes).and_return(single_page_response)
      allow(sandbox_api).to receive(:get_sandbox).with(sandbox_dto.id)
                                                 .and_raise(DaytonaApiClient::ApiError.new(code: 404,
                                                                                           message: 'Not found'))

      expect(described_class.new(config).list.to_a).to be_empty
      expect(Daytona::Sandbox).not_to have_received(:new)
    end

    it 'yields sandboxes from a single page' do
      allow(sandbox_api).to receive(:list_sandboxes).and_return(single_page_response)

      collected = described_class.new(config).list.to_a

      expect(collected).to eq([sandbox])
      expect(sandbox_api).to have_received(:list_sandboxes).once
    end

    it 'passes label filters and limit hint to the API client' do
      query = Daytona::ListSandboxesQuery.new(labels: { 'env' => 'test' }, limit: 10)
      allow(sandbox_api).to receive(:list_sandboxes)
        .and_return(single_page_response)

      described_class.new(config).list(query).to_a

      expect(sandbox_api).to have_received(:list_sandboxes) do |opts|
        expect(opts[:labels]).to eq('{"env":"test"}')
        expect(opts[:limit]).to eq(10)
        # cursor is internal: first page fetch must omit it (or pass nil).
        expect(opts[:cursor]).to be_nil
      end
    end

    it 'paginates across multiple pages using next_cursor' do
      page1 = instance_double(
        DaytonaApiClient::ListSandboxesResponse,
        items: [sandbox_dto, sandbox_dto],
        next_cursor: 'cursor-2'
      )
      page2 = instance_double(
        DaytonaApiClient::ListSandboxesResponse,
        items: [sandbox_dto],
        next_cursor: nil
      )
      allow(sandbox_api).to receive(:list_sandboxes).and_return(page1, page2)

      collected = described_class.new(config).list.to_a

      expect(collected.size).to eq(3)
      expect(sandbox_api).to have_received(:list_sandboxes).twice
    end

    it 'stops fetching when iteration terminates early' do
      page1 = instance_double(
        DaytonaApiClient::ListSandboxesResponse,
        items: [sandbox_dto, sandbox_dto],
        next_cursor: 'cursor-2'
      )
      allow(sandbox_api).to receive(:list_sandboxes).and_return(page1)

      first = described_class.new(config).list.first

      expect(first).to eq(sandbox)
      # Only page 1 was fetched; we never advanced past the first item.
      expect(sandbox_api).to have_received(:list_sandboxes).once
    end
  end

  describe '#start' do
    it 'delegates to sandbox.start' do
      allow(sandbox).to receive(:start)

      described_class.new(config).start(sandbox, 30)

      expect(sandbox).to have_received(:start).with(30)
    end
  end

  describe '#stop' do
    it 'delegates to sandbox.stop' do
      allow(sandbox).to receive(:stop)

      described_class.new(config).stop(sandbox, 30)

      expect(sandbox).to have_received(:stop).with(30)
    end
  end

  describe '#delete' do
    it 'delegates to sandbox.delete' do
      allow(sandbox).to receive(:delete)

      described_class.new(config).delete(sandbox)

      expect(sandbox).to have_received(:delete)
    end
  end

  describe '#close' do
    it 'shuts down otel and clears the state' do
      otel_state = double('OtelState')
      allow(Daytona).to receive(:init_otel).and_return(otel_state)
      allow(Daytona).to receive(:shutdown_otel)
      daytona = described_class.new(build_config(_experimental: { 'otel_enabled' => true }))

      daytona.close
      daytona.close

      expect(Daytona).to have_received(:shutdown_otel).with(otel_state).once
    end
  end
end
