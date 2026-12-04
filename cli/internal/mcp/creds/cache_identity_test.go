// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/app"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIdentityIsRequestLocalEvenForNestedCLIClients(t *testing.T) {
	// Given: nested CLI credential hooks construct their ordinary API client.
	var mu sync.Mutex
	seen := map[string]bool{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		assert.Equal(t, "mcp", req.Header.Get("X-Daytona-Source"))
		assert.Equal(t, app.Version, req.Header.Get("X-Daytona-SDK-Version"))
		mu.Lock()
		seen[req.Header.Get("User-Agent")] = true
		mu.Unlock()
		w.WriteHeader(204)
	}))
	defer upstream.Close()
	client := api.New(upstream.URL, "account-token", app.Version)
	// When: two independent request identities use one unchanged client.
	var wg sync.WaitGroup
	for _, name := range []string{"one/1", "two/2"} {
		wg.Go(func() {
			ctx := WithClientIdentity(t.Context(), name)
			assert.NoError(t, client.Do(ctx, http.MethodPost, "/auth/token", nil, nil, nil))
		})
	}
	wg.Wait()
	// Then: header attribution stays per request, including nested exchanges.
	require.Len(t, seen, 2)
	require.True(t, seen["daytona-mcp/"+app.Version+" (one/1)"])
	require.True(t, seen["daytona-mcp/"+app.Version+" (two/2)"])
	require.Empty(t, client.Source)
	require.Equal(t, "cli/"+app.Version, client.UserAgent)
}

func TestIdentityRemovesControlsAndBoundsUnicodeCharacters(t *testing.T) {
	// Given.
	raw := "client\r\n" + strings.Repeat("界", 200)
	// When.
	ctx := WithClientIdentity(context.Background(), raw)
	// Then: names remain useful while header controls and overlong tails do not.
	value := ClientIdentity(ctx)
	require.Len(t, []rune(value), 128)
	require.NotContains(t, value, "\r")
	require.NotContains(t, value, "\n")
	require.Contains(t, value, "界")
}
