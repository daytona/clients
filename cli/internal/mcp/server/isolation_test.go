// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package server

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/daytona/clients/cli/internal/app"
	"github.com/daytona/clients/cli/internal/mcp/creds"
	"github.com/daytona/clients/cli/internal/mcp/tools"
	"github.com/daytona/clients/cli/internal/workload"
	"github.com/stretchr/testify/require"
)

func TestSharedCatalogsDoNotExposeAnotherOrganizationsRegion(t *testing.T) {
	// Given: only organization A can discover the dedicated region.
	var regionalReads atomic.Int64
	regional := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		regionalReads.Add(1)
		if req.Header.Get("Authorization") != "Bearer key-a" {
			t.Error("another organization reached the private region")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = io.WriteString(w, `{"id":"s1","status":"running","class":"linux","region_id":"dedicated"}`)
	}))
	defer regional.Close()
	home := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/regions":
			if req.Header.Get("Authorization") == "Bearer key-a" {
				_, _ = fmt.Fprintf(w, `{"regions":[{"id":"dedicated","name":"dedicated","api_base_url":%q}]}`, regional.URL)
			} else {
				_, _ = io.WriteString(w, `{"regions":[]}`)
			}
		case "/sandboxes/s1":
			w.WriteHeader(http.StatusNotFound)
		default:
			t.Errorf("unexpected %s", req.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer home.Close()
	catalogs := creds.NewCache[string, *workload.CatalogCache](10000)

	// When: connections for A and B use the same process-wide catalog cache.
	for _, org := range []string{"a", "b"} {
		dir := t.TempDir()
		a, err := app.Load(app.Globals{APIURL: home.URL, APIKey: "key-" + org, APIKeySet: true}, io.Discard, io.Discard, func(key string) string {
			if key == "DAYTONA_CONFIG_DIR" {
				return dir
			}
			return ""
		})
		require.NoError(t, err)
		a.StaticKeyProjectFn = func(context.Context) (app.StaticKeyProject, bool, error) {
			return app.StaticKeyProject{ID: "project-" + org, OrgID: "org-" + org}, true, nil
		}
		runtime := &tools.Runtime{Credentials: creds.NewProfile(a), Catalogs: catalogs}
		resolved, err := runtime.Resolve(t.Context(), "s1")
		switch org {
		case "a":
			require.NoError(t, err)
			require.Equal(t, "s1", resolved.Detail.Id)
		case "b":
			require.Error(t, err)
		}
	}

	// Then: B never borrows A's region even after A warmed the shared cache.
	require.EqualValues(t, 1, regionalReads.Load())
}
