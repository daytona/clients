// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package toolbox

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/stretchr/testify/require"
)

func TestClient_reportsWakeFailure_withoutRetryingRequest(t *testing.T) {
	for _, tc := range []struct {
		code, hint   string
		status, exit int
	}{
		{api.CodeSandboxWaking, "retry the same request", 503, cerr.ExitFailure},
		{api.CodeSandboxStartFailed, "daytona sandbox get", 409, cerr.ExitConflict},
	} {
		t.Run(tc.code, func(t *testing.T) {
			// Given
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, err := fmt.Fprintf(w, `{"code":%q,"message":"sandbox unavailable","source":"DAYTONA_PROXY"}`, tc.code)
				if err != nil {
					t.Errorf("write wake error response: %v", err)
				}
			}))
			t.Cleanup(server.Close)
			client := New(api.New(server.URL, "sandbox-token", "test"))
			// When
			err := client.PostJSON(context.Background(), "/process", nil, nil, nil)
			// Then
			require.Equal(t, tc.exit, cerr.ExitCode(err))
			require.Equal(t, int32(1), calls.Load(), "a process submission must not be replayed")
			require.Equal(t, tc.code, cerr.DetailsOf(err).Code)
			require.Equal(t, api.SourceProxy, cerr.DetailsOf(err).Source)
			require.Contains(t, cerr.DetailsOf(err).Hint, tc.hint)
		})
	}
}
