# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

# frozen_string_literal: true

require 'rubygems/package'
require 'delegate'
require 'tmpdir'

# `.dockerignore` rules apply to a COPY source reached through a linked directory: a source is
# matched by its path with the links in its parent directories resolved, as well as by the path it
# is written with, and left out of the archive and the hash when either is excluded. A link that is
# itself the source, or an entry of a walked directory, stays a link.
RSpec.describe 'build context sources reached through linked directories' do
  marker = 'EXCLUDED-MARKER'

  let(:s3_client) { instance_double(Aws::S3::Client) }
  let(:transfer_manager) { instance_double(Aws::S3::TransferManager) }
  let(:storage) do
    allow(Aws::S3::Client).to receive(:new).and_return(s3_client)
    Daytona::ObjectStorage.new(endpoint_url: 'https://s3.example.com', aws_access_key_id: 'key-id',
                               aws_secret_access_key: 'secret', aws_session_token: 'token', region: 'us-east-2')
  end

  around do |example|
    Dir.mktmpdir do |dir|
      @root = dir
      example.run
    end
  end

  before do
    skip 'creating symlinks needs privileges on Windows' if Gem.win_platform?
    allow(s3_client).to receive(:head_object).and_raise(Aws::S3::Errors::NotFound.new(nil, 'not found'))
    allow(Aws::S3::TransferManager).to receive(:new).with(client: s3_client).and_return(transfer_manager)
    allow(transfer_manager).to receive(:upload_file) { |archive, **| @archives << read_archive(archive) }
  end

  def write(path, content)
    FileUtils.mkdir_p(File.dirname(path))
    File.write(path, content)
  end

  def link(target, path)
    FileUtils.mkdir_p(File.dirname(path))
    File.symlink(target, path)
  end

  def read_archive(path) # rubocop:disable Metrics/MethodLength
    members = {}
    File.open(path, 'rb') do |archive|
      Gem::Package::TarReader.new(archive) do |tar|
        tar.each do |entry|
          members[entry.full_name.delete_suffix('/')] =
            if entry.symlink? then [:link, entry.header.linkname]
            elsif entry.file? then [:file, entry.read.to_s]
            else [:dir, nil]
            end
        end
      end
    end
    members
  end

  # Excluded files, kept files and the links alias_root -> . and alias_sec -> secrets
  def issue_tree(marker) # rubocop:disable Metrics/AbcSize, Metrics/MethodLength
    context = File.join(@root, 'ctx')
    write(File.join(context, '.dockerignore'), ".env\n.git\n*.pem\ncreds/\n**/secrets\n")
    write(File.join(context, '.env'), "#{marker} env")
    write(File.join(context, 'prod.pem'), "#{marker} pem")
    write(File.join(context, 'creds/key.txt'), "#{marker} creds")
    write(File.join(context, '.git/config'), "#{marker} git")
    write(File.join(context, 'secrets/token.txt'), "#{marker} token")
    write(File.join(context, 'app.py'), 'kept app')
    write(File.join(context, '.kept'), 'kept dotfile')
    link('.', File.join(context, 'alias_root'))
    link('secrets', File.join(context, 'alias_sec'))
    write(File.join(@root, 'outside/x.txt'), 'outside')
    link('../outside', File.join(context, 'alias_out'))
    context
  end

  # A subdirectory services/foo/assets that is a link to the context root, or a plain one
  def glob_tree(marker, rules, linked) # rubocop:disable Metrics/MethodLength
    context = File.join(@root, 'ctx')
    write(File.join(context, '.dockerignore'), rules)
    write(File.join(context, 'prod.pem'), "#{marker} pem")
    write(File.join(context, 'creds/key.txt'), "#{marker} creds")
    write(File.join(context, 'app.py'), 'kept app')
    if linked
      link('../..', File.join(context, 'services/foo/assets'))
    else
      write(File.join(context, 'services/foo/assets/logo.svg'), 'kept logo')
    end
    context
  end

  def images(context, source, strict)
    dockerfile = File.join(context, 'Dockerfile')
    File.write(dockerfile, "FROM alpine\nCOPY #{source} /app/\n")
    [
      Daytona::Image.from_dockerfile(dockerfile, strict_context: strict),
      Daytona::Image.debian_slim('3.12').dockerfile_commands(["COPY #{source} /app/"], context_dir: context,
                                                                                       strict_context: strict)
    ]
  end

  # Archives and hashes every context source of each image as a snapshot build uploads it
  def build(context, source, strict)
    images(context, source, strict).map do |image|
      @archives = []
      hashes = image.context_list.map do |c|
        storage.upload(c.source_path, 'org-1', c.archive_path, dockerignore_path: c.dockerignore_path)
      end
      { members: @archives.reduce({}, :merge), hashes: }
    end
  end

  def leaked(built, marker)
    built[:members].select { |_name, (type, content)| type == :file && content.include?(marker) }.keys
  end

  def contents(built)
    built[:members].values.filter_map { |type, content| content if type == :file }
  end

  def links(built)
    built[:members].select { |_name, (type, _)| type == :link }.keys
  end

  [false, true].each do |strict|
    context "with strict_context #{strict}" do
      %w[alias_root/.env alias_root/prod.pem alias_root/creds alias_root/.git alias_root/.*
         alias_sec/token.txt].each do |source|
        it "matches #{source} by its resolved path" do
          build(issue_tree(marker), source, strict).each { |built| expect(leaked(built, marker)).to eq([]) }
        end
      end

      it 'does not hash an excluded source reached through a link' do
        context = issue_tree(marker)
        before = build(context, 'alias_root/.env', strict).map { |built| built[:hashes] }

        write(File.join(context, '.env'), "#{marker} changed")

        expect(build(context, 'alias_root/.env', strict).map { |built| built[:hashes] }).to eq(before)
      end

      it 'keeps files reached through a link that the rules keep' do
        context = issue_tree(marker)

        build(context, 'alias_root/app.py', strict).each { |built| expect(contents(built)).to eq(['kept app']) }
        build(context, 'alias_root/.*', strict).each do |built|
          expect(leaked(built, marker)).to eq([])
          expect(contents(built)).to include('kept dotfile')
        end
      end

      %w[.env prod.pem creds .git secrets/token.txt].each do |source|
        it "archives nothing for a direct copy of #{source}" do
          build(issue_tree(marker), source, strict).each { |built| expect(built[:members]).to be_empty }
        end
      end

      { '.' => %w[alias_root alias_sec], 'alias_root' => %w[alias_root],
        'alias_sec/' => %w[alias_sec] }.each do |source, expected|
        it "keeps links as link entries for #{source}" do
          build(issue_tree(marker), source, strict).each do |built|
            expect(leaked(built, marker)).to eq([])
            expected.each { |name| expect(links(built)).to include(end_with(name)) }
          end
        end
      end

      [
        ['G0', "*.pem\ncreds/\n", false, 'services/foo/assets/*'],
        ['G1', "*.pem\ncreds/\n", true, 'services/foo/assets/*'],
        ['G2', "**/*.pem\n**/creds\n", true, 'services/foo/assets/*'],
        ['G3', "*.pem\ncreds/\n", true, 'services/foo/assets'],
        ['G4', "*.pem\ncreds/\n", true, 'services/foo/']
      ].each do |name, rules, linked, source|
        it "#{name}: a glob below a directory linked to the root" do
          build(glob_tree(marker, rules, linked), source, strict).each do |built|
            expect(leaked(built, marker)).to eq([])
            expect(links(built)).not_to be_empty if %w[G3 G4].include?(name)
            expect(contents(built)).to include('kept app') if %w[G1 G2].include?(name)
            expect(contents(built)).to include('kept logo') if name == 'G0'
          end
        end
      end
    end
  end

  it 'refuses a source resolving outside the context with strict_context' do
    context = issue_tree(marker)

    expect { images(context, 'alias_out/x.txt', true) }.to raise_error(Daytona::Sdk::Error, /outside the build context/)
  end

  ["packages/app/.env\n", "packages/*/.env\n", "node_modules\n", "**/.env\n"].each do |rules|
    it "matches a workspace link by either name with #{rules.inspect}" do
      context = File.join(@root, 'ctx')
      write(File.join(context, '.dockerignore'), rules)
      write(File.join(context, 'packages/app/.env'), "#{marker} env")
      write(File.join(context, 'packages/app/index.js'), 'kept index')
      link('../packages/app', File.join(context, 'node_modules/app'))

      [false, true].each do |strict|
        build(context, 'node_modules/app/.env', strict).each { |built| expect(leaked(built, marker)).to eq([]) }
      end
      build(context, 'packages/app/index.js', false).each { |built| expect(contents(built)).to eq(['kept index']) }
    end
  end

  it 'keeps the names of a context reached through a link' do
    real = File.join(@root, 'real')
    write(File.join(real, '.dockerignore'), ".env\n")
    write(File.join(real, '.env'), 'env')
    linked = File.join(@root, 'linked')
    link(real, linked)
    dockerignore = Daytona::Utils::DockerIgnore.load(File.join(linked, '.dockerignore'))

    expect(dockerignore.relative(linked)).to eq('.')
    expect(dockerignore.relative(File.join(linked, '.env'))).to eq('.env')
  end
