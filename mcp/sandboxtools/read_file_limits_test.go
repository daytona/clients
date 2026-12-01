// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools_test

import (
	"encoding/json"
	"io"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
)

func TestReadFileLimitsLinesAndCharacters(t *testing.T) {
	for _, tc := range []struct {
		name, text, expected, next string
	}{
		{"lines", strings.Repeat("line\n", 2001), strings.Repeat("line\n", 2000), "2001"},
		{"ascii", strings.Repeat("a", 36001), strings.Repeat("a", 36000), "2"},
		{"unicode", strings.Repeat("界", 36001), strings.Repeat("界", 36000), "2"},
		{"html", strings.Repeat("<", 36001), strings.Repeat("<", 36000), "2"},
		{"exact characters", strings.Repeat("a", 35999) + "\nmore", strings.Repeat("a", 35999) + "\n", "2"},
		{"short remainder", strings.Repeat("a", 35998) + "\nbig", strings.Repeat("a", 35998) + "\nb", "3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			daemon := sandboxtest.New(t)
			daemon.PutFile("/text", []byte(tc.text))
			// When
			result := runFileRead(t, daemon, readFileRequest{Path: "/text"})
			// Then
			header, body := fileReadText(t, result)
			require.Equal(t, tc.expected, body)
			require.Equal(t, tc.next, header["next_offset"])
			require.Equal(t, "true", header["truncated"])
			require.LessOrEqual(t, utf8.RuneCountInString(body), 36000)
		})
	}
}

func TestReadFileLongPathSharesResultBudget(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	name := "/" + strings.Repeat("a", 4095)
	daemon.PutFile(name, []byte(strings.Repeat("界", 36001)))
	// When
	result := runFileRead(t, daemon, readFileRequest{Path: name})
	// Then
	header, body := fileReadText(t, result)
	require.Equal(t, name, header["path"])
	require.Equal(t, "true", header["truncated"])
	require.Less(t, utf8.RuneCountInString(body), 36000)
	require.LessOrEqual(t, utf8.RuneCountInString(fileResultText(t, result)), 40000)
}

type repeatedFileByte byte

func (value repeatedFileByte) Read(data []byte) (int, error) {
	for i := range data {
		data[i] = byte(value)
	}
	return len(data), nil
}

func serveRepeatedFile(daemon *sandboxtest.Daemon, size int64, chunked bool) {
	daemon.Handle("GET /files/download", func(w http.ResponseWriter, r *http.Request) {
		if !chunked {
			w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
		}
		w.WriteHeader(http.StatusOK)
		if chunked {
			if err := http.NewResponseController(w).Flush(); err != nil {
				return
			}
		}
		if _, err := io.CopyN(w, repeatedFileByte('a'), size); err != nil {
			return // The bounded reader intentionally closes an oversized response.
		}
	})
}

func TestReadFileLongLineAdvancesAfterCounting(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	serveRepeatedFile(daemon, 5<<20, false)
	// When
	result := runFileRead(t, daemon, readFileRequest{Path: "/bundle"})
	// Then
	header, body := fileReadText(t, result)
	require.Equal(t, strings.Repeat("a", 36000), body)
	require.Equal(t, "2", header["next_offset"])
	require.Contains(t, header["note"], strconv.Itoa((5<<20)-36000))
	require.Contains(t, header["note"], "sandbox_exec")
	require.Contains(t, header["note"], "cut -c")
}

func TestReadFileUnfinishedLineHasNoNextOffset(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	serveRepeatedFile(daemon, 65<<20, true)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	// When
	result := runFileRead(t, daemon, readFileRequest{Path: "/bundle"})
	runtime.ReadMemStats(&after)
	// Then
	header, body := fileReadText(t, result)
	require.Len(t, body, 36000)
	require.Equal(t, "true", header["truncated"])
	require.NotContains(t, header, "next_offset")
	require.Contains(t, header["note"], strconv.Itoa((64<<20)-36000))
	require.Contains(t, header["note"], "sandbox_exec")
	require.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(8<<20), "a long line must not be buffered")
}

func TestReadFileOffsetPastReadLimitUsesNativeShellHint(t *testing.T) {
	for _, tc := range []struct {
		os   sandboxtools.OS
		hint string
	}{
		{sandboxtools.OSLinux, "sed -n"},
		{sandboxtools.OSMacOS, "sed -n"},
		{sandboxtools.OSWindows, "Select-Object -Skip"},
		{sandboxtools.OSUnknown, "sandbox_exec"},
	} {
		t.Run(string(tc.os), func(t *testing.T) {
			// Given
			daemon := sandboxtest.New(t)
			serveRepeatedFile(daemon, 65<<20, false)
			// When
			result := sandboxtools.Run(t.Context(), sandboxtools.NewState(sandboxtools.StateConfig{}),
				sandboxtools.Env{Daemon: daemon, OS: tc.os, Grant: sandboxtools.Grant{FS: true}},
				"sandbox_read_file", json.RawMessage(`{"path":"/bundle","offset":2}`), nil)
			defer result.Release()
			// Then
			require.Equal(t, "PAYLOAD_TOO_LARGE", result.Code)
			require.True(t, result.Tool.IsError)
			require.Contains(t, fileResultText(t, result), tc.hint)
			for _, request := range daemon.Requests() {
				require.Equal(t, "/files/download", request.Path)
				require.Len(t, request.Query, 1)
			}
		})
	}
}

func TestReadFileKeepsCompleteLineAtBodyLimit(t *testing.T) {
	// Given: the requested line ends exactly at the byte cap.
	daemon := sandboxtest.New(t)
	daemon.Handle("GET /files/download", func(w http.ResponseWriter, _ *http.Request) {
		body := io.MultiReader(io.LimitReader(repeatedFileByte('x'), (64<<20)-3), strings.NewReader("\na\nb\n"))
		if _, err := io.Copy(w, body); err != nil {
			return
		}
	})
	// When
	result := runFileRead(t, daemon, readFileRequest{Path: "/boundary", Offset: 2})
	// Then
	header, body := fileReadText(t, result)
	require.Equal(t, "a\n", body)
	require.Equal(t, "2", header["end_line"])
	require.Equal(t, "3", header["next_offset"])
	require.Equal(t, "true", header["truncated"])
}
