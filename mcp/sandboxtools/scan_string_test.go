// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"encoding/json"
	"strings"
	"testing"
	"testing/iotest"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

func TestJSONScannerStringPrefixHandlesSplitUnicode(t *testing.T) {
	for _, tc := range []struct {
		name, input, want string
		chars             int
	}{
		{"ascii", `"abc"`, "ab", 2},
		{"zero", `"abc"`, "", 0},
		{"empty", `""`, "", 200},
		{"unicode", `"a€😀z"`, "a€😀", 3},
		{"escapes", `"a\u20ac\ud83d\ude00z"`, "a€😀", 3},
		{"surrogate boundary", `"\udbff\udfffz"`, "\U0010ffff", 1},
		{"replacement rune", `"�x"`, "�", 1},
		{"all escapes", `"\"\\\/\b\f\n\r\t\u0000"`, "\"\\/\b\f\n\r\t\x00", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			s := newJSONScanner(iotest.OneByteReader(strings.NewReader(tc.input)))
			// When
			prefix, err := s.stringPrefix(tc.chars)
			if err == nil {
				err = s.finish()
			}
			// Then
			require.NoError(t, err)
			require.Equal(t, tc.want, prefix)
			require.True(t, utf8.ValidString(prefix))
		})
	}
}

func TestJSONScannerRejectsInvalidUnicodeEvenInDiscardedTails(t *testing.T) {
	for _, tail := range []string{
		`\ud800`, `\udfff`, `\ud800x`, `\ud800\u0000`, `\ud800\ud800`,
		"\xff", "\xc0\xaf", "\xed\xa0\x80", "\xf4\x90\x80\x80", "\xe2\x82",
		"\\", "\x00", `\q`, `\u000g`,
	} {
		for _, mode := range []string{"value", "skip", "prefix", "key"} {
			t.Run(mode+"/"+tail, func(t *testing.T) {
				// Given
				input := `"valid` + tail + `"`
				if mode == "key" {
					input = `{` + input + `:0}`
				}
				s := newJSONScanner(iotest.OneByteReader(strings.NewReader(input)))
				// When
				var err error
				switch mode {
				case "value":
					_, err = s.value(8192)
				case "skip":
					err = s.skip()
				case "prefix":
					_, err = s.stringPrefix(1)
				case "key":
					err = s.object(func(string) error { return s.skip() })
				}
				if err == nil {
					err = s.finish()
				}
				// Then
				require.Error(t, err)
			})
		}
	}
}

func TestJSONScannerPrefixConsumesLongCommandBeforeNextMember(t *testing.T) {
	// Given
	command := strings.Repeat("€", 300000)
	s := newJSONScanner(strings.NewReader(`{"command":"` + command + `","pid":42}`))
	var prefix string
	var pid int
	// When
	err := s.object(func(key string) error {
		if key == "command" {
			var err error
			prefix, err = s.stringPrefix(200)
			return err
		}
		raw, err := s.value(64 * 1024)
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, &pid)
	})
	if err == nil {
		err = s.finish()
	}
	// Then
	require.NoError(t, err)
	require.Equal(t, strings.Repeat("€", 200), prefix)
	require.Equal(t, 42, pid)
}

func TestJSONScannerPrefixRejectsNonString(t *testing.T) {
	for _, input := range []string{`null`, `123`, `["x"]`, `{"x":"y"}`} {
		t.Run(input, func(t *testing.T) {
			// Given
			s := newJSONScanner(strings.NewReader(input))
			// When
			prefix, err := s.stringPrefix(200)
			// Then
			require.ErrorIs(t, err, errJSONSyntax)
			require.Empty(t, prefix)
		})
	}
}