end

RSpec.describe 'build context sources written in another case' do
  marker = 'EXCLUDED-MARKER'

  let(:s3_client) { instance_double(Aws::S3::Client) }
  let(:transfer_manager) { instance_double(Aws::S3::TransferManager) }
  let(:storage) do
    allow(Aws::S3::Client).to receive(:new).and_return(s3_client)
    Daytona::ObjectStorage.new(endpoint_url: 'https://s3.example.com', aws_access_key_id: 'key-id',
                               aws_secret_access_key: 'secret', aws_session_token: 'token', region: 'us-east-2')
  end

  # A directory whose entries are found in any case: the temp directory on macOS and Windows, or
  # one under CASE_INSENSITIVE_TEST_DIR (for example a tmpfs mounted with casefold)
  around do |example|
    Dir.mktmpdir(nil, ENV.fetch('CASE_INSENSITIVE_TEST_DIR', nil)) do |dir|
      File.write(File.join(dir, 'probe'), '')
      found = File.exist?(File.join(dir, 'PROBE'))
      File.delete(File.join(dir, 'probe'))
      skip 'no case-insensitive directory available' unless found
      @root = dir
      example.run
    end
  end

  before do
    allow(s3_client).to receive(:head_object).and_raise(Aws::S3::Errors::NotFound.new(nil, 'not found'))
    allow(Aws::S3::TransferManager).to receive(:new).with(client: s3_client).and_return(transfer_manager)
    allow(transfer_manager).to receive(:upload_file) { |archive, **| @names.concat(archive_names(archive)) }
  end

  def archive_names(path)
    names = []
    File.open(path, 'rb') { |archive| Gem::Package::TarReader.new(archive) { |tar| tar.each { |e| names << e.full_name } } }
    names
  end

  [false, true].each do |strict|
    ['.ENV', 'SECRETS/token.txt', 'SECRETS', 'Secrets/Token.txt'].each do |source|
      it "archives nothing for #{source} with strict_context #{strict}" do
        context = File.join(@root, 'ctx')
        FileUtils.mkdir_p(File.join(context, 'secrets'))
        File.write(File.join(context, '.dockerignore'), ".env\nsecrets/\n")
        File.write(File.join(context, '.env'), "#{marker} env")
        File.write(File.join(context, 'secrets/token.txt'), "#{marker} token")
        dockerfile = File.join(context, 'Dockerfile')
        File.write(dockerfile, "FROM alpine\nCOPY #{source} /app/\n")

        @names = []
        Daytona::Image.from_dockerfile(dockerfile, strict_context: strict).context_list.each do |c|
          storage.upload(c.source_path, 'org-1', c.archive_path, dockerignore_path: c.dockerignore_path)
        end
        expect(@names).to be_empty
      end
    end
  end

  %w[Proj proj].each do |written|
    %w[rel_upper/token.txt abs_alias/.env abs_alias/secrets].each do |source|
      it "matches #{source} through a link that spells the context in another case (context #{written})" do
        skip 'creating symlinks needs privileges on Windows' if Gem.win_platform?

        context = File.join(@root, 'Proj')
        FileUtils.mkdir_p(File.join(context, 'secrets'))
        File.write(File.join(context, '.dockerignore'), ".env\nsecrets/\n")
        File.write(File.join(context, '.env'), "#{marker} env")
        File.write(File.join(context, 'secrets/token.txt'), "#{marker} token")
        File.write(File.join(context, 'app.py'), 'kept app')
        File.symlink('../PROJ/secrets', File.join(context, 'rel_upper'))
        File.symlink(File.join(@root, 'PROJ'), File.join(context, 'abs_alias'))

        uploaded = lambda do |copy, strict|
          dockerfile = File.join(@root, written, 'Dockerfile')
          File.write(dockerfile, "FROM alpine\nCOPY #{copy} /app/\n")
          @names = []
          Daytona::Image.from_dockerfile(dockerfile, strict_context: strict).context_list.each do |c|
            storage.upload(c.source_path, 'org-1', c.archive_path, dockerignore_path: c.dockerignore_path)
          end
          @names
        end
        # The links resolve inside the context, so strict context checks accept them.
        [false, true].each do |strict|
          expect(uploaded.call(source, strict)).to be_empty
          expect(uploaded.call('abs_alias/app.py', strict)).not_to be_empty
        end
      end
    end
  end
