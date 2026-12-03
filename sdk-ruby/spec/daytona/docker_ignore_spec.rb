# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

# frozen_string_literal: true

require 'tmpdir'

RSpec.describe Daytona::Utils::DockerIgnore do
  def load_rules(dir, rules)
    path = File.join(dir, '.dockerignore')
    File.binwrite(path, rules)
    dockerignore = described_class.load(path)
    expect(dockerignore).not_to be_nil
    dockerignore
  end

  def archive_names(dockerignore, source)
    dockerignore.context_entries(source).map { |_local_path, name| name }
  end

  def write(path, content)
    FileUtils.mkdir_p(File.dirname(path))
    File.write(path, content)
  end

  around do |example|
    Dir.mktmpdir { |dir| @dir = dir; example.run } # rubocop:disable Style/Semicolon
  end

  let(:dir) { @dir }

  describe 'matching' do
    # Expectations follow what `docker build` sends for the same rules, and are the cases the
    # Python and TypeScript SDKs check.
    [
      # Patterns are anchored at the context root, unlike .gitignore.
      ['*.pyc', 'a.pyc', true],
      ['*.pyc', 'src/a.pyc', false],
      ['node_modules', 'node_modules/m/index.js', true],
      ['node_modules', 'src/node_modules/index.js', false],
      ['README.md', 'docs/README.md', false],
      # "**" spans directories, including none.
      ['**/*.pyc', 'a.pyc', true],
      ['**/*.pyc', 'src/deep/a.pyc', true],
      ['**/node_modules', 'src/node_modules/index.js', true],
      ['data/**', 'data/sub/3.csv', true],
      ['x/**/z.txt', 'x/z.txt', true],
      ['x/**/z.txt', 'x/y/w/z.txt', true],
      # "*" and "?" stay within one path segment.
      ['*', 'dir/file', true],
      ['dir/*', 'dir/sub/file', true],
      ['foo?bar', 'fooXbar', true],
      ['foo?bar', 'foo/bar', false],
      ['[ab].py', 'a.py', true],
      ['[ab].py', 'c.py', false],
      ['weird\\[1\\].txt', 'weird[1].txt', true],
      # Leading and trailing slashes and dot segments are cleaned away.
      ['/README.md', 'README.md', true],
      ['.venv/', '.venv/bin/python', true],
      ['x/../logs', 'logs/a.log', true],
      # Later rules override earlier ones.
      [".venv\n!.venv/keep.txt", '.venv/keep.txt', false],
      [".venv\n!.venv/keep.txt", '.venv/bin/python', true],
      ["*.py\n!*.py", 'a.py', false],
      ["*.py\n!*.py\n*.py", 'a.py', true],
      # A rule skipped for a parent directory is not checked against that parent again, so
      # repeating an exclusion after an exception does not re-exclude what is inside it.
      ["d\n!d/keep\nd", 'd/keep', false],
      ["d\n!d/keep\nd", 'd/other', true],
      ["d\n!d/keep\n**/d", 'd/keep', false],
      ["node_modules\n!node_modules/local\n**/node_modules", 'node_modules/local/index.js', false],
      ["node_modules\n!node_modules/local\n**/node_modules", 'src/node_modules/index.js', true],
      ["d\n!d/sub\nd/sub/keep", 'd/sub/keep', true],
      ["d\n!d/sub\nd/sub/keep", 'd/sub/other', false],
      # Bracket expressions follow Go's regexp, POSIX classes included.
      ['[[:alpha:]]*', 'app.py', true],
      ['[[:alpha:]]*', '9.txt', false],
      ['[[:digit:][:upper:]]*', 'Upper.txt', true],
      ['[^a-m]*', 'zeta', true],
      ['[^a-m]*', 'alpha', false],
      ['[!a]*', '!x', true],
      ['\\d*', '9.txt', true],
      # Go regexp escapes, alternation and repetition reach Docker's regexp as they are.
      ['\\x41*', 'A1', true],
      ['\\x{55}*', 'Upper.txt', true],
      ['\\101*', 'A1', true],
      ['tab\\tx', "tab\tx", true],
      ['[\\x41-\\x5a]*', 'Upper.txt', true],
      ['\\Qa\\E.py', 'a.py', true],
      ['a|U*', 'app.py', true],
      ['a|U*', 'Upper.txt', true],
      ['a|U*', 'b.py', false],
      ['*.p{1}y', 'a.py', true],
      ['x{,2}*', 'x{,2}z', true],
      ['*.{py,txt}', 'a.{py,txt}', true],
      ['*.{py,txt}', 'a.py', false],
      ['Up$*', 'Up$1', true],
      ['Up$*', 'Up', false],
      # Comments, blank lines and "." match nothing.
      ["# a.py\n\n.", 'a.py', false],
      ["\u{feff}a.py\r\n", 'a.py', true]
    ].each do |rules, path, excluded|
      it "#{excluded ? 'excludes' : 'keeps'} #{path.inspect} for #{rules.inspect}" do
        expect(load_rules(dir, rules).excludes?(path)).to be(excluded)
      end
    end

    # Negated POSIX classes and \s/\S, alone, mixed and inside a negated class, as
    # moby/patternmatcher v0.6.1 matches them. Names have the pattern's length, so every row
    # reaches the class.
    [
      ['[[:^alpha:]]*', 'app.py', false],
      ['[[:^alpha:]]*', '9.txt', true],
      ['[[:^alpha:]]*', '_x', true],
      ['[[:^alpha:]]*', ' x', true],
      ['[[:^alpha:]]*', "\u{b}x", true],
      ['[[:^alpha:]]*', "\u{a0}x", true],
      ['[^[:^alpha:]]*', 'app.py', true],
      ['[^[:^alpha:]]*', '9.txt', false],
      ['[^[:^alpha:]]*', '_x', false],
      ['[^[:^alpha:]]*', ' x', false],
      ['[^[:^alpha:]]*', "\u{b}x", false],
      ['[^[:^alpha:]]*', "\u{a0}x", false],
      ['[a[:^alpha:]]x', 'ax', true],
      ['[a[:^alpha:]]x', 'bx', false],
      ['[a[:^alpha:]]x', 'Ax', false],
      ['[a[:^alpha:]]x', '1x', true],
      ['[a[:^alpha:]]x', '_x', true],
      ['[a[:^alpha:]]x', '.x', true],
      ['[a[:^alpha:]]x', ' x', true],
      ['[a[:^alpha:]]x', "\tx", true],
      ['[a[:^alpha:]]x', "\u{b}x", true],
      ['[a[:^alpha:]]x', "\u{a0}x", true],
      ['[^a[:^alpha:]]x', 'ax', false],
      ['[^a[:^alpha:]]x', 'bx', true],
      ['[^a[:^alpha:]]x', 'Ax', true],
      ['[^a[:^alpha:]]x', '1x', false],
      ['[^a[:^alpha:]]x', '_x', false],
      ['[^a[:^alpha:]]x', '.x', false],
      ['[^a[:^alpha:]]x', ' x', false],
      ['[^a[:^alpha:]]x', "\tx", false],
      ['[^a[:^alpha:]]x', "\u{b}x", false],
      ['[^a[:^alpha:]]x', "\u{a0}x", false],
      ['[[:^digit:][:^alpha:]]x', 'ax', true],
      ['[[:^digit:][:^alpha:]]x', 'bx', true],
      ['[[:^digit:][:^alpha:]]x', 'Ax', true],
      ['[[:^digit:][:^alpha:]]x', '1x', true],
      ['[[:^digit:][:^alpha:]]x', '_x', true],
      ['[[:^digit:][:^alpha:]]x', '.x', true],
      ['[[:^digit:][:^alpha:]]x', ' x', true],
      ['[[:^digit:][:^alpha:]]x', "\tx", true],
      ['[[:^digit:][:^alpha:]]x', "\u{b}x", true],
      ['[[:^digit:][:^alpha:]]x', "\u{a0}x", true],
      ['[^[:^digit:][:^alpha:]]x', 'ax', false],
      ['[^[:^digit:][:^alpha:]]x', 'bx', false],
      ['[^[:^digit:][:^alpha:]]x', 'Ax', false],
      ['[^[:^digit:][:^alpha:]]x', '1x', false],
      ['[^[:^digit:][:^alpha:]]x', '_x', false],
      ['[^[:^digit:][:^alpha:]]x', '.x', false],
      ['[^[:^digit:][:^alpha:]]x', ' x', false],
      ['[^[:^digit:][:^alpha:]]x', "\tx", false],
      ['[^[:^digit:][:^alpha:]]x', "\u{b}x", false],
      ['[^[:^digit:][:^alpha:]]x', "\u{a0}x", false],
      ['[[:^space:]]x', 'ax', true],
      ['[[:^space:]]x', 'bx', true],
      ['[[:^space:]]x', 'Ax', true],
      ['[[:^space:]]x', '1x', true],
      ['[[:^space:]]x', '_x', true],
      ['[[:^space:]]x', '.x', true],
      ['[[:^space:]]x', ' x', false],
      ['[[:^space:]]x', "\tx", false],
      ['[[:^space:]]x', "\u{b}x", false],
      ['[[:^space:]]x', "\u{a0}x", true],
      ['[[:^alpha:]\\S]x', 'ax', true],
      ['[[:^alpha:]\\S]x', 'bx', true],
      ['[[:^alpha:]\\S]x', 'Ax', true],
      ['[[:^alpha:]\\S]x', '1x', true],
      ['[[:^alpha:]\\S]x', '_x', true],
      ['[[:^alpha:]\\S]x', '.x', true],
      ['[[:^alpha:]\\S]x', ' x', true],
      ['[[:^alpha:]\\S]x', "\tx", true],
      ['[[:^alpha:]\\S]x', "\u{b}x", true],
      ['[[:^alpha:]\\S]x', "\u{a0}x", true],
      ['[^[:^space:]\\S]x', 'ax', false],
      ['[^[:^space:]\\S]x', 'bx', false],
      ['[^[:^space:]\\S]x', 'Ax', false],
      ['[^[:^space:]\\S]x', '1x', false],
      ['[^[:^space:]\\S]x', '_x', false],
      ['[^[:^space:]\\S]x', '.x', false],
      ['[^[:^space:]\\S]x', ' x', true],
      ['[^[:^space:]\\S]x', "\tx", true],
      ['[^[:^space:]\\S]x', "\u{b}x", false],
      ['[^[:^space:]\\S]x', "\u{a0}x", false],
      ['[[:^space:]\\S]x', 'ax', true],
      ['[[:^space:]\\S]x', 'bx', true],
      ['[[:^space:]\\S]x', 'Ax', true],
      ['[[:^space:]\\S]x', '1x', true],
      ['[[:^space:]\\S]x', '_x', true],
      ['[[:^space:]\\S]x', '.x', true],
      ['[[:^space:]\\S]x', ' x', false],
      ['[[:^space:]\\S]x', "\tx", false],
      ['[[:^space:]\\S]x', "\u{b}x", true],
      ['[[:^space:]\\S]x', "\u{a0}x", true],
      ['[^[:^space:]\\s]x', 'ax', false],
      ['[^[:^space:]\\s]x', 'bx', false],
      ['[^[:^space:]\\s]x', 'Ax', false],
      ['[^[:^space:]\\s]x', '1x', false],
      ['[^[:^space:]\\s]x', '_x', false],
      ['[^[:^space:]\\s]x', '.x', false],
      ['[^[:^space:]\\s]x', ' x', false],
      ['[^[:^space:]\\s]x', "\tx", false],
      ['[^[:^space:]\\s]x', "\u{b}x", true],
      ['[^[:^space:]\\s]x', "\u{a0}x", false],
      ['[\\s[:^alpha:]]x', 'ax', false],
      ['[\\s[:^alpha:]]x', 'bx', false],
      ['[\\s[:^alpha:]]x', 'Ax', false],
      ['[\\s[:^alpha:]]x', '1x', true],
      ['[\\s[:^alpha:]]x', '_x', true],
      ['[\\s[:^alpha:]]x', '.x', true],
      ['[\\s[:^alpha:]]x', ' x', true],
      ['[\\s[:^alpha:]]x', "\tx", true],
      ['[\\s[:^alpha:]]x', "\u{b}x", true],
      ['[\\s[:^alpha:]]x', "\u{a0}x", true],
      ['[^\\s[:^alpha:]]x', 'ax', true],
      ['[^\\s[:^alpha:]]x', 'bx', true],
      ['[^\\s[:^alpha:]]x', 'Ax', true],
      ['[^\\s[:^alpha:]]x', '1x', false],
      ['[^\\s[:^alpha:]]x', '_x', false],
      ['[^\\s[:^alpha:]]x', '.x', false],
      ['[^\\s[:^alpha:]]x', ' x', false],
      ['[^\\s[:^alpha:]]x', "\tx", false],
      ['[^\\s[:^alpha:]]x', "\u{b}x", false],
      ['[^\\s[:^alpha:]]x', "\u{a0}x", false],
      ['[a\\S]x', 'ax', true],
      ['[a\\S]x', 'bx', true],
      ['[a\\S]x', 'Ax', true],
      ['[a\\S]x', '1x', true],
      ['[a\\S]x', '_x', true],
      ['[a\\S]x', '.x', true],
      ['[a\\S]x', ' x', false],
      ['[a\\S]x', "\tx", false],
      ['[a\\S]x', "\u{b}x", true],
      ['[a\\S]x', "\u{a0}x", true],
      ['[^a\\S]x', 'ax', false],
      ['[^a\\S]x', 'bx', false],
      ['[^a\\S]x', 'Ax', false],
      ['[^a\\S]x', '1x', false],
      ['[^a\\S]x', '_x', false],
      ['[^a\\S]x', '.x', false],
      ['[^a\\S]x', ' x', true],
      ['[^a\\S]x', "\tx", true],
      ['[^a\\S]x', "\u{b}x", false],
      ['[^a\\S]x', "\u{a0}x", false],
      ['[^a\\s]x', 'ax', false],
      ['[^a\\s]x', 'bx', true],
      ['[^a\\s]x', 'Ax', true],
      ['[^a\\s]x', '1x', true],
      ['[^a\\s]x', '_x', true],
      ['[^a\\s]x', '.x', true],
      ['[^a\\s]x', ' x', false],
      ['[^a\\s]x', "\tx", false],
      ['[^a\\s]x', "\u{b}x", true],
      ['[^a\\s]x', "\u{a0}x", true],
      ['[\\s]x', 'ax', false],
      ['[\\s]x', 'bx', false],
      ['[\\s]x', 'Ax', false],
      ['[\\s]x', '1x', false],
      ['[\\s]x', '_x', false],
      ['[\\s]x', '.x', false],
      ['[\\s]x', ' x', true],
      ['[\\s]x', "\tx", true],
      ['[\\s]x', "\u{b}x", false],
      ['[\\s]x', "\u{a0}x", false],
      ['\\sx', 'ax', false],
      ['\\sx', 'bx', false],
      ['\\sx', 'Ax', false],
      ['\\sx', '1x', false],
      ['\\sx', '_x', false],
      ['\\sx', '.x', false],
      ['\\sx', ' x', true],
      ['\\sx', "\tx", true],
      ['\\sx', "\u{b}x", false],
      ['\\sx', "\u{a0}x", false],
      ['\\Sx', 'ax', true],
      ['\\Sx', 'bx', true],
      ['\\Sx', 'Ax', true],
      ['\\Sx', '1x', true],
      ['\\Sx', '_x', true],
      ['\\Sx', '.x', true],
      ['\\Sx', ' x', false],
      ['\\Sx', "\tx", false],
      ['\\Sx', "\u{b}x", true],
      ['\\Sx', "\u{a0}x", true]
    ].each do |rules, path, excluded|
      it "#{excluded ? 'excludes' : 'keeps'} #{path.inspect} for #{rules.inspect}" do
        expect(load_rules(dir, rules).excludes?(path)).to be(excluded)
      end
    end

    # Docker fails the build on each of these, so uploading the rest would fail open.
    [
      '[',
      '!',
      'abc\\',
      '[]a]',
      '[-a]',
      '[a-]',
      '[z-a]',
      '[[:foo:]]',
      '[[:^foo:]]',
      '[[:constructor:]]',
      'a{1001}*',
      'b{2,1}*',
      '*{2}',
      '\\1a'
    ].each do |rule|
      it "rejects #{rule.inspect}" do
        path = File.join(dir, '.dockerignore')
        File.write(path, "*.log\n#{rule}\n")

        expect { described_class.load(path) }.to raise_error(Daytona::Sdk::Error, /\.dockerignore:2: invalid pattern/)
      end
    end

    %w[constructor ^constructor toString ^foo].each do |name|
      it "rejects the class name #{name}" do
        path = File.join(dir, '.dockerignore')
        File.write(path, "[[:#{name}:]]\n")

        expect { described_class.load(path) }
          .to raise_error(Daytona::Sdk::Error, /#{Regexp.escape("unsupported character class [:#{name}:]")}/)
      end
    end

    it 'rejects Unicode classes' do
      # Docker accepts \p{Lu}, but there is no exact Ruby equivalent of Go's Unicode tables.
      path = File.join(dir, '.dockerignore')
      File.write(path, "\\p{Lu}*\n")

      expect { described_class.load(path) }.to raise_error(Daytona::Sdk::Error, /unsupported escape \\p/)
    end

    # Cases where Go's regexp and glob syntax differ from Ruby's, as moby/patternmatcher v0.6.1 decides them
    [
      ['a{01}*', 'a{01}x', true],
      ['a{1,02}*', 'a{1,02}x', true],
      ['*^{2}x', 'x', true],
      ['*\\b{2}x', 'x', true],
      ['a\\x{D800}*', 'a', false],
      ['[\\x{D800}a]', 'a', true],
      ['[^\\x{D800}]', 'a', true],
      ['a*\\', 'ab', false],
      ["x\n/!keep", 'keep', false],
      ["*\n/!keep", 'keep', false],
      ["*\n/!keep", 'other', true],
      ['/ a', 'a', true],
      ['a{1001}', 'a{1001}', true]
    ].each do |rules, path, excluded|
      it "#{excluded ? 'excludes' : 'keeps'} #{path.inspect} for #{rules.inspect} as Docker does" do
        expect(load_rules(dir, rules).excludes?(path)).to be(excluded)
      end
    end

    [
      '!/',
      '//!',
      '!/..',
      '*\\',
      'a{1001}*',
      '\\x{}*'
    ].each do |rule|
      it "rejects #{rule.inspect} as Docker does" do
        path = File.join(dir, '.dockerignore')
        File.write(path, "#{rule}\n")

        expect { described_class.load(path) }.to raise_error(Daytona::Sdk::Error, /\.dockerignore:1: invalid pattern/)
      end
    end

    it 'treats a backslash as a separator on Windows' do
      stub_const('File::ALT_SEPARATOR', '\\')

      dockerignore = load_rules(dir, "build\\out\n")

      expect(dockerignore.excludes?('build/out/a.o')).to be(true)
      expect(dockerignore.excludes?('build/keep.txt')).to be(false)
    end

    it 'never excludes the context root' do
      expect(load_rules(dir, '**').excludes?('.')).to be(false)
    end

    it 'loads a missing or empty .dockerignore as nil' do
      path = File.join(dir, '.dockerignore')
      expect(described_class.load(nil)).to be_nil
      expect(described_class.load(path)).to be_nil
      File.write(path, "# nothing\n\n")
      expect(described_class.load(path)).to be_nil
    end

    it 'does not filter paths outside the context' do
      context = File.join(dir, 'ctx')
      FileUtils.mkdir_p(context)
      outside = File.join(dir, 'elsewhere.txt')
      File.write(outside, 'outside')
      dockerignore = load_rules(context, "*\n")

      expect(dockerignore.relative(outside)).to be_nil
      expect(archive_names(dockerignore, outside)).to eq(['elsewhere.txt'])
    end
  end

  describe 'context entries' do
    it 'skips excluded entries and lists parents before children in name order' do
      write(File.join(dir, 'src/deep/b.py'), 'b')
      write(File.join(dir, 'src/a.pyc'), 'a')
      write(File.join(dir, 'a.pyc'), 'a')
      write(File.join(dir, 'app.py'), 'app')
      dockerignore = load_rules(dir, "*.pyc\n")
      base = File.basename(dir)

      expect(archive_names(dockerignore, dir)).to eq(
        [base, "#{base}/.dockerignore", "#{base}/app.py", "#{base}/src", "#{base}/src/a.pyc", "#{base}/src/deep",
         "#{base}/src/deep/b.py"]
      )
    end

    it 'brings the excluded parents of a re-included file' do
      write(File.join(dir, '.venv/lib/keep.txt'), 'keep')
      write(File.join(dir, '.venv/python3'), 'host interpreter')
      dockerignore = load_rules(dir, ".venv\n!.venv/lib/keep.txt\n")
      base = File.basename(dir)

      expect(archive_names(dockerignore, dir)).to eq(
        [base, "#{base}/.dockerignore", "#{base}/.venv", "#{base}/.venv/lib", "#{base}/.venv/lib/keep.txt"]
      )
    end

    it 'leaves out an excluded source entirely' do
      write(File.join(dir, '.venv/bin/python3'), 'host interpreter')
      dockerignore = load_rules(dir, ".venv\n")

      expect(archive_names(dockerignore, File.join(dir, '.venv'))).to eq([])
      expect(archive_names(dockerignore, File.join(dir, '.venv/bin/python3'))).to eq([])
    end

    it 'matches a nested source with the rules of its parent directories' do
      write(File.join(dir, 'd/keep'), 'keep')
      write(File.join(dir, 'd/other'), 'other')
      write(File.join(dir, 'd/sub/keep'), 'keep')
      reapplied = load_rules(dir, "d\n!d/keep\nd\n")

      expect(archive_names(reapplied, File.join(dir, 'd'))).to eq(%w[d d/keep])
      expect(archive_names(reapplied, File.join(dir, 'd/keep'))).to eq(['keep'])
      expect(archive_names(load_rules(dir, "d\n"), File.join(dir, 'd/sub/keep'))).to eq([])
    end

    it 'does not walk an excluded directory without exceptions' do
      write(File.join(dir, 'node_modules/pkg/index.js'), 'js')
      dockerignore = load_rules(dir, "node_modules\n!keep.txt\n")
      listed = []
      allow(Dir).to receive(:children).and_wrap_original do |original, path|
        listed << path
        original.call(path)
      end

      expect(archive_names(dockerignore, dir)).to eq([File.basename(dir), "#{File.basename(dir)}/.dockerignore"])
      expect(listed).to eq([dir])
    end

    it 'leaves out sockets, FIFOs and devices' do
      write(File.join(dir, 'app.py'), 'app')
      File.mkfifo(File.join(dir, 'fifo'))
      dockerignore = load_rules(dir, "*.log\n")
      base = File.basename(dir)

      expect(archive_names(dockerignore, dir)).to eq([base, "#{base}/.dockerignore", "#{base}/app.py"])
      expect(archive_names(dockerignore, File.join(dir, 'fifo'))).to eq([])
    end

    it 'names the source and its entries after the given name' do
      write(File.join(dir, 'src/app.py'), 'app')
      dockerignore = load_rules(dir, "*.log\n")

      expect(dockerignore.context_entries(File.join(dir, 'src'), 'src').map(&:last)).to eq(%w[src src/app.py])
      expect(dockerignore.context_entries(File.join(dir, 'src/app.py'), 'src/app.py').map(&:last)).to eq(['src/app.py'])
    end

    it 'keeps symlinks as links and does not follow them' do
      outside = File.join(dir, 'outside')
      write(File.join(outside, 'secret.txt'), 'secret')
      context = File.join(dir, 'ctx')
      FileUtils.mkdir_p(context)
      File.symlink(outside, File.join(context, 'link'))
      dockerignore = load_rules(context, "*.log\n")

      expect(archive_names(dockerignore, context)).to eq(%w[ctx ctx/.dockerignore ctx/link])
      expect(archive_names(dockerignore, File.join(context, 'link'))).to eq(['link'])
    end
  end
end
