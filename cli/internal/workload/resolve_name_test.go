// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package workload

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	api "github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const taggedSandboxID = "sbx_37EWfWxhwVEGTT5BcjfE2L-region-a"

func sandboxDetailJSON(id, name string) string {
	return `{"class":"linux","spot":false,"cpu":1,"id":"` + id + `","image":{"id":"img_py312","name":"python:3.12"},"labels":{"name":"` + name + `"},"lifecycle_policy":{},"memory_mib":512,"name":"` + name + `","port_map":[],"region_id":"region-a","disk_mib":1024,"status":"running","toolbox_proxy_url":"https://tb.example","cores_max":1}`
}

func searchItemJSON(id, name, status string) string {
	return `{"class":"linux","cpu":1,"id":"` + id + `","name":"` + name + `","region_id":"region-a","status":"` + status + `","cores_max":1,"memory_mib":512,"disk_mib":1024,"port_map":[],"cursor":"c"}`
}

// nameLookupServer is a home API that answers a sandbox name the way the
// platform does: GET /sandboxes/<name> is a 404 (the router reads a hyphenated
// name as an id with a region tag), and search finds the name label.
func nameLookupServer(t *testing.T, regional, trap string, searchBody string, searches *atomic.Int32) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/regions":
			_, _ = w.Write([]byte(`{"regions":[
				{"id":"region-a","name":"Region A","available":true,"api_base_url":"` + regional + `"},
				{"id":"sum","name":"Sum","available":true,"api_base_url":"` + trap + `"}
			],"default_region_id":null,"default_region_pinned":false}`))
		case "/sandboxes/search":
			searches.Add(1)
			var labels map[string]string
			assert.NoError(t, json.Unmarshal([]byte(r.URL.Query().Get("labels")), &labels))
			assert.Equal(t, map[string]string{"name": "primes-sum"}, labels)
			_, _ = w.Write([]byte(searchBody))
		case "/sandboxes/primes-sum":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"NOT_FOUND","message":"region \"sum\" does not exist","source":"DAYTONA_ROUTER"}`))
		default:
			t.Errorf("unexpected home request %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

func trapServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("a sandbox name was routed as a region tag: %s", r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}))
}

func TestResolveSandbox_hyphenatedNameResolvesByName(t *testing.T) {
	// Given a sandbox named primes-sum in region-a, and a listed region "sum".
	trap := trapServer(t)
	defer trap.Close()
	regional := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/sandboxes/"+taggedSandboxID, r.URL.Path)
		_, _ = w.Write([]byte(sandboxDetailJSON(taggedSandboxID, "primes-sum")))
	}))
	defer regional.Close()
	var searches atomic.Int32
	home := nameLookupServer(t, regional.URL, trap.URL, `{"sandboxes":[`+
		searchItemJSON("sbx_5DU2L2vQsyTXuu9NEUKT3f-region-a", "primes-sum", "deleted")+`,`+
		searchItemJSON("sbx_5DU2L2vQsyTXuu9NEUKT3f-region-b", "primes-sum-2", "running")+`,`+
		searchItemJSON(taggedSandboxID, "primes-sum", "running")+`]}`, &searches)
	defer home.Close()

	// When resolving the name.
	resolved, err := ResolveSandbox(context.Background(), api.New(home.URL, "k", "test"), NewCatalogCache(), "primes-sum")

	// Then the live sandbox with exactly that name is found, in its region.
	require.NoError(t, err)
	require.Equal(t, taggedSandboxID, resolved.Detail.Id)
	require.Equal(t, regional.URL, resolved.Client.BaseURL)
	require.Equal(t, int32(1), searches.Load())
}

func TestResolveSandbox_unknownNameIsNotFoundNotAMissingRegion(t *testing.T) {
	trap := trapServer(t)
	defer trap.Close()
	var searches atomic.Int32
	home := nameLookupServer(t, trap.URL, trap.URL, `{"sandboxes":[]}`, &searches)
	defer home.Close()

	_, err := ResolveSandbox(context.Background(), api.New(home.URL, "k", "test"), NewCatalogCache(), "primes-sum")

	require.Equal(t, cerr.ExitNotFound, cerr.ExitCode(err))
	require.EqualError(t, err, `no sandbox with id or name "primes-sum"`)
	details := cerr.DetailsOf(err)
	require.Equal(t, cerr.SourceCLI, details.Source)
	require.NotContains(t, details.Hint, "region")
}

func TestResolveSandbox_nameOfSeveralSandboxesIsAmbiguous(t *testing.T) {
	trap := trapServer(t)
	defer trap.Close()
	var searches atomic.Int32
	home := nameLookupServer(t, trap.URL, trap.URL, `{"sandboxes":[`+
		searchItemJSON(taggedSandboxID, "primes-sum", "running")+`,`+
		searchItemJSON("sbx_5DU2L2vQsyTXuu9NEUKT3f-region-a", "primes-sum", "stopped")+`]}`, &searches)
	defer home.Close()

	_, err := ResolveSandbox(context.Background(), api.New(home.URL, "k", "test"), NewCatalogCache(), "primes-sum")

	require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
	require.ErrorContains(t, err, "ambiguous")
	require.ErrorContains(t, err, taggedSandboxID)
	require.ErrorContains(t, err, "sbx_5DU2L2vQsyTXuu9NEUKT3f-region-a")
}

func TestResolveSandbox_nameSearchFollowsPages(t *testing.T) {
	trap := trapServer(t)
	defer trap.Close()
	regional := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(sandboxDetailJSON(taggedSandboxID, "primes-sum")))
	}))
	defer regional.Close()
	var pages atomic.Int32
	home := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/regions":
			_, _ = w.Write([]byte(`{"regions":[{"id":"region-a","name":"Region A","available":true,"api_base_url":"` + regional.URL + `"}]}`))
		case "/sandboxes/search":
			if pages.Add(1) == 1 {
				assert.Empty(t, r.URL.Query().Get("cursor"))
				_, _ = w.Write([]byte(`{"sandboxes":[` + searchItemJSON("sbx_5DU2L2vQsyTXuu9NEUKT3f-region-a", "primes-sum", "deleting") + `],"next_cursor":"p2"}`))
				return
			}
			assert.Equal(t, "p2", r.URL.Query().Get("cursor"))
			_, _ = w.Write([]byte(`{"sandboxes":[` + searchItemJSON(taggedSandboxID, "primes-sum", "running") + `]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"NOT_FOUND","message":"not found","source":"DAYTONA_API"}`))
		}
	}))
	defer home.Close()

	resolved, err := ResolveSandbox(context.Background(), api.New(home.URL, "k", "test"), NewCatalogCache(), "primes-sum")

	require.NoError(t, err)
	require.Equal(t, taggedSandboxID, resolved.Detail.Id)
	require.Equal(t, int32(2), pages.Load())
}

func TestResolveSandbox_withoutSearchKeepsProbingRegions(t *testing.T) {
	// Given a deployment without search, whose region-a API finds the reference.
	regional := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/sandboxes/dev-box", r.URL.Path)
		_, _ = w.Write([]byte(sandboxDetailJSON(taggedSandboxID, "dev-box")))
	}))
	defer regional.Close()
	home := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/regions":
			_, _ = w.Write([]byte(`{"regions":[{"id":"region-a","name":"Region A","available":true,"api_base_url":"` + regional.URL + `"}]}`))
		case "/sandboxes/search":
			w.WriteHeader(http.StatusNotImplemented)
			_, _ = w.Write([]byte(`{"code":"SEARCH_NOT_CONFIGURED","message":"search is not configured","source":"DAYTONA_API"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"NOT_FOUND","message":"not found","source":"DAYTONA_API"}`))
		}
	}))
	defer home.Close()

	resolved, err := ResolveSandbox(context.Background(), api.New(home.URL, "k", "test"), NewCatalogCache(), "dev-box")

	require.NoError(t, err)
	require.Equal(t, regional.URL, resolved.Client.BaseURL)
}

func TestResolveSandboxID_neverSearchesByName(t *testing.T) {
	var searches atomic.Int32
	home := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sandboxes/search":
			searches.Add(1)
			_, _ = w.Write([]byte(`{"sandboxes":[]}`))
		case "/regions":
			_, _ = w.Write([]byte(`{"regions":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"NOT_FOUND","message":"not found","source":"DAYTONA_API"}`))
		}
	}))
	defer home.Close()

	_, err := ResolveSandboxID(context.Background(), api.New(home.URL, "k", "test"), NewCatalogCache(), "primes-sum")

	var apiErr *api.APIError
	require.ErrorAs(t, err, &apiErr)
	require.Equal(t, http.StatusNotFound, apiErr.Status)
	require.Zero(t, searches.Load())
}

func TestResolveSandbox_idIsNeverSearchedByName(t *testing.T) {
	// An untagged sandbox id the API does not find is missing, not a name.
	var searches atomic.Int32
	home := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sandboxes/search":
			searches.Add(1)
		case "/regions":
			_, _ = w.Write([]byte(`{"regions":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"NOT_FOUND","message":"not found","source":"DAYTONA_API"}`))
		}
	}))
	defer home.Close()

	for _, id := range []string{"sbx_37EWfWxhwVEGTT5BcjfE2L", "11111111-1111-1111-1111-111111111111"} {
		_, err := ResolveSandbox(context.Background(), api.New(home.URL, "k", "test"), NewCatalogCache(), id)
		require.Equal(t, cerr.ExitNotFound, cerr.ExitCode(err), id)
	}
	require.Zero(t, searches.Load())
}
