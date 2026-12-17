// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/cli/internal/cerr"
)

func projectSearchFixture(next any, total int, relation string, projects ...map[string]any) map[string]any {
	if projects == nil {
		projects = []map[string]any{}
	}
	return map[string]any{"projects": projects, "next_cursor": next, "total": total, "total_relation": relation}
}

func requestCount(f *fakeAPI, method, path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return countRequests(f.requests, method, path)
}

func writeProjectJSON(w http.ResponseWriter, body any) {
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(body)
}

var (
	projectsPath       = "/orgs/" + testOrgP + "/projects"
	projectsSearchPath = "/orgs/" + testOrgP + "/projects/search"
)

func TestProjectGet_byName_resolvesThroughSearchWithoutListing(t *testing.T) {
	// Given
	f := newFakeAPI(t)
	lab := projectFixture(testProjP2, testOrgP, "lab")
	f.handle("GET", projectsSearchPath, func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, url.Values{"name": {"lab"}}, r.URL.Query())
		writeProjectJSON(w, projectSearchFixture(nil, 1, "eq", lab))
	})
	f.on("GET", "/projects/"+testProjP2, 200, lab)
	d := cfgDir(t)
	oidcProfile(t, d, f.srv.URL, time.Hour)
	// When
	out, errb, code := run(t, d, nil, "project", "get", "lab", "-o", "json")
	// Then
	require.Zero(t, code, errb)
	require.Equal(t, testProjP2, mustJSON(t, out)["id"])
	require.Zero(t, requestCount(f, "GET", projectsPath), "a name search settles must not walk the list route")
}

func TestProjectUse_byName_resolvesThroughSearch(t *testing.T) {
	// Given
	f := newFakeAPI(t)
	lab := projectFixture(testProjP2, testOrgP, "lab")
	f.on("GET", projectsSearchPath, 200, projectSearchFixture(nil, 1, "eq", lab))
	f.on("GET", "/projects/"+testProjP2, 200, lab)
	d := cfgDir(t)
	oidcProfile(t, d, f.srv.URL, time.Hour)
	// When
	_, errb, code := run(t, d, nil, "project", "use", "lab")
	// Then
	require.Zero(t, code, errb)
	require.Zero(t, requestCount(f, "GET", projectsPath))
	out, _, code := run(t, d, nil, "project", "get", "-o", "json")
	require.Zero(t, code)
	require.Equal(t, testProjP2, mustJSON(t, out)["id"])
}

func TestProjectOverride_byName_resolvesThroughSearch(t *testing.T) {
	// Given
	f := newFakeAPI(t)
	lab := projectFixture(testProjP2, testOrgP, "lab")
	f.on("GET", projectsSearchPath, 200, projectSearchFixture(nil, 1, "eq", lab))
	f.on("GET", "/projects/"+testProjP2, 200, lab)
	d := cfgDir(t)
	oidcProfile(t, d, f.srv.URL, time.Hour)
	// When
	out, errb, code := run(t, d, nil, "--project", "lab", "project", "get", "-o", "json")
	// Then
	require.Zero(t, code, errb)
	require.Equal(t, testProjP2, mustJSON(t, out)["id"])
	require.Zero(t, requestCount(f, "GET", projectsPath))
}

