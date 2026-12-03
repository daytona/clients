# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

# frozen_string_literal: true

require 'strscan'

module Daytona
  module Utils
    # Translates the Go regexp Docker builds for a `.dockerignore` pattern into a Ruby Regexp that
    # matches the same paths.
    #
    # Only the syntax that can reach Docker's regexp is handled: Docker escapes `.`, `+`, `(`, `)`
    # and `$`, but brackets, escapes, `|`, `{n,m}` and `^` reach it as they are. Ruby spells
    # several of these differently (`^` and `$` are line anchors, `{,n}` is a repetition, POSIX
    # classes are Unicode-aware), so everything is translated explicitly. Unicode classes (`\p`)
    # are not supported, so a pattern using one is rejected.
    class GoRegexp # rubocop:disable Metrics/ClassLength
      # Raised for a regexp Go rejects or that has no Ruby equivalent
      class Error < StandardError; end

      # POSIX classes Go's regexp accepts in brackets, as ASCII ranges
      POSIX_CLASSES = {
        'alnum' => [[0x30, 0x39], [0x41, 0x5a], [0x61, 0x7a]],
        'alpha' => [[0x41, 0x5a], [0x61, 0x7a]],
        'ascii' => [[0x00, 0x7f]],
        'blank' => [[0x09, 0x09], [0x20, 0x20]],
        'cntrl' => [[0x00, 0x1f], [0x7f, 0x7f]],
        'digit' => [[0x30, 0x39]],
        'graph' => [[0x21, 0x7e]],
        'lower' => [[0x61, 0x7a]],
        'print' => [[0x20, 0x7e]],
        'punct' => [[0x21, 0x2f], [0x3a, 0x40], [0x5b, 0x60], [0x7b, 0x7e]],
        'space' => [[0x09, 0x0d], [0x20, 0x20]],
        'upper' => [[0x41, 0x5a]],
        'word' => [[0x30, 0x39], [0x41, 0x5a], [0x61, 0x7a], [0x5f, 0x5f]],
        'xdigit' => [[0x30, 0x39], [0x41, 0x46], [0x61, 0x66]]
      }.freeze
      # Go's Perl classes; \s is narrower than POSIX space
      PERL_CLASSES = {
        'd' => POSIX_CLASSES['digit'],
        's' => [[0x09, 0x0a], [0x0c, 0x0d], [0x20, 0x20]],
        'w' => POSIX_CLASSES['word']
      }.freeze
      CONTROL_ESCAPES = { 'a' => 0x07, 'f' => 0x0c, 'n' => 0x0a, 'r' => 0x0d, 't' => 0x09, 'v' => 0x0b }.freeze
      WORD = '[0-9A-Za-z_]'
      # Go's ASCII word boundaries, independent of the string's encoding
      ASSERTIONS = {
        'A' => '\A',
        'z' => '\z',
        'b' => "(?:(?<=#{WORD})(?!#{WORD})|(?<!#{WORD})(?=#{WORD}))",
        'B' => "(?:(?<=#{WORD})(?=#{WORD})|(?<!#{WORD})(?!#{WORD}))"
      }.freeze
      # Go's limit on repetition counts
      MAX_REPEAT = 1000
      MAX_RUNE = 0x10FFFF
      SURROGATES = (0xD800..0xDFFF)
      # Matches nothing
      NEVER = '(?:(?!))'
      private_constant :POSIX_CLASSES, :PERL_CLASSES, :CONTROL_ESCAPES, :WORD, :ASSERTIONS, :MAX_REPEAT, :MAX_RUNE,
                       :SURROGATES, :NEVER

      # @param regex [String] A Go regexp as Docker builds it
      # @return [Regexp] The Ruby equivalent
      # @raise [GoRegexp::Error] If Go rejects the regexp, or it has no Ruby equivalent
      def self.compile(regex) # rubocop:disable Metrics/MethodLength
        raise Error, 'invalid UTF-8' unless regex.valid_encoding?

        translated = new(regex).translate
        verbose = $VERBOSE
        begin
          # Go accepts overlapping class ranges, which Ruby warns about
          $VERBOSE = nil
          Regexp.new(translated)
        rescue RegexpError => e
          raise Error, e.message
        ensure
          $VERBOSE = verbose
        end
      end

      def initialize(regex)
        @scanner = StringScanner.new(regex)
        @out = +''
        # :none where a repetition has nothing to repeat, :repeat right after one
        @last = :none
      end

      def translate # rubocop:disable Metrics/AbcSize, Metrics/CyclomaticComplexity, Metrics/MethodLength
        until @scanner.eos?
          char = @scanner.getch
          case char
          when '[' then atom(translate_class)
          when '\\' then translate_escape
          when '{' then translate_brace
          when '*', '?' then repeat(char)
          when '|' then emit('|', :none)
          when '(' then emit('(?:', :none)
          when ')' then atom(')')
          when '^' then atom('\A')
          when '$' then atom('\z')
          when '.' then atom('.')
          else atom(literal(char.ord))
          end
        end
        @out
      end

      private

      # The next character, without consuming it (`StringScanner#peek` counts bytes)
      def next_char
        @scanner.check(/./m) || ''
      end

      def emit(fragment, kind)
        @out << fragment
        @last = kind
      end

      def atom(fragment)
        emit(fragment, :atom)
      end

      def repeat(operator)
        raise Error, 'missing argument to repetition operator' if @last == :none
        raise Error, 'invalid nested repetition operator' if @last == :repeat

        emit(operator, :repeat)
      end

      # A Go repetition `{n}`, `{n,}` or `{n,m}`; any other `{`, including one whose count has a
      # leading zero, is a literal
      def translate_brace # rubocop:disable Metrics/CyclomaticComplexity, Metrics/PerceivedComplexity
        match = @scanner.scan(/(0|[1-9]\d*)(,(0|[1-9]\d*)?)?\}/)
        return atom('\{') unless match

        low = @scanner[1].to_i
        high = @scanner[2] && @scanner[3] ? @scanner[3].to_i : nil
        high = low if @scanner[2].nil?
        raise Error, "invalid repeat count {#{match}" if low > MAX_REPEAT || (high && (high > MAX_REPEAT || high < low))

        repeat("{#{match}")
      end

      def translate_escape # rubocop:disable Metrics/AbcSize, Metrics/CyclomaticComplexity, Metrics/MethodLength, Metrics/PerceivedComplexity
        char = next_char
        raise Error, 'trailing backslash at end of expression' if char.empty?

        if (code = escaped_char)
          atom(literal(code))
        elsif PERL_CLASSES.key?(char.downcase)
          @scanner.getch
          set = PERL_CLASSES[char.downcase]
          atom(char == char.downcase ? class_of(set, []) : class_of([], [set]))
        elsif ASSERTIONS.key?(char)
          @scanner.getch
          atom(ASSERTIONS[char])
        elsif char == 'Q'
          @scanner.getch
          text = @scanner.scan_until(/\\E/)
          text = text ? text[0..-3] : @scanner.rest.tap { @scanner.terminate }
          atom(text.each_char.map { |c| literal(c.ord) }.join)
        else
          raise Error, "unsupported escape \\#{char}"
        end
      end

      # Reads the escape after a backslash when it stands for a single character, or returns nil
      def escaped_char # rubocop:disable Metrics/MethodLength
        char = next_char
        if CONTROL_ESCAPES.key?(char)
          @scanner.getch
          CONTROL_ESCAPES[char]
        elsif char == 'x'
          @scanner.getch
          hex_escape
        elsif char.match?(/[0-7]/)
          octal_escape
        elsif char.match?(/[0-9A-Za-z]/)
          nil
        elsif !char.ascii_only?
          raise Error, "invalid escape \\#{char}"
        else
          @scanner.getch.ord
        end
      end

      def hex_escape
        digits = @scanner.scan(/\{([0-9A-Fa-f]+)\}/) ? @scanner[1] : @scanner.scan(/[0-9A-Fa-f]{2}/)
        raise Error, 'invalid escape \\x' if digits.nil? || digits.to_i(16) > MAX_RUNE

        digits.to_i(16)
      end

      def octal_escape
        digits = @scanner.scan(/[0-7]{1,3}/)
        # A single non-zero digit would be a backreference, which Go does not support
        raise Error, "invalid escape \\#{digits}" if digits.length == 1 && digits != '0'

        digits.to_i(8)
      end

      # Translates a Go bracket expression, starting after its `[`
      def translate_class # rubocop:disable Metrics/AbcSize, Metrics/CyclomaticComplexity, Metrics/MethodLength
        negated = !@scanner.scan('^').nil?
        ranges = []
        complements = []
        first = true
        loop do
          raise Error, 'missing closing ]' if @scanner.eos?
          break @scanner.getch if !first && next_char == ']'

          first = false
          next if named_class?(ranges, complements) || perl_class?(ranges, complements)

          low = class_char
          high = low
          if @scanner.check(/-[^\]]/)
            @scanner.getch
            high = class_char
            raise Error, 'invalid character class range' if high < low
          end
          ranges << [low, high]
        end
        class_of(ranges, complements, negated:)
      end

      def named_class?(ranges, complements)
        return false unless @scanner.check(/\[:(.*?):\]/m)

        name = @scanner[1]
        class_name = name.delete_prefix('^')
        raise Error, "unsupported character class [:#{name}:]" unless POSIX_CLASSES.key?(class_name)

        @scanner.pos += name.bytesize + 4
        name.start_with?('^') ? complements << POSIX_CLASSES[class_name] : ranges.concat(POSIX_CLASSES[class_name])
        true
      end

      def perl_class?(ranges, complements)
        escape = @scanner.check(/\\[dDsSwW]/)
        return false unless escape

        @scanner.pos += 2
        set = PERL_CLASSES[escape[1].downcase]
        escape[1] == escape[1].upcase ? complements << set : ranges.concat(set)
        true
      end

      def class_char
        char = @scanner.getch
        raise Error, 'missing closing ]' if char.nil?
        return char.ord unless char == '\\'

        code = escaped_char
        raise Error, "unsupported escape \\#{next_char} in a character class" if code.nil?

        code
      end

      # A Ruby class holding `ranges` plus the complement of each set in `complements`
      def class_of(ranges, complements, negated: false)
        body = class_body(ranges) + complements.map { |set| "[^#{class_body(set)}]" }.join
        # Every range was a surrogate, which no text holds.
        return negated ? '(?m:.)' : NEVER if body.empty?

        negated ? "[^#{body}]" : "[#{body}]"
      end

      def class_body(ranges)
        without_surrogates(ranges).map do |low, high|
          low == high ? literal(low) : "#{literal(low)}-#{literal(high)}"
        end.join
      end

      # Go accepts surrogates, which never match UTF-8 text, and Ruby cannot spell them
      def without_surrogates(ranges)
        ranges.flat_map do |low, high|
          next [[low, high]] if high < SURROGATES.first || low > SURROGATES.last

          [[low, SURROGATES.first - 1], [SURROGATES.last + 1, high]].reject { |l, h| l > h }
        end
      end

      def literal(code)
        SURROGATES.cover?(code) ? NEVER : format('\\u{%x}', code)
      end
    end
  end
end
