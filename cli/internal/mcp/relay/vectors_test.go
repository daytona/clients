// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package relay_test

import (
	"net/http"
	"net/netip"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/cli/internal/mcp/relay"
)

func TestTransportMatchesEveryServerVector(t *testing.T) {
	corpus := loadCorpus(t)
	for _, v := range corpus.Vectors {
		t.Run(v.Name, func(t *testing.T) {
			// Given the independent server corpus and a real HTTP receiver.
			server, received := captureServer(t)
			config := configFor(t, server.URL)
			config.Now = func() time.Time { return time.Unix(v.Timestamp, 0) }
			client, err := relay.NewClient(server.Client(), config)
			require.NoError(t, err)
			ctx := t.Context()
			if v.ClientIP != "" {
				ctx = relay.WithCaller(ctx, netip.MustParseAddr(v.ClientIP))
			}
			req, err := http.NewRequestWithContext(ctx, v.Method, server.URL+v.Target, nil)
			require.NoError(t, err)
			req.Header.Set("Authorization", v.Authorization)

			// When signed and sent on the wire.
			send(t, client, req)

			// Then byte-exact inputs and the independently computed MAC agree.
			got := <-received
			require.Equal(t, v.Method, got.Method)
			require.Equal(t, v.Target, got.Target)
			require.Equal(t, []string{v.Authorization}, got.Header.Values("Authorization"))
			require.Equal(t, []string{v.ExpectedHeader}, got.Header.Values("X-Daytona-Relay"))
			if v.CanonicalClientIP == "" {
				require.NotContains(t, got.Header, "X-Daytona-Client-Ip")
			} else {
				require.Equal(t, []string{v.CanonicalClientIP}, got.Header.Values("X-Daytona-Client-IP"))
			}
		})
	}
}

func TestTransportReplacesEveryInvalidCorpusHeaderAndDuplicates(t *testing.T) {
	corpus := loadCorpus(t)
	for i, invalid := range corpus.InvalidHeaders {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			// Given malicious relay/IP duplicates, including noncanonical map keys.
			server, received := captureServer(t)
			client, err := relay.NewClient(server.Client(), configFor(t, server.URL))
			require.NoError(t, err)
			v := corpus.Vectors[0]
			req := requestFor(t, server.URL+v.Target)
			req.Header["X-Daytona-Relay"] = []string{invalid, invalid}
			req.Header["x-daytona-relay"] = []string{invalid}
			req.Header["X-DAYTONA-CLIENT-IP"] = []string{"198.51.100.1", "198.51.100.2"}
			req.Header["x-daytona-client-ip"] = []string{"garbage"}

			// When sent through the signer.
			send(t, client, req)

			// Then none of the input values can author or duplicate the wire headers.
			got := <-received
			require.Equal(t, []string{v.ExpectedHeader}, got.Header.Values("X-Daytona-Relay"))
			require.Equal(t, []string{v.CanonicalClientIP}, got.Header.Values("X-Daytona-Client-IP"))
			require.Equal(t, []string{invalid, invalid}, req.Header["X-Daytona-Relay"])
		})
	}
}

func TestTransportReadsCallerFromEachConcurrentRequest(t *testing.T) {
	// Given one shared client, used concurrently with distinct caller contexts.
	server, received := captureServer(t)
	client, err := relay.NewClient(server.Client(), configFor(t, server.URL))
	require.NoError(t, err)
	for _, ip := range []string{"203.0.113.7", "203.0.113.8", "2001:db8::1"} {
		t.Run(ip, func(t *testing.T) {
			t.Parallel()
			req := requestFor(t, server.URL+"/api-keys/current")
			req = req.WithContext(relay.WithCaller(t.Context(), netip.MustParseAddr(ip)))

			// When a cached client performs a caller-specific request.
			send(t, client, req)
		})
	}
	// Parent cleanup runs after the concurrent requests finish.
	t.Cleanup(func() {
		// Then every caller is represented exactly once with a distinct MAC.
		require.Len(t, received, 3)
		ips := map[string]bool{}
		macs := map[string]bool{}
		for range 3 {
			got := <-received
			ips[got.Header.Get("X-Daytona-Client-IP")] = true
			macs[got.Header.Get("X-Daytona-Relay")] = true
		}
		require.Equal(t, map[string]bool{"203.0.113.7": true, "203.0.113.8": true, "2001:db8::1": true}, ips)
		require.Len(t, macs, 3)
	})
}

func TestTransportClearsSpoofedAddressForDerivedCredentials(t *testing.T) {
	// Given a derived credential with no caller and attacker-supplied IP headers.
	server, received := captureServer(t)
	client, err := relay.NewClient(server.Client(), configFor(t, server.URL))
	require.NoError(t, err)
	v := loadCorpus(t).Vectors[4]
	req, err := http.NewRequestWithContext(t.Context(), v.Method, server.URL+v.Target, nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", v.Authorization)
	req.Header["x-daytona-client-ip"] = []string{"203.0.113.7"}

	// When sent as the server's own request.
	send(t, client, req)

	// Then the empty-address form has no IP header at all.
	got := <-received
	require.Empty(t, got.Header.Values("X-Daytona-Client-IP"))
	require.Equal(t, []string{v.ExpectedHeader}, got.Header.Values("X-Daytona-Relay"))
}
