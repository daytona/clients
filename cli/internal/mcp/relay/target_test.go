// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package relay_test

import (
	"net/http"
	"net/netip"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/cli/internal/mcp/relay"
)

func TestTransportPreservesStableRawTargets(t *testing.T) {
	for _, target := range []string{
		"/", "/sandboxes/name%2Fpart?name=a%20b&path=%2Ftmp%2Fa&x=%2f",
		"/sandboxes/name%2fpart?x=1&x=2&b=a+b&a=a%20b", "/%252e/%252F",
		"/a//b///c?empty=&=value&&flag", "/a%5Cb/%23/%3F/%25/%00",
		"/a?quote=%27&slash=\\&braces={}&tick=`", "/caf%C3%A9?name=%E2%98%83",
		"/a/%2efoo/foo%2e/%2e%2efoo?dot=..", "/%2e%2F%2e%2e",
	} {
		t.Run(target, func(t *testing.T) {
			// Given an already normalized path/query with significant raw bytes.
			server, received := captureServer(t)
			client, err := relay.NewClient(server.Client(), configFor(t, server.URL))
			require.NoError(t, err)
			req := requestFor(t, server.URL+target)

			// When transported through a real HTTP connection.
			send(t, client, req)

			// Then the request target keeps its exact escaped representation.
			got := <-received
			require.Equal(t, target, got.Target)
			require.NotEmpty(t, got.Header.Get("X-Daytona-Relay"))
		})
	}
}

func TestTransportRefusesWHATWGRewrites(t *testing.T) {
	for _, target := range []string{
		"//other.example/path", "///other.example/path",
		"/a/./b", "/a/../b", "/a/%2e/b", "/a/%2E/b", "/a/.%2e/b",
		"/a/%2e./b", "/a/%2e%2E/b", "/a/..", "/a/%2e", "/a?",
		"/a?quote='", "/a?q=hello world", "/a?q=é",
		"/a?q=\"", "/a?q=<", "/a?q=>", "/a?q=%", "/a?q=%zz",
	} {
		t.Run(target, func(t *testing.T) {
			// Given a target whose raw bytes cannot be attested across the router.
			server, received := captureServer(t)
			transport, err := relay.NewTransport(server.Client().Transport, configFor(t, server.URL))
			require.NoError(t, err)
			req := requestFor(t, server.URL+target)

			// When rejected at the signer boundary.
			resp, err := transport.RoundTrip(req)
			if resp != nil {
				defer resp.Body.Close()
			}

			// Then no request is sent with a MAC the receiver cannot verify.
			require.ErrorIs(t, err, relay.ErrTarget)
			require.Nil(t, resp)
			require.Empty(t, received)
		})
	}
}

func TestTransportChangesMACForEveryCoveredInput(t *testing.T) {
	v := loadCorpus(t).Vectors[3]
	for _, tc := range []struct {
		name   string
		change func(*http.Request)
	}{
		{"method", func(r *http.Request) { r.Method = http.MethodPost }},
		{"encoded_path_case", func(r *http.Request) { r.URL.RawPath = "/sandboxes/name%2fpart" }},
		{"decoded_path", func(r *http.Request) { r.URL.RawPath = "" }},
		{"query_case", func(r *http.Request) { r.URL.RawQuery = "name=a%20b&path=%2Ftmp%2Fa&x=%2F" }},
		{"query_order", func(r *http.Request) { r.URL.RawQuery = "x=%2f&name=a%20b&path=%2Ftmp%2Fa" }},
		{"query_space", func(r *http.Request) { r.URL.RawQuery = "name=a+b&path=%2Ftmp%2Fa&x=%2f" }},
		{"authorization", func(r *http.Request) { r.Header.Set("Authorization", v.Authorization+"other") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given one changed input of a known-good MAC.
			server, received := captureServer(t)
			client, err := relay.NewClient(server.Client(), configFor(t, server.URL))
			require.NoError(t, err)
			req := requestFor(t, server.URL+v.Target)
			req = req.WithContext(relay.WithCaller(t.Context(), netip.MustParseAddr(v.ClientIP)))
			tc.change(req)

			// When signed using the changed bytes.
			send(t, client, req)

			// Then the old MAC is no longer emitted.
			require.NotEqual(t, v.ExpectedHeader, (<-received).Header.Get("X-Daytona-Relay"))
		})
	}
}
