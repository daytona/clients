# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

# frozen_string_literal: true

# URLs the API returns are used over https only, and no credentialed request follows a redirect.
RSpec.describe Daytona::ApiSuppliedUrl do
  let(:https_api) { 'https://app.daytona.example/api' }
  let(:public_http) { 'http://192.0.2.1/toolbox' }

  describe '.allowed?' do
    [
      ['https://proxy.app.daytona.io/toolbox', 'https://api.example', true],
      ['HTTPS://proxy.example/toolbox', 'https://api.example', true],
      ['https://xn--bcher-kva.example/toolbox', 'https://api.example', true],
      # Ruby's URI parser, which builds the toolbox client, cannot read a Unicode host in any label:
      # refused, not used. The IDNA (xn--) form of the same host is accepted.
      ['https://bücher.example/toolbox', 'https://api.example', false],
      ['https://www.bücher.de/p', 'https://api.example', false],
      ['https://sub.例え.jp/p', 'https://api.example', false],
      ['https://storage.пример.рф/p', 'https://api.example', false],
      ['https://例え。jp/p', 'https://api.example', false],
      ['https://例え．jp/p', 'https://api.example', false],
      ['http://127.0.0.1:4000/toolbox', 'https://api.example', true],
      ['http://localhost:4000/toolbox', 'https://api.example', true],
      ['http://LOCALHOST/toolbox', 'https://api.example', true],
      ['http://[::1]:4000/toolbox', 'https://api.example', true],
      ['http://192.0.2.1/toolbox', 'http://api.internal:3000/api', true],
      ['http://192.0.2.1/toolbox', 'https://api.example', false],
      ['http://192.0.2.1/toolbox', nil, false],
      ['http://127.1/toolbox', 'https://api.example', false],
      ['http://localhost.example.com/toolbox', 'https://api.example', false],
      ['http://127.0.0.1@192.0.2.1/toolbox', 'https://api.example', false],
      ['http://127.0.0.2:4000\\@127.0.0.1/toolbox', 'https://api.example', false],
      ['http://evil.example\\@127.0.0.1/toolbox', 'https://api.example', false],
      ['http://127.0.0.1\\@evil.example/toolbox', 'https://api.example', false],
      ['https://evil.example\\@proxy.example/toolbox', 'https://api.example', false],
      ['http://127.0.0.1:4000/tool\\box', 'https://api.example', false],
      ['http://evil.example\\@127.0.0.1/toolbox', 'http://api.internal', false],
      ['ws://proxy.example/toolbox', 'https://api.example', false],
      ['ftp://proxy.example/toolbox', 'https://api.example', false],
      [' https://proxy.example/toolbox', 'https://api.example', false],
      ["https://proxy.example/tool\nbox", 'https://api.example', false],
      ['https:///toolbox', 'https://api.example', false],
      # Not RFC 3986: Ruby's URI parser, which the SDK sends through, refuses them.
      ['https://proxy.example/tool box', 'https://api.example', false],
      ['https://proxy.example/tool|box', 'https://api.example', false],
      ['https://user@/toolbox', 'https://api.example', false],
      ['https://:443/toolbox', 'https://api.example', false],
      ['/toolbox', 'https://api.example', false],
      ['', 'https://api.example', false],
      [nil, 'https://api.example', false]
    ].each do |url, api_url, expected|
      it "is #{expected} for #{url.inspect} under #{api_url.inspect}" do
        expect(described_class.allowed?(url, api_url)).to be(expected)
      end
    end
  end

  describe '.build_logs_follow_uri' do
    it 'refuses a plain http URL for a public host without naming it' do
      expect { described_class.build_logs_follow_uri('http://192.0.2.1/logs', https_api) }
        .to raise_error(Daytona::Sdk::Error, described_class::REFUSED_BUILD_LOGS_URL_MESSAGE)
    end

    it 'accepts https, loopback http and http under an http API URL' do
      expect(described_class.build_logs_follow_uri('https://proxy.example/logs', https_api).to_s)
        .to eq('https://proxy.example/logs?follow=true')
      expect(described_class.build_logs_follow_uri('http://127.0.0.1:9/logs', https_api).to_s)
        .to eq('http://127.0.0.1:9/logs?follow=true')
      expect(described_class.build_logs_follow_uri('http://192.0.2.1/logs', 'http://api.internal').to_s)
        .to eq('http://192.0.2.1/logs?follow=true')
    end
  end

  describe 'Daytona#create build logs' do
    let(:sandbox_api) { instance_double(DaytonaApiClient::SandboxApi) }
    let(:api_client) { instance_double(DaytonaApiClient::ApiClient, config: DaytonaApiClient::Configuration.new) }

    before do
      allow(DaytonaApiClient::SandboxApi).to receive(:new).and_return(sandbox_api)
      allow(sandbox_api).to receive(:api_client).and_return(api_client)
      allow(api_client).to receive(:update_params_for_auth!)
      allow(sandbox_api).to receive(:create_sandbox)
        .and_return(build_sandbox_dto(id: 'sb-1', state: DaytonaApiClient::SandboxState::PENDING_BUILD))
      allow(sandbox_api).to receive(:get_sandbox)
        .and_return(build_sandbox_dto(id: 'sb-1', state: DaytonaApiClient::SandboxState::BUILDING_SNAPSHOT))
      allow(sandbox_api).to receive(:get_build_logs_url)
        .and_return(double('BuildLogsResponse', url: 'http://192.0.2.1/logs'))
      allow(Daytona::Util).to receive(:stream_async)
      allow_any_instance_of(Daytona::Daytona).to receive(:sleep)
    end

    it 'refuses a plain http build logs URL for a public host before streaming' do
      daytona = Daytona::Daytona.new(build_config(api_url: https_api))

      expect do
        daytona.create(Daytona::CreateSandboxFromSnapshotParams.new(snapshot: 'snap-1'),
                       on_snapshot_create_logs: proc { |_chunk| })
      end.to raise_error(Daytona::Sdk::Error, /build logs URL the API returned is not a usable https URL/) { |error|
        expect(error.message).not_to include('192.0.2.1')
        expect(error.message).to include('Sandbox sb-1 was created')
      }
      expect(Daytona::Util).not_to have_received(:stream_async)
    ensure
      daytona&.close
    end
  end

  describe 'SnapshotService#create build logs' do
    let(:snapshots_api) { instance_double(DaytonaApiClient::SnapshotsApi) }
    let(:api_client) { double('ApiClient', update_params_for_auth!: nil) }

    def service(api_url)
      Daytona::SnapshotService.new(snapshots_api:, object_storage_api: double('ObjectStorageApi'), api_url:)
    end

    before do
      allow(snapshots_api).to receive(:api_client).and_return(api_client)
      allow(snapshots_api).to receive(:get_snapshot_build_logs_url)
        .and_return(double('BuildLogsResponse', url: 'http://192.0.2.1/logs'))
      allow(Daytona::Util).to receive(:stream_async)
    end

    it 'refuses a plain http build logs URL for a public host' do
      expect { service(https_api).send(:start_log_streaming, double(id: 'snap-1'), on_logs: proc {}) }
        .to raise_error(Daytona::Sdk::Error, described_class::REFUSED_BUILD_LOGS_URL_MESSAGE)
      expect(Daytona::Util).not_to have_received(:stream_async)
    end

    it 'accepts it when the API URL is plain http' do
      service('http://api.internal').send(:start_log_streaming, double(id: 'snap-1'), on_logs: proc {})

      expect(Daytona::Util).to have_received(:stream_async) do |uri:, **|
        expect(uri.to_s).to eq('http://192.0.2.1/logs?follow=true')
      end
    end
  end

  describe 'build log stream' do
    it 'does not follow a redirect' do
      stub = stub_request(:get, 'https://logs.example.com/build?follow=true')
             .to_return(status: 302, headers: { 'Location' => 'https://elsewhere.example.com/elsewhere' })
      elsewhere = stub_request(:get, 'https://elsewhere.example.com/elsewhere')

      Daytona::Util.stream_async(uri: URI('https://logs.example.com/build?follow=true'),
                                 headers: { 'Authorization' => 'Bearer key' }, on_chunk: ->(_chunk) {}).join

      expect(stub).to have_been_requested.once
      expect(elsewhere).not_to have_been_requested
    end
  end

  describe 'toolbox URL' do
    let(:sandbox_api) { instance_double(DaytonaApiClient::SandboxApi) }
    let(:manager) { instance_double(Daytona::EventSubscriptionManager) }

    def sandbox_with(toolbox_proxy_url, api_url: https_api)
      allow(sandbox_api).to receive(:get_sandbox_signing_key).and_return('signing-key')
      Daytona::Sandbox.new(sandbox_dto: build_sandbox_dto(toolbox_proxy_url:),
                           config: build_config(api_url:), sandbox_api:, subscription_manager: manager)
    end

    def expect_refused(&)
      expect(&).to raise_error(Daytona::Sdk::Error) { |error|
        expect(error.message).to include(described_class::REFUSED_TOOLBOX_URL_MESSAGE)
        expect(error.message).not_to include('192.0.2.1')
        expect(error.message).not_to include('test-api-key')
      }
    end

    it 'refuses a plain http toolbox URL for a public host before any request' do
      sandbox = sandbox_with(public_http)

      # The handle and its metadata stay usable.
      expect(sandbox.id).to eq('sandbox-123')
      expect_refused { sandbox.fs.list_files('/') }
      expect_refused { sandbox.process.get_session('session') }
      expect_refused { sandbox.download_url('/file.txt') }
      expect(WebMock).not_to have_requested(:any, /192\.0\.2\.1/)
    end

    it 'keeps the handle usable and refuses calls for a toolbox URL the URI parser cannot read' do
      sandbox = sandbox_with('https://proxy.example/tool box')

      expect(sandbox.id).to eq('sandbox-123')
      expect_refused { sandbox.fs.list_files('/') }
      expect_refused { sandbox.download_url('/file.txt') }
      expect { sandbox.send(:process_response, build_sandbox_dto(toolbox_proxy_url: 'https://proxy.example/a|b')) }
        .not_to raise_error
      expect_refused { sandbox.fs.list_files('/') }
    end

    it 'refuses node toolbox calls too' do
      nodes = 2.times.map do |rank|
        DaytonaApiClient::SandboxNode.new(id: rank.zero? ? 'sandbox-123' : "worker-#{rank}", rank:,
                                          cpu: 1, gpu: 0, memory: 1, disk: 1, state: 'started', incarnation: 1)
      end
      dto = build_sandbox_dto(gpu: 0, node_count: 2, topology_generation: 1, nodes:, toolbox_proxy_url: public_http)
      sandbox = Daytona::Sandbox.new(sandbox_dto: dto, config: build_config(api_url: https_api), sandbox_api:,
                                     subscription_manager: manager)

      expect_refused { sandbox.nodes[1].fs.list_files('/') }
    end

    it 'sends toolbox calls to a loopback http URL with the credential' do
      stub = stub_request(:get, %r{\Ahttp://127\.0\.0\.1:4000/toolbox/sandbox-123/files})
             .with(headers: { 'Authorization' => 'Bearer test-api-key' })
             .to_return(status: 200, body: '[]', headers: { 'Content-Type' => 'application/json' })

      expect(sandbox_with('http://127.0.0.1:4000/toolbox').fs.list_files('/')).to eq([])
      expect(stub).to have_been_requested.once
    end

    it 'accepts https and, under an http API URL, any http toolbox URL' do
      expect(sandbox_with('https://proxy.example/toolbox').download_url('/f')).to start_with('https://proxy.example/')
      expect(sandbox_with(public_http, api_url: 'http://api.internal/api').download_url('/f'))
        .to start_with(public_http)
    end

    it 'refuses a toolbox URL the API changes to plain http on refresh' do
      stub = stub_request(:get, %r{\Ahttps://proxy\.example/toolbox/sandbox-123/files})
             .to_return(status: 200, body: '[]', headers: { 'Content-Type' => 'application/json' })
      sandbox = sandbox_with('https://proxy.example/toolbox')
      sandbox.fs.list_files('/')

      sandbox.send(:process_response, build_sandbox_dto(toolbox_proxy_url: public_http))

      expect_refused { sandbox.fs.list_files('/') }
      expect(stub).to have_been_requested.once
    end

    it 'does not follow a redirect from the toolbox' do
      stub = stub_request(:get, %r{\Ahttps://proxy\.example/toolbox/sandbox-123/files})
             .to_return(status: 302, headers: { 'Location' => 'https://elsewhere.example.com/elsewhere' })
      elsewhere = stub_request(:any, /elsewhere\.example\.com/)

      expect { sandbox_with('https://proxy.example/toolbox').fs.list_files('/') }.to raise_error(Daytona::Sdk::Error)
      expect(stub).to have_been_requested.once
      expect(elsewhere).not_to have_been_requested
    end
  end

  describe 'generated clients' do
    [
      [DaytonaApiClient::ApiClient, DaytonaApiClient::Configuration],
      [DaytonaToolboxApiClient::ApiClient, DaytonaToolboxApiClient::Configuration],
      [DaytonaAnalyticsApiClient::ApiClient, DaytonaAnalyticsApiClient::Configuration]
    ].each do |client_class, config_class|
      it "#{client_class} follows no redirect by default and honours follow_location: false" do
        client = client_class.new(config_class.new.tap { |c| c.host = 'api.example.com' })

        expect(client.build_request(:get, '/x').options[:followlocation]).to be(false)
        expect(client.build_request(:get, '/x', follow_location: false).options[:followlocation]).to be(false)
        expect(client.build_request(:get, '/x', follow_location: true).options[:followlocation]).to be(true)
      end
    end
  end
end