func TestProjectGet_byName_whenSearchDoesNotSettle_usesTheList(t *testing.T) {
	notConfigured := map[string]any{"code": "SEARCH_NOT_CONFIGURED", "message": "search is not enabled", "source": "DAYTONA_API"}
	unavailable := map[string]any{"code": "SEARCH_UNAVAILABLE", "message": "search unavailable", "source": "DAYTONA_API"}
	for _, tc := range []struct {
		name   string
		ref    string
		search func(f *fakeAPI)
	}{
		{name: "route not served (404)", ref: "lab", search: func(*fakeAPI) {}},
		{name: "search not configured (501)", ref: "lab", search: func(f *fakeAPI) { f.on("GET", projectsSearchPath, 501, notConfigured) }},
		{name: "search unavailable (503)", ref: "lab", search: func(f *fakeAPI) { f.on("GET", projectsSearchPath, 503, unavailable) }},
		{name: "no hit yet", ref: "lab", search: func(f *fakeAPI) { f.on("GET", projectsSearchPath, 200, projectSearchFixture(nil, 0, "eq")) }},
		{name: "case-insensitive reference", ref: "LAB", search: func(f *fakeAPI) { f.on("GET", projectsSearchPath, 200, projectSearchFixture(nil, 0, "eq")) }},
		{name: "renamed since it was indexed", ref: "lab", search: func(f *fakeAPI) {
			f.on("GET", projectsSearchPath, 200, projectSearchFixture(nil, 1, "eq", projectFixture(testProjP1, testOrgP, "lab")))
			f.on("GET", "/projects/"+testProjP1, 200, projectFixture(testProjP1, testOrgP, "old"))
		}},
		{name: "deleted since it was indexed", ref: "lab", search: func(f *fakeAPI) {
			f.on("GET", projectsSearchPath, 200, projectSearchFixture(nil, 1, "eq", projectFixture(testProjP1, testOrgP, "lab")))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			f := newFakeAPI(t)
			tc.search(f)
			f.on("GET", projectsPath, 200, projectsFixture(testOrgP, "default", "lab"))
			f.on("GET", "/projects/"+testProjP2, 200, projectFixture(testProjP2, testOrgP, "lab"))
			d := cfgDir(t)
			oidcProfile(t, d, f.srv.URL, time.Hour)
			// When
			out, errb, code := run(t, d, nil, "project", "get", tc.ref, "-o", "json")
			// Then
			require.Zero(t, code, errb)
			require.Equal(t, testProjP2, mustJSON(t, out)["id"])
			require.Equal(t, 1, requestCount(f, "GET", projectsSearchPath))
			require.Equal(t, 1, requestCount(f, "GET", projectsPath))
		})
	}
}

func TestProjectUse_byName_keepsAmbiguityAndNotFoundErrors(t *testing.T) {
	// Given
	f := newFakeAPI(t)
	f.on("GET", projectsSearchPath, 200, projectSearchFixture(nil, 0, "eq"))
	f.on("GET", projectsPath, 200, projectsFixture(testOrgP, "default", "lab", "Lab"))
	d := cfgDir(t)
	oidcProfile(t, d, f.srv.URL, time.Hour)
	// When
	_, ambiguous, ambiguousCode := run(t, d, nil, "project", "use", "LAB")
	_, missing, missingCode := run(t, d, nil, "project", "use", "nope")
	// Then
	require.Equal(t, cerr.ExitUsage, ambiguousCode, ambiguous)
	require.Contains(t, ambiguous, "ambiguous")
	require.Equal(t, cerr.ExitNotFound, missingCode, missing)
	require.Contains(t, missing, `no project "nope"`)
}

func TestProjectGet_byID_neverSearches(t *testing.T) {
	// Given
	f := newFakeAPI(t)
	f.on("GET", "/projects/"+testProjP2, 200, projectFixture(testProjP2, testOrgP, "lab"))
	d := cfgDir(t)
	oidcProfile(t, d, f.srv.URL, time.Hour)
	// When
	_, errb, code := run(t, d, nil, "project", "get", testProjP2, "-o", "json")
	// Then
	require.Zero(t, code, errb)
	require.Zero(t, requestCount(f, "GET", projectsSearchPath))
}

func TestProjectOverride_withAPIKey_neverSearches(t *testing.T) {
	// Given
	f := newFakeAPI(t)
	f.on("GET", projectsPath, 200, projectsFixture(testOrgP, "default", "lab"))
	d := cfgDir(t)
	// When
	_, _, _ = run(t, d, nil, "--api-url", f.srv.URL, "--api-key", "dtn_key", "--org", testOrgP, "--project", "lab", "secret", "list")
	// Then
	require.Zero(t, requestCount(f, "GET", projectsSearchPath), "the search route refuses API keys")
	require.NotZero(t, requestCount(f, "GET", projectsPath))
}

func TestProjectGet_byName_withLoginBearerFlag_resolvesThroughSearch(t *testing.T) {
	// Given
	f := newFakeAPI(t)
	lab := projectFixture(testProjP2, testOrgP, "lab")
	f.on("GET", projectsSearchPath, 200, projectSearchFixture(nil, 1, "eq", lab))
	f.on("GET", "/projects/"+testProjP2, 200, lab)
	// When
	out, errb, code := run(t, cfgDir(t), nil, "--api-url", f.srv.URL, "--api-key", testLoginBearer, "--org", testOrgP, "project", "get", "lab", "-o", "json")
	// Then
	require.Zero(t, code, errb)
	require.Equal(t, testProjP2, mustJSON(t, out)["id"])
	require.Zero(t, requestCount(f, "GET", projectsPath))
}

