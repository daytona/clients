// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/require"
)

func TestJSONScannerValuePreservesCompleteJSON(t *testing.T) {
	for _, input := range []string{
		`null`, `true`, `false`, `0`, `-0`, `-123.456e+789`, `1E-99`,
		`""`, `"a\tb\"\\\/\u0000\u20ac\ud83d\ude00"`,
		`[]`, `{}`, `{"nested":[true, {"x": "y"}], "duplicate":1,"duplicate":2}`,
		`[0,1,2,-3,4.5,6e7]`,
	} {
		t.Run(input, func(t *testing.T) {
			// Given
			s := newJSONScanner(iotest.OneByteReader(strings.NewReader(" \n" + input + "\r\t ")))
			// When
			value, err := s.value(len(input))
			if err == nil {
				err = s.finish()
			}
			// Then
			require.NoError(t, err)
			require.True(t, json.Valid(value))
			require.Equal(t, input, string(value))
			require.LessOrEqual(t, cap(value), len(input))
		})
	}
}

func TestJSONScannerRejectsMalformedGrammar(t *testing.T) {
	for _, input := range []string{
		``, ` `, `{`, `[`, `{"x"}`, `{"x":}`, `{"x":1,}`, `{"x":1 "y":2}`,
		`{1:2}`, `{"x":1]`, `[1,]`, `[,1]`, `[1,,2]`, `[1 2]`, `[1}`,
		`True`, `Null`, `nul`, `truex`, `false0`, `null:`,
		`+1`, `01`, `-01`, `-`, `.1`, `1.`, `1e`, `1e+`, `--1`,
		`NaN`, `Infinity`, `"unfinished`, `"bad\q"`, `"bad\u12"`,
		"\"control\n\"", `"ok"junk`, `{}[]`, `true false`, "\xef\xbb\xbf{}",
	} {
		t.Run(input, func(t *testing.T) {
			// Given
			s := newJSONScanner(iotest.OneByteReader(strings.NewReader(input)))
			// When
			_, err := s.value(8192)
			if err == nil {
				err = s.finish()
			}
			// Then
			require.Error(t, err)
		})
	}
}

func TestJSONScannerCallbacksConsumeValuesInOrder(t *testing.T) {
	// Given
	s := newJSONScanner(strings.NewReader(`{"files":[{"name":"a"},{"name":"b"}],"flag":true}`))
	var names []string
	var flag bool
	// When
	err := s.object(func(key string) error {
		switch key {
		case "files":
			return s.array(func() error {
				return s.object(func(key string) error {
					require.Equal(t, "name", key)
					name, err := s.stringPrefix(200)
					if err == nil {
						names = append(names, name)
					}
					return err
				})
			})
		default:
			raw, err := s.value(1024)
			if err != nil {
				return err
			}
			return json.Unmarshal(raw, &flag)
		}
	})
	if err == nil {
		err = s.finish()
	}
	// Then
	require.NoError(t, err)
	require.Equal(t, []string{"a", "b"}, names)
	require.True(t, flag)
}

func TestJSONScannerRequiresExactlyOneValuePerCallback(t *testing.T) {
	for _, input := range []string{`{"a":}`, `[1]`, `[1 2]`, `{"a":1 2}`} {
		for _, count := range []int{0, 2} {
			t.Run(input+string(rune('0'+count)), func(t *testing.T) {
				// Given
				s := newJSONScanner(strings.NewReader(input))
				visit := func() error {
					for range count {
						if err := s.skip(); err != nil {
							return err
						}
					}
					return nil
				}
				// When
				var err error
				if input[0] == '[' {
					err = s.array(visit)
				} else {
					err = s.object(func(string) error { return visit() })
				}
				// Then
				require.Error(t, err)
			})
		}
	}
}

func TestJSONScannerStopsWhenCallbackFails(t *testing.T) {
	// Given
	s := newJSONScanner(strings.NewReader(`[1,2,3]`))
	stopped := errors.New("consumer stopped")
	var visits int
	// When
	err := s.array(func() error {
		visits++
		return stopped
	})
	// Then
	require.ErrorIs(t, err, stopped)
	require.Equal(t, 1, visits)
}

func TestJSONScannerFinishRequiresCompleteDocument(t *testing.T) {
	// Given
	s := newJSONScanner(strings.NewReader(``))
	// When
	err := s.finish()
	// Then
	require.ErrorIs(t, err, errJSONSyntax)
}

func TestJSONScannerRetainedValuesAreIndependent(t *testing.T) {
	// Given
	s := newJSONScanner(strings.NewReader(`["first","second"]`))
	var values []json.RawMessage
	// When
	err := s.array(func() error {
		value, err := s.value(1024)
		values = append(values, value)
		return err
	})
	// Then
	require.NoError(t, err)
	require.Equal(t, []json.RawMessage{json.RawMessage(`"first"`), json.RawMessage(`"second"`)}, values)
}
