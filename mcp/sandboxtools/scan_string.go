// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"unicode/utf16"
	"unicode/utf8"
)

// stringPrefix retains at most chars Unicode code points and validates the
// entire string, including the discarded suffix. Memory is O(chars), not the
// input length. Invalid UTF-8 and unpaired escaped surrogates are rejected.
func (s *jsonScanner) stringPrefix(chars int) (string, error) {
	s.begin()
	if chars < 0 {
		s.fail(errJSONValueLimit)
	}
	var prefix []byte
	remaining := chars
	s.scanString(func(r rune) {
		if remaining > 0 {
			prefix = utf8.AppendRune(prefix, r)
			remaining--
		}
	})
	if s.err != nil {
		return "", s.err
	}
	return string(prefix), nil
}

func (s *jsonScanner) scanString(keep func(rune)) {
	s.expect('"')
	for s.err == nil {
		b := s.take()
		if s.err != nil {
			return
		}
		var r rune
		switch {
		case b == '"':
			return
		case b == '\\':
			r = s.escape()
		case b < 0x20:
			s.fail(errJSONSyntax)
		case b < utf8.RuneSelf:
			r = rune(b)
		default:
			r = s.utf8Rune(b)
		}
		if s.err == nil && keep != nil {
			keep(r)
		}
	}
}

func (s *jsonScanner) escape() rune {
	b := s.take()
	switch b {
	case '"', '\\', '/':
		return rune(b)
	case 'b':
		return '\b'
	case 'f':
		return '\f'
	case 'n':
		return '\n'
	case 'r':
		return '\r'
	case 't':
		return '\t'
	case 'u':
		first := s.hexRune()
		switch {
		case first >= 0xd800 && first <= 0xdbff:
			s.expect('\\')
			s.expect('u')
			second := s.hexRune()
			if second < 0xdc00 || second > 0xdfff {
				s.fail(errJSONSyntax)
				return 0
			}
			return utf16.DecodeRune(first, second)
		case first >= 0xdc00 && first <= 0xdfff:
			s.fail(errJSONSyntax)
			return 0
		default:
			return first
		}
	default:
		s.fail(errJSONSyntax)
		return 0
	}
}

func (s *jsonScanner) hexRune() rune {
	var r rune
	for range 4 {
		b := s.take()
		r <<= 4
		switch {
		case b >= '0' && b <= '9':
			r += rune(b - '0')
		case b >= 'a' && b <= 'f':
			r += rune(b-'a') + 10
		case b >= 'A' && b <= 'F':
			r += rune(b-'A') + 10
		default:
			s.fail(errJSONSyntax)
			return 0
		}
	}
	return r
}

func (s *jsonScanner) utf8Rune(first byte) rune {
	var data [utf8.UTFMax]byte
	data[0] = first
	n := 1
	for !utf8.FullRune(data[:n]) && n < len(data) && s.err == nil {
		data[n] = s.take()
		n++
	}
	r, size := utf8.DecodeRune(data[:n])
	if r == utf8.RuneError && size == 1 {
		s.fail(errJSONSyntax)
	}
	return r
}
