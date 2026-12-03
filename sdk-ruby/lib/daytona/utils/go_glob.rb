# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

# frozen_string_literal: true

module Daytona
  module Utils
    # Go's `filepath.Match(pattern, ".")`, which Docker calls to check the syntax of a
    # `.dockerignore` pattern. It reports a malformed part only when matching reaches it, so it is
    # followed step by step here rather than by checking the whole pattern.
    module GoGlob # rubocop:disable Metrics/ModuleLength
      SEPARATOR = 0x2f
      NAME = [0x2e].freeze
      RUNE_ERROR = 0xFFFD
      private_constant :SEPARATOR, :NAME, :RUNE_ERROR

      # Whether Go's `filepath.Match` rejects `pattern`
      #
      # @param pattern [String]
      # @return [Boolean]
      def self.bad_pattern?(pattern) # rubocop:disable Metrics/AbcSize, Metrics/CyclomaticComplexity, Metrics/MethodLength, Metrics/PerceivedComplexity
        pattern = pattern.b.bytes
        name = NAME
        until pattern.empty?
          star, chunk, pattern = scan_chunk(pattern)
          return false if star && chunk.empty?

          rest, ok, bad = match_chunk(chunk, name)
          if ok && (rest.empty? || !pattern.empty?)
            name = rest
            next
          end
          return true if bad
          return false unless star

          matched = false
          (0...name.length).each do |i|
            break if name[i] == SEPARATOR

            rest, ok, bad = match_chunk(chunk, name[(i + 1)..])
            next if ok && pattern.empty? && !rest.empty?

            if ok
              name = rest
              matched = true
              break
            end
            return true if bad
          end
          return false unless matched
        end
        false
      end

      def self.scan_chunk(pattern) # rubocop:disable Metrics/CyclomaticComplexity, Metrics/MethodLength
        star = false
        while pattern.first == 0x2a
          pattern = pattern.drop(1)
          star = true
        end
        in_range = false
        i = 0
        while i < pattern.length
          case pattern[i]
          when 0x5c then i += 1 if i + 1 < pattern.length
          when 0x5b then in_range = true
          when 0x5d then in_range = false
          when 0x2a then return [star, pattern[0...i], pattern[i..]] unless in_range
          end
          i += 1
        end
        [star, pattern, []]
      end

      # Returns [rest, ok, bad pattern]
      def self.match_chunk(chunk, str) # rubocop:disable Metrics/AbcSize, Metrics/CyclomaticComplexity, Metrics/MethodLength, Metrics/PerceivedComplexity
        failed = false
        until chunk.empty?
          failed ||= str.empty?
          case chunk.first
          when 0x5b
            rune = nil
            unless failed
              rune, size = decode_rune(str)
              str = str.drop(size)
            end
            chunk, matched, bad = match_class(chunk.drop(1), rune)
            return [[], false, true] if bad

            failed ||= !matched
          when 0x3f
            unless failed
              failed = str.first == SEPARATOR
              str = str.drop(decode_rune(str)[1])
            end
            chunk = chunk.drop(1)
          else
            if chunk.first == 0x5c
              chunk = chunk.drop(1)
              return [[], false, true] if chunk.empty?
            end
            unless failed
              failed = chunk.first != str.first
              str = str.drop(1)
            end
            chunk = chunk.drop(1)
          end
        end
        failed ? [[], false, false] : [str, true, false]
      end

      # Reads a bracket expression after its `[`. Returns [rest, matched, bad pattern]
      def self.match_class(chunk, rune) # rubocop:disable Metrics/AbcSize, Metrics/CyclomaticComplexity, Metrics/MethodLength, Metrics/PerceivedComplexity
        negated = chunk.first == 0x5e
        chunk = chunk.drop(1) if negated
        matched = false
        ranges = 0
        loop do
          return [chunk.drop(1), matched != negated, false] if chunk.first == 0x5d && ranges.positive?

          low, chunk = class_char(chunk)
          return [[], false, true] if low.nil?

          high = low
          if chunk.first == 0x2d
            high, chunk = class_char(chunk.drop(1))
            return [[], false, true] if high.nil?
          end
          matched ||= !rune.nil? && low <= rune && rune <= high
          ranges += 1
        end
      end

      # Go's getEsc: one character of a bracket expression, or nil for a bad pattern
      def self.class_char(chunk) # rubocop:disable Metrics/CyclomaticComplexity
        return nil if chunk.empty? || [0x2d, 0x5d].include?(chunk.first)

        if chunk.first == 0x5c
          chunk = chunk.drop(1)
          return nil if chunk.empty?
        end
        rune, size = decode_rune(chunk)
        rest = chunk.drop(size)
        return nil if (rune == RUNE_ERROR && size == 1) || rest.empty?

        [rune, rest]
      end

      # Go's utf8.DecodeRune
      def self.decode_rune(bytes)
        return [RUNE_ERROR, 0] if bytes.empty?
        return [bytes.first, 1] if bytes.first < 0x80

        size = if bytes.first >= 0xF0 then 4
               elsif bytes.first >= 0xE0 then 3
               else 2
               end
        text = bytes.first(size).pack('C*').force_encoding(Encoding::UTF_8)
        bytes.length >= size && text.valid_encoding? ? [text.ord, size] : [RUNE_ERROR, 1]
      end

      private_class_method :scan_chunk, :match_chunk, :match_class, :class_char, :decode_rune
    end
  end
end
