# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

# frozen_string_literal: true

require 'rubygems/package'
require 'socket'
require 'timeout'

RSpec.describe Daytona::ObjectStorage do
  let(:s3_client) { instance_double(Aws::S3::Client) }

  let(:storage) do
    allow(Aws::S3::Client).to receive(:new).and_return(s3_client)
    described_class.new(
      endpoint_url: 'https://s3.example.com',
      aws_access_key_id: 'key-id',
      aws_secret_access_key: 'secret',
      aws_session_token: 'token',
      bucket_name: 'test-bucket',
      region: 'us-east-2'
    )
  end

  describe '#initialize' do
    it 'stores bucket_name and creates the S3 client' do
      expect(storage.bucket_name).to eq('test-bucket')
      expect(storage.s3_client).to eq(s3_client)
    end

    it 'passes the provided region to the S3 client' do
      allow(Aws::S3::Client).to receive(:new).and_return(s3_client)

      described_class.new(
        endpoint_url: 'https://s3.us-west-2.amazonaws.com',
        aws_access_key_id: 'key-id',
        aws_secret_access_key: 'secret',
        aws_session_token: 'token',
        region: 'ap-south-1'
      )

      expect(Aws::S3::Client).to have_received(:new).with(hash_including(region: 'ap-south-1'))
    end

    it 'requires a region' do
      expect do
        described_class.new(
          endpoint_url: 'https://s3.us-west-2.amazonaws.com',
          aws_access_key_id: 'key-id',
          aws_secret_access_key: 'secret',
          aws_session_token: 'token'
        )
      end.to raise_error(ArgumentError, /region/)
    end

    it 'configures connection timeouts and a retry limit on the S3 client' do
      storage

      expect(Aws::S3::Client).to have_received(:new).with(
        hash_including(http_open_timeout: 15, http_read_timeout: 120, retry_limit: 3)
      )
    end
  end

  describe '#upload' do
    it 'raises Errno::ENOENT for non-existent paths' do
      expect { storage.upload('/nonexistent/path', 'org-1') }
        .to raise_error(Errno::ENOENT, /Path does not exist/)
    end

    let(:transfer_manager) { instance_double(Aws::S3::TransferManager) }

    it 'skips upload if the file already exists in S3' do
      Dir.mktmpdir do |dir|
        file_path = File.join(dir, 'test.txt')
        File.write(file_path, 'content')
        allow(s3_client).to receive(:head_object).and_return(double('HeadResponse'))
        allow(Aws::S3::TransferManager).to receive(:new).with(client: s3_client).and_return(transfer_manager)
        allow(transfer_manager).to receive(:upload_file)

        result = storage.upload(file_path, 'org-1')

        expect(result).to be_a(String)
        expect(transfer_manager).not_to have_received(:upload_file)
      end
    end

    it 'uploads a file as a tar when missing from S3' do
      Dir.mktmpdir do |dir|
        file_path = File.join(dir, 'test.txt')
        File.write(file_path, 'content')
        allow(s3_client).to receive(:head_object).and_raise(Aws::S3::Errors::NotFound.new(nil, 'not found'))
        allow(Aws::S3::TransferManager).to receive(:new).with(client: s3_client).and_return(transfer_manager)
        allow(transfer_manager).to receive(:upload_file)
        allow(storage).to receive(:system).with('tar', '-cf', anything, '-C', dir, '--', 'test.txt').and_return(true)

        result = storage.upload(file_path, 'org-1')

        expect(result).to be_a(String)
        expect(transfer_manager).to have_received(:upload_file).with(
          anything,
          hash_including(
            bucket: 'test-bucket',
            key: a_string_matching(%r{\Aorg-1/.+/context\.tar\z}),
            multipart_threshold: 5 * 1024 * 1024,
            thread_count: 4,
            content_type: 'application/x-tar'
          )
        )
      end
    end

    ['-Tlist.txt', '--files-from=list.txt'].each do |dashed_name|
      it "archives a source named #{dashed_name} as that file" do
        Dir.mktmpdir do |dir|
          outside = File.join(dir, 'outside-the-context.txt')
          File.write(outside, 'not part of the build context')
          context = File.join(dir, 'context')
          FileUtils.mkdir_p(context)
          # tar resolves a list file against the working directory, which is the context
          # root when the documented flow is run from a checkout.
          File.write(File.join(context, 'list.txt'), "#{outside}\n")
          dashed = File.join(context, dashed_name)
          File.write(dashed, '')

          allow(s3_client).to receive(:head_object).and_raise(Aws::S3::Errors::NotFound.new(nil, 'not found'))
          allow(Aws::S3::TransferManager).to receive(:new).with(client: s3_client).and_return(transfer_manager)
          members = nil
          allow(transfer_manager).to receive(:upload_file) do |archive_path, **_options|
            members = []
            File.open(archive_path, 'rb') do |archive|
              Gem::Package::TarReader.new(archive) { |tar| tar.each { |entry| members << entry.full_name } }
            end
          end

          Dir.chdir(context) { storage.upload(dashed, 'org-1') }

          expect(members).to eq([dashed_name])
        end
      end
    end

    it 'raises instead of uploading a partial archive when tar fails' do
      Dir.mktmpdir do |dir|
        file_path = File.join(dir, 'test.txt')
        File.write(file_path, 'content')
        allow(s3_client).to receive(:head_object).and_raise(Aws::S3::Errors::NotFound.new(nil, 'not found'))
        allow(Aws::S3::TransferManager).to receive(:new).with(client: s3_client).and_return(transfer_manager)
        allow(transfer_manager).to receive(:upload_file)
        allow(storage).to receive(:system).with('tar', '-cf', anything, '-C', dir, '--', 'test.txt').and_return(false)

        expect { storage.upload(file_path, 'org-1') }
          .to raise_error(Daytona::Sdk::Error, /Failed to create tar archive/)
        expect(transfer_manager).not_to have_received(:upload_file)
      end
    end
  end

  describe '.dockerignore' do
    def make_context(dir)
      context = File.join(dir, 'env')
      FileUtils.mkdir_p(File.join(context, '.venv/bin'))
      FileUtils.mkdir_p(File.join(context, 'src'))
      File.write(File.join(context, '.venv/bin/python3'), 'host interpreter')
      File.write(File.join(context, 'src/app.py'), 'print(1)')
      File.write(File.join(context, 'debug.log'), 'log')
      context
    end

    def archive_members(archive_path)
      members = []
      File.open(archive_path, 'rb') do |archive|
        Gem::Package::TarReader.new(archive) { |tar| tar.each { |entry| members << entry.full_name } }
      end
      members
    end

    # Uploads `path` and returns its hash and the names in the uploaded archive
    def upload_capture(path, archive_base_path, dockerignore_path) # rubocop:disable Metrics/AbcSize
      allow(s3_client).to receive(:head_object).and_raise(Aws::S3::Errors::NotFound.new(nil, 'not found'))
      allow(Aws::S3::TransferManager).to receive(:new).with(client: s3_client).and_return(transfer_manager)
      members = nil
      allow(transfer_manager).to receive(:upload_file) { |archive, **| members = archive_members(archive) }
      hash = storage.upload(path, 'org-1', archive_base_path, dockerignore_path:)
      [hash, members]
    end

    let(:transfer_manager) { instance_double(Aws::S3::TransferManager) }

    it 'leaves excluded entries out of the uploaded archive' do
      Dir.mktmpdir do |dir|
        context = make_context(dir)
        File.write(File.join(context, '.dockerignore'), ".venv/\n*.log\n")

        _hash, members = upload_capture(context, 'env', File.join(context, '.dockerignore'))

        expect(members.map { |name| name.delete_suffix('/') }).to eq(%w[env env/.dockerignore env/src env/src/app.py])
      end
    end

    it 'keeps the archive and hash unchanged when there is no .dockerignore or it has no rules' do
      Dir.mktmpdir do |dir|
        context = make_context(dir)
        File.write(File.join(context, '.dockerignore'), "# only a comment\n\n")
        allow(s3_client).to receive(:head_object).and_return(true)
        legacy = storage.upload(context, 'org-1', 'env')

        [nil, File.join(context, '.dockerignore'), File.join(context, 'missing')].each do |dockerignore_path|
          expect(storage.upload(context, 'org-1', 'env', dockerignore_path:)).to eq(legacy)
        end
        allow(storage).to receive(:system).and_return(true)
        allow(Aws::S3::TransferManager).to receive(:new).and_return(transfer_manager)
        allow(transfer_manager).to receive(:upload_file)
        allow(s3_client).to receive(:head_object).and_raise(Aws::S3::Errors::NotFound.new(nil, 'not found'))
        storage.upload(context, 'org-1', 'env', dockerignore_path: File.join(context, '.dockerignore'))
        expect(storage).to have_received(:system).with('tar', '-cf', anything, '-C', dir, '--', 'env')
      end
    end

    it 'hashes the kept entries only' do
      Dir.mktmpdir do |dir|
        context = make_context(dir)
        dockerignore_path = File.join(context, '.dockerignore')
        File.write(dockerignore_path, ".venv\n*.log\n")
        allow(s3_client).to receive(:head_object).and_return(true)
        context_hash = -> { storage.upload(context, 'org-1', 'env', dockerignore_path:) }

        first = context_hash.call
        expect(first).not_to eq(storage.upload(context, 'org-1', 'env'))
        File.write(File.join(context, '.venv/bin/python3'), 'another interpreter')
        File.write(File.join(context, 'more.log'), 'noise')
        expect(context_hash.call).to eq(first)
        File.write(File.join(context, 'src/app.py'), 'print(2)')
        expect(context_hash.call).not_to eq(first)
      end
    end

    it 'follows the directories the archive keeps in the hash' do
      Dir.mktmpdir do |dir|
        context = File.join(dir, 'env')
        FileUtils.mkdir_p(context)
        dockerignore_path = File.join(context, '.dockerignore')
        File.write(dockerignore_path, "*.log\n")
        allow(s3_client).to receive(:head_object).and_return(true)

        first = storage.upload(context, 'org-1', 'env', dockerignore_path:)
        Dir.mkdir(File.join(context, 'logs'))

        expect(storage.upload(context, 'org-1', 'env', dockerignore_path:)).not_to eq(first)
      end
    end

    it 'hashes the entries under the names the archive holds them' do
      Dir.mktmpdir do |dir|
        context = make_context(dir)
        dockerignore_path = File.join(context, '.dockerignore')
        File.write(dockerignore_path, "*.log\n")
        hashed = []
        allow(Digest::MD5).to receive(:new).and_wrap_original do |original|
          digest = original.call
          allow(digest).to receive(:update).and_wrap_original do |update, data|
            match = /\A[dfl]\0([^\0]*)\0/.match(data)
            hashed << match[1] if match
            update.call(data)
          end
          digest
        end

        _hash, members = upload_capture(context, 'env', dockerignore_path)

        expect(hashed).not_to be_empty
        expect(hashed).to eq(members.map { |name| name.delete_suffix('/') })
      end
    end

    it 'uploads an empty archive for a source the rules exclude entirely' do
      Dir.mktmpdir do |dir|
        context = make_context(dir)
        dockerignore_path = File.join(context, '.dockerignore')
        File.write(dockerignore_path, ".venv\n*.log\n")

        [[File.join(context, '.venv'), '.venv'], [File.join(context, 'debug.log'), 'debug.log']].each do |source, base|
          hash, members = upload_capture(source, base, dockerignore_path)

          expect(hash).to eq(Digest::MD5.hexdigest(base))
          expect(members).to eq([])
        end
      end
    end

    it 'archives a name beginning with a dash as that file' do
      Dir.mktmpdir do |dir|
        context = File.join(dir, '-Tlist.txt')
        FileUtils.mkdir_p(File.join(context, '-C'))
        File.write(File.join(context, '-C/x'), 'x')
        File.write(File.join(context, '.dockerignore'), "*.log\n")

        _hash, members = upload_capture(context, '-Tlist.txt', File.join(context, '.dockerignore'))

        expect(members.map { |name| name.delete_suffix('/') })
          .to eq(%w[-Tlist.txt -Tlist.txt/-C -Tlist.txt/-C/x -Tlist.txt/.dockerignore])
      end
    end

    it 'keeps symlinks as links' do
      Dir.mktmpdir do |dir|
        context = File.join(dir, 'env')
        FileUtils.mkdir_p(context)
        File.write(File.join(context, 'target.txt'), 'target')
        File.symlink('target.txt', File.join(context, 'link.txt'))
        File.write(File.join(context, '.dockerignore'), "*.log\n")
        allow(s3_client).to receive(:head_object).and_raise(Aws::S3::Errors::NotFound.new(nil, 'not found'))
        allow(Aws::S3::TransferManager).to receive(:new).with(client: s3_client).and_return(transfer_manager)
        link = nil
        allow(transfer_manager).to receive(:upload_file) do |archive_path, **_options|
          File.open(archive_path, 'rb') do |archive|
            Gem::Package::TarReader.new(archive) do |tar|
              tar.each { |entry| link = entry.header.linkname if entry.full_name == 'env/link.txt' }
            end
          end
        end

        storage.upload(context, 'org-1', 'env', dockerignore_path: File.join(context, '.dockerignore'))

        expect(link).to eq('target.txt')
      end
    end

    it 'fails on a pattern Docker rejects without uploading' do
      Dir.mktmpdir do |dir|
        context = make_context(dir)
        File.write(File.join(context, '.dockerignore'), "*.log\n[\n")
        allow(Aws::S3::TransferManager).to receive(:new)

        expect { storage.upload(context, 'org-1', 'env', dockerignore_path: File.join(context, '.dockerignore')) }
          .to raise_error(Daytona::Sdk::Error, /\.dockerignore:2: invalid pattern/)
        expect(Aws::S3::TransferManager).not_to have_received(:new)
      end
    end

    it 'archives a nested COPY source where the Dockerfile refers to it' do
      Dir.mktmpdir do |dir|
        FileUtils.mkdir_p(File.join(dir, 'src/lib'))
        File.write(File.join(dir, 'src/app.rb'), 'puts 1')
        File.write(File.join(dir, 'src/lib/util.rb'), 'puts 2')
        File.write(File.join(dir, 'src/debug.log'), 'log')
        File.write(File.join(dir, '.dockerignore'), "*.log\nsrc/*.log\n")
        File.write(File.join(dir, 'Dockerfile'),
                   "FROM ruby\nCOPY src/app.rb /app/\nCOPY src/lib /app/lib\nCOPY . /all\n")
        from_dockerfile = Daytona::Image.from_dockerfile(File.join(dir, 'Dockerfile')).context_list
        from_commands = Daytona::Image.base('ruby')
                                      .dockerfile_commands(['COPY src/app.rb /app/'], context_dir: dir).context_list

        archives = (from_dockerfile + from_commands).map do |c|
          members = upload_capture(c.source_path, c.archive_path, c.dockerignore_path)[1]
          members.map { |name| name.delete_suffix('/') }
        end

        expect(archives).to eq(
          [['src/app.rb'], ['src/lib', 'src/lib/util.rb'],
           ['.', './.dockerignore', './Dockerfile', './src', './src/app.rb', './src/lib', './src/lib/util.rb'],
           ['src/app.rb']]
        )
      end
    end

    it 'leaves sockets and FIFOs out without blocking' do
      Dir.mktmpdir do |dir|
        context = make_context(dir)
        File.write(File.join(context, '.dockerignore'), "*.log\n")
        server = UNIXServer.new(File.join(context, 'sock'))
        File.mkfifo(File.join(context, 'fifo'))

        _hash, members = Timeout.timeout(10) do
          upload_capture(context, 'env', File.join(context, '.dockerignore'))
        end

        expect(members.map { |name| name.delete_suffix('/') })
          .to eq(%w[env env/.dockerignore env/.venv env/.venv/bin env/.venv/bin/python3 env/src env/src/app.py])
      ensure
        server&.close
      end
    end

    it 'uploads every match of a COPY glob when the rules exclude some of them' do
      Dir.mktmpdir do |dir|
        File.write(File.join(dir, 'app.py'), 'print(1)')
        File.write(File.join(dir, 'test_app.py'), 'assert True')
        File.write(File.join(dir, '.dockerignore'), "test_*.py\n")
        File.write(File.join(dir, 'Dockerfile'), "FROM python:3.12\nCOPY *.py /app/\n")
        contexts = Daytona::Image.from_dockerfile(File.join(dir, 'Dockerfile')).context_list

        archives = contexts.to_h do |c|
          [c.archive_path, upload_capture(c.source_path, c.archive_path, c.dockerignore_path)[1]]
        end

        expect(archives).to eq('app.py' => ['app.py'], 'test_app.py' => [])
      end
    end
  end

  describe '.compute_archive_base_path' do
    it 'returns basename for simple paths' do
      expect(described_class.compute_archive_base_path('/home/user/file.txt')).to eq('file.txt')
    end

    it 'removes Windows drive prefixes and separators from basenames' do
      expect(described_class.compute_archive_base_path('C:/Users/me/project')).to eq('project')
    end
  end

  describe 'private helpers' do
    it 'returns false for generic S3 head_object errors' do
      allow(s3_client).to receive(:head_object).and_raise(StandardError, 'broken')

      expect(storage.send(:file_exists_in_s3, 'org/hash/context.tar')).to be(false)
    end

    it 'computes different hashes for different file contents' do
      Dir.mktmpdir do |dir|
        path_a = File.join(dir, 'a.txt')
        path_b = File.join(dir, 'b.txt')
        File.write(path_a, 'alpha')
        File.write(path_b, 'beta')

        hash_a = storage.send(:compute_hash_for_path_md5, path_a)
        hash_b = storage.send(:compute_hash_for_path_md5, path_b)

        expect(hash_a).not_to eq(hash_b)
      end
    end

    it 'includes empty directories in directory hashes' do
      Dir.mktmpdir do |dir|
        Dir.mkdir(File.join(dir, 'empty'))

        hash = storage.send(:compute_hash_for_path_md5, dir)

        expect(hash).to match(/\A[0-9a-f]{32}\z/)
      end
    end
  end
end
