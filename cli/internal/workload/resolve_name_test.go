// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package workload

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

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
			assertNameQuery(t, r, "primes-sum")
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

// assertNameQuery checks a name lookup: a name-prefix search sorted by name,
// which finds sandboxes whether or not their create added the `name` label.
func assertNameQuery(t *testing.T, r *http.Request, name string) {
	t.Helper()
	q := r.URL.Query()
	assert.Equal(t, name, q.Get("name_prefix"))
	assert.Equal(t, "name", q.Get("sort"))
	assert.Equal(t, "asc", q.Get("order"))
	assert.Empty(t, q.Get("labels"))
}

// fastNameRetries makes the retries of an empty name search immediate.
func fastNameRetries(t *testing.T) {
	t.Helper()
	old := nameSearchRetries
	nameSearchRetries = []time.Duration{0, 0}
	t.Cleanup(func() { nameSearchRetries = old })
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
		searchItemJSON(taggedSandboxID, "primes-sum", "running")+`,`+
		searchItemJSON("sbx_5DU2L2vQsyTXuu9NEUKT3f-region-b", "primes-sum-2", "running")+`]}`, &searches)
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
	fastNameRetries(t)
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
	// An empty search is read again before the name is reported missing.
	require.Equal(t, int32(3), searches.Load())
}

