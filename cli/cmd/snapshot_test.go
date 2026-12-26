// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"net/http"
	"testing"

	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/stretchr/testify/require"
)

func TestSnapshotCommands_routeAndRenderJSON(t *testing.T) {
	tests := []struct {
		name     string
		args     []string
		expected []expectedRequest
		wantExit int
	}{
		{
			name: "create linux snapshot waits for ready",
			args: []string{"snapshot", "create", "11111111-1111-1111-1111-111111111111", "--name", "snap1"},
			expected: []expectedRequest{
				{method: http.MethodGet, path: "/sandboxes/11111111-1111-1111-1111-111111111111", status: 200, response: sandboxDetailFixture("11111111-1111-1111-1111-111111111111", "linux", "running")},
				{method: http.MethodPost, path: "/sandboxes/11111111-1111-1111-1111-111111111111/snapshots", status: 202, bodyJSON: `{"name":"snap1"}`, response: `{"id":"33333333-3333-3333-3333-333333333333","status":"pending"}`},
				{method: http.MethodGet, path: "/snapshots/33333333-3333-3333-3333-333333333333", query: "wait=ready&timeout_ms=55000", status: 200, response: snapshotFixture("33333333-3333-3333-3333-333333333333", "full", "ready")},
			},
		},
		{
			name: "create linux snapshot",
			args: []string{"snapshot", "create", "11111111-1111-1111-1111-111111111111", "--name", "snap1", "--no-wait"},
			expected: []expectedRequest{
				{method: http.MethodGet, path: "/sandboxes/11111111-1111-1111-1111-111111111111", status: 200, response: sandboxDetailFixture("11111111-1111-1111-1111-111111111111", "linux", "running")},
				{method: http.MethodPost, path: "/sandboxes/11111111-1111-1111-1111-111111111111/snapshots", status: 202, bodyJSON: `{"name":"snap1"}`, response: `{"id":"33333333-3333-3333-3333-333333333333","status":"pending"}`},
			},
		},
		{
			name:     "delete snapshot",
			args:     []string{"snapshot", "delete", "33333333-3333-3333-3333-333333333333", "--yes"},
			expected: []expectedRequest{{method: http.MethodDelete, path: "/snapshots/33333333-3333-3333-3333-333333333333", status: 204, response: ``}},
		},
		{
			name:     "list snapshots",
			args:     []string{"snapshot", "list", "--limit", "1"},
			expected: []expectedRequest{{method: http.MethodGet, path: "/snapshots/search", query: "limit=1", status: 200, response: withSearchTotals(t, snapshotPageFixture("33333333-3333-3333-3333-333333333333"))}},
		},
		{
			name:     "list snapshots by name and source sandbox",
			args:     []string{"snapshot", "list", "--limit", "1", "--name", "snap1", "--sandbox", "11111111-1111-1111-1111-111111111111"},
			expected: []expectedRequest{{method: http.MethodGet, path: "/snapshots/search", query: "limit=1&name=snap1&sandbox_id=11111111-1111-1111-1111-111111111111", status: 200, response: withSearchTotals(t, snapshotPageFixture("33333333-3333-3333-3333-333333333333"))}},
		},
		{
			name:     "list snapshots by a padded source sandbox id, sent trimmed",
			args:     []string{"snapshot", "list", "--limit", "1", "--sandbox", " 11111111-1111-1111-1111-111111111111 "},
			expected: []expectedRequest{{method: http.MethodGet, path: "/snapshots/search", query: "limit=1&sandbox_id=11111111-1111-1111-1111-111111111111", status: 200, response: withSearchTotals(t, snapshotPageFixture("33333333-3333-3333-3333-333333333333"))}},
		},
		{
			name: "list snapshots by name without search, empty name kept",
			args: []string{"snapshot", "list", "--limit", "1", "--name", ""},
			expected: []expectedRequest{
				searchNotConfiguredRequest("/snapshots/search"),
				{method: http.MethodGet, path: "/snapshots", query: "limit=1&name=", status: 200, response: `{"snapshots":[],"next_cursor":null}`},
			},
		},
		{
			name: "list snapshots without search",
			args: []string{"snapshot", "list", "--limit", "1"},
			expected: []expectedRequest{
				searchNotConfiguredRequest("/snapshots/search"),
				{method: http.MethodGet, path: "/snapshots", query: "limit=1", status: 200, response: snapshotPageFixture("33333333-3333-3333-3333-333333333333")},
			},
		},
		{
			name: "list snapshots on an API without the search route",
			args: []string{"snapshot", "list", "--limit", "1"},
			expected: []expectedRequest{
				{method: http.MethodGet, path: "/snapshots/search", status: http.StatusNotFound, response: `{"code":"NOT_FOUND","message":"not found","source":"DAYTONA_API"}`},
				{method: http.MethodGet, path: "/snapshots", query: "limit=1", status: 200, response: snapshotPageFixture("33333333-3333-3333-3333-333333333333")},
			},
		},
		{
			name: "list snapshots when search is unavailable",
			args: []string{"snapshot", "list", "--limit", "1"},
			expected: []expectedRequest{
				{method: http.MethodGet, path: "/snapshots/search", query: "limit=1", status: http.StatusServiceUnavailable, response: `{"code":"SEARCH_UNAVAILABLE","message":"search is unavailable","source":"DAYTONA_API"}`},
			},
			wantExit: cerr.ExitFailure,
		},
		{
			name:     "get snapshot",
			args:     []string{"snapshot", "get", "33333333-3333-3333-3333-333333333333"},
			expected: []expectedRequest{{method: http.MethodGet, path: "/snapshots/33333333-3333-3333-3333-333333333333", status: 200, response: snapshotFixture("33333333-3333-3333-3333-333333333333", "full", "ready")}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stdout, _, err := runCLI(t, tt.args, tt.expected)
			if tt.wantExit != 0 {
				require.Error(t, err)
				require.Equal(t, tt.wantExit, cerr.ExitCode(err))
				return
			}
			require.NoError(t, err)
			require.NotEmpty(t, requireJSONStdout(t, stdout))
			if tt.name == "delete snapshot" {
				require.True(t, isAck(t, stdout, "ref", "33333333-3333-3333-3333-333333333333", "deleted"), stdout)
			}
		})
	}
}

