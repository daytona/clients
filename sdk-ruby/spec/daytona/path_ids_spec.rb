# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

# frozen_string_literal: true

require 'socket'
require 'tmpdir'
require 'websocket'

# Loopback server that records each request target as received on the wire.
# WebSocket upgrades are accepted; a PTY connect gets the `connected` control
# message, a log stream is closed right away. Plain HTTP requests get `body`.
# Errors while serving are kept in `errors` so a test can fail on them.
class PathIdsServer
  attr_reader :port
  attr_reader :errors

  def initialize(body: 'recording')
    @body = body
    @server = TCPServer.new('127.0.0.1', 0)
    @port = @server.addr[1]
    @targets = Queue.new
    @errors = Queue.new
    @clients = []
    @thread = Thread.new { loop { serve(@server.accept) } }
  end

  def targets(count, wait: 5)
    Array.new(count) { @targets.pop(timeout: wait) }.compact
  end

  def stop
    @thread.kill
    @clients.each { |client| client.close rescue nil } # rubocop:disable Style/RescueModifier
    @server.close
  end

  private

  def serve(client)
    @clients << client
    request = +''
    request << client.readpartial(4096) until request.include?("\r\n\r\n")
    target = request.lines.first.split[1]
    @targets << target
    request.match?(/^upgrade: websocket/i) ? upgrade(client, request, target) : respond(client)
  rescue IOError, Errno::ECONNRESET, Errno::EPIPE
    nil # the client closed the connection; a missing target shows in `targets`
  rescue StandardError => e
    @errors << e
  end

  def respond(client)
    type = @body.start_with?('{') ? "Content-Type: application/json\r\n" : ''
    client.write("HTTP/1.1 200 OK\r\n#{type}Content-Length: #{@body.bytesize}\r\nConnection: close\r\n\r\n#{@body}")
    client.close
  end

  def upgrade(client, request, target)
    handshake = WebSocket::Handshake::Server.new
    handshake << request
    client.write(handshake.to_s)
    frame = if target.end_with?('/connect')
              WebSocket::Frame::Outgoing::Server.new(version: handshake.version, type: :text,
                                                     data: '{"type":"control","status":"connected"}')
            else
              WebSocket::Frame::Outgoing::Server.new(version: handshake.version, type: :close, code: 1000)
            end
    client.write(frame.to_s)
  end
end