func TestResolveSandbox_nameOfSeveralSandboxesIsAmbiguous(t *testing.T) {
	trap := trapServer(t)
	defer trap.Close()
	var searches atomic.Int32
	home := nameLookupServer(t, trap.URL, trap.URL, `{"sandboxes":[`+
		searchItemJSON(taggedSandboxID, "primes-sum", "running")+`,`+
		searchItemJSON("sbx_5DU2L2vQsyTXuu9NEUKT3f-region-a", "primes-sum", "stopped")+`,`+
		searchItemJSON("sbx_5DU2L2vQsyTXuu9NEUKT3f-region-b", "primes-sum", "failed")+`]}`, &searches)
	defer home.Close()

	_, err := ResolveSandbox(context.Background(), api.New(home.URL, "k", "test"), NewCatalogCache(), "primes-sum")

	require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
	require.ErrorContains(t, err, "ambiguous: 3 sandboxes")
	require.ErrorContains(t, err, "sbx_5DU2L2vQsyTXuu9NEUKT3f-region-b")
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

// pagedSearchServer is a home API whose name search answers the given pages
// in turn (the last one again on further reads), and whose region-a API
// returns the detail of taggedSandboxID.
func pagedSearchServer(t *testing.T, name string, pages []string, reads *atomic.Int32) (home, regional *httptest.Server) {
	t.Helper()
	regional = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/sandboxes/"+taggedSandboxID, r.URL.Path)
		_, _ = w.Write([]byte(sandboxDetailJSON(taggedSandboxID, name)))
	}))
	home = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/regions":
			_, _ = w.Write([]byte(`{"regions":[{"id":"region-a","name":"Region A","available":true,"api_base_url":"` + regional.URL + `"}]}`))
		case "/sandboxes/search":
			assertNameQuery(t, r, name)
			n := int(reads.Add(1))
			_, _ = w.Write([]byte(pages[min(n, len(pages))-1]))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"NOT_FOUND","message":"not found","source":"DAYTONA_API"}`))
		}
	}))
	return home, regional
}

func TestResolveSandbox_generatedNameWithoutNameLabelResolves(t *testing.T) {
	// Given a sandbox created with no name, which has the generated name
	// sandbox-f70528f4 and no labels at all.
	var reads atomic.Int32
	item := `{"class":"linux","cpu":1,"id":"` + taggedSandboxID + `","name":"sandbox-f70528f4","labels":{},"region_id":"region-a","status":"running","cores_max":1,"memory_mib":512,"disk_mib":1024,"port_map":[],"cursor":"c"}`
	home, regional := pagedSearchServer(t, "sandbox-f70528f4", []string{`{"sandboxes":[` + item + `]}`}, &reads)
	defer home.Close()
	defer regional.Close()

	resolved, err := ResolveSandbox(context.Background(), api.New(home.URL, "k", "test"), NewCatalogCache(), "sandbox-f70528f4")

	require.NoError(t, err)
	require.Equal(t, taggedSandboxID, resolved.Detail.Id)
	require.Equal(t, regional.URL, resolved.Client.BaseURL)
}

func TestResolveSandbox_ambiguousNameListsEveryMatchAcrossPages(t *testing.T) {
	var reads atomic.Int32
	home, regional := pagedSearchServer(t, "primes-sum", []string{
		`{"sandboxes":[` + searchItemJSON("sbx_37EWfWxhwVEGTT5BcjfE2L-region-a", "primes-sum", "running") + `,` +
			searchItemJSON("sbx_5DU2L2vQsyTXuu9NEUKT3f-region-a", "primes-sum", "stopped") + `],"next_cursor":"p2"}`,
		`{"sandboxes":[` + searchItemJSON("sbx_5DU2L2vQsyTXuu9NEUKT3f-region-b", "primes-sum", "paused") + `]}`,
	}, &reads)
	defer home.Close()
	defer regional.Close()

	_, err := ResolveSandbox(context.Background(), api.New(home.URL, "k", "test"), NewCatalogCache(), "primes-sum")

	require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
	require.ErrorContains(t, err, "ambiguous: 3 sandboxes")
	require.ErrorContains(t, err, "sbx_5DU2L2vQsyTXuu9NEUKT3f-region-b")
	require.Equal(t, int32(2), reads.Load())
}

func TestResolveSandbox_nameSearchStopsAtTheFirstLongerName(t *testing.T) {
	// Results are sorted by name: past the exact matches only longer names
	// with the same prefix follow, so their pages are not read.
	var reads atomic.Int32
	home, regional := pagedSearchServer(t, "primes-sum", []string{
		`{"sandboxes":[` + searchItemJSON(taggedSandboxID, "primes-sum", "running") + `,` +
			searchItemJSON("sbx_5DU2L2vQsyTXuu9NEUKT3f-region-a", "primes-sum-2", "running") + `],"next_cursor":"p2"}`,
		`{"sandboxes":[` + searchItemJSON("sbx_5DU2L2vQsyTXuu9NEUKT3f-region-b", "primes-sum", "running") + `]}`,
	}, &reads)
	defer home.Close()
	defer regional.Close()

	resolved, err := ResolveSandbox(context.Background(), api.New(home.URL, "k", "test"), NewCatalogCache(), "primes-sum")

	require.NoError(t, err)
	require.Equal(t, taggedSandboxID, resolved.Detail.Id)
	require.Equal(t, int32(1), reads.Load())
}

func TestResolveSandbox_nameNotYetSearchableIsReadAgain(t *testing.T) {
	// Given a sandbox created a moment ago, which search finds on its second read.
	fastNameRetries(t)
	var reads atomic.Int32
	home, regional := pagedSearchServer(t, "primes-sum", []string{
		`{"sandboxes":[]}`,
		`{"sandboxes":[` + searchItemJSON(taggedSandboxID, "primes-sum", "running") + `]}`,
	}, &reads)
	defer home.Close()
	defer regional.Close()

	resolved, err := ResolveSandbox(context.Background(), api.New(home.URL, "k", "test"), NewCatalogCache(), "primes-sum")

	require.NoError(t, err)
	require.Equal(t, taggedSandboxID, resolved.Detail.Id)
	require.Equal(t, int32(2), reads.Load())
}

func TestResolveSandbox_nameRetryEndsOnCallerCancellation(t *testing.T) {
	var reads atomic.Int32
	home, regional := pagedSearchServer(t, "primes-sum", []string{`{"sandboxes":[]}`}, &reads)
	defer home.Close()
	defer regional.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	_, err := ResolveSandbox(ctx, api.New(home.URL, "k", "test"), NewCatalogCache(), "primes-sum")

	require.Equal(t, cerr.ExitTimeout, cerr.ExitCode(err))
	require.Equal(t, int32(1), reads.Load())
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
