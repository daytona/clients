// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/daytona/clients/cli/gen/mcp/apiindex"
	"github.com/stretchr/testify/require"
)

func TestQueryValueHonorsClosedEnums(t *testing.T) {
	for _, tc := range []struct {
		name, value string
		open, valid bool
	}{
		{"known closed", `"known"`, false, true},
		{"unknown closed", `"new"`, false, false},
		{"unknown open", `"new"`, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given.
			schema := &apiindex.Schema{Type: "string", Enum: []json.RawMessage{json.RawMessage(`"known"`)}, OpenEnum: tc.open}
			// When.
			_, err := queryValue(json.RawMessage(tc.value), schema)
			// Then.
			if tc.valid {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}

func TestQueryValueHonorsIntegerBounds(t *testing.T) {
	zero, ten := 0.0, 10.0
	for _, tc := range []struct {
		name, value string
		schema      *apiindex.Schema
		valid       bool
	}{
		{"int64 overflow", "9223372036854775808", &apiindex.Schema{Type: "integer", Format: "int64"}, false},
		{"int64 underflow", "-9223372036854775809", &apiindex.Schema{Type: "integer", Format: "int64"}, false},
		{"int64 maximum", "9223372036854775807", &apiindex.Schema{Type: "integer", Format: "int64"}, true},
		{"int32 overflow", "2147483648", &apiindex.Schema{Type: "integer", Format: "int32"}, false},
		{"negative timeout", "-1", &apiindex.Schema{Type: "integer", Minimum: &zero}, false},
		{"zero timeout", "0", &apiindex.Schema{Type: "integer", Minimum: &zero}, true},
		{"above maximum", "11", &apiindex.Schema{Type: "integer", Maximum: &ten}, false},
		{"reference sibling bound", "-1", &apiindex.Schema{Type: "integer", AllOf: []*apiindex.Schema{{Minimum: &zero}}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given / When.
			_, err := queryValue(json.RawMessage(tc.value), tc.schema)
			// Then.
			if tc.valid {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}

func TestRetryHeaderSurvivesInvalidBodyDelay(t *testing.T) {
	for _, delay := range []string{`-1`, `"invalid"`, `"NaN"`, `"Inf"`} {
		t.Run(delay, func(t *testing.T) {
			// Given.
			resp := &http.Response{StatusCode: 429,
				Header: http.Header{"Content-Type": {"application/json"}, "Retry-After": {"13"}},
				Body:   io.NopCloser(strings.NewReader(`{"code":"RATE_LIMITED","retry_after_seconds":` + delay + `}`))}
			defer resp.Body.Close()
			// When.
			err := upstreamError(resp, apiRequest{})
			// Then.
			var failure *upstreamFailure
			require.ErrorAs(t, err, &failure)
			require.Equal(t, "13", failure.retryAfter)
		})
	}
}

func TestClampWaitsRejectsNegativeTimeout(t *testing.T) {
	// Given.
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	call := apiRequest{op: apiindex.Operation{Parameters: []apiindex.Parameter{{Name: "timeout_ms", In: "query"}}},
		params: parameters{query: url.Values{"timeout_ms": {"-1"}}}}
	// When.
	err := call.clampWaits(ctx)
	// Then.
	require.Error(t, err)
}

func TestClampWaitsPreservesNonblockingTimeout(t *testing.T) {
	// Given.
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	call := apiRequest{op: apiindex.Operation{Parameters: []apiindex.Parameter{{Name: "timeout_ms", In: "query"}}},
		params: parameters{query: url.Values{"timeout_ms": {"0"}, "wait": {"running"}}}}
	// When.
	err := call.clampWaits(ctx)
	// Then.
	require.NoError(t, err)
	require.Equal(t, "0", call.params.query.Get("timeout_ms"))
}