RSpec.describe 'Ids in hand-built toolbox URLs' do
  unsafe_ids = [
    '../../../sandbox-b/process/pty/x',
    '../../../../../sandbox-b/process/session/s/command/c',
    '..%2F..%2F..%2Fsandbox-b',
    'x/../../..',
    'x?follow=false',
    'x#frag',
    'a b'
  ]
  refused_ids = ['', '.', '..', ' ', "\u00A0", "\u2007\t", "a\xFF".b, "a\xFF", '..'.encode('UTF-16LE'), nil, :x]

  def encoded(id) = ERB::Util.url_encode(id)

  let(:server) { PathIdsServer.new }

  describe 'whitespace rule (the same set in every SDK)' do
    # Python's str.isspace() set.
    space = [0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x1c, 0x1d, 0x1e, 0x1f, 0x20, 0x85, 0xa0, 0x1680,
             0x2000, 0x2001, 0x2002, 0x2003, 0x2004, 0x2005, 0x2006, 0x2007, 0x2008, 0x2009, 0x200a,
             0x2028, 0x2029, 0x202f, 0x205f, 0x3000]

    (space.map { |c| c.chr(Encoding::UTF_8) } + ["\u3000\u2028\t"]).each do |id|
      it "refuses #{id.inspect}" do
        expect { Daytona::Util.path_segment(id, 'id') }
          .to raise_error(Daytona::Sdk::BadRequestError, 'id must be a non-empty string')
      end
    end

    { "\uFEFF" => '%EF%BB%BF', "\u200B" => '%E2%80%8B', "\u180E" => '%E1%A0%8E',
      " x\u0085" => '%20x%C2%85' }.each do |id, encoded|
      it "encodes #{id.inspect}" do
        expect(Daytona::Util.path_segment(id, 'id')).to eq(encoded)
      end
    end
  end

  describe 'string encodings' do
    it 'refuses non-ASCII text that is not UTF-8, which would be validated in one form and sent in another' do
      ['é'.encode('ISO-8859-1'), 'ab'.encode('UTF-16LE'), 'あ'.encode('Shift_JIS'), 'é'.encode('UTF-32BE')].each do |id|
        expect { Daytona::Util.path_segment(id, 'id') }
          .to raise_error(Daytona::Sdk::BadRequestError, 'id must be valid UTF-8'), id.encoding.name
      end
    end

    it 'accepts UTF-8 text, UTF-8 bytes in a binary string and ASCII-only text in any ASCII-compatible encoding' do
      expect(Daytona::Util.path_segment('é', 'id')).to eq('%C3%A9')
      expect(Daytona::Util.path_segment('é'.b, 'id')).to eq('%C3%A9')
      expect(Daytona::Util.path_segment('a b'.encode('ISO-8859-1'), 'id')).to eq('a%20b')
      expect(Daytona::Util.path_segment('a b'.encode('US-ASCII'), 'id')).to eq('a%20b')
    end
  end

  it 'percent-encodes every reserved character, spaces as %20' do
    expect(Daytona::Util.path_segment('a b+/?#%~', 'id')).to eq('a%20b%2B%2F%3F%23%25~')
  end

  after do
    server.stop
    expect(server.errors).to be_empty
  end

  describe 'computer use recording download' do
    let(:api_client) do
      config = double('Configuration', base_url: "http://127.0.0.1:#{server.port}/toolbox/sandbox-a",
                                       timeout: 5, verify_ssl: true, verify_ssl_host: true)
      double('ApiClient', config:, default_headers: { 'Authorization' => 'Bearer token' })
    end
    let(:recording) do
      Daytona::ComputerUse::Recording.new(sandbox_id: 'sandbox-a', toolbox_api: double('ComputerUseApi', api_client:))
    end

    unsafe_ids.each do |id|
      it "keeps #{id.inspect} in one segment under the sandbox prefix" do
        Dir.mktmpdir do |dir|
          path = File.join(dir, 'recording.mp4')

          recording.download(id:, local_path: path)

          expect(server.targets(1)).to eq(["/toolbox/sandbox-a/computeruse/recordings/#{encoded(id)}/download"])
          expect(File.binread(path)).to eq('recording')
        end
      end
    end

    refused_ids.each do |id|
      it "refuses #{id.inspect} before any request and keeps an existing local file" do
        Dir.mktmpdir do |dir|
          path = File.join(dir, 'recording.mp4')
          File.write(path, 'kept')

          expect { recording.download(id:, local_path: path) }.to raise_error(Daytona::Sdk::BadRequestError)
          expect(server.targets(1, wait: 0.2)).to be_empty
          expect(File.read(path)).to eq('kept')
        end
      end
    end
  end

  describe Daytona::Process do
    let(:toolbox_api) do
      instance_double(DaytonaToolboxApiClient::ProcessApi,
                      api_client: double('ApiClient', default_headers: { 'Authorization' => 'Bearer token' }))
    end
    let(:preview_link) { double('PreviewUrl', url: "http://127.0.0.1:#{server.port}", token: 'tok') }
    let(:process) do
      described_class.new(sandbox_id: 'sandbox-a', toolbox_api:, get_preview_link: proc { |_port| preview_link })
    end

    unsafe_ids.each do |id|
      it "connects PTY #{id.inspect} as one segment and the handle reuses the id" do
        allow(toolbox_api).to receive(:resize_pty_session)
        allow(toolbox_api).to receive(:delete_pty_session)

        handle = process.connect_pty_session(id)
        handle.resize(Daytona::PtySize.new(cols: 100, rows: 30))
        handle.kill
        handle.disconnect

        expect(server.targets(1)).to eq(["/process/pty/#{encoded(id)}/connect"])
        expect(toolbox_api).to have_received(:resize_pty_session).with(id, anything)
        expect(toolbox_api).to have_received(:delete_pty_session).with(id)
      end

      it "streams session command logs for #{id.inspect} as one segment" do
        process.get_session_command_logs_async(session_id: id, command_id: id, on_stdout: ->(_) {},
                                               on_stderr: ->(_) {})

        expect(server.targets(1)).to eq(["/process/session/#{encoded(id)}/command/#{encoded(id)}/logs?follow=true"])
      end

      it "streams logs of a command id returned by the toolbox (#{id.inspect}) as one segment" do
        allow(toolbox_api).to receive(:session_execute_command)
          .and_return(double('SessionExecuteResponse', cmd_id: id, output: nil, stdout: nil, stderr: nil,
                                                       exit_code: nil))

        cmd_id = process.execute_session_command(
          session_id: 's1', req: Daytona::SessionExecuteRequest.new(command: 'echo', run_async: true)
        ).cmd_id
        process.get_session_command_logs_async(session_id: 's1', command_id: cmd_id, on_stdout: ->(_) {},
                                               on_stderr: ->(_) {})

        expect(server.targets(1)).to eq(["/process/session/s1/command/#{encoded(id)}/logs?follow=true"])
      end

      it "connects a PTY id listed by the toolbox (#{id.inspect}) as one segment" do
        allow(toolbox_api).to receive(:list_pty_sessions).and_return(double('PtyListResponse', sessions: [double(id:)]))

        process.connect_pty_session(process.list_pty_sessions.first.id).disconnect

        expect(server.targets(1)).to eq(["/process/pty/#{encoded(id)}/connect"])
      end
    end

    it 'keeps plain ids unchanged' do
      process.connect_pty_session('my-pty_1.0~x').disconnect
      process.get_session_command_logs_async(session_id: 'sess-1', command_id: '3f2c9a1e-0b7d-4a43-9f0e-1c2d3e4f5a6b',
                                             on_stdout: ->(_) {}, on_stderr: ->(_) {})

      expect(server.targets(2)).to eq(
        ['/process/pty/my-pty_1.0~x/connect',
         '/process/session/sess-1/command/3f2c9a1e-0b7d-4a43-9f0e-1c2d3e4f5a6b/logs?follow=true']
      )
    end

    refused_ids.each do |id|
      it "refuses #{id.inspect} before any request" do
        expect { process.connect_pty_session(id) }.to raise_error(Daytona::Sdk::BadRequestError)
        expect do
          process.get_session_command_logs_async(session_id: id, command_id: 'c1', on_stdout: ->(_) {},
                                                 on_stderr: ->(_) {})
        end.to raise_error(Daytona::Sdk::BadRequestError)
        expect do
          process.get_session_command_logs_async(session_id: 's1', command_id: id, on_stdout: ->(_) {},
                                                 on_stderr: ->(_) {})
        end.to raise_error(Daytona::Sdk::BadRequestError)
        expect { process.get_session_command_logs(session_id: id, command_id: 'c1') }
          .to raise_error(Daytona::Sdk::BadRequestError)
        expect { process.get_session_command_logs(session_id: 's1', command_id: id) }
          .to raise_error(Daytona::Sdk::BadRequestError)
        expect { process.create_pty_session(id:) }.to raise_error(Daytona::Sdk::BadRequestError)
        expect(server.targets(1, wait: 0.2)).to be_empty
      end

      it "refuses #{id.inspect} in every generated-client call that takes a session, command or PTY id" do
        size = Daytona::PtySize.new(cols: 80, rows: 24)
        req = Daytona::SessionExecuteRequest.new(command: 'echo')
        calls = {
          create_session: -> { process.create_session(id) },
          get_session: -> { process.get_session(id) },
          get_session_command_session: -> { process.get_session_command(session_id: id, command_id: 'c1') },
          get_session_command_command: -> { process.get_session_command(session_id: 's1', command_id: id) },
          execute_session_command: -> { process.execute_session_command(session_id: id, req:) },
          send_input_session: -> { process.send_session_command_input(session_id: id, command_id: 'c1', data: 'x') },
          send_input_command: -> { process.send_session_command_input(session_id: 's1', command_id: id, data: 'x') },
          delete_session: -> { process.delete_session(id) },
          resize_pty_session: -> { process.resize_pty_session(id, size) },
          delete_pty_session: -> { process.delete_pty_session(id) },
          get_pty_session_info: -> { process.get_pty_session_info(id) }
        }

        calls.each_value { |call| expect(&call).to raise_error(Daytona::Sdk::BadRequestError) }
        expect(server.targets(1, wait: 0.2)).to be_empty
      end
    end

    ['.', '..', ' ', "\u00A0"].each do |id|
      it "refuses #{id.inspect} returned by the toolbox before the follow-up request" do
        allow(toolbox_api).to receive(:session_execute_command)
          .and_return(double('SessionExecuteResponse', cmd_id: id, output: nil, stdout: nil, stderr: nil,
                                                       exit_code: nil))
        allow(toolbox_api).to receive(:list_pty_sessions).and_return(double('PtyListResponse', sessions: [double(id:)]))

        cmd_id = process.execute_session_command(
          session_id: 's1', req: Daytona::SessionExecuteRequest.new(command: 'echo', run_async: true)
        ).cmd_id
        expect do
          process.get_session_command_logs_async(session_id: 's1', command_id: cmd_id, on_stdout: ->(_) {},
                                                 on_stderr: ->(_) {})
        end.to raise_error(Daytona::Sdk::BadRequestError)
        expect { process.get_session_command_logs(session_id: 's1', command_id: cmd_id) }
          .to raise_error(Daytona::Sdk::BadRequestError)
        expect { process.connect_pty_session(process.list_pty_sessions.first.id) }
          .to raise_error(Daytona::Sdk::BadRequestError)
        expect(server.targets(1, wait: 0.2)).to be_empty
      end
    end
  end

  describe 'PTY handle calls through the generated client' do
    let(:server) do
      PathIdsServer.new(body: '{"id":"x","active":true,"cols":100,"rows":30,"createdAt":"2026-01-01T00:00:00Z",' \
                              '"cwd":"/","envs":{},"lazyStart":false}')
    end
    let(:toolbox_api) do
      config = DaytonaToolboxApiClient::Configuration.new
      config.scheme = 'http'
      config.host = "127.0.0.1:#{server.port}"
      config.base_path = '/toolbox/sandbox-a'
      DaytonaToolboxApiClient::ProcessApi.new(DaytonaToolboxApiClient::ApiClient.new(config))
    end
    let(:process) do
      preview_link = double('PreviewUrl', url: "http://127.0.0.1:#{server.port}", token: 'tok')
      Daytona::Process.new(sandbox_id: 'sandbox-a', toolbox_api:, get_preview_link: proc { |_port| preview_link })
    end

    it 'sends connect, resize and kill for a non-UTF-8 text id the same way or not at all' do
      handle = process.connect_pty_session('my sessión'.encode('ISO-8859-1'))
    rescue Daytona::Sdk::BadRequestError
      expect(server.targets(1, wait: 0.2)).to be_empty
    else
      handle.resize(Daytona::PtySize.new(cols: 100, rows: 30))
      handle.kill
      handle.disconnect
      ids = server.targets(3).map { |target| target.split('/process/pty/').last.sub(%r{/(connect|resize)\z}, '') }
      expect(ids.uniq.size).to eq(1)
    end

    it 'sends resize and kill for an id with a space to the same id as connect' do
      handle = process.connect_pty_session('my session')
      handle.resize(Daytona::PtySize.new(cols: 100, rows: 30))
      handle.kill
      handle.disconnect

      expect(server.targets(3)).to eq(['/process/pty/my%20session/connect',
                                       '/toolbox/sandbox-a/process/pty/my%20session/resize',
                                       '/toolbox/sandbox-a/process/pty/my%20session'])
    end
  end

  describe 'node session log stream' do
    let(:stream_class) { Daytona.const_get(:NodeLogStream) }
    let(:node) do
      api_client = double('api_client', default_headers: {},
                                        config: double(base_url: 'https://node.example/toolbox/sandbox-a'))
      double('node', rank: 0, process_api: double(api_client:))
    end

    unsafe_ids.each do |id|
      it "keeps command id #{id.inspect} in one segment under the sandbox prefix" do
        stream = stream_class.new(node, 'daytona-nodes-exec-1', id, double('deadline'), {})

        url = stream.instance_variable_get(:@url)
        expect(url.path).to eq("/toolbox/sandbox-a/process/session/daytona-nodes-exec-1/command/#{encoded(id)}/logs")
        expect(URI.parse('https://node.example/').merge(url.path).path).to eq(url.path)
      end
    end

    refused_ids.each do |id|
      it "refuses command id #{id.inspect}" do
        expect { stream_class.new(node, 'daytona-nodes-exec-1', id, double('deadline'), {}) }
          .to raise_error(Daytona::Sdk::BadRequestError)
      end
    end
  end
end
