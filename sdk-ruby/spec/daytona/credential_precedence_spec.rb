# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

# frozen_string_literal: true

# Credential precedence: a credential set in code or in the process environment wins over
# .env / .env.local. Each case writes real dotenv files and sends one request through the
# generated client's HTTP transport, then checks the headers it carried.
RSpec.describe 'credential precedence', :real_dotenv do
  file_key = 'file-api-key'
  file_jwt = 'file-jwt'
  file_org = 'file-org'
  caller_key = 'caller-api-key'
  caller_jwt = 'caller-jwt'
  caller_org = 'caller-org'

  let(:api_url) { 'https://api.test.example' }
  let(:requests) { [] }

  around do |example|
    Dir.mktmpdir do |dir|
      Dir.chdir(dir) { example.run }
    end
  end

  before do
    ENV['DAYTONA_API_URL'] = api_url
    stub_request(:get, "#{api_url}/volumes").to_return do |request|
      requests << request.headers
      { body: '[]', headers: { 'Content-Type' => 'application/json' } }
    end
  end

  def write_dotenv(name, **values)
    File.write(name, values.map { |key, value| "DAYTONA_#{key.to_s.upcase}=#{value}\n" }.join)
  end

  # Returns the Authorization and X-Daytona-Organization-ID headers of the one request sent.
  def wire(**config)
    daytona = Daytona::Daytona.new(Daytona::Config.new(**config))
    daytona.volume.list
    daytona.close
    expect(requests.size).to eq(1)
    [requests.first['Authorization'], requests.first['X-Daytona-Organization-Id']]
  end

  %w[.env .env.local].each do |dotenv|
    it "uses a key from #{dotenv} when the caller supplies no credential" do
      write_dotenv(dotenv, api_key: file_key)

      expect(wire).to eq(["Bearer #{file_key}", nil])
    end

    it "lets a process-env JWT win over a key in #{dotenv}" do
      write_dotenv(dotenv, api_key: file_key)
      ENV['DAYTONA_JWT_TOKEN'] = caller_jwt
      ENV['DAYTONA_ORGANIZATION_ID'] = caller_org

      expect(wire).to eq(["Bearer #{caller_jwt}", caller_org])
    end
  end

  it 'uses a JWT and organization ID from the files together when the caller supplies no credential' do
    write_dotenv('.env', jwt_token: file_jwt, organization_id: file_org)

    expect(wire).to eq(["Bearer #{file_jwt}", file_org])
  end

  it 'lets a constructor JWT win over a file key' do
    write_dotenv('.env', api_key: file_key)

    expect(wire(jwt_token: caller_jwt, organization_id: caller_org)).to eq(["Bearer #{caller_jwt}", caller_org])
  end

  it 'lets a process-env key win over a file key' do
    write_dotenv('.env', api_key: file_key)
    ENV['DAYTONA_API_KEY'] = caller_key

    expect(wire).to eq(["Bearer #{caller_key}", nil])
  end

  { 'process env' => {}, 'constructor' => { api_key: caller_key } }.each do |source, config|
    it "does not combine a caller key from the #{source} with a JWT or organization ID from the files" do
      write_dotenv('.env', jwt_token: file_jwt, organization_id: file_org)
      ENV['DAYTONA_API_KEY'] = caller_key if config.empty?

      expect(wire(**config)).to eq(["Bearer #{caller_key}", nil])
      # The organization ID also feeds the event stream; a file's value must not reach it.
      expect(Daytona::Config.new(**config).organization_id).to be_nil
    end
  end

  it 'lets a constructor JWT win over a process-env key' do
    ENV['DAYTONA_API_KEY'] = caller_key

    expect(wire(jwt_token: caller_jwt, organization_id: caller_org)).to eq(["Bearer #{caller_jwt}", caller_org])
  end

  it 'lets a constructor JWT win over a file key that comes with a process-env organization ID' do
    write_dotenv('.env', api_key: file_key, organization_id: file_org)
    ENV['DAYTONA_ORGANIZATION_ID'] = caller_org

    expect(wire(jwt_token: caller_jwt)).to eq(["Bearer #{caller_jwt}", caller_org])
  end

  it "does not take a caller JWT's organization ID from the files" do
    write_dotenv('.env', api_key: file_key, organization_id: file_org)
    ENV['DAYTONA_JWT_TOKEN'] = caller_jwt

    expect { Daytona::Daytona.new(Daytona::Config.new) }
      .to raise_error(Daytona::Sdk::Error, /DAYTONA_ORGANIZATION_ID is required/)
  end

  describe 'empty credential values count as unset' do
    %w[DAYTONA_API_KEY DAYTONA_JWT_TOKEN].each do |name|
      it "lets a file key win over an empty process-env #{name}" do
        write_dotenv('.env', api_key: file_key)
        ENV[name] = ''

        expect(wire).to eq(["Bearer #{file_key}", nil])
      end
    end

    it 'lets a file JWT win over an empty process-env JWT' do
      write_dotenv('.env', jwt_token: file_jwt, organization_id: file_org)
      ENV['DAYTONA_JWT_TOKEN'] = ''

      expect(wire).to eq(["Bearer #{file_jwt}", file_org])
    end

    it 'lets a file key win over an empty constructor key' do
      write_dotenv('.env', api_key: file_key)

      expect(wire(api_key: '')).to eq(["Bearer #{file_key}", nil])
    end

    it 'lets the file organization ID win over an empty process-env one' do
      write_dotenv('.env', jwt_token: file_jwt, organization_id: file_org)
      ENV['DAYTONA_ORGANIZATION_ID'] = ''

      expect(wire).to eq(["Bearer #{file_jwt}", file_org])
    end

    it 'does not let an empty key in .env.local hide the key in .env' do
      write_dotenv('.env', api_key: file_key)
      write_dotenv('.env.local', api_key: '')

      expect(wire).to eq(["Bearer #{file_key}", nil])
    end

    it 'does not let an empty JWT in .env.local hide the JWT in .env' do
      write_dotenv('.env', jwt_token: file_jwt, organization_id: file_org)
      write_dotenv('.env.local', jwt_token: '', organization_id: '')

      expect(wire).to eq(["Bearer #{file_jwt}", file_org])
    end
  end

  describe 'organization header' do
    # A config whose fields were set after construction can hold both credentials; requests
    # then authenticate with the API key, so no organization header belongs on them.
    let(:config) do
      Daytona::Config.new(api_key: caller_key, api_url:).tap do |config|
        config.jwt_token = caller_jwt
        config.organization_id = caller_org
      end
    end
    let(:gang) do
      nodes = 2.times.map do |rank|
        DaytonaApiClient::SandboxNode.new(id: rank.zero? ? 'sandbox-123' : "worker-#{rank}", rank:,
                                          cpu: 1, gpu: 0, memory: 1, disk: 1, state: 'started', incarnation: 1)
      end
      build_sandbox_dto(gpu: 0, node_count: 2, topology_generation: 1, nodes:, toolbox_proxy_url: 'https://proxy.example')
    end
    let(:sandbox) do
      Daytona::Sandbox.new(sandbox_dto: gang, config:, sandbox_api: instance_double(DaytonaApiClient::SandboxApi),
                           subscription_manager: instance_double(Daytona::EventSubscriptionManager))
    end

    it 'is not sent beside an API key on API requests' do
      daytona = Daytona::Daytona.new(config)
      daytona.volume.list
      daytona.close

      expect(requests.first['Authorization']).to eq("Bearer #{caller_key}")
      expect(requests.first).not_to have_key('X-Daytona-Organization-Id')
    end

    it 'is not sent beside an API key on toolbox requests' do
      headers = sandbox.process.toolbox_api.api_client.default_headers

      expect(headers['Authorization']).to eq("Bearer #{caller_key}")
      expect(headers).not_to have_key('X-Daytona-Organization-ID')
    end

    it 'is not sent beside an API key on node toolbox requests' do
      headers = sandbox.nodes[1].process.toolbox_api.api_client.default_headers

      expect(headers['Authorization']).to eq("Bearer #{caller_key}")
      expect(headers).not_to have_key('X-Daytona-Organization-ID')
    end

    context 'when authenticating with a JWT' do
      let(:config) { Daytona::Config.new(jwt_token: caller_jwt, organization_id: caller_org, api_url:) }

      it 'is sent on API requests' do
        expect(wire(jwt_token: caller_jwt, organization_id: caller_org)).to eq(["Bearer #{caller_jwt}", caller_org])
      end

      it 'is sent on toolbox requests' do
        headers = sandbox.process.toolbox_api.api_client.default_headers

        expect(headers['Authorization']).to eq("Bearer #{caller_jwt}")
        expect(headers['X-Daytona-Organization-ID']).to eq(caller_org)
      end

      it 'is sent on node toolbox requests' do
        headers = sandbox.nodes[1].process.toolbox_api.api_client.default_headers

        expect(headers['Authorization']).to eq("Bearer #{caller_jwt}")
        expect(headers['X-Daytona-Organization-ID']).to eq(caller_org)
      end
    end
  end
end
