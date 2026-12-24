# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

# frozen_string_literal: true

require 'pathname'
require_relative 'go_glob'
require_relative 'go_regexp'

module Daytona
  module Utils
    # The `.dockerignore` rules of one build context.
    #
    # Matching follows Docker's own rules (moby/patternmatcher and the BuildKit context walker),
    # not `.gitignore` rules: every pattern is anchored at the context root, `*` and `?` never
    # cross a `/`, `**` spans any number of directories, a later `!` rule re-includes what an
    # earlier rule excluded, and a rule that matches a directory excludes everything below it. A
    # pattern Docker rejects fails the upload instead of being skipped.
    class DockerIgnore # rubocop:disable Metrics/ClassLength
      # One compiled pattern
      class Pattern
        attr_reader :cleaned
        attr_reader :exclusion

        def initialize(cleaned, exclusion, match_type, regex)
          @cleaned = cleaned
          @exclusion = exclusion
          @match_type = match_type
          @regex = regex
        end

        def match?(path)
          case @match_type
          when :exact then path == @cleaned
          when :prefix then path.start_with?(@cleaned[0..-3])
          when :suffix
            suffix = @cleaned[2..]
            path.end_with?(suffix) || (suffix.start_with?('/') && path == suffix[1..])
          else
            # Like Go's MatchString, the regexp may match anywhere; its own anchors decide.
            @regex.match?(path.valid_encoding? ? path : path.scrub)
          end
        end

        def without_trailing_glob
          @cleaned.delete_suffix('/**').delete_suffix('/*')
        end
      end

      # Regexp metacharacters Docker escapes so that they match literally. Its escape table is meant
      # to cover "{", "|" and "}" too but overflows for them, so those reach the regexp unescaped.
      LITERAL_REGEX_CHARS = '.+()$'
      # Characters that make a pattern more than a plain path prefix
      WILDCARD_CHARS = /[*\[\]?^\\]/
      # Go's unicode.IsSpace, which strings.TrimSpace strips
      SPACE = "\t\n\v\f\r \u0085\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000"
      TRIM_SPACE = /\A[#{SPACE}]+|[#{SPACE}]+\z/
      private_constant :LITERAL_REGEX_CHARS, :WILDCARD_CHARS, :SPACE, :TRIM_SPACE

      # @return [String] The absolute build context root
      attr_reader :context_root

      # Reads the rules at `dockerignore_path`
      #
      # @param dockerignore_path [String, nil] The `.dockerignore` to read
      # @return [DockerIgnore, nil] The rules, or nil when there is no such file or it has no rules,
      #   so that callers keep the unfiltered behaviour for contexts without a `.dockerignore`
      # @raise [Sdk::Error] If the file holds a pattern Docker rejects
      def self.load(dockerignore_path)
        return nil if dockerignore_path.nil? || !File.file?(dockerignore_path)

        patterns = parse(File.binread(dockerignore_path).force_encoding(Encoding::UTF_8), dockerignore_path)
        return nil if patterns.empty?

        new(File.dirname(File.expand_path(dockerignore_path)), patterns)
      end

      # Parses `.dockerignore` content into patterns, in file order
      #
      # @param content [String] The file content
      # @param source [String] The file name, for error messages
      # @return [Array<Pattern>]
      # @raise [Sdk::Error] If a line holds a pattern Docker rejects
      def self.parse(content, source) # rubocop:disable Metrics/AbcSize, Metrics/CyclomaticComplexity, Metrics/MethodLength, Metrics/PerceivedComplexity
        patterns = []
        content.split("\n", -1).each_with_index do |raw_line, line_number|
          line = raw_line.delete_suffix("\r")
          line = line.byteslice(3..) if line_number.zero? && line.b.start_with?("\xEF\xBB\xBF".b)
          next if line.start_with?('#')

          line = trim_space(line)
          next if line.empty?

          # On Windows a backslash is a path separator, never an escape.
          line = line.tr('\\', '/') if File::ALT_SEPARATOR == '\\'
          exclusion = line.start_with?('!')
          line = trim_space(line[1..]) if exclusion
          line = clean(line) unless line.empty?
          begin
            pattern = read_pattern(exclusion ? "!#{line}" : line)
            patterns << pattern if pattern
          rescue GoRegexp::Error => e
            raise Sdk::Error,
                  "#{source}:#{line_number + 1}: invalid pattern #{trim_space(raw_line).inspect}: #{e.message}"
          end
        end
        patterns
      end

      # Reads one pattern the way Docker's matcher does. It cleans the pattern again, `!` included,
      # and reads the `!` anew, so `!/` becomes the illegal `!` and `/!a` re-includes `a`.
      #
      # @return [Pattern, nil] The pattern, or nil when it is left empty
      def self.read_pattern(line)
        line = trim_space(line)
        return nil if line.empty?

        line = clean(line, strip_root: false)
        exclusion = line.start_with?('!')
        if exclusion
          raise GoRegexp::Error, 'illegal exclusion pattern: "!"' if line.length == 1

          line = line[1..]
        end
        compile(line, exclusion)
      end

      # Lexically cleans a pattern the way Go's `filepath.Clean` does. With `strip_root`, a leading
      # slash is dropped as the ignore file reader does: every pattern is relative to the context root.
      def self.clean(path, strip_root: true) # rubocop:disable Metrics/AbcSize, Metrics/CyclomaticComplexity, Metrics/MethodLength, Metrics/PerceivedComplexity
        rooted = path.start_with?('/')
        parts = []
        path.split('/').each do |part|
          next if part.empty? || part == '.'

          if part == '..'
            if !parts.empty? && parts.last != '..' then parts.pop
            elsif !rooted then parts << part
            end
            next
          end
          parts << part
        end
        cleaned = parts.join('/')
        return rooted ? '/' : '.' if cleaned.empty?

        rooted && !strip_root ? "/#{cleaned}" : cleaned
      end

      # Translates one pattern into a matcher, raising if Docker would reject it
      def self.compile(cleaned, exclusion) # rubocop:disable Metrics/AbcSize, Metrics/CyclomaticComplexity, Metrics/MethodLength, Metrics/PerceivedComplexity
        # Docker checks the syntax with Go's filepath.Match against ".".
        raise GoRegexp::Error, 'syntax error in pattern' if GoGlob.bad_pattern?(cleaned)

        regex = +'^'
        match_type = :exact
        chars = cleaned.chars
        position = 0
        index = 0
        while position < chars.length
          char = chars[position]
          position += 1
          if char == '*' && chars[position] == '*'
            position += 1
            # "**/" behaves like "**".
            position += 1 if chars[position] == '/'
            if position == chars.length && match_type == :exact
              match_type = :prefix
            elsif position == chars.length
              regex << '.*'
              match_type = :regex
            else
              regex << '(.*/)?'
              match_type = :regex
            end
            match_type = :suffix if index.zero?
          elsif char == '*'
            regex << '[^/]*'
            match_type = :regex
          elsif char == '?'
            regex << '[^/]'
            match_type = :regex
          elsif LITERAL_REGEX_CHARS.include?(char)
            regex << "\\#{char}"
          elsif char == '\\'
            if position < chars.length
              regex << "\\#{chars[position]}"
              position += 1
              match_type = :regex
            else
              regex << '\\'
            end
          elsif ['[', ']'].include?(char)
            regex << char
            match_type = :regex
          else
            regex << char
          end
          index += 1
        end

        return Pattern.new(cleaned, exclusion, match_type, nil) unless match_type == :regex

        # Docker's regexp is a Go one. Translate it so that it matches the same paths in Ruby.
        Pattern.new(cleaned, exclusion, match_type, GoRegexp.compile("#{regex}$"))
      end

      def self.trim_space(text)
        return text.gsub(TRIM_SPACE, '') if text.valid_encoding?

        text.b.gsub(/\A[\t\n\v\f\r ]+|[\t\n\v\f\r ]+\z/n, '').force_encoding(Encoding::UTF_8)
      end

      private_class_method :parse, :read_pattern, :clean, :compile, :trim_space

      # @param context_root [String] The absolute build context root
      # @param patterns [Array<Pattern>] The rules, in file order
      def initialize(context_root, patterns)
        @context_root = context_root
        @real_context_root = DockerIgnore.real_path(context_root)
        @patterns = patterns
        exclusions = patterns.select(&:exclusion)
        @has_exclusions = !exclusions.empty?
        @only_prefix_exclusions = exclusions.none? { |pattern| pattern.without_trailing_glob.match?(WILDCARD_CHARS) }
      end

      # Returns `path` relative to the context root with `/` separators, or nil when it lies outside.
      #
      # Links in the parent directories of `path` are resolved first and the result is taken against
      # the resolved context root, so a path that reaches a file through a linked directory gets the
      # name the file has in the context. The last element is not resolved: a link is named by itself.
      #
      # @param path [String]
      # @return [String, nil]
      def relative(path)
        absolute = File.expand_path(path)
        return '.' if absolute == @context_root

        resolved = File.join(DockerIgnore.real_path(File.dirname(absolute)), File.basename(absolute))
        DockerIgnore.relative_to(resolved, @real_context_root)
      end

      # Every name `path` has in the context: the one {#relative} returns and the one it is written
      # with. A source is left out when the rules exclude either name, since Docker sends it under
      # neither. Empty when `path` lies outside the context.
      #
      # @param path [String]
      # @return [Array<String>]
      def relatives(path)
        [relative(path), DockerIgnore.relative_to(File.expand_path(path), @context_root)].compact.uniq
      end

      # @param path [String]
      # @return [String] `path` with every link resolved, or as given when it cannot be resolved
      def self.real_path(path)
        File.realpath(path)
      rescue SystemCallError
        File.expand_path(path)
      end

      # @param absolute [String]
      # @param root [String]
      # @return [String, nil] `absolute` relative to `root` with `/` separators, or nil when outside
      def self.relative_to(absolute, root)
        relative = lexical_relative(absolute, root)
        # On a case-insensitive file system the two can name the same directory in different cases,
        # for example through a link whose target spells the context in another case.
        relative = relative_by_same_file(absolute, root) if relative.nil?
        relative && on_disk_relative(root, relative)
      end

      # @param absolute [String]
      # @param root [String]
      # @return [String, nil] `absolute` relative to `root` as written, or nil when outside
      def self.lexical_relative(absolute, root)
        relative = Pathname.new(absolute).relative_path_from(Pathname.new(root)).to_s
        relative = relative.tr(File::ALT_SEPARATOR, '/') if File::ALT_SEPARATOR
        relative == '..' || relative.start_with?('../') ? nil : relative
      rescue ArgumentError
        # A different drive on Windows
        nil
      end

      # Finds `root` among `absolute` and its parent directories by file identity, and returns
      # `absolute` relative to it. `absolute` itself is not followed if it is a link.
      #
      # @param absolute [String]
      # @param root [String]
      # @return [String, nil]
      def self.relative_by_same_file(absolute, root) # rubocop:disable Metrics/CyclomaticComplexity, Metrics/MethodLength
        return nil unless File.directory?(root)
        return '.' if !File.symlink?(absolute) && same_file?(absolute, root)

        directory = File.dirname(absolute)
        loop do
          if same_file?(directory, root)
            relative = Pathname.new(absolute).relative_path_from(Pathname.new(directory)).to_s
            return File::ALT_SEPARATOR ? relative.tr(File::ALT_SEPARATOR, '/') : relative
          end
          return nil if File.dirname(directory) == directory

          directory = File.dirname(directory)
        end
      rescue SystemCallError, ArgumentError
        nil
      end

      # File IDs Windows reports for a file it cannot name by one: all ones in 64 and in 128 bits
      WINDOWS_NO_FILE_ID = [(2**64) - 1, (2**128) - 1].freeze
      private_constant :WINDOWS_NO_FILE_ID

      # Whether an inode number or Windows file ID names a single file. A file system without them
      # reports 0, and Windows reports all ones for a file whose ID it cannot give.
      #
      # @param file_id [Integer]
      # @param windows [Boolean]
      # @return [Boolean]
      def self.known_file_id?(file_id, windows: Gem.win_platform?)
        file_id != 0 && !(windows && WINDOWS_NO_FILE_ID.include?(file_id))
      end

      # Whether two paths are the same file. Their device and inode decide when both name a single
      # file; otherwise the paths are compared with every link resolved, and two entries of which
      # one is a link, compared without following it, are never the same.
      #
      # @param first [String]
      # @param second [String]
      # @param follow [Boolean]
      # @return [Boolean]
      def self.same_file?(first, second, follow: true) # rubocop:disable Metrics/CyclomaticComplexity, Metrics/PerceivedComplexity
        stats = [first, second].map { |path| follow ? stat_or_nil(path) : lstat_or_nil(path) }
        return false if stats.include?(nil)
        return same_identity?(*stats) if stats.all? { |stat| known_file_id?(stat.ino) }
        return false if !follow && stats.any?(&:symlink?)

        canonical_path(first) == canonical_path(second)
      rescue SystemCallError
        false
      end

      # The path with every link resolved. On Windows File.realpath keeps the spelling it is given, so
      # File.expand_path also gives the last component its long name, without trailing dots or spaces;
      # both sides of a comparison use the same form.
      #
      # @param path [String]
      # @return [String]
      def self.canonical_path(path)
        real = File.realpath(path)
        Gem.win_platform? ? File.expand_path(real) : real
      end

      # Whether the entry `other` may be the one `path` opens, for finding the name a directory lists.
      # Links are compared, not followed. Without usable file IDs on both, two entries whose names
      # differ only in case count as the same: a name that opens an entry but is not listed can only
      # be such an alias. Any other pair is compared as {same_file?} does.
      #
      # @param path [String]
      # @param other [String]
      # @param same_case [Boolean] Whether the two names differ only in case
      # @return [Boolean]
      def self.may_be_same_entry?(path, other, same_case:)
        stats = [path, other].map { |entry| lstat_or_nil(entry) }
        return false if stats.include?(nil)
        return same_identity?(*stats) if stats.all? { |stat| known_file_id?(stat.ino) }

        same_case || trailing_dot_alias?(path, other) || same_file?(path, other, follow: false)
      end

      # Whether `path` names `other` once Windows drops the trailing dots and spaces it ignores when it
      # opens a name. File.realpath keeps the spelling it is given on Windows, so without usable file
      # IDs such a pair is taken as the same rather than left unmatched.
      #
      # @param path [String]
      # @param other [String]
      # @return [Boolean]
      def self.trailing_dot_alias?(path, other)
        return false unless Gem.win_platform?

        name = File.basename(path)
        stripped = name.sub(/[. ]+\z/, '')
        stripped != name && stripped.casecmp?(File.basename(other))
      end

      def self.same_identity?(first, second)
        first.dev == second.dev && first.ino == second.ino
      end

      def self.stat_or_nil(path)
        File.stat(path)
      rescue SystemCallError
        nil
      end

      def self.lstat_or_nil(path)
        File.lstat(path)
      rescue SystemCallError
        nil
      end

      # Spells each element of `relative` as its directory lists it. On a case-insensitive file
      # system a path written in another case opens the same file, and the rules must see the name
      # Docker's walk would. An element that does not exist is left as written.
      #
      # @param root [String]
      # @param relative [String]
      # @return [String]
      def self.on_disk_relative(root, relative)
        return relative if relative == '.'

        current = root
        relative.split('/').map do |part|
          listed = listed_name(current, part)
          current = File.join(current, listed)
          listed
        end.join('/')
      end

      # The name `directory` lists for its entry `name`: `name` itself when it is listed, else the
      # listed entry that is the same file (another case, a Windows short name or another Unicode
      # form), else `name`. Links are compared, not followed.
      #
      # @param directory [String]
      # @param name [String]
      # @return [String]
      def self.listed_name(directory, name) # rubocop:disable Metrics/CyclomaticComplexity, Metrics/PerceivedComplexity
        path = File.join(directory, name)
        return name unless File.exist?(path) || File.symlink?(path)
        return name unless may_be_alias?(directory, name)

        entries = Dir.children(directory)
        return name if entries.include?(name)

        entries.sort_by { |entry| entry.casecmp?(name) ? 0 : 1 }.find do |entry|
          may_be_same_entry?(path, File.join(directory, entry), same_case: entry.casecmp?(name))
        end || name
      rescue SystemCallError
        name
      end

      # Whether `name` may open an entry `directory` lists under another name. That needs a
      # case-insensitive file system, a Windows short name (which holds a `~`) or a non-ASCII name;
      # an ASCII name whose other case is not the same entry is the listed name.
      #
      # @param directory [String]
      # @param name [String]
      # @return [Boolean]
      def self.may_be_alias?(directory, name)
        return true if !name.ascii_only? || name.include?('~')
        # Windows drops a trailing dot or space when it opens a name.
        return true if Gem.win_platform? && name.end_with?('.', ' ')

        swapped = name.swapcase
        return false if swapped == name

        may_be_same_entry?(File.join(directory, name), File.join(directory, swapped), same_case: true)
      end

      # Matches a context-relative path the way BuildKit does while it walks the context.
      #
      # @param relative [String] The context-relative path
      # @param parent [Array<Boolean>, nil] Per pattern, whether it matched the parent directory (nil
      #   for an entry at the context root). A pattern that matched a parent applies to every entry
      #   below it, and one skipped at the parent is checked against the entry itself only.
      # @return [Array(Boolean, Array<Boolean>)] Whether the path is excluded, and the per-pattern
      #   results to pass on to its children
      def match(relative, parent)
        excluded = false
        results = @patterns.each_with_index.map do |pattern, index|
          matched = !parent.nil? && parent[index]
          # An exclusion can only change an excluded path, an inclusion an included one.
          next false if !matched && pattern.exclusion != excluded

          matched ||= pattern.match?(relative)
          excluded = !pattern.exclusion if matched
          matched
        end
        [excluded, results]
      end

      # Whether a context-relative path is excluded, given the directories above it
      #
      # @param relative [String]
      # @return [Boolean]
      def excludes?(relative)
        # Docker never excludes the context root itself.
        return false if relative == '.'

        parts = relative.split('/')
        parent = nil
        (1...parts.length).each { |depth| parent = match(parts[0, depth].join('/'), parent)[1] }
        match(relative, parent)[0]
      end

      # Whether a later `!` rule could re-include something inside an excluded directory
      #
      # @param relative_dir [String]
      # @return [Boolean]
      def may_include_below?(relative_dir)
        return false unless @has_exclusions
        return true unless @only_prefix_exclusions

        dir_slash = "#{relative_dir}/"
        @patterns.any? { |pattern| pattern.exclusion && "#{pattern.without_trailing_glob}/".start_with?(dir_slash) }
      end

      # Lists `[local path, name]` for every entry of a source that the rules keep, parents before
      # children and siblings in name order. The source is named `name` and the entries below it
      # `name/...`. Symlinks are kept as links and never followed, entries that are neither a
      # regular file, a directory nor a symlink (sockets, FIFOs, devices) are left out, and a source
      # outside the context root is not filtered at all. A source reached through a linked directory
      # is matched by the name of what it reaches as well as by its own (see {#relatives}), and left
      # out when either is excluded, as a directory walk leaves out an excluded entry.
      #
      # @param source_path [String] The file or directory to archive
      # @param name [String] The name of the source in the archive
      # @return [Array<Array(String, String)>]
      def context_entries(source_path, name = File.basename(File.expand_path(source_path))) # rubocop:disable Metrics/AbcSize, Metrics/MethodLength
        source_path = File.expand_path(source_path)
        views = []
        relatives(source_path).each do |relative|
          parent = nil
          if relative != '.'
            # Match the directories above the source as BuildKit's walk from the context root would.
            parts = relative.split('/')
            (1...parts.length).each do |depth|
              ancestor = parts[0, depth].join('/')
              excluded, parent = match(ancestor, parent)
              return [] if excluded && !may_include_below?(ancestor)
            end
          end
          views << [relative, parent]
        end
        entries = []
        walk(source_path, name, views, [], entries)
        entries
      end

      private

      # An excluded directory that is archived only if something below it is re-included
      PendingDir = Struct.new(:local_path, :name, :emitted)
      private_constant :PendingDir

      # @param views [Array<Array(String, Array<Boolean>)>] Each context-relative name of the entry
      #   and, per pattern, whether it matched the entry's parent directory (nil at the root)
      def walk(local_path, name, views, pending, entries) # rubocop:disable Metrics/AbcSize, Metrics/CyclomaticComplexity, Metrics/MethodLength, Metrics/PerceivedComplexity
        type = File.lstat(local_path).ftype
        # A socket cannot be archived, and reading a FIFO or a device would block or never end.
        return unless %w[file directory link].include?(type)

        is_dir = type == 'directory'
        # An entry is kept only when the rules keep it under each of its names.
        excluded = false
        may_include_below = true
        child_views = views.map do |relative, parent|
          next [relative, nil] if relative == '.'

          view_excluded, results = match(relative, parent)
          if view_excluded
            excluded = true
            may_include_below &&= may_include_below?(relative)
          end
          [relative, results]
        end
        if excluded
          return if !is_dir || !may_include_below

          pending = [*pending, PendingDir.new(local_path, name, false)]
        else
          pending.each do |directory|
            next if directory.emitted

            directory.emitted = true
            entries << [directory.local_path, directory.name]
          end
          pending = []
          entries << [local_path, name]
        end
        return unless is_dir

        Dir.children(local_path).sort.each do |child|
          grandchild_views = child_views.map do |relative, results|
            [relative == '.' ? child : "#{relative}/#{child}", results]
          end
          walk(File.join(local_path, child), "#{name}/#{child}", grandchild_views, pending, entries)
        end
      end
    end
  end
end
