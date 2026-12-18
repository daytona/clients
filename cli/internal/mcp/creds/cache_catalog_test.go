// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestSandboxRetriesCatalogAfterFailedFetch(t *testing.T) {
	for _, cancelFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancelled=%t", cancelFirst), func(t *testing.T) {
			// Given: the first catalog request fails or its caller disconnects.
			var catalogReads atomic.Int32
			started := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch req.URL.Path {
				case "/regions":
					if catalogReads.Add(1) == 1 {
						close(started)
						if cancelFirst {
							<-req.Context().Done()
						}
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					_, _ = io.WriteString(w, `{"regions":[{"id":"east"}]}`)
				case "/sandboxes/sbx_37EWfWxhwVEGTT5BcjfE2L-east":
					_, _ = io.WriteString(w, `{"id":"sbx_37EWfWxhwVEGTT5BcjfE2L-east","class":"linux","status":"running","region_id":"east","toolbox_proxy_url":"https://proxy.example.test"}`)
				case "/sandboxes/sbx_37EWfWxhwVEGTT5BcjfE2L-east/access-token":
					_, _ = fmt.Fprintf(w, `{"access_token":"sandbox","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
				default:
					t.Errorf("unexpected %s", req.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			profile := NewProfile(profileApp(t, server.URL))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			failed := make(chan error, 1)
			go func() {
				_, err := profile.Sandbox(ctx, "sbx_37EWfWxhwVEGTT5BcjfE2L-east")
				failed <- err
			}()
			<-started
			if cancelFirst {
				cancel()
			}
			require.Error(t, <-failed)

			// When: a healthy caller resolves the same sandbox immediately.
			access, err := profile.Sandbox(t.Context(), "sbx_37EWfWxhwVEGTT5BcjfE2L-east")

			// Then: the failed request has not poisoned routing for ten minutes.
			require.NoError(t, err)
			require.Equal(t, "sandbox", access.Token)
			require.Equal(t, int32(2), catalogReads.Load())
		})
	}
}
