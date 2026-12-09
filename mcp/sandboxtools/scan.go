// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// Matches go-sdk v1.9.0 internal/json/json.go:17-24 and 73-75.
// Its Unmarshal path checks this limit before decoding the wire value.
const jsonScanMaxDepth = 1000

const jsonScanKeyLimit = 1024

var (
	errJSONSyntax     = errors.New("invalid JSON")
	errJSONDepth      = errors.New("JSON nesting limit exceeded")
	errJSONValueLimit = errors.New("JSON value limit exceeded")
	errJSONValueCount = errors.New("JSON value count limit exceeded")
)

// jsonScanner validates a single JSON document without buffering its body.
// The reader must enforce the route's body limit and cancellation. Reader errors,
// including ErrBodyLimit, remain distinguishable from an oversized JSON value.
// After a successful top-level parse, call finish to check the rest of the body.
// After any error, the scanner must be discarded.
type jsonScanner struct {
	reader  *bufio.Reader
	offset  int64
	depth   int
	ready   bool
	eof     bool
	err     error
	collect bool
	raw     []byte
	limit   int
	// values counts the values scanned; past maxValues, when positive, the
	// scan fails with errJSONValueCount.
	values    int
	maxValues int
}

func newJSONScanner(r io.Reader) *jsonScanner {
	return &jsonScanner{reader: bufio.NewReaderSize(r, 4096), ready: true}
}

// value retains one complete value, including its internal whitespace, within
// limit raw bytes. Leading/trailing whitespace is not part of the value.
// Both the returned length and its backing buffer's capacity are at most limit.
func (s *jsonScanner) value(limit int) (json.RawMessage, error) {
	s.begin()
	if limit < 0 {
		s.fail(errJSONValueLimit)
	}
	if s.err != nil {
		return nil, s.err
	}
	s.startCapture(limit)
	s.scanValue()
	s.collect = false
	if s.err != nil {
		return nil, s.err
	}
	return json.RawMessage(s.raw), nil
}

// skip validates one value without retaining it. Callers use it only for
// explicitly discardable fields; unknown fields must instead use value(limit).
func (s *jsonScanner) skip() error {
	s.begin()
	s.scanValue()
	return s.err
}

// finish requires one complete document and rejects any trailing non-whitespace.
func (s *jsonScanner) finish() error {
	if s.ready || s.depth != 0 {
		s.fail(errJSONSyntax)
	}
	s.space()
	if !s.eof {
		s.fail(errJSONSyntax)
	}
	return s.err
}

func (s *jsonScanner) begin() {
	if !s.ready {
		s.fail(errJSONSyntax)
	}
	s.ready = false
	s.space()
}

func (s *jsonScanner) fail(cause error) {
	if s.err == nil {
		s.err = fmt.Errorf("scan JSON at byte %d: %w", s.offset, cause)
	}
}

func (s *jsonScanner) peek() byte {
	if s.err != nil || s.eof {
		return 0
	}
	data, err := s.reader.Peek(1)
	if errors.Is(err, io.EOF) {
		s.eof = true
		return 0
	}
	if err != nil {
		s.fail(err)
		return 0
	}
	return data[0]
}

func (s *jsonScanner) take() byte {
	b := s.peek()
	if s.eof {
		s.fail(io.ErrUnexpectedEOF)
	}
	if s.err != nil {
		return 0
	}
	if s.collect {
		if len(s.raw) == s.limit {
			s.fail(errJSONValueLimit)
			return 0
		}
		if len(s.raw) == cap(s.raw) {
			// Clamp capacity explicitly: append's implicit growth can exceed
			// the caller's value budget even when its length does not.
			next := min(s.limit, max(32, cap(s.raw)*2))
			grown := make([]byte, len(s.raw), next)
			copy(grown, s.raw)
			s.raw = grown
		}
		s.raw = append(s.raw, b)
	}
	if _, err := s.reader.Discard(1); err != nil {
		s.fail(err)
		return 0
	}
	s.offset++
	return b
}

func (s *jsonScanner) startCapture(limit int) {
	s.raw = nil
	s.limit = limit
	s.collect = true
}

func (s *jsonScanner) expect(want byte) {
	if s.peek() != want {
		s.fail(errJSONSyntax)
		return
	}
	s.take()
}

func (s *jsonScanner) space() {
	for s.err == nil {
		switch s.peek() {
		case ' ', '\t', '\r', '\n':
			s.take()
		default:
			return
		}
	}
}

func (s *jsonScanner) boundary() {
	switch s.peek() {
	case ' ', '\t', '\r', '\n', ',', ']', '}':
		return
	default:
		if !s.eof {
			s.fail(errJSONSyntax)
		}
	}
}
