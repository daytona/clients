// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"testing/iotest"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

func FuzzJSONScannerValue(f *testing.F) {
	for _, input := range []string{
		`null`, `0`, `-1.23e+4`, `[]`, `{"files":[{"name":"a"}]}`,
		`{"a":"\u20ac\ud83d\ude00"}`, `{"x":1,}`, `"\xff"`, `"\ud800"`,
		strings.Repeat("[", 1001) + "0" + strings.Repeat("]", 1001),
	} {
		f.Add([]byte(input), uint16(1024))
	}
	f.Fuzz(func(t *testing.T, input []byte, bound uint16) {
		// Given: include zero, uneven allocation boundaries, and arbitrary chunks.
		limit := int(bound)
		s := newJSONScanner(iotest.OneByteReader(bytes.NewReader(input)))
		// When
		raw, err := s.value(limit)
		if err == nil {
			err = s.finish()
		}
		// Then: inspect the capacity even on failure, not only the visible length.
		require.LessOrEqual(t, len(raw), limit)
		require.LessOrEqual(t, cap(raw), limit)
		require.LessOrEqual(t, cap(s.raw), limit)
		if err == nil {
			require.True(t, json.Valid(input), "accepted invalid JSON: %q", input)
			require.Equal(t, bytes.TrimSpace(input), []byte(raw))
		}
	})
}

func FuzzJSONScannerStringPrefix(f *testing.F) {
	for _, text := range []string{"", "a", "€😀x", "\"\\/\b\f\n\r\t\x00", "\xff", strings.Repeat("x", 400)} {
		f.Add(text, uint8(200))
	}
	f.Fuzz(func(t *testing.T, text string, bound uint8) {
		// Given: json.Marshal provides valid Unicode even for an invalid Go string.
		input, err := json.Marshal(text)
		require.NoError(t, err)
		var decoded string
		require.NoError(t, json.Unmarshal(input, &decoded))
		s := newJSONScanner(iotest.OneByteReader(bytes.NewReader(input)))
		// When
		prefix, err := s.stringPrefix(int(bound))
		if err == nil {
			err = s.finish()
		}
		// Then
		require.NoError(t, err)
		runes := []rune(decoded)
		require.Equal(t, string(runes[:min(len(runes), int(bound))]), prefix)
		require.True(t, utf8.ValidString(prefix))
	})
}

func FuzzJSONScannerSkip(f *testing.F) {
	for _, input := range []string{`null`, `"hi"`, `[1,{"k":"v"}]`, `{"x":1,}`, `"a\uD800"`, `"\uD83D\uDE00"`} {
		f.Add([]byte(input))
	}
	f.Fuzz(func(t *testing.T, input []byte) {
		// Given
		s := newJSONScanner(iotest.OneByteReader(bytes.NewReader(input)))
		// When
		err := s.skip()
		if err == nil {
			err = s.finish()
		}
		// Then
		if err == nil {
			require.True(t, json.Valid(input), "accepted invalid JSON: %q", input)
		}
		require.Nil(t, s.raw)
	})
}
