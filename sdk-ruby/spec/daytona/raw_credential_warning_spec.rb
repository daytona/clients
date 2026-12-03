# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

# frozen_string_literal: true

RSpec.describe 'Raw credential environment warnings' do
  let(:client) { Daytona::Daytona.new(build_config) }
  let(:sandbox) { client.get('sandbox-123') }
  let(:api_url) { 'https://api.example.com/sandbox' }
  let(:toolbox_url) { 'https://proxy.example.com/sandbox-123' }
  let(:json_headers) { { 'Content-Type' => 'application/json' } }
  let(:warning) do
    'A sandbox environment variable may contain a raw API key, token, password, or other secret. ' \
      'Raw environment values are readable by sandbox code and may be persisted. ' \
      'Prefer a Daytona Secret with an allowed host for supported HTTPS-header authentication; ' \
      'otherwise keep credentials outside the sandbox or use short-lived, scoped credentials. ' \
      'https://www.daytona.io/docs/en/secrets/'
  end
  let(:anthropic_prefix) { ['sk', 'ant', ''].join('-') }
  let(:router_prefix) { ['sk', 'or', 'v1', ''].join('-') }
  let(:raw_value) { " #{anthropic_prefix}synthetic-value \n".freeze }

  before do
    body = build_sandbox_dto.to_hash.to_json
    stub_request(:post, api_url).to_return(body: body, headers: json_headers)
    stub_request(:get, "#{api_url}/sandbox-123").to_return(body: body, headers: json_headers)
  end

  after { client.close }

  describe 'credential names' do
    %w[ANTHROPIC_API_KEY ANTHROPIC_AUTH_TOKEN CLAUDE_CODE_OAUTH_TOKEN OPENROUTER_API_KEY
       OTHER_ANTHROPIC_API_KEY NOT_ANTHROPIC_API_KEY OPENAI_API_KEY ACME_API_KEY GITHUB_TOKEN
       AWS_SECRET_ACCESS_KEY AWS_SESSION_TOKEN DATABASE_PASSWORD DATABASE_PASS DB_PWD CLIENT_SECRET
       JWT_SIGNING_KEY ENCRYPTION_KEY SESSION_COOKIE CREDENTIALS API_KEY_PRIMARY SECRET_VALUE
       myApiKey myClientSecret AUTH AUTHORIZATION SSHKEY].each do |name|
      [name, name.downcase].each do |spelling|
        it "warns for a nonempty credential under #{spelling}" do
          env = { spelling => ' opaque-synthetic-value ' }.freeze

          expect do
            expect(client.create(Daytona::CreateSandboxFromSnapshotParams.new(env_vars: env)).id).to eq('sandbox-123')
          end.to output("#{warning}\n").to_stderr.and output('').to_stdout

          expect(WebMock).to have_requested(:post, api_url).with(body: hash_including('env' => env)).once
        end
      end
    end

    it 'does not exempt JWT-shaped credentials under credential names' do
      value = [['ey', 'J', 'a' * 5].join, 'b' * 8, 'c' * 8].join('.')
      params = Daytona::CreateSandboxFromSnapshotParams.new(env_vars: { 'CLAUDE_CODE_OAUTH_TOKEN' => value })

      expect { client.create(params) }.to output("#{warning}\n").to_stderr
    end
  end

  describe 'prefixes under custom names' do
    %i[anthropic_prefix router_prefix].each do |prefix|
      it "warns for #{prefix} without revealing the caller name or value" do
        env = { "custom-#{anthropic_prefix}synthetic-name" => " #{public_send(prefix)}synthetic-value " }.freeze
        params = Daytona::CreateSandboxFromSnapshotParams.new(env_vars: env)

        expect { client.create(params) }.to output("#{warning}\n").to_stderr

        expect(WebMock).to have_requested(:post, api_url).with(body: hash_including('env' => env)).once
        expect(params.env_vars).to equal(env)
      end
    end
  end

  describe 'recognizable values under unrelated or misleading names' do
    it 'recognizes opaque token families without changing submitted values' do
      prefixes = %w[sk- ghp_ gho_ ghu_ ghs_ ghr_ github_pat_ glpat- npm_ sk_live_ sk_test_ rk_live_
                    rk_test_ xoxb- xoxp- xoxa- xoxr- xoxs- xapp- AIza ya29.]
      prefixes.each_with_index do |prefix, index|
        aggregate_failures(prefix) do
          env = { "CUSTOM_#{index}" => " #{prefix}#{'a' * 20} \n".freeze }.freeze
          params = Daytona::CreateSandboxFromSnapshotParams.new(env_vars: env)

          expect { client.create(params) }.to output("#{warning}\n").to_stderr.and output('').to_stdout
          expect(WebMock).to have_requested(:post, api_url).with(body: hash_including('env' => env)).once
          expect(params.env_vars).to equal(env)
        end
      end
    end

    it 'recognizes cloud identifiers, Daytona credentials, JWTs, and private-key frames' do
      private_labels = ['PRIVATE KEY', 'RSA PRIVATE KEY', 'EC PRIVATE KEY', 'DSA PRIVATE KEY',
                        'OPENSSH PRIVATE KEY', 'ENCRYPTED PRIVATE KEY', 'PGP PRIVATE KEY BLOCK']
      values = [
        ['AWS access identifier', 'CUSTOM', ['AKIA', 'A' * 16].join],
        ['AWS session identifier', 'CUSTOM', ['ASIA', 'B' * 16].join],
        ['JWT', 'CUSTOM', [['ey', 'J', 'a' * 5].join, 'b' * 8, 'c' * 8].join('.')],
        ['metadata override', 'TOKEN_FILE', ['ghp', '_', 'a' * 20].join],
        ['public-name override', 'SSH_PUBLIC_KEY', ['sk', '-', 'a' * 20].join]
      ]
      %w[dtn dtno dtnv].each do |prefix|
        [32, 64].each { |length| values << ["#{prefix} #{length}", 'CUSTOM', [prefix, '_', 'a' * length].join] }
      end
      values << ['Daytona identity token', 'CUSTOM', ['dtni', '_', 'a' * 43].join]
      private_labels.each do |label|
        pem = ["-----BEGIN #{label}-----", 'synthetic-body', "-----END #{label}-----"].join("\n")
        values << [label, 'CUSTOM', pem]
      end
      values << ['structured private key', 'PUBLIC_KEY', { private_key: values.last.last }.to_json]

      values.each do |label, name, value|
        aggregate_failures(label) do
          env = { name => value.freeze }.freeze
          params = Daytona::CreateSandboxFromSnapshotParams.new(env_vars: env)

          expect { client.create(params) }.to output("#{warning}\n").to_stderr.and output('').to_stdout
          expect(WebMock).to have_requested(:post, api_url).with(body: hash_including('env' => env)).once
          expect(params.env_vars).to equal(env)
        end
      end
    end
  end

  describe 'credential-bearing URLs' do
    it 'classifies userinfo and query credentials lexically without scanning fragments or embedded URLs' do
      cases = [
        ['PostgreSQL password', 'CUSTOM', 'postgresql://user:opaque-password@db.example/database', true],
        ['MySQL password', 'CUSTOM', 'mysql://user:opaque-password@db.example/database', true],
        ['Redis password', 'CUSTOM', 'redis://user:opaque-password@db.example:6379/0', true],
        ['HTTPS password', 'CUSTOM', 'https://user:opaque-password@example.com', true],
        ['token username', 'CUSTOM', 'https://opaque-token@example.com', true],
        ['last userinfo delimiter', 'CUSTOM', 'https://user:opaque@password@example.com', true],
        ['mixed-case scheme', 'CUSTOM', 'PoStGrEsQl://user:opaque-password@db.example/database', true],
        ['API key query', 'CUSTOM', 'https://example.com/?api_key=opaque-value', true],
        ['key query', 'CUSTOM', 'https://example.com/?KEY=opaque-value', true],
        ['token query', 'CUSTOM', 'https://example.com/?access_token=opaque-value', true],
        ['password query', 'CUSTOM', 'https://example.com/?password=opaque-value', true],
        ['signature query', 'CUSTOM', 'https://example.com/?x-signature=opaque-value', true],
        ['short signature query', 'CUSTOM', 'https://example.com/?sig=opaque-value', true],
        ['malformed credential escape', 'CUSTOM', 'https://example.com/?token=%broken', true],
        ['recognizable query value', 'CUSTOM', "https://example.com/?file=#{['ghp', '_', 'a' * 20].join}", true],
        ['ordinary URL under sensitive name', 'DATABASE_PASSWORD', 'https://example.com/path', false],
        ['numeric port', 'API_KEY', 'redis://db.example:6379/0', false],
        ['ordinary query', 'API_KEY', 'https://example.com/?page=2&mode=ordinary', false],
        ['empty password', 'CUSTOM', 'https://user:@example.com', false],
        ['empty userinfo', 'CUSTOM', 'https://@example.com', false],
        ['dummy password', 'CUSTOM', 'https://user:DuMmY@example.com', false],
        ['Secret password', 'CUSTOM', 'postgresql://user:dtn_secret_placeholder@db.example/database', false],
        ['Secret query', 'CUSTOM', 'https://example.com/?token=dtns_placeholder', false],
        ['reference query', 'CUSTOM', 'https://example.com/?api_key=rlps_placeholder', false],
        ['dummy query', 'CUSTOM', 'https://example.com/?token=YOUR_API_KEY', false],
        ['empty query', 'CUSTOM', 'https://example.com/?password=', false],
        ['metadata query', 'CUSTOM', 'https://example.com/?token_ttl=60&api_key_id=ordinary', false],
        ['public query', 'CUSTOM', 'https://example.com/?public_key=ordinary', false],
        ['fragment', 'CUSTOM', 'https://example.com/#?token=opaque-value', false],
        ['embedded URL', 'CUSTOM', 'https://example.com/?next=https://other.example/?token=opaque-value', false],
        ['malformed ordinary escape', 'API_KEY', 'https://example.com/?page=%broken', false]
      ]
      cases.each do |label, name, value, suspicious|
        aggregate_failures(label) do
          env = { name => value.freeze }.freeze
          params = Daytona::CreateSandboxFromSnapshotParams.new(env_vars: env)

          expect do
            client.create(params)
          end.to output(suspicious ? "#{warning}\n" : '').to_stderr.and output('').to_stdout
          expect(WebMock).to have_requested(:post, api_url).with(body: hash_including('env' => env)).once
          expect(params.env_vars).to equal(env)
        end
      end
    end
  end

  describe 'noncredential values' do
    ['', " \t\n", 'test', 'DuMmY', 'PLACEHOLDER', 'your-api-key', 'YOUR_API_KEY', 'ChangeMe',
     'http://example.com/token', 'https://example.com/token', 'HTTP://example.com/key', 'HtTp://example.com/key',
     'HTTPS://example.com/key', 'HtTpS://example.com/key', '/tmp/token', './token', '../token', '~/token',
     'C:/tokens/key', 'z:\\tokens\\key', '\\\\server\\share\\token', '\\token', '.\\token', '..\\token', '~\\token',
     'dtn_secret_', ' dtn_secret_synthetic-placeholder ',
     ' dtns_synthetic-placeholder ', ' rlps_synthetic-placeholder '].each do |value|
      it "does not warn for #{value.inspect} under a credential name" do
        env = { 'ANTHROPIC_AUTH_TOKEN' => value }.freeze
        params = Daytona::CreateSandboxFromSnapshotParams.new(env_vars: env)

        expect { client.create(params) }.to output('').to_stderr

        expect(WebMock).to have_requested(:post, api_url).with(body: hash_including('env' => env)).once
        expect(params.env_vars).to equal(env)
      end
    end

    it 'leaves ordinary environment values and prefix-only custom values alone' do
      env = {
        'APP_MODE' => 'production',
        'ANTHROPIC_MODEL' => 'ordinary',
        'ANTHROPIC_API_KEY_FILE' => '/tmp/token',
        'CUSTOM_ONE' => anthropic_prefix,
        'CUSTOM_TWO' => router_prefix,
        'CUSTOM_THREE' => "before-#{anthropic_prefix}synthetic-value"
      }.freeze

      expect { client.create(Daytona::CreateSandboxFromSnapshotParams.new(env_vars: env)) }.to output('').to_stderr
      expect(WebMock).to have_requested(:post, api_url).with(body: hash_including('env' => env)).once
    end

    it 'leaves unrelated names, metadata, public material, and incomplete formats alone' do
      names = %w[LOG_LEVEL MONKEY KEYBOARD_LAYOUT TOKENIZERS_PARALLELISM MAX_TOKENS TOKEN_COUNT TOKEN_TTL
                 SECRET_NAME API_KEY_ENABLED CLIENT_ID PUBLIC_KEY SSH_PUBLIC_KEY STRIPE_PUBLISHABLE_KEY
                 GOOGLE_APPLICATION_CREDENTIALS_FILE TOKEN_TYPE AUTH_METHOD AUTH_SCHEME TOKEN_PATH TOKEN_FILENAME
                 TOKEN_DIR TOKEN_DIRECTORY TOKEN_URL TOKEN_URI TOKEN_ENDPOINT TOKEN_HOST TOKEN_DOMAIN TOKEN_PORT
                 TOKEN_LENGTH TOKEN_SIZE TOKEN_LIMIT TOKEN_DISABLED TOKEN_REQUIRED TOKEN_PRESENT TOKEN_EXISTS
                 TOKEN_FORMAT TOKEN_ALGORITHM TOKEN_VERSION TOKEN_EXPIRY TOKEN_EXPIRES TOKEN_DURATION TOKEN_TIMEOUT
                 TOKEN_PREFIX TOKEN_SUFFIX TOKEN_REF TOKEN_REFERENCE TOKEN_ARN TOKEN_POLICY COOKIE_SECURE
                 COOKIE_HTTPONLY COOKIE_SAMESITE SSH-PUBLIC-KEY PUBLISHABLEKEY]
      cases = names.map { |name| [name, 'ordinary-value'] }
      ['PUBLIC KEY', 'CERTIFICATE'].each do |label|
        cases << ['CUSTOM', ["-----BEGIN #{label}-----", 'synthetic-body', "-----END #{label}-----"].join("\n")]
      end
      private_label = 'PRIVATE KEY'
      rsa_label = 'RSA PRIVATE KEY'
      ec_label = 'EC PRIVATE KEY'
      empty_frame = ["-----BEGIN #{private_label}-----", ' ', "-----END #{private_label}-----"].join("\n")
      mismatched_frame = ["-----BEGIN #{rsa_label}-----", 'body', "-----END #{ec_label}-----"].join("\n")
      cases.push(
        ['CUSTOM', ['sk', '-', 'a' * 19].join],
        ['CUSTOM', ['GHP', '_', 'a' * 20].join],
        ['CUSTOM', ['pk', '_live_', 'a' * 20].join],
        ['CUSTOM', ['AKIA', 'A' * 15].join],
        ['CUSTOM', ['dtn', '_', 'a' * 31].join],
        ['CUSTOM', [['ey', 'J', 'a' * 5].join, 'b' * 8, 'c' * 7].join('.')],
        ['CUSTOM', ['-----BEGIN ', 'PRIVATE KEY', '-----'].join],
        ['CUSTOM', empty_frame],
        ['CUSTOM', mismatched_frame]
      )
      cases.each do |name, value|
        aggregate_failures(name) do
          env = { name => value.freeze }.freeze
          params = Daytona::CreateSandboxFromSnapshotParams.new(env_vars: env)

          expect { client.create(params) }.to output('').to_stderr.and output('').to_stdout
          expect(WebMock).to have_requested(:post, api_url).with(body: hash_including('env' => env)).once
          expect(params.env_vars).to equal(env)
        end
      end
    end

    [nil, {}].each do |env|
      it "does not warn for #{env.inspect} environment input" do
        expect { client.create(Daytona::CreateSandboxFromSnapshotParams.new(env_vars: env)) }.to output('').to_stderr
      end
    end
  end

  it 'preserves bounded stress inputs and detects a valid PEM after an empty frame' do
    label = 'PRIVATE KEY'
    opening = ['-----BEGIN ', label, '-----'].join
    closing = ['-----END ', label, '-----'].join
    mismatched_closing = ['-----END ', 'RSA PRIVATE KEY', '-----'].join
    cases = [
      ['ordinary parameters', "https://example.com/?#{'field=ordinary&' * 2000}last=ordinary", false],
      ['bare flags', "https://example.com/?#{'flag&' * 6000}last=ordinary", false],
      ['mismatched private-key frames', ["#{opening}\n" * 1000, mismatched_closing].join, false],
      ['empty then valid frame', [opening, " \t\n", closing, opening, 'synthetic-body', closing].join("\n"), true]
    ]
    cases.each do |description, value, suspicious|
      aggregate_failures(description) do
        env = { 'CUSTOM' => value.freeze }.freeze
        params = Daytona::CreateSandboxFromSnapshotParams.new(env_vars: env)

        expect { client.create(params) }.to output(suspicious ? "#{warning}\n" : '').to_stderr.and output('').to_stdout
        expect(WebMock).to have_requested(:post, api_url).with(body: hash_including('env' => env)).once
        expect(params.env_vars).to equal(env)
      end
    end
  end

  it 'warns once per create even with same-name Secret attachments, without caching warnings' do
    env = { 'ANTHROPIC_API_KEY' => raw_value, 'CUSTOM' => "#{router_prefix}synthetic-value" }.freeze
    params = Daytona::CreateSandboxFromSnapshotParams.new(env_vars: env,
                                                          secrets: { 'ANTHROPIC_API_KEY' => 'provider-secret' })

    expect do
      2.times { expect(client.create(params).id).to eq('sandbox-123') }
    end.to output("#{warning}\n" * 2).to_stderr

    expect(WebMock).to have_requested(:post, api_url).with(
      body: hash_including('env' => env, 'secrets' => [{ 'ANTHROPIC_API_KEY' => 'provider-secret' }])
    ).twice
    expect(params.env_vars).to equal(env)
  end

  it 'warns for image creation without changing its environment or build request' do
    env = { 'OPENROUTER_API_KEY' => 'opaque-synthetic-value' }.freeze
    params = Daytona::CreateSandboxFromImageParams.new(image: 'ruby:3.4', env_vars: env)

    expect { client.create(params) }.to output("#{warning}\n").to_stderr

    expect(WebMock).to have_requested(:post, api_url).with(
      body: hash_including('env' => env, 'buildInfo' => { 'dockerfileContent' => "FROM ruby:3.4\n" })
    ).once
  end

  it 'validates create options before warning or submitting a request' do
    params = Daytona::CreateSandboxFromSnapshotParams.new(env_vars: { 'ANTHROPIC_API_KEY' => raw_value },
                                                          queue_timeout: 0)

    expect do
      expect { client.create(params) }.to raise_error(Daytona::Sdk::Error, 'queue_timeout must be a positive integer')
    end.to output('').to_stderr
    expect(WebMock).not_to have_requested(:post, api_url)
  end

  it 'warns once for environment updates and preserves set, unset, and the successful return' do
    env = { 'ANTHROPIC_API_KEY' => raw_value, 'OPENROUTER_API_KEY' => 'opaque-synthetic-value' }.freeze
    request = stub_request(:post, "#{toolbox_url}/env").with(
      body: { 'set' => env, 'unset' => ['OLD_VAR'] }
    ).to_return(body: '{"message":"Environment updated successfully"}', headers: json_headers)

    expect { expect(sandbox.update_env(env: env, unset: ['OLD_VAR'])).to be_nil }.to output("#{warning}\n").to_stderr
    expect(request).to have_been_requested.once
    expect(env['ANTHROPIC_API_KEY']).to eq(raw_value)
  end

  { exec: 'execute', code_run: 'code-run' }.each do |operation, endpoint|
    it "warns once for structured #{operation} environment and preserves its request and result" do
      env = { 'CUSTOM' => raw_value, 'OPENROUTER_API_KEY' => 'opaque-synthetic-value' }.freeze
      body = if operation == :exec
               { command: 'echo ok', cwd: '/workspace', envs: env, timeout: 5 }
             else
               { code: 'print("ok")', language: 'python', argv: ['arg'], envs: env, timeout: 5 }
             end
      request = stub_request(:post, "#{toolbox_url}/process/#{endpoint}").with(body: body).to_return(
        body: '{"exitCode":0,"result":"ok"}', headers: json_headers
      )

      expect do
        result = if operation == :exec
                   sandbox.process.exec(command: 'echo ok', cwd: '/workspace', env: env, timeout: 5)
                 else
                   params = Daytona::CodeRunParams.new(argv: ['arg'], env: env)
                   sandbox.process.code_run(code: 'print("ok")', params: params, timeout: 5)
                 end
        expect(result).to have_attributes(exit_code: 0, result: 'ok')
      end.to output("#{warning}\n").to_stderr
      expect(request).to have_been_requested.once
      expect(env['CUSTOM']).to eq(raw_value)
    end
  end

  it 'rejects invalid command input before warning' do
    process = sandbox.process

    expect do
      expect { process.exec(command: nil, env: { 'ANTHROPIC_API_KEY' => raw_value }) }
        .to raise_error(ArgumentError, 'command cannot be nil')
    end.to output('').to_stderr
    expect(WebMock).not_to have_requested(:post, "#{toolbox_url}/process/execute")
  end

  it 'does not scan command source or treat unset names as raw environment values' do
    command = "echo #{anthropic_prefix}synthetic-value"
    stub_request(:post, "#{toolbox_url}/process/execute").to_return(
      body: '{"exitCode":0,"result":"ok"}', headers: json_headers
    )
    stub_request(:post, "#{toolbox_url}/env").with(body: { unset: ['ANTHROPIC_API_KEY'] }.to_json).to_return(
      body: '{}', headers: json_headers
    )

    expect do
      expect(sandbox.process.exec(command: command).result).to eq('ok')
      sandbox.update_env(unset: ['ANTHROPIC_API_KEY'])
    end.to output('').to_stderr
  end

  it 'warns once for PTY environment without changing the encoded map or the connected handle' do
    env = { 'CUSTOM' => raw_value, 'ANTHROPIC_AUTH_TOKEN' => 'opaque-synthetic-value' }.freeze
    preview = {
      sandboxId: 'sandbox-123',
      url: 'https://preview.example.com/base',
      token: 'synthetic-preview-token'
    }
    stub_request(:get, %r{#{api_url}/sandbox-123/ports/\d+/preview-url$}).to_return(
      body: preview.to_json, headers: json_headers
    )
    socket = double('PtySocket', on: nil, open?: true, close: nil)
    allow(socket).to receive(:on).with(:message) do |&callback|
      callback.call(double(type: :text, data: '{"type":"control","status":"connected"}'))
    end
    allow(Daytona::Common::WebSocketDialer).to receive(:connect).and_return(socket)
    handle = nil

    expect do
      handle = sandbox.process.create_pty_session(id: 'pty-warning', cwd: '/workspace', envs: env)
    end.to output("#{warning}\n").to_stderr

    expect(handle).to be_a(Daytona::PtyHandle)
    expect(handle).to be_connected
    expect(Daytona::Common::WebSocketDialer).to have_received(:connect) do |url, headers:|
      uri = URI(url)
      expect(uri.scheme).to eq('wss')
      expect(uri.host).to eq('preview.example.com')
      expect(uri.path).to eq('/process/pty/create-connect')
      expect(URI.decode_www_form(uri.query).to_h).to eq(
        'id' => 'pty-warning', 'cols' => '80', 'rows' => '24', 'cwd' => '/workspace'
      )
      protocols = headers.fetch('Sec-WebSocket-Protocol').split(', ')
      encoded = protocols.find { |value| value.start_with?('X-Daytona-Pty-Envs~') }
      expect(JSON.parse(Base64.urlsafe_decode64(encoded.split('~', 2).last))).to eq(env)
    end
    expect(env['CUSTOM']).to eq(raw_value)
  ensure
    handle&.disconnect
  end
end
