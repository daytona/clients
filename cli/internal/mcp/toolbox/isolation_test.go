// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package toolbox

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/daytona/clients/cli/internal/mcp/creds"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDaemonDoesNotForwardTrailers(t *testing.T) {
	// Given: a request with caller-controlled trailers as well as headers.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, err := io.ReadAll(req.Body)
		assert.NoError(t, err)
		assert.Equal(t, "payload", string(body))
		assert.Empty(t, req.Trailer)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	daemon, err := localPool(t).Daemon(creds.SandboxAccess{URL: server.URL, Token: "sandbox"})
	require.NoError(t, err)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "/files/upload", io.NopCloser(strings.NewReader("payload")))
	require.NoError(t, err)
	req.Trailer = http.Header{"X-Inbound-Secret": []string{"private"}}

	// When.
	response, err := daemon.Do(t.Context(), req, 32, sandboxtools.DoOptions{})

	// Then: only the intended body and synthesized headers crossed the boundary.
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
}