func TestSnapshotList_regionFlag(t *testing.T) {
	regions := `{"regions":[{"id":"earth","name":"Earth","available":false,"parent_region_ids":[]},{"id":"us","name":"US","available":true,"parent_region_ids":["earth"]},{"id":"eu","name":"EU","available":true,"parent_region_ids":["earth"]}],"default_region_id":null}`
	page := withSearchTotals(t, snapshotPageFixture("33333333-3333-3333-3333-333333333333"))

	t.Run("single region resolves via catalog and sends region_ids", func(t *testing.T) {
		stdout, _, err := runCLI(t, []string{"snapshot", "list", "--region", "us"}, []expectedRequest{
			{method: http.MethodGet, path: "/regions", status: 200, response: regions},
			{method: http.MethodGet, path: "/snapshots/search", query: "limit=100&region_ids=us", status: 200, response: page},
		})
		require.NoError(t, err)
		require.Len(t, requireJSONStdout(t, stdout)["items"], 1)
	})

	t.Run("case-insensitive canonicalization", func(t *testing.T) {
		stdout, _, err := runCLI(t, []string{"snapshot", "list", "--region", "US"}, []expectedRequest{
			{method: http.MethodGet, path: "/regions", status: 200, response: regions},
			{method: http.MethodGet, path: "/snapshots/search", query: "limit=100&region_ids=us", status: 200, response: page},
		})
		require.NoError(t, err)
		require.Len(t, requireJSONStdout(t, stdout)["items"], 1)
	})

	t.Run("comma-separated multiple regions", func(t *testing.T) {
		stdout, _, err := runCLI(t, []string{"snapshot", "list", "--region", "us,eu"}, []expectedRequest{
			{method: http.MethodGet, path: "/regions", status: 200, response: regions},
			{method: http.MethodGet, path: "/snapshots/search", query: "limit=100&region_ids=us,eu", status: 200, response: page},
		})
		require.NoError(t, err)
		require.Len(t, requireJSONStdout(t, stdout)["items"], 1)
	})

	t.Run("comma-separated regions trim whitespace and canonicalize", func(t *testing.T) {
		stdout, _, err := runCLI(t, []string{"snapshot", "list", "--region", " US , eu "}, []expectedRequest{
			{method: http.MethodGet, path: "/regions", status: 200, response: regions},
			{method: http.MethodGet, path: "/snapshots/search", query: "limit=100&region_ids=us,eu", status: 200, response: page},
		})
		require.NoError(t, err)
		require.Len(t, requireJSONStdout(t, stdout)["items"], 1)
	})

	t.Run("duplicate regions are deduplicated preserving order", func(t *testing.T) {
		stdout, _, err := runCLI(t, []string{"snapshot", "list", "--region", "US,eu,us"}, []expectedRequest{
			{method: http.MethodGet, path: "/regions", status: 200, response: regions},
			{method: http.MethodGet, path: "/snapshots/search", query: "limit=100&region_ids=us,eu", status: 200, response: page},
		})
		require.NoError(t, err)
		require.Len(t, requireJSONStdout(t, stdout)["items"], 1)
	})

	t.Run("broader parent region with available false is accepted", func(t *testing.T) {
		stdout, _, err := runCLI(t, []string{"snapshot", "list", "--region", "earth"}, []expectedRequest{
			{method: http.MethodGet, path: "/regions", status: 200, response: regions},
			{method: http.MethodGet, path: "/snapshots/search", query: "limit=100&region_ids=earth", status: 200, response: page},
		})
		require.NoError(t, err)
		require.Len(t, requireJSONStdout(t, stdout)["items"], 1)
	})

	t.Run("region combined with name and sandbox filters", func(t *testing.T) {
		stdout, _, err := runCLI(t, []string{"snapshot", "list", "--region", "us", "--name", "base", "--sandbox", "sbx-1"}, []expectedRequest{
			{method: http.MethodGet, path: "/regions", status: 200, response: regions},
			{method: http.MethodGet, path: "/snapshots/search", query: "limit=100&name=base&region_ids=us&sandbox_id=sbx-1", status: 200, response: page},
		})
		require.NoError(t, err)
		require.Len(t, requireJSONStdout(t, stdout)["items"], 1)
	})

	t.Run("catalog fetch error propagates before searching", func(t *testing.T) {
		_, _, err := runCLI(t, []string{"snapshot", "list", "--region", "us"}, []expectedRequest{
			{method: http.MethodGet, path: "/regions", status: 503, response: `{"error":{"code":"UNAVAILABLE","message":"regions down"}}`},
		})
		require.Error(t, err)
	})

	t.Run("pre-command --region flag", func(t *testing.T) {
		stdout, _, err := runCLI(t, []string{"--region", "us", "snapshot", "list"}, []expectedRequest{
			{method: http.MethodGet, path: "/regions", status: 200, response: regions},
			{method: http.MethodGet, path: "/snapshots/search", query: "limit=100&region_ids=us", status: 200, response: page},
		})
		require.NoError(t, err)
		require.Len(t, requireJSONStdout(t, stdout)["items"], 1)
	})

	t.Run("unknown region exits 2 before searching", func(t *testing.T) {
		_, _, err := runCLI(t, []string{"snapshot", "list", "--region", "nowhere"}, []expectedRequest{
			{method: http.MethodGet, path: "/regions", status: 200, response: regions},
		})
		require.Error(t, err)
		require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
		require.Contains(t, err.Error(), `unknown region "nowhere"`)
	})

	for _, raw := range []string{"us,", ",eu", "us,,eu", "us, ,eu"} {
		t.Run("malformed comma list "+raw+" exits 2 with zero HTTP calls", func(t *testing.T) {
			_, _, err := runCLI(t, []string{"snapshot", "list", "--region", raw}, nil)
			require.Error(t, err)
			require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
			require.Contains(t, err.Error(), "--region contains an empty region")
		})
	}
}
