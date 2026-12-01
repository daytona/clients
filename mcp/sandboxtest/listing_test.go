// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
)

type listedEntry struct {
	Name        string `json:"name"`
	Path        string `json:"path"`
	IsDir       bool   `json:"isDir"`
	Size        int64  `json:"size"`
	Mode        string `json:"mode"`
	ModifiedAt  string `json:"modifiedAt"`
	Permissions string `json:"permissions"`
}

func TestListingIncludesHiddenFilesAtRequestedDepth(t *testing.T) {
	for _, test := range []struct {
		depth int
		paths []string
	}{
		{depth: 1, paths: []string{"/workspace/.hidden", "/workspace/src"}},
		{depth: 2, paths: []string{"/workspace/.hidden", "/workspace/src", "/workspace/src/main.go", "/workspace/src/sub"}},
		{depth: 3, paths: []string{"/workspace/.hidden", "/workspace/src", "/workspace/src/main.go", "/workspace/src/sub", "/workspace/src/sub/a"}},
	} {
		t.Run(strconv.Itoa(test.depth), func(t *testing.T) {
			// Given
			d := sandboxtest.New(t)
			d.PutFile("/workspace/.hidden", []byte("hidden"))
			d.PutFile("/workspace/src/main.go", []byte("main"))
			d.PutFile("/workspace/src/sub/a", nil)
			d.PutFile("/workspace-other/not-a-child", nil)
			// When
			response := exchange(t, d, httptest.NewRequestWithContext(t.Context(), "GET", fmt.Sprintf("/files?depth=%d", test.depth), nil))
			// Then
			require.Equal(t, http.StatusOK, response.status)
			var entries []listedEntry
			require.NoError(t, json.Unmarshal(response.body, &entries))
			paths := make([]string, 0, len(entries))
			for _, entry := range entries {
				paths = append(paths, entry.Path)
				require.NotEmpty(t, entry.ModifiedAt)
				if entry.Path == "/workspace/src" {
					require.True(t, entry.IsDir)
					require.Equal(t, "drwxr-xr-x", entry.Mode)
				}
				if entry.Path == "/workspace/.hidden" {
					require.False(t, entry.IsDir)
					require.Equal(t, int64(6), entry.Size)
				}
			}
			require.Equal(t, test.paths, paths)
		})
	}
}

func TestListingFailureLeavesShallowerDepthAvailable(t *testing.T) {
	for _, status := range []int{400, 403, 404} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			// Given
			d := sandboxtest.New(t)
			d.SetListingFailure(3, status)
			// When
			failed := exchange(t, d, httptest.NewRequestWithContext(t.Context(), "GET", "/files?depth=3", nil))
			shallow := exchange(t, d, httptest.NewRequestWithContext(t.Context(), "GET", "/files?depth=2", nil))
			// Then
			require.Equal(t, status, failed.status)
			require.Equal(t, http.StatusOK, shallow.status)
			require.JSONEq(t, "[]", string(shallow.body))
		})
	}
}

func TestRecursiveListingEnforcesDaemonEntryCap(t *testing.T) {
	// Given
	d := sandboxtest.New(t)
	for i := range 10001 {
		d.PutFile(fmt.Sprintf("/workspace/%05d", i), nil)
	}
	// When
	deep := exchange(t, d, httptest.NewRequestWithContext(t.Context(), "GET", "/files?depth=2", nil))
	shallow := exchange(t, d, httptest.NewRequestWithContext(t.Context(), "GET", "/files?depth=1", nil))
	// Then
	require.Equal(t, http.StatusBadRequest, deep.status)
	require.Equal(t, http.StatusOK, shallow.status)
	var entries []listedEntry
	require.NoError(t, json.Unmarshal(shallow.body, &entries))
	require.Len(t, entries, 10001)
}

func TestWindowsListingUsesGuestPathSyntax(t *testing.T) {
	// Given
	d := sandboxtest.New(t)
	d.SetInfo(sandboxtest.Info{WorkDir: `D:\work`, UserHomeDir: `D:\Users\guest`})
	d.PutFile(`D:\work\.hidden`, []byte("file"))
	d.PutFile(`D:\work\sub\file`, []byte("nested"))
	// When
	query := url.Values{"path": {"/work"}, "depth": {"2"}}
	response := exchange(t, d, httptest.NewRequestWithContext(t.Context(), "GET", "/files?"+query.Encode(), nil))
	// Then
	require.Equal(t, http.StatusOK, response.status)
	var entries []listedEntry
	require.NoError(t, json.Unmarshal(response.body, &entries))
	require.Len(t, entries, 3)
	require.Equal(t, `D:\work\.hidden`, entries[0].Path)
	require.Equal(t, `D:\work\sub\file`, entries[2].Path)
}
