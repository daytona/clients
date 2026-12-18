// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

var errTestTransportScope = errors.New("test transport refused another API base")

func TestHostedRegionalSandboxRebindsScopedAPITransport(t *testing.T) {
	// Given: the trusted catalog routes a tagged sandbox to another API base.
	var reads, mints atomic.Int32
	regional := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sandboxes/sbx_37EWfWxhwVEGTT5BcjfE2L-r1":
			reads.Add(1)
			_, _ = io.WriteString(w, `{"id":"sbx_37EWfWxhwVEGTT5BcjfE2L-r1","class":"linux","status":"running","toolbox_proxy_url":"https://proxy.example.test"}`)
		case "/sandboxes/sbx_37EWfWxhwVEGTT5BcjfE2L-r1/access-token":
			mints.Add(1)
			_, _ = fmt.Fprintf(w, `{"access_token":"sandbox","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
		default:
			w.WriteHeader(404)
		}
	}))
	defer regional.Close()
	a, _ := keyAuthenticator(t, newAuthClock(), func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api-keys/current":
			keyReply(w, `[]`)
		case "/regions":
			_, _ = fmt.Fprintf(w, `{"regions":[{"id":"r1","api_base_url":%q}]}`, regional.URL)
		default:
			w.WriteHeader(404)
		}
	})
	caller := netip.MustParseAddr("203.0.113.1")
	a.options.APITransport = func(base string) http.RoundTripper {
		return authRoundTrip(func(r *http.Request) (*http.Response, error) {
			if r.URL.Scheme+"://"+r.URL.Host != base {
				return nil, errTestTransportScope
			}
			if CallerAddress(r.Context()) != caller {
				t.Error("regional request lost its API-key caller")
			}
			return http.DefaultTransport.RoundTrip(r)
		})
	}
	provider, _, err := a.Authenticate(t.Context(), AuthenticationRequest{Bearer: "dtn_test", Caller: caller})
	require.NoError(t, err)
	// When.
	access, err := provider.Sandbox(t.Context(), "sbx_37EWfWxhwVEGTT5BcjfE2L-r1")
	// Then.
	require.NoError(t, err)
	require.Equal(t, regional.URL, access.APIBase)
	require.Equal(t, int32(1), reads.Load())
	require.Equal(t, int32(1), mints.Load())
}

func TestHostedRegionalOAuthClonePreservesRefreshAndEmptyCaller(t *testing.T) {
	// Given: a regional request rejects the first derived project token.
	rig := newOAuthRig(t)
	var calls atomic.Int32
	regional := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(401)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	defer regional.Close()
	rig.a.options.APITransport = func(base string) http.RoundTripper {
		return authRoundTrip(func(r *http.Request) (*http.Response, error) {
			if r.URL.Scheme+"://"+r.URL.Host != base {
				return nil, errTestTransportScope
			}
			if CallerAddress(r.Context()).IsValid() {
				t.Error("OAuth request retained a caller address")
			}
			return http.DefaultTransport.RoundTrip(r)
		})
	}
	provider, _, err := rig.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: rig.clientToken(nil)})
	require.NoError(t, err)
	home, err := provider.API(t.Context())
	require.NoError(t, err)
	// When: the existing routing helper clones directly, without APIForRegion.
	err = home.WithBaseURL(regional.URL).Do(t.Context(), http.MethodGet, "/probe", nil, nil, nil)
	// Then.
	require.NoError(t, err)
	require.Equal(t, int32(2), calls.Load())
	require.Equal(t, int32(2), rig.projectCalls.Load())
	require.Equal(t, rig.apiServer.URL, home.BaseURL)
}
