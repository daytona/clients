// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDirectoryEntry_whenPOSIXNameContainsBackslashes(t *testing.T) {
	// Given
	raw := json.RawMessage(`{"path":"/app/a\\b","size":1,"mode":"-rw-r--r--","modifiedAt":"2026-12-01T00:00:00Z","isDir":false}`)
	// When
	entry, err := parseDirectoryEntry(raw, "/app", OSLinux)
	// Then
	require.NoError(t, err)
	require.Equal(t, 0, entry.depth)
	require.Equal(t, `a\b`, entry.Path)
}

func TestDirectoryEntry_whenOutsideRequestedDirectory(t *testing.T) {
	// Given
	for _, target := range []string{"/other/file", "/app2/file", "/app/../other/file"} {
		t.Run(target, func(t *testing.T) {
			// When
			_, err := relativeEntry("/app", target, OSLinux)
			// Then
			require.Error(t, err)
		})
	}
}

func TestDirectoryEntry_whenRequiredDataIsMalformed(t *testing.T) {
	// Given
	for _, raw := range []string{
		`{"path":"/app/a"}`,
		`{"path":"/app/a","size":-1,"mode":"-","modifiedAt":"2026-12-01T00:00:00Z","isDir":false}`,
		`{"path":"/app/a","size":0,"mode":"-","modifiedAt":"bad","isDir":false}`,
		`{"path":"/app/a","size":0,"mode":"-","modifiedAt":"2026-12-01T00:00:00,1Z","isDir":false}`,
		`{"path":"/app/a","size":0,"mode":"-","modifiedAt":"2026-12-01T0:00:00Z","isDir":false}`,
		`{"path":"/app/a","size":0,"mode":"-","modifiedAt":"2026-12-01T00:00:00+24:00","isDir":false}`,
		`{"path":"/app/a","size":0,"mode":"-","modifiedAt":"2026-12-01T00:00:00+00:60","isDir":false}`,
	} {
		t.Run(raw, func(t *testing.T) {
			// When
			_, err := parseDirectoryEntry(json.RawMessage(raw), "/app", OSLinux)
			// Then
			require.Error(t, err)
		})
	}
}

func TestDirectoryEntry_whenWindowsRootCaseChangesByteLengthPreservesName(t *testing.T) {
	for _, tc := range []struct{ base, full string }{
		{`C:\K`, `c:\k\File.txt`},
		{`C:\k`, `c:\K\File.txt`},
		{`C:\K\Sub`, `c:\k\sub\Nested\File.txt`},
	} {
		t.Run(tc.base+tc.full, func(t *testing.T) {
			// Given / When
			name, err := relativeEntry(tc.base, tc.full, OSWindows)
			// Then
			require.NoError(t, err)
			want := "File.txt"
			if tc.base == `C:\K\Sub` {
				want = `Nested\File.txt`
			}
			require.Equal(t, want, name)
		})
	}
}
