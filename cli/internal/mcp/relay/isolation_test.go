// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package relay_test

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/cli/internal/mcp/relay"
)

func TestClientNeverFollowsRedirects(t *testing.T) {
	for _, code := range []int{301, 302, 303, 307, 308} {
		for _, crossHost := range []bool{false, true} {
			t.Run(strconv.Itoa(code)+"/cross_host="+strconv.FormatBool(crossHost), func(t *testing.T) {
				// Given a signed endpoint redirecting to itself or another service.
				other, leaked := captureServer(t)
				var hits atomic.Int32
				api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					hits.Add(1)
					location := "/stolen"
					if crossHost {
						location = other.URL + "/stolen"
					}
					w.Header().Set("Location", location)
					w.WriteHeader(code)
				}))
				t.Cleanup(api.Close)
				base := api.Client()
				base.Timeout = 9 * time.Second
				base.CheckRedirect = func(*http.Request, []*http.Request) error {
					t.Error("inherited redirect callback must not run")
					return nil
				}
				client, err := relay.NewClient(base, configFor(t, api.URL))
				require.NoError(t, err)
				req := requestFor(t, api.URL+"/redirect")

				// When a caller receives the redirect.
				resp, err := client.Do(req)
				require.NoError(t, err)
				defer resp.Body.Close()

				// Then the original response is returned and no second request occurs.
				require.Equal(t, code, resp.StatusCode)
				require.Equal(t, int32(1), hits.Load())
				require.Empty(t, leaked)
				require.Equal(t, 9*time.Second, client.Timeout)
				require.NotSame(t, base, client)
			})
		}
	}
}

func TestTransportRejectsRedirectEvenWithoutClientPolicy(t *testing.T) {
	// Given a caller accidentally using the transport with default redirects.
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Location", "/redirected")
		w.WriteHeader(http.StatusTemporaryRedirect)
	}))
	t.Cleanup(server.Close)
	transport, err := relay.NewTransport(server.Client().Transport, configFor(t, server.URL))
	require.NoError(t, err)
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}

	// When net/http tries to dispatch the redirect request.
	resp, err := client.Do(requestFor(t, server.URL+"/start"))
	if resp != nil {
		defer resp.Body.Close()
	}

	// Then the transport's backstop prevents a second signed request.
	require.ErrorIs(t, err, relay.ErrRedirect)
	require.Equal(t, int32(1), hits.Load())
}

func TestTransportNeverSendsToOtherServices(t *testing.T) {
	for _, host := range []string{"auth.example.test", "toolbox.example.test", "api.example.test.evil.test"} {
		t.Run(host, func(t *testing.T) {
			// Given a signer scoped to the configured API and an unrelated destination.
			server, leaked := captureServer(t)
			config := configFor(t, "https://api.example.test")
			transport, err := relay.NewTransport(server.Client().Transport, config)
			require.NoError(t, err)
			req := requestFor(t, "https://"+host+"/auth/token")
			req.Header.Set("X-Daytona-Relay", "inbound")
			req.Header.Set("X-Daytona-Client-IP", "203.0.113.8")

			// When misrouted through the API transport.
			resp, err := transport.RoundTrip(req)

			// Then neither credentials nor relay headers leave the process.
			require.ErrorIs(t, err, relay.ErrDestination)
			require.Nil(t, resp)
			require.Empty(t, leaked)
		})
	}
}

func TestAPIBasePathsHaveSegmentBoundaries(t *testing.T) {
	for _, tc := range []struct {
		path string
		ok   bool
	}{
		{"/api", true},
		{"/api/sandboxes", true},
		{"/api/", true},
		{"/apix/sandboxes", false},
		{"/toolbox", false},
		{"/api%2Fother", false},
	} {
		t.Run(tc.path, func(t *testing.T) {
			// Given a configured API beneath a base path.
			server, received := captureServer(t)
			client, err := relay.NewClient(server.Client(), configFor(t, server.URL+"/api/"))
			require.NoError(t, err)
			req := requestFor(t, server.URL+tc.path)

			// When dispatching within or outside its path boundary.
			resp, err := client.Do(req)
			if resp != nil {
				defer resp.Body.Close()
			}

			// Then only actual descendants carry a signature.
			if tc.ok {
				require.NoError(t, err)
				require.Equal(t, tc.path, (<-received).Target)
			} else {
				require.ErrorIs(t, err, relay.ErrDestination)
				require.Empty(t, received)
			}
		})
	}
}

func TestRegionalConstructionUsesIsolatedAllowlistAndSharedPool(t *testing.T) {
	// Given two regional clients constructed over one pooled transport.
	first, firstReceived := captureServer(t)
	second, secondReceived := captureServer(t)
	pool := http.DefaultTransport.(*http.Transport).Clone()
	t.Cleanup(pool.CloseIdleConnections)
	base := &http.Client{Transport: pool, Timeout: 5 * time.Second}
	config := configFor(t, first.URL)
	one, err := relay.NewClient(base, config)
	require.NoError(t, err)
	config.APIBaseURLs[0] = second.URL
	two, err := relay.NewClient(base, config)
	require.NoError(t, err)

	// When both approved clients run, followed by an unapproved cross-region call.
	send(t, one, requestFor(t, first.URL+"/sandboxes"))
	send(t, two, requestFor(t, second.URL+"/sandboxes"))
	resp, err := one.Do(requestFor(t, second.URL+"/sandboxes"))

	// Then construction did not broaden or mutate the first client's allowlist.
	require.ErrorIs(t, err, relay.ErrDestination)
	require.Nil(t, resp)
	require.Len(t, firstReceived, 1)
	require.Len(t, secondReceived, 1)
	require.Same(t, pool, base.Transport)
}
