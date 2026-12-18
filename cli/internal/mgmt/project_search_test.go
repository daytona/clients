// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package mgmt

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/cli/internal/api"
)

const searchTestOrg = "11111111-1111-1111-1111-111111111111"

type projectRoutes struct {
	mu    sync.Mutex
	paths []string
}

func (r *projectRoutes) record(path string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.paths = append(r.paths, path)
}

func (r *projectRoutes) count(path string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, p := range r.paths {
		if p == path {
			n++
		}
	}
	return n
}

func TestFindProject_whenSearchConnectionDrops_returnsTheErrorWithoutListing(t *testing.T) {
	// Given
	routes := &projectRoutes{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routes.record(r.URL.Path)
		if strings.HasSuffix(r.URL.Path, "/projects/search") {
			conn, _, err := w.(http.Hijacker).Hijack()
			require.NoError(t, err)
			_ = conn.Close()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"projects":[],"next_cursor":null}`))
	}))
	t.Cleanup(srv.Close)
	c := api.New(srv.URL, "jwt", "test")
	// When
	_, err := FindProject(context.Background(), c, searchTestOrg, "lab")
	// Then
	require.Error(t, err)
	var apiErr *api.APIError
	require.False(t, errors.As(err, &apiErr), "a dropped connection is not an API answer: %v", err)
	require.Equal(t, 1, routes.count("/orgs/"+searchTestOrg+"/projects/search"))
	require.Zero(t, routes.count("/orgs/"+searchTestOrg+"/projects"), "a transport failure must not fall back to the list")
}

func TestSearchExactProject_whenReferenceIsUUID_sendsNoRequest(t *testing.T) {
	for _, ref := range []string{
		"44444444-4444-4444-4444-444444444444",
		"44444444444444444444444444444444",
		"{44444444-4444-4444-4444-444444444444}",
	} {
		t.Run(ref, func(t *testing.T) {
			// Given
			routes := &projectRoutes{}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				routes.record(r.URL.Path)
				w.WriteHeader(http.StatusInternalServerError)
			}))
			t.Cleanup(srv.Close)
			c := api.New(srv.URL, "jwt", "test")
			// When
			found, err := SearchExactProject(context.Background(), c, searchTestOrg, ref)
			// Then
			require.NoError(t, err)
			require.Nil(t, found)
			require.Empty(t, routes.paths, "an id is matched as an id by the list, never searched as a name")
		})
	}
}
