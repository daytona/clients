// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"encoding/json"
	"testing"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/stretchr/testify/require"
)

// A sandbox summary carries the GPU count when the API reports it, 0
// included, and omits it otherwise; list items map the same way.
func TestSummaryCarriesReportedGpuCount(t *testing.T) {
	for _, tc := range []struct {
		detail string
		want   any
	}{
		{`{"id":"s1","name":"g","class":"gpu","status":"running","region_id":"earth","gpu_count":2}`, float64(2)},
		{`{"id":"s1","name":"g","class":"linux","status":"running","region_id":"earth","gpu_count":0}`, float64(0)},
		{`{"id":"s1","name":"g","class":"linux","status":"running","region_id":"earth"}`, nil},
	} {
		var detail gen.Sandbox
		require.NoError(t, json.Unmarshal([]byte(tc.detail), &detail))
		var item gen.SandboxListItem
		require.NoError(t, json.Unmarshal([]byte(tc.detail), &item))
		fromItem, err := decodeItem(item)
		require.NoError(t, err)
		for _, out := range []SandboxSummary{summary(detail), fromItem} {
			raw, err := json.Marshal(out)
			require.NoError(t, err)
			var fields map[string]any
			require.NoError(t, json.Unmarshal(raw, &fields))
			got, present := fields["gpu_count"]
			require.Equal(t, tc.want != nil, present, tc.detail)
			require.Equal(t, tc.want, got, tc.detail)
		}
	}
}

// A sandbox summary carries the GPU type when the API reports one, a type the
// contract does not list included, and omits it otherwise; list items map the
// same way.
func TestSummaryCarriesReportedGpuType(t *testing.T) {
	for _, tc := range []struct {
		detail string
		want   any
	}{
		{`{"id":"s1","name":"g","class":"gpu","status":"running","region_id":"earth","gpu_count":1,"gpu_type":"h100"}`, "h100"},
		{`{"id":"s1","name":"g","class":"linux","status":"running","region_id":"earth","gpu_count":1,"gpu_type":"gb10"}`, "gb10"},
		{`{"id":"s1","name":"g","class":"gpu","status":"running","region_id":"earth","gpu_count":1,"gpu_type":"future-gpu"}`, "future-gpu"},
		{`{"id":"s1","name":"g","class":"gpu","status":"running","region_id":"earth","gpu_count":1}`, nil},
		// An empty type names no type.
		{`{"id":"s1","name":"g","class":"gpu","status":"running","region_id":"earth","gpu_count":1,"gpu_type":""}`, nil},
		{`{"id":"s1","name":"g","class":"linux","status":"running","region_id":"earth"}`, nil},
	} {
		var detail gen.Sandbox
		require.NoError(t, json.Unmarshal([]byte(tc.detail), &detail))
		var item gen.SandboxListItem
		require.NoError(t, json.Unmarshal([]byte(tc.detail), &item))
		fromItem, err := decodeItem(item)
		require.NoError(t, err)
		for _, out := range []SandboxSummary{summary(detail), fromItem} {
			raw, err := json.Marshal(out)
			require.NoError(t, err)
			var fields map[string]any
			require.NoError(t, json.Unmarshal(raw, &fields))
			got, present := fields["gpu_type"]
			require.Equal(t, tc.want != nil, present, tc.detail)
			require.Equal(t, tc.want, got, tc.detail)
		}
	}
}
