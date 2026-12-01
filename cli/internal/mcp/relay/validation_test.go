// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package relay_test

import (
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/cli/internal/mcp/relay"
)

func TestTransportRejectsInvalidInputsBeforeSending(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*http.Request)
		want   error
	}{
		{"duplicate_auth", func(r *http.Request) { r.Header.Add("Authorization", "Bearer other") }, relay.ErrAuthorization},
		{"case_duplicate_auth", func(r *http.Request) { r.Header["authorization"] = []string{"Bearer other"} }, relay.ErrAuthorization},
		{"missing_auth", func(r *http.Request) { r.Header.Del("Authorization") }, relay.ErrAuthorization},
		{"blank_auth", func(r *http.Request) { r.Header.Set("Authorization", "Bearer ") }, relay.ErrAuthorization},
		{"wrong_scheme", func(r *http.Request) { r.Header.Set("Authorization", "Basic secret") }, relay.ErrAuthorization},
		{"auth_prefix_space", func(r *http.Request) { r.Header.Set("Authorization", " Bearer secret") }, relay.ErrAuthorization},
		{"auth_suffix_space", func(r *http.Request) { r.Header.Set("Authorization", "Bearer secret ") }, relay.ErrAuthorization},
		{"auth_tab", func(r *http.Request) { r.Header.Set("Authorization", "Bearer secret\t") }, relay.ErrAuthorization},
		{"auth_newline", func(r *http.Request) { r.Header.Set("Authorization", "Bearer secret\n") }, relay.ErrAuthorization},
		{"auth_non_ascii", func(r *http.Request) { r.Header.Set("Authorization", "Bearer sécret") }, relay.ErrAuthorization},
		{"auth_oversized", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+strings.Repeat("s", 16385)) }, relay.ErrAuthorization},
		{"auth_trailer", func(r *http.Request) { r.Trailer = http.Header{"authorization": {"Bearer secret"}} }, relay.ErrAuthorization},
		{"invalid_caller", func(r *http.Request) { *r = *r.WithContext(relay.WithCaller(r.Context(), netip.Addr{})) }, relay.ErrCaller},
		{"zoned_caller", func(r *http.Request) {
			*r = *r.WithContext(relay.WithCaller(r.Context(), netip.MustParseAddr("fe80::1%eth0")))
		}, relay.ErrCaller},
		{"request_uri", func(r *http.Request) { r.RequestURI = "/other" }, relay.ErrTarget},
		{"raw_path_mismatch", func(r *http.Request) { r.URL.RawPath = "/other%2f" }, relay.ErrTarget},
		{"opaque_url", func(r *http.Request) { r.URL.Opaque = "//other.test/secret" }, relay.ErrDestination},
		{"fragment", func(r *http.Request) { r.URL.Fragment = "secret" }, relay.ErrDestination},
		{"user_info", func(r *http.Request) { r.URL.User = url.UserPassword("user", "secret") }, relay.ErrDestination},
		{"host_override", func(r *http.Request) { r.Host = "other.test" }, relay.ErrDestination},
		{"nil_url", func(r *http.Request) { r.URL = nil }, relay.ErrDestination},
		{"bad_method", func(r *http.Request) { r.Method = "GET\nsecret" }, relay.ErrMethod},
		{"long_target", func(r *http.Request) { r.URL.Path = "/" + strings.Repeat("s", 65536) }, relay.ErrTarget},
		{"raw_query_fragment", func(r *http.Request) { r.URL.RawQuery = "q=#secret" }, relay.ErrTarget},
		{"raw_query_control", func(r *http.Request) { r.URL.RawQuery = "q=\x7f" }, relay.ErrTarget},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given a malformed boundary input.
			server, received := captureServer(t)
			transport, err := relay.NewTransport(nil, configFor(t, server.URL))
			require.NoError(t, err)
			req := requestFor(t, server.URL+"/api-keys/current")
			tc.change(req)

			// When the signer receives it.
			resp, err := transport.RoundTrip(req)
			if resp != nil {
				defer resp.Body.Close()
			}

			// Then validation is value-free and refuses before network I/O.
			require.ErrorIs(t, err, tc.want)
			require.NotContains(t, err.Error(), "secret")
			require.Nil(t, resp)
			require.Empty(t, received)
		})
	}
}

func TestTransportRejectsAPIKeysWithoutCaller(t *testing.T) {
	for _, prefix := range []string{"dtn_", "dtn1_"} {
		for _, scheme := range []string{"Bearer", "bearer", "BEARER"} {
			t.Run(scheme+"/"+prefix, func(t *testing.T) {
				// Given an API key with no context address.
				transport, err := relay.NewTransport(nil, configFor(t, "https://api.example.test"))
				require.NoError(t, err)
				req := requestFor(t, "https://api.example.test/api-keys/current").WithContext(t.Context())
				req.Header.Set("Authorization", scheme+" "+prefix+"fixture")

				// When it would otherwise be signed as a derived credential.
				resp, err := transport.RoundTrip(req)

				// Then it fails closed instead of attesting an empty address.
				require.ErrorIs(t, err, relay.ErrCaller)
				require.Nil(t, resp)
			})
		}
	}
}

func TestTransportRejectsPreEpochTimestamp(t *testing.T) {
	// Given a clock that cannot produce the unsigned wire timestamp.
	config := configFor(t, "https://api.example.test")
	config.Now = func() time.Time { return time.Unix(-1, 0) }
	transport, err := relay.NewTransport(nil, config)
	require.NoError(t, err)

	// When attempting to sign.
	resp, err := transport.RoundTrip(requestFor(t, "https://api.example.test/sandboxes"))

	// Then no signed negative timestamp can escape.
	require.ErrorIs(t, err, relay.ErrTimestamp)
	require.Nil(t, resp)
}

func TestTransportRemovesRelayTrailers(t *testing.T) {
	// Given streaming body trailers with spoofed relay headers.
	server, received := captureServer(t)
	client, err := relay.NewClient(server.Client(), configFor(t, server.URL))
	require.NoError(t, err)
	req := requestFor(t, server.URL+"/api-keys/current")
	req.Body = io.NopCloser(strings.NewReader("body"))
	req.ContentLength = -1
	req.Trailer = http.Header{
		"x-daytona-relay": {"attacker"}, "X-DAYTONA-CLIENT-IP": {"198.51.100.1"},
		"X-Other": {"kept"},
	}

	// When the body and trailers are sent.
	send(t, client, req)

	// Then only the synthesized header pair can reach the receiver.
	got := <-received
	require.Empty(t, got.Trailer.Values("X-Daytona-Relay"))
	require.Empty(t, got.Trailer.Values("X-Daytona-Client-IP"))
	require.Equal(t, "kept", got.Trailer.Get("X-Other"))
	require.Equal(t, loadCorpus(t).Vectors[0].ExpectedHeader, got.Header.Get("X-Daytona-Relay"))
	require.Contains(t, req.Trailer, "x-daytona-relay")
}
