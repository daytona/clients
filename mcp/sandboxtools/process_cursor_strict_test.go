// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOutputCursor_whenDecoderStateIsMalformedRejectsIt(t *testing.T) {
	const valid = `{"v":1,"mode":"next","position":{"after":"a","offset":0},` +
		`"held":[null,null,null,null,null,null,null],"continued":[false,false,false,false,false,false,false]}`
	for name, raw := range map[string]string{
		"duplicate version":         strings.Replace(valid, `"v":1`, `"v":1,"v":1`, 1),
		"duplicate mode":            strings.Replace(valid, `"mode":"next"`, `"mode":"next","mode":"next"`, 1),
		"duplicate held":            strings.Replace(valid, `"held":`, `"held":[null,null,null,null,null,null,null],"held":`, 1),
		"duplicate continued":       strings.Replace(valid, `"continued":`, `"continued":[false,false,false,false,false,false,false],"continued":`, 1),
		"duplicate position":        strings.Replace(valid, `"after":"a"`, `"after":"b","after":"a"`, 1),
		"duplicate position object": strings.Replace(valid, `"position":`, `"position":{"after":"b","offset":0},"position":`, 1),
		"duplicate offset":          strings.Replace(valid, `"offset":0`, `"offset":1,"offset":0`, 1),
		"short held":                strings.Replace(valid, `"held":[null,null,null,null,null,null,null]`, `"held":[null]`, 1),
		"long held":                 strings.Replace(valid, `"held":[null,null,null,null,null,null,null]`, `"held":[null,null,null,null,null,null,null,"4g=="]`, 1),
		"short continued":           strings.Replace(valid, `"continued":[false,false,false,false,false,false,false]`, `"continued":[]`, 1),
		"long continued":            strings.Replace(valid, `"continued":[false,false,false,false,false,false,false]`, `"continued":[false,false,false,false,false,false,false,true]`, 1),
		"null continued entry":      strings.Replace(valid, `[false,false`, `[null,false`, 1),
		"missing held":              strings.Replace(valid, `"held":[null,null,null,null,null,null,null],`, ``, 1),
		"missing continued":         strings.Replace(valid, `,"continued":[false,false,false,false,false,false,false]`, ``, 1),
		"null position":             strings.Replace(valid, `{"after":"a","offset":0}`, `null`, 1),
		"null held":                 strings.Replace(valid, `"held":[null,null,null,null,null,null,null]`, `"held":null`, 1),
		"null continued":            strings.Replace(valid, `"continued":[false,false,false,false,false,false,false]`, `"continued":null`, 1),
		"missing after":             strings.Replace(valid, `"after":"a",`, ``, 1),
		"missing offset":            strings.Replace(valid, `,"offset":0`, ``, 1),
		"unknown":                   strings.Replace(valid, `"v":1`, `"unknown":1,"v":1`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			// Given
			value := base64.RawURLEncoding.EncodeToString([]byte(raw))
			// When
			_, err := decodeLogCursor(value)
			// Then
			require.Error(t, err)
		})
	}
}

func TestOutputCursor_whenReturnedStateIsCompleteRoundTrips(t *testing.T) {
	for _, mode := range []string{"next", "omitted"} {
		t.Run(mode, func(t *testing.T) {
			// Given
			cursor := logCursor{
				Version: 1, Mode: mode, Position: logPosition{After: "frame", Offset: 4},
				Held:      [logChannels][]byte{{0xe2}, nil, {0xf0, 0x90}, nil, nil, nil, {0xe2, 0x82}},
				Continued: [logChannels]bool{true, false, true, true, false, true, false},
			}
			if mode == "omitted" {
				cursor.End = &logPosition{After: "end", Offset: 8}
			}
			value, err := cursor.encode()
			require.NoError(t, err)
			// When
			decoded, err := decodeLogCursor(value)
			// Then
			require.NoError(t, err)
			require.Equal(t, cursor, decoded)
		})
	}
}

func TestOutputCursor_whenOpaquePositionsNeedEscapingRoundTrips(t *testing.T) {
	for _, ch := range []string{"<", "&", "\u2028", "界"} {
		t.Run(ch, func(t *testing.T) {
			// Given
			position := logPosition{After: strings.Repeat(ch, 1024/len(ch))}
			cursor := logCursor{Version: 1, Mode: "omitted", Position: position, End: &position}
			value, err := cursor.encode()
			require.NoError(t, err)
			// When
			decoded, err := decodeLogCursor(value)
			// Then
			require.NoError(t, err)
			require.Equal(t, cursor, decoded)
		})
	}
}

func TestOutputCursor_whenEscapingExceedsBudgetRejectsEncoding(t *testing.T) {
	// Given
	position := logPosition{After: strings.Repeat("\x00", 1024)}
	cursor := logCursor{Version: 1, Mode: "omitted", Position: position, End: &position}
	// When
	value, err := cursor.encode()
	// Then
	require.Error(t, err)
	require.Empty(t, value)
}