end

RSpec.describe 'file identities that name no single file' do
  let(:dockerignore) { Daytona::Utils::DockerIgnore }

  # Every stat result reports file_id on device 0, as a file system without usable IDs does
  def with_file_id(file_id)
    %i[stat lstat].each do |method|
      allow(File).to receive(method).and_wrap_original do |original, *args|
        stat = SimpleDelegator.new(original.call(*args))
        stat.define_singleton_method(:dev) { 0 }
        stat.define_singleton_method(:ino) { file_id }
        stat
      end
    end
  end

  it 'never takes two directories as the same by an unusable file ID' do
    Dir.mktmpdir do |dir|
      context = File.join(dir, 'ctx')
      FileUtils.mkdir_p(File.join(context, 'sub'))
      FileUtils.mkdir_p(File.join(dir, 'outside'))
      with_file_id(0)

      expect(dockerignore.relative_by_same_file(File.join(dir, 'outside', 'x'), context)).to be_nil
      # The paths themselves still decide
      expect(dockerignore.relative_by_same_file(File.join(context, 'sub', 'x'), context)).to eq('sub/x')
    end
  end

  it 'finds the on-disk spelling of a name when file IDs are unusable' do
    Dir.mktmpdir(nil, ENV.fetch('CASE_INSENSITIVE_TEST_DIR', nil)) do |dir|
      context = File.join(dir, 'ctx')
      FileUtils.mkdir_p(File.join(context, 'secrets'))
      File.write(File.join(context, 'secrets/token.txt'), 'token')
      File.write(File.join(context, '.dockerignore'), "secrets/\n")
      skip 'no case-insensitive directory available' unless File.exist?(File.join(context, 'SECRETS'))
      loaded = dockerignore.load(File.join(context, '.dockerignore'))
      with_file_id(0)

      expect(loaded.relative(File.join(context, 'SECRETS', 'token.txt'))).to eq('secrets/token.txt')
      expect(loaded.relative(File.join(context, 'Secrets'))).to eq('secrets')
    end
  end

  it 'takes a name with trailing dots or spaces as its stripped form on Windows when file IDs are unusable' do
    stat = instance_double(File::Stat, dev: 0, ino: 0, symlink?: false)
    allow(dockerignore).to receive(:lstat_or_nil).and_return(stat)
    allow(dockerignore).to receive(:stat_or_nil).and_return(stat)
    allow(File).to receive(:realpath) { |path| path }

    allow(Gem).to receive(:win_platform?).and_return(true)
    expect(dockerignore.may_be_same_entry?('/ctx/secrets.', '/ctx/secrets', same_case: false)).to be(true)
    expect(dockerignore.may_be_same_entry?('/ctx/Secrets .', '/ctx/secrets', same_case: false)).to be(true)
    expect(dockerignore.may_be_same_entry?('/ctx/secrets.', '/ctx/other', same_case: false)).to be(false)

    allow(Gem).to receive(:win_platform?).and_return(false)
    expect(dockerignore.may_be_same_entry?('/ctx/secrets.', '/ctx/secrets', same_case: false)).to be(false)
  end

  it 'matches a short name on Windows by its long name when file IDs are unusable' do
    Dir.mktmpdir do |dir|
      context = File.join(dir, 'ctx')
      FileUtils.mkdir_p(File.join(context, 'secrets'))
      File.write(File.join(context, 'secrets/token.txt'), 'token')
      File.write(File.join(context, '.dockerignore'), "secrets/\n")
      loaded = dockerignore.load(File.join(context, '.dockerignore'))
      short = File.join(context, 'SECRE~1')
      long_name = ->(path) { path.sub(short, File.join(context, 'secrets')) }

      allow(Gem).to receive(:win_platform?).and_return(true)
      # Windows opens the short name with no usable file ID; File.realpath keeps the short name,
      # File.expand_path long-names it.
      %i[stat lstat].each do |method|
        allow(File).to receive(method).and_wrap_original do |original, path|
          stat = SimpleDelegator.new(original.call(long_name.call(path)))
          stat.define_singleton_method(:dev) { 0 }
          stat.define_singleton_method(:ino) { 0 }
          stat
        end
      end
      allow(File).to(receive(:exist?).and_wrap_original { |original, path| original.call(long_name.call(path)) })
      allow(File).to receive(:realpath).and_wrap_original do |original, path|
        path.include?('SECRE~1') ? (original.call(long_name.call(path)) && path) : original.call(path)
      end
      # Like Windows, only the last component is long-named.
      allow(File).to receive(:expand_path).and_wrap_original do |original, *args|
        expanded = original.call(*args)
        expanded == short ? long_name.call(expanded) : expanded
      end

      relative = loaded.relative(File.join(short, 'token.txt'))
      expect(relative).to eq('secrets/token.txt')
      expect(loaded.excludes?(relative)).to be(true)
    end
  end

  it 'treats 0, and all ones on Windows, as unusable file IDs' do
    expect(dockerignore.known_file_id?(0, windows: false)).to be(false)
    expect(dockerignore.known_file_id?((2**64) - 1, windows: false)).to be(true)
    expect(dockerignore.known_file_id?((2**64) - 1, windows: true)).to be(false)
    expect(dockerignore.known_file_id?((2**128) - 1, windows: true)).to be(false)
    expect(dockerignore.known_file_id?(42, windows: true)).to be(true)
  end
end
