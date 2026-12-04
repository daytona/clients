// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package toolbox

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/daytona/clients/mcp/v2/sandboxtools"
	"github.com/stretchr/testify/require"
)

func TestProxyOutcomeUsesGenericRetryWhenHeaderIsInvalid(t *testing.T) {
	for _, header := range []string{"+Inf", "Inf", "Infinity", "NaN", "-Inf", "-1", "invalid"} {
		t.Run(header, func(t *testing.T) {
			// Given.
			resp := &http.Response{StatusCode: http.StatusTooManyRequests,
				Header: http.Header{"Content-Type": {"application/json"}, "Retry-After": {header}},
				Body:   io.NopCloser(strings.NewReader(`{"source":"DAYTONA_API","code":"RATE_LIMITED","message":"busy"}`))}
			// When.
			_, err := classify(t.Context(), resp, 1024)
			// Then.
			var outcome *sandboxtools.OutcomeError
			require.ErrorAs(t, err, &outcome)
			require.Equal(t, "Daytona is busy; retry shortly", outcome.Message)
		})
	}
}
