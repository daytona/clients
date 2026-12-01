// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWakeErrors_whenToolboxResponds_mapsWithoutRetry(t *testing.T) {
	for _, test := range []struct {
		code     string
		status   int
		want     error
		category error
	}{
		{CodeSandboxWaking, 503, ErrSandboxWaking, ErrServiceUnavailable},
		{CodeSandboxStartFailed, 409, ErrSandboxStartFailed, ErrConflict},
	} {
		t.Run(test.code, func(t *testing.T) {
			// Given
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"/": func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(test.status)
					writeJSON(t, w, map[string]string{"source": "DAYTONA_PROXY", "code": test.code, "message": "sandbox unavailable"})
				},
			})
			sandbox := newMutatorSandbox(t, fake)
			// When
			_, err := sandbox.Exec(t.Context(), "true", nil)
			// Then
			require.ErrorIs(t, err, test.want)
			require.ErrorIs(t, err, test.category)
			var failure *Error
			require.ErrorAs(t, err, &failure)
			require.Equal(t, "DAYTONA_PROXY", failure.Source)
			require.Equal(t, test.status, failure.StatusCode)
			require.Len(t, fake.requests(), 1)
		})
	}
}
