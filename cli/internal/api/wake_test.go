// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/stretchr/testify/require"
)

func TestClient_reportsWakeCode_whenProxyRefuses(t *testing.T) {
	for _, tc := range []struct {
		code, hint   string
		status, exit int
	}{
		{CodeSandboxWaking, "retry the same request", 503, cerr.ExitFailure},
		{CodeSandboxStartFailed, "daytona sandbox get", 409, cerr.ExitConflict},
	} {
		t.Run(tc.code, func(t *testing.T) {
			// Given
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, err := fmt.Fprintf(w, `{"code":%q,"message":"sandbox unavailable","source":"DAYTONA_PROXY"}`, tc.code)
				if err != nil {
					t.Errorf("write wake error response: %v", err)
				}
			}))
			t.Cleanup(server.Close)
			// When
			err := New(server.URL, "token", "test").Do(context.Background(), http.MethodGet, "/sandboxes/example", nil, nil, nil)
			// Then
			require.Equal(t, tc.exit, cerr.ExitCode(err))
			require.Equal(t, tc.code, cerr.DetailsOf(err).Code)
			require.Equal(t, SourceProxy, cerr.DetailsOf(err).Source)
			require.Contains(t, cerr.DetailsOf(err).Hint, tc.hint)
			require.Equal(t, int32(1), requests.Load(), "a wake code is never retried")
		})
	}
}
