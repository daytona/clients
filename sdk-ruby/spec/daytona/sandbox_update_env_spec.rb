# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

# frozen_string_literal: true

# Exercises update_env through the generated toolbox client's HTTP transport, not a mocked ServerApi.
RSpec.describe Daytona::Sandbox do
  let(:api) do
    cfg = DaytonaApiClient::Configuration.new
    cfg.scheme = 'https'
    cfg.host = 'api.example.com'
    DaytonaApiClient::SandboxApi.new(DaytonaApiClient::ApiClient.new(cfg))
  end
  let(:manager) { instance_double(Daytona::EventSubscriptionManager, subscribe: 'sub', refresh: true) }
  let(:sandbox) do
    described_class.new(
      sandbox_dto: build_sandbox_dto(toolbox_proxy_url: 'https://proxy.example.com/toolbox'),
      config: build_config,
      sandbox_api: api,
      subscription_manager: manager
    )
  end
  let(:env_url) { "https://proxy.example.com/toolbox/#{sandbox.id}/env" }

  describe '#update_env' do
    it 'sends the set and unset values as a JSON body' do
      stub = stub_request(:post, env_url).with(
        headers: { 'Content-Type' => 'application/json' },
        body: { 'set' => { 'FOO' => 'bar' }, 'unset' => ['OLD_VAR'] }
      ).to_return(body: '{"message":"Environment updated successfully"}',
                  headers: { 'Content-Type' => 'application/json' })

      expect(sandbox.update_env(env: { 'FOO' => 'bar' }, unset: ['OLD_VAR'])).to be_nil
      expect(stub).to have_been_requested.once
    end

    it 'wraps HTTP errors in Sdk::Error' do
      stub_request(:post, env_url).to_return(
        status: 400,
        body: '{"message":"invalid request body","code":"INVALID_REQUEST_BODY"}',
        headers: { 'Content-Type' => 'application/json' }
      )

      expect { sandbox.update_env(env: { 'FOO' => 'bar' }) }
        .to raise_error(Daytona::Sdk::Error, /Failed to update environment/)
    end
  end
end
