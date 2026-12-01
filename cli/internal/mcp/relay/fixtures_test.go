// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package relay_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/cli/internal/mcp/relay"
)

type vector struct {
	Name              string `json:"name"`
	Timestamp         int64  `json:"timestamp"`
	Method            string `json:"method"`
	Target            string `json:"target"`
	ClientIP          string `json:"client_ip"`
	CanonicalClientIP string `json:"canonical_client_ip"`
	Authorization     string `json:"authorization"`
	ExpectedHeader    string `json:"expected_header"`
}

type corpus struct {
	Version        int      `json:"version"`
	SecretHex      string   `json:"secret_hex"`
	Vectors        []vector `json:"vectors"`
	InvalidHeaders []string `json:"invalid_headers"`
}

func loadCorpus(t *testing.T) corpus {
	t.Helper()
	raw, err := os.ReadFile("../../../../contract/relay-mac-vectors.json")
	require.NoError(t, err)
	var c corpus
	require.NoError(t, json.Unmarshal(raw, &c))
	require.Equal(t, 1, c.Version)
	require.NotEmpty(t, c.Vectors)
	require.NotEmpty(t, c.InvalidHeaders)
	return c
}

func configFor(t *testing.T, base string) relay.Config {
	t.Helper()
	return relay.Config{
		SecretHex:   loadCorpus(t).SecretHex,
		APIBaseURLs: []string{base},
		Now:         func() time.Time { return time.Unix(1800000000, 0) },
	}
}

type capturedRequest struct {
	Method  string
	Target  string
	Header  http.Header
	Trailer http.Header
}

func captureServer(t *testing.T) (*httptest.Server, <-chan capturedRequest) {
	t.Helper()
	captured := make(chan capturedRequest, 32)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, io.LimitReader(r.Body, 1024*1024)); err != nil {
			t.Error(err)
		}
		captured <- capturedRequest{r.Method, r.RequestURI, r.Header.Clone(), r.Trailer.Clone()}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)
	return server, captured
}

func requestFor(t *testing.T, target string) *http.Request {
	t.Helper()
	ctx := relay.WithCaller(t.Context(), netip.MustParseAddr("203.0.113.7"))
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	require.NoError(t, err)
	r.Header.Set("Authorization", loadCorpus(t).Vectors[0].Authorization)
	return r
}

func send(t *testing.T, client *http.Client, req *http.Request) {
	t.Helper()
	response, err := client.Do(req)
	require.NoError(t, err)
	defer response.Body.Close()
	require.Equal(t, http.StatusNoContent, response.StatusCode)
}
