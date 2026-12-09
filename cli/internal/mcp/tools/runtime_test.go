// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"io"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRuntimeRetriesCatalogWhenPreviousFetchFailed(t *testing.T) {
	for _, route := range []string{"resolve", "region"} {
		t.Run(route, func(t *testing.T) {
			// Given: the initial region catalog read fails transiently.
			var reads atomic.Int64
			r := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
				switch req.URL.Path {
				case "/regions":
					if reads.Add(1) == 1 {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					_, _ = io.WriteString(w, `{"regions":[]}`)
				case "/sandboxes/s1":
					w.WriteHeader(http.StatusNotFound)
				default:
					t.Errorf("unexpected request %s", req.URL.Path)
					w.WriteHeader(http.StatusInternalServerError)
				}
			})
			switch route {
			case "resolve":
				_, err := r.Resolve(t.Context(), "s1")
				require.Error(t, err)
			case "region":
				_, err := r.regionClient(t.Context(), "r")
				require.Error(t, err)
			}

			// When: a subsequent call uses the same connection.
			switch route {
			case "resolve":
				_, err := r.Resolve(t.Context(), "s1")
				require.Error(t, err) // The sandbox still does not exist.
			case "region":
				_, err := r.regionClient(t.Context(), "r")
				require.NoError(t, err)
			}

			// Then: the catalog failure was not cached for ten minutes.
			require.EqualValues(t, 2, reads.Load())
		})
	}
}