func TestProjectSearch_sendsFiltersAndPrintsTotals(t *testing.T) {
	// Given
	f := newFakeAPI(t)
	f.handle("GET", projectsSearchPath, func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, url.Values{
			"q":                {"web"},
			"name_prefix":      {"team-"},
			"ids":              {testProjP1 + "," + testProjP2},
			"created_start_at": {"2026-10-01T00:00:00Z"},
			"sort":             {"created_at"},
			"order":            {"desc"},
			"limit":            {"5"},
		}, r.URL.Query())
		writeProjectJSON(w, projectSearchFixture(nil, 2, "gte", projectFixture(testProjP1, testOrgP, "team-web"), projectFixture(testProjP2, testOrgP, "team-webapp")))
	})
	d := cfgDir(t)
	oidcProfile(t, d, f.srv.URL, time.Hour)
	// When
	out, errb, code := run(t, d, nil, "project", "search", "web", "--name-prefix", "team-", "--id", testProjP1, "--id", testProjP2,
		"--created-start-at", "2026-10-01T00:00:00Z", "--sort", "created_at", "--order", "desc", "--limit", "5", "-o", "table")
	// Then
	require.Zero(t, code, errb)
	require.Contains(t, out, "team-webapp")
	require.Contains(t, out, "2 matches (at least)")
}

func TestProjectSearch_all_followsCursorsInJSON(t *testing.T) {
	// Given
	f := newFakeAPI(t)
	f.handle("GET", projectsSearchPath, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("cursor") == "" {
			writeProjectJSON(w, projectSearchFixture("c2", 2, "eq", projectFixture(testProjP1, testOrgP, "a")))
			return
		}
		require.Equal(t, "c2", r.URL.Query().Get("cursor"))
		require.Equal(t, "a", r.URL.Query().Get("q"))
		writeProjectJSON(w, projectSearchFixture(nil, 2, "eq", projectFixture(testProjP2, testOrgP, "ab")))
	})
	d := cfgDir(t)
	oidcProfile(t, d, f.srv.URL, time.Hour)
	// When
	out, errb, code := run(t, d, nil, "project", "search", "a", "--all", "-o", "json")
	// Then
	require.Zero(t, code, errb)
	result := mustJSON(t, out)
	require.Len(t, result["items"], 2)
	require.EqualValues(t, 2, result["total"])
	require.Equal(t, "eq", result["total_relation"])
	require.NotContains(t, result, "next_cursor")
}

func TestProjectSearch_idLimitCountsDistinctProjects(t *testing.T) {
	// Given
	f := newFakeAPI(t)
	f.on("GET", projectsSearchPath, 200, projectSearchFixture(nil, 0, "eq"))
	d := cfgDir(t)
	oidcProfile(t, d, f.srv.URL, time.Hour)
	ids := make([]string, 0, 51)
	for i := 0; i < 50; i++ {
		ids = append(ids, fmt.Sprintf("00000000-0000-4000-8000-%012d", i))
	}
	ids = append(ids, strings.ToUpper(ids[0]))
	// When
	_, errb, code := run(t, d, nil, "project", "search", "--id", strings.Join(ids, ","), "-o", "json")
	// Then
	require.Zero(t, code, errb)
	require.Equal(t, 1, requestCount(f, "GET", projectsSearchPath))
}

func TestProjectSearch_refusesBadFlagsBeforeAnyRequest(t *testing.T) {
	many := make([]string, 51)
	for i := range many {
		many[i] = fmt.Sprintf("00000000-0000-4000-8000-%012d", i)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{args: []string{"--created-end-at", "yesterday"}, want: "--created-end-at must be an RFC3339 timestamp"},
		{args: []string{"--id", testProjP1 + ",,"}, want: "--id entries must not be blank"},
		{args: []string{"--id", strings.Join(many, ",")}, want: "--id names 51 projects; at most 50"},
	} {
		args := tc.args
		t.Run(tc.want, func(t *testing.T) {
			// Given
			f := newFakeAPI(t)
			d := cfgDir(t)
			oidcProfile(t, d, f.srv.URL, time.Hour)
			// When
			_, errb, code := run(t, d, nil, append([]string{"project", "search"}, args...)...)
			// Then
			require.Equal(t, cerr.ExitUsage, code, errb)
			require.Contains(t, errb, tc.want)
			require.Zero(t, requestCount(f, "GET", projectsSearchPath))
		})
	}
}
