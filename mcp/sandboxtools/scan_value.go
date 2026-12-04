// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

func (s *jsonScanner) scanValue() {
	if s.err != nil {
		return
	}
	if s.values++; s.maxValues > 0 && s.values > s.maxValues {
		s.fail(errJSONValueCount)
		return
	}
	// Self-delimited values stop before reading the following separator. Their
	// container (or finish) checks it, preserving a whole frame when the reader
	// reports a body-limit error immediately after its closing brace.
	switch s.peek() {
	case '{':
		s.scanObject(nil)
		return
	case '[':
		s.scanArray(nil)
		return
	case '"':
		s.scanString(nil)
		return
	case 't':
		s.literal("true")
	case 'f':
		s.literal("false")
	case 'n':
		s.literal("null")
	case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		s.number()
	default:
		s.fail(errJSONSyntax)
	}
	s.boundary()
}

func (s *jsonScanner) literal(text string) {
	for i := range len(text) {
		s.expect(text[i])
	}
}

func (s *jsonScanner) number() {
	if s.peek() == '-' {
		s.take()
	}
	switch s.peek() {
	case '0':
		s.take()
	case '1', '2', '3', '4', '5', '6', '7', '8', '9':
		s.digits()
	default:
		s.fail(errJSONSyntax)
		return
	}
	if s.peek() == '.' {
		s.take()
		s.digits()
	}
	if b := s.peek(); b == 'e' || b == 'E' {
		s.take()
		if sign := s.peek(); sign == '+' || sign == '-' {
			s.take()
		}
		s.digits()
	}
}

func (s *jsonScanner) digits() {
	b := s.peek()
	if b < '0' || b > '9' {
		s.fail(errJSONSyntax)
		return
	}
	for s.err == nil {
		b = s.peek()
		if b < '0' || b > '9' {
			return
		}
		s.take()
	}
}
