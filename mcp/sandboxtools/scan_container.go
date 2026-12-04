// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import "encoding/json"

// object visits each member in wire order. visit must consume exactly one value
// using a scanner method. Keys are limited to 1 KiB of raw JSON, never truncated.
func (s *jsonScanner) object(visit func(key string) error) error {
	s.begin()
	s.scanObject(visit)
	return s.err
}

// array visits each element in wire order. visit must consume exactly one value
// using a scanner method. Returning an error stops reading immediately.
func (s *jsonScanner) array(visit func() error) error {
	s.begin()
	s.scanArray(visit)
	return s.err
}

func (s *jsonScanner) open(delimiter byte) bool {
	if s.depth == jsonScanMaxDepth {
		s.fail(errJSONDepth)
		return false
	}
	s.expect(delimiter)
	if s.err != nil {
		return false
	}
	s.depth++
	s.space()
	return true
}

func (s *jsonScanner) scanObject(visit func(string) error) {
	if !s.open('{') {
		return
	}
	defer func() { s.depth-- }()
	if s.peek() == '}' {
		s.take()
		return
	}
	for s.err == nil {
		var key string
		if visit == nil {
			s.scanString(nil)
		} else {
			s.startCapture(jsonScanKeyLimit)
			s.scanString(nil)
			s.collect = false
			if s.err != nil {
				return
			}
			if err := json.Unmarshal(s.raw, &key); err != nil {
				s.fail(err)
				return
			}
		}
		s.space()
		s.expect(':')
		s.space()
		if s.err != nil {
			return
		}
		if visit == nil {
			s.scanValue()
		} else {
			s.ready = true
			if err := visit(key); err != nil {
				s.fail(err)
			}
			if s.ready {
				s.fail(errJSONSyntax)
			}
		}
		if s.closeOrContinue('}') {
			return
		}
	}
}

func (s *jsonScanner) scanArray(visit func() error) {
	if !s.open('[') {
		return
	}
	defer func() { s.depth-- }()
	if s.peek() == ']' {
		s.take()
		return
	}
	for s.err == nil {
		if visit == nil {
			s.scanValue()
		} else {
			s.ready = true
			if err := visit(); err != nil {
				s.fail(err)
			}
			if s.ready {
				s.fail(errJSONSyntax)
			}
		}
		if s.closeOrContinue(']') {
			return
		}
	}
}

func (s *jsonScanner) closeOrContinue(end byte) bool {
	s.space()
	if s.peek() == end {
		s.take()
		return true
	}
	s.expect(',')
	s.space()
	return s.err != nil
}
