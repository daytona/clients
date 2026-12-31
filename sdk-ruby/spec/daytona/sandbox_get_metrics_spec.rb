# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

# frozen_string_literal: true

# Exercises get_metrics through the generated analytics client's HTTP transport.
RSpec.describe Daytona::Sandbox do
  let(:api) do
    cfg = DaytonaApiClient::Configuration.new
    cfg.scheme = 'https'
    cfg.host = 'api.example.com'
    cfg.access_token_getter = proc { 'test-key' }
    DaytonaApiClient::SandboxApi.new(DaytonaApiClient::ApiClient.new(cfg))
  end
  let(:manager) { instance_double(Daytona::EventSubscriptionManager, subscribe: 'sub', refresh: true) }
  let(:sandbox) do
    described_class.new(
      sandbox_dto: build_sandbox_dto(toolbox_proxy_url: 'https://proxy.example.com/toolbox'),
      config: build_config,
      sandbox_api: api,
      subscription_manager: manager,
      analytics_api_url_provider: -> { 'https://analytics.example.com' }
    )
  end
  let(:metrics_url) do
    %r{\Ahttps://analytics\.example\.com/organization/org-1/sandbox/#{sandbox.id}/telemetry/metrics\?}
  end

  describe '#get_metrics' do
    [
      [404, 'Sandbox not found', {}, Daytona::Sdk::NotFoundError],
      [429, 'Daytona API rate limit exceeded', { 'Retry-After' => '10' }, Daytona::Sdk::RateLimitError],
      [401, 'Unauthorized', {}, Daytona::Sdk::AuthenticationError]
    ].each do |status, message, headers, error_class|
      it "maps an Analytics API #{status} to #{error_class}" do
        stub = stub_request(:get, metrics_url)
               .with(headers: { 'Authorization' => 'Bearer test-key' })
               .to_return(status:, body: { message: }.to_json,
                          headers: { 'Content-Type' => 'application/json' }.merge(headers))

        expect { sandbox.get_metrics }.to raise_error(error_class) { |error|
          expect(error.status_code).to eq(status)
          expect(error.message).to eq("Failed to get sandbox metrics: #{message}")
          headers.each { |key, value| expect(error.headers[key]).to eq(value) }
        }
        expect(stub).to have_been_requested.once
      end
    end

    context 'with a plain http analytics API URL' do
      let(:sandbox_under) do
        lambda do |api_url|
          described_class.new(
            sandbox_dto: build_sandbox_dto(toolbox_proxy_url: 'https://proxy.example.com/toolbox'),
            config: build_config(api_url:),
            sandbox_api: api,
            subscription_manager: manager,
            analytics_api_url_provider: -> { 'http://192.0.2.1/analytics' }
          )
        end
      end
      let(:plain_metrics_url) { %r{\Ahttp://192\.0\.2\.1/analytics/organization/org-1/sandbox/[^/]+/telemetry/metrics\?} }

      it 'refuses it before any request, naming neither the URL nor the credential' do
        stub = stub_request(:get, plain_metrics_url).to_return(status: 200, body: '[]')

        expect { sandbox_under.call('https://api.example.com').get_metrics }
          .to raise_error(Daytona::Sdk::Error) { |error|
            expect(error.message).to include(Daytona::ApiSuppliedUrl::REFUSED_ANALYTICS_URL_MESSAGE)
            expect(error.message).not_to include('192.0.2.1')
            expect(error.message).not_to include('test-key')
          }
        expect(stub).not_to have_been_requested
      end

      it 'uses it when the client API URL is plain http' do
        stub = stub_request(:get, plain_metrics_url)
               .with(headers: { 'Authorization' => 'Bearer test-key' })
               .to_return(status: 200, body: '[]', headers: { 'Content-Type' => 'application/json' })

        expect(sandbox_under.call('http://api.internal').get_metrics).to eq([])
        expect(stub).to have_been_requested.once
      end
    end

    context 'without an Analytics API' do
      let(:sandbox) do
        described_class.new(
          sandbox_dto: build_sandbox_dto(toolbox_proxy_url: 'https://proxy.example.com/toolbox'),
          config: build_config,
          sandbox_api: api,
          subscription_manager: manager,
          analytics_api_url_provider: -> { '' }
        )
      end

      it 'maps a control-plane error to the Sdk error for its status' do
        stub = stub_request(:get, %r{\Ahttps://api\.example\.com/sandbox/#{sandbox.id}/telemetry/metrics\?})
               .to_return(status: 404, body: '{"message":"Sandbox not found"}',
                          headers: { 'Content-Type' => 'application/json' })

        expect { sandbox.get_metrics }.to raise_error(Daytona::Sdk::NotFoundError) { |error|
          expect(error.status_code).to eq(404)
          expect(error.message).to eq('Failed to get sandbox metrics: Sandbox not found')
        }
        expect(stub).to have_been_requested.once
      end
    end
  end
end
