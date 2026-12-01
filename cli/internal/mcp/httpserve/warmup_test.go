// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

type warmupTransport struct {
	calls       atomic.Int32
	failRefresh bool
}

func (tr *warmupTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	calls := tr.calls.Add(1)
	status := http.StatusOK
	if tr.failRefresh && calls == 2 {
		status = http.StatusServiceUnavailable
	}
	modulus := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{255}, 256))
	body := fmt.Sprintf(`{"keys":[{"kty":"RSA","kid":"test","n":%q,"e":"AQAB"}]}`, modulus)
	return &http.Response{
		StatusCode: status, Header: http.Header{"Content-Type": []string{"application/json"}},
		Body: io.NopCloser(strings.NewReader(body)), Request: req,
	}, nil
}

func TestWarmupRefreshesIdleReadinessAfterTTL(t *testing.T) {
	for _, failRefresh := range []bool{false, true} {
		t.Run(fmt.Sprintf("refresh_failure=%t", failRefresh), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: an idle server with no authenticated requests to refresh keys.
				transport := &warmupTransport{failRefresh: failRefresh}
				config := testConfig("https://api.example")
				config.OAuth = OAuthConfig{Issuer: "https://auth.example", ClientID: "client", ClientSecret: "fixture", APIResource: "https://api.example"}
				config.RelaySecret = strings.Repeat("a", 64)
				config.Transport = transport
				handler, err := New(t.Context(), config)
				require.NoError(t, err)
				defer handler.Close()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan struct{})
				go func() { handler.warmup(ctx); close(done) }()
				synctest.Wait()
				require.Equal(t, int32(1), transport.calls.Load())

				// When: virtual time crosses the cache TTL, without other traffic.
				time.Sleep(time.Hour - time.Second)
				synctest.Wait()
				require.Equal(t, int32(1), transport.calls.Load(), "fresh keys must not be fetched again")
				time.Sleep(time.Second)
				synctest.Wait()
				// Then: a refresh occurs, with failure removing readiness until retry.
				require.Equal(t, int32(2), transport.calls.Load())
				recorder := httptest.NewRecorder()
				handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/readyz", nil))
				status := http.StatusOK
				if failRefresh {
					status = http.StatusServiceUnavailable
				}
				require.Equal(t, status, recorder.Code)
				time.Sleep(29 * time.Second)
				synctest.Wait()
				require.Equal(t, int32(2), transport.calls.Load(), "failed refresh must respect backoff")
				time.Sleep(time.Second)
				synctest.Wait()
				expected := int32(2)
				if failRefresh {
					expected = 3
				}
				require.Equal(t, expected, transport.calls.Load())
				recovered := httptest.NewRecorder()
				handler.ServeHTTP(recovered, httptest.NewRequest(http.MethodGet, "/readyz", nil))
				require.Equal(t, http.StatusOK, recovered.Code)
				cancel()
				synctest.Wait()
				select {
				case <-done:
				default:
					t.Fatal("warmup did not stop on cancellation")
				}
			})
		})
	}
}
