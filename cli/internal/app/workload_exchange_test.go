// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/daytona/clients/cli/internal/config"
	"github.com/daytona/clients/cli/internal/output"
	"github.com/daytona/clients/cli/internal/ui"
	"github.com/stretchr/testify/require"
)

const (
	exchangeTestOrg     = "11111111-1111-1111-1111-111111111111"
	exchangeTestProject = "22222222-2222-2222-2222-222222222222"
)

// latestOnlyServer accepts only `Bearer <current>` and answers any other
// bearer with the status in refusal (401 or 403).
func latestOnlyServer(t *testing.T, current *atomic.Value, refusal *atomic.Int32) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+current.Load().(string) {
			w.WriteHeader(int(refusal.Load()))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// credentialCache stands in for the login's credential cache: it returns the
// cached credential, drops it only when it is the one named rejected, and
// issues prefix-N when nothing is cached.
type credentialCache struct {
	mu     sync.Mutex
	prefix string
	cached string
	issued int
}

func (c *credentialCache) get(rejected string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if rejected != "" && rejected == c.cached {
		c.cached = ""
	}
	if c.cached == "" {
		c.cached = fmt.Sprintf("%s-%d", c.prefix, c.issued)
		c.issued++
	}
	return c.cached
}

func exchangeTestApp(srv *httptest.Server) *App {
	return &App{
		Profile:          &config.Profile{Name: "default", APIURL: srv.URL, OrgID: exchangeTestOrg, ProjectByOrg: map[string]string{exchangeTestOrg: exchangeTestProject}},
		Format:           output.FormatJSON,
		Mode:             ui.Mode{},
		CredentialSource: "profile-oidc",
	}
}

// A long command re-arms a copy of the workload client before each mint (a
// sandbox access token's minter). Each exchange must drop the credential the
// refused request carried: dropping the one the client was built with leaves
// the cache serving the refused credential back, and the command fails.
func TestWorkloadClient_platformToken_exchangesTheRefusedToken_afterEachRearm(t *testing.T) {
	var current atomic.Value
	current.Store("ptok-0")
	var refusal atomic.Int32
	refusal.Store(http.StatusUnauthorized)
	srv := latestOnlyServer(t, &current, &refusal)
	cache := &credentialCache{prefix: "ptok"}
	a := exchangeTestApp(srv)
	a.PlatformTokenFn = func(_ context.Context, project, rejected string) (string, bool, error) {
		require.Equal(t, exchangeTestProject, project)
		return cache.get(rejected), true, nil
	}
	a.WorkloadCredentialFn = func(context.Context, string, string) (string, error) {
		return "", errors.New("the project key path must not run")
	}
	c, _, err := a.WorkloadClient(t.Context(), nil)
	require.NoError(t, err)
	require.Equal(t, "ptok-0", c.Credential)
	for _, next := range []string{"ptok-1", "ptok-2"} {
		// When the token the client holds expires and the client is re-armed.
		current.Store(next)
		c.RearmUnauthorized()
		// Then the exchange replaces it, and the request succeeds.
		require.NoError(t, c.Do(t.Context(), http.MethodGet, "/x", nil, nil, nil), next)
		require.Equal(t, next, c.Credential)
	}
}

// The cached-key client exchanges on a 403 as well (RetryForbidden): a key
// cached under a narrower ceiling is refused with 403. The key it exchanges
// for is authoritative, so the next refusal is a 401 on that fresh key.
func TestWorkloadClient_cachedKey_exchangesTheRefusedKey_afterEachRearm(t *testing.T) {
	for _, first := range []int32{http.StatusUnauthorized, http.StatusForbidden} {
		t.Run(http.StatusText(int(first)), func(t *testing.T) {
			var current atomic.Value
			current.Store("key-0")
			var refusal atomic.Int32
			srv := latestOnlyServer(t, &current, &refusal)
			cache := &credentialCache{prefix: "key"}
			a := exchangeTestApp(srv)
			a.CachedWorkloadKeyFn = func(project string) string {
				require.Equal(t, exchangeTestProject, project)
				return cache.get("")
			}
			a.WorkloadCredentialFn = func(_ context.Context, project, rejected string) (string, error) {
				require.Equal(t, exchangeTestProject, project)
				return cache.get(rejected), nil
			}
			c, _, err := a.WorkloadClient(t.Context(), nil)
			require.NoError(t, err)
			require.Equal(t, "key-0", c.Credential)
			require.True(t, c.RetryForbidden, "a cached key is exchanged on a 403 too")
			for round, next := range []string{"key-1", "key-2"} {
				// When the key the client holds is refused (the first time
				// with first, then with 401) and the client is re-armed.
				refusal.Store(http.StatusUnauthorized)
				if round == 0 {
					refusal.Store(first)
				}
				current.Store(next)
				c.RearmUnauthorized()
				// Then the exchange replaces it, and the request succeeds.
				require.NoError(t, c.Do(t.Context(), http.MethodGet, "/x", nil, nil, nil), next)
				require.Equal(t, next, c.Credential)
			}
		})
	}
}
