// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"context"
	"io"
	"net/http"
	runtimepkg "runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/daytona/clients/cli/internal/mcp/creds"
	"github.com/daytona/clients/cli/internal/workload"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type projectCredentials struct {
	creds.Credentials
	project creds.Project
}

func (c projectCredentials) Project() creds.Project { return c.project }

func TestProjectLifetimeMaximumCacheScopesAndExpires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: two organizations share one cache and different credentials.
		reads := map[string]int{}
		transport := projectRoundTrip(func(req *http.Request) (*http.Response, error) {
			reads[req.URL.Path]++
			body := `{"sandbox_timeout":{"max_seconds":3600}}`
			if strings.Contains(req.URL.Path, "other-org") {
				body = `{"sandbox_timeout":{"max_seconds":7200}}`
			}
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		cache := creds.NewCache[string, int64](10000)
		connection := func(org string) *Runtime {
			return &Runtime{Limits: cache, Credentials: projectCredentials{
				Credentials: transportCredentials{transport: transport},
				project:     creds.Project{ID: "project", OrgID: org},
			}}
		}
		first, member, other := connection("org"), connection("org"), connection("other-org")
		// When: another member reuses the org cap, then its cache expires.
		a, err := first.LifetimeMaximum(t.Context())
		require.NoError(t, err)
		b, err := member.LifetimeMaximum(t.Context())
		require.NoError(t, err)
		c, err := other.LifetimeMaximum(t.Context())
		require.NoError(t, err)
		require.Equal(t, 1, reads["/orgs/org/limits"])
		<-time.After(10 * time.Minute)
		d, err := member.LifetimeMaximum(t.Context())
		require.NoError(t, err)
		// Then.
		require.Equal(t, []int64{3600, 3600, 7200, 3600}, []int64{a, b, c, d})
		require.Equal(t, 2, reads["/orgs/org/limits"])
		require.Equal(t, 1, reads["/orgs/other-org/limits"])
	})
}

func TestRestoreScopeTimeoutLeavesCleanupReserve(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: an unreadable restored secret exhausts only the work budget.
		deletes := 0
		transport := projectRoundTrip(func(req *http.Request) (*http.Response, error) {
			body := ""
			switch req.URL.Path {
			case "/sandboxes/s1":
				if req.Method == http.MethodDelete {
					assert.NoError(t, req.Context().Err())
					deletes++
				} else {
					body = `{"id":"s1","class":"linux","status":"running"}`
				}
			case "/sandboxes/s1/secrets":
				body = `{"bindings":[{"name":"key"}]}`
			case "/secrets/key":
				<-req.Context().Done()
				return nil, req.Context().Err()
			default:
				t.Errorf("unexpected request: %s", req.URL.Path)
			}
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		runtime := &Runtime{Credentials: projectCredentials{Credentials: transportCredentials{transport: transport}, project: creds.Project{OrgID: "org"}},
			Catalogs: creds.NewCache[string, *workload.CatalogCache](10000)}
		client, err := runtime.Credentials.API(t.Context())
		require.NoError(t, err)
		ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
		defer cancel()
		start := time.Now()
		// When.
		err = runtime.checkRestore(ctx, client, "s1")
		// Then: cleanup was sent before the overall call deadline.
		var toolErr *ToolError
		require.ErrorAs(t, err, &toolErr)
		require.Equal(t, "FORBIDDEN", toolErr.Code)
		require.Equal(t, 1, deletes)
		require.Equal(t, 40*time.Second, time.Since(start))
	})
}

func TestProjectListBoundsOversizedAPIResponse(t *testing.T) {
	// Given: a response larger than the credential transport's 8 MiB ceiling.
	runtime := testRuntime(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"sandboxes":[{"id":"s1","name":"`)
		block := strings.Repeat("x", 64<<10)
		for range 480 {
			if _, err := io.WriteString(w, block); err != nil {
				return
			}
		}
		_, _ = io.WriteString(w, `"}],"total":1,"total_relation":"eq"}`)
	})
	client, definitions := projectClient(t, runtime)
	var before, after runtimepkg.MemStats
	runtimepkg.ReadMemStats(&before)
	// When.
	result := callProject(t, client, definitions["sandbox_list"], map[string]any{})
	runtimepkg.ReadMemStats(&after)
	// Then.
	require.True(t, result.IsError)
	require.Equal(t, "PAYLOAD_TOO_LARGE", result.Meta["com.daytona/error_code"])
	require.LessOrEqual(t, len(result.Content[0].(*mcp.TextContent).Text), ErrorBudget)
	// An uncapped decoder grows its buffer for the full 30 MiB value, then
	// allocates that value; the bounded transport stays below that footprint.
	require.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(64<<20))
}
