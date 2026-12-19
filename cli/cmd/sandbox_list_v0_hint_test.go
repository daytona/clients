// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/stretchr/testify/require"
)

const v0SandboxFixture = `{"v0_id":"v0-sbx-1","name":"legacy","status":"archived","class":"container","importable":true,"labels":{},"cpu":1,"memory_gib":1,"disk_gib":3}`

const v2SandboxListItemFixture = `{"class":"linux","cpu":1,"created_at":"2026-09-13T00:00:01Z","cursor":"c1","id":"aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaa1","image":{"id":"img_py312","name":"python:3.12"},"labels":{},"lifecycle_policy":{"wake_on_request":false},"memory_mib":512,"name":"a1","port_map":[],"region_id":"region-b","disk_mib":1024,"spot":false,"status":"running","cores_max":1}`

func sandboxListRequests(items string) []expectedRequest {
	return []expectedRequest{
		searchNotConfiguredRequest("/sandboxes/search"),
		{method: http.MethodGet, path: "/regions", status: http.StatusOK, response: regionsFixture()},
		{method: http.MethodGet, path: "/sandboxes", query: "limit=100", status: http.StatusOK, response: `{"sandboxes":[` + items + `],"next_cursor":null}`},
	}
}

func v0SummaryRequest(fromV0 bool) expectedRequest {
	return expectedRequest{method: http.MethodGet, path: "/migration/v0/summary", status: http.StatusOK,
		response: fmt.Sprintf(`{"from_v0":%t,"api_keys":1,"registries":0,"images_to_convert":0,"images_converted":0,"sandboxes_imported":0,"personal":false}`, fromV0)}
}

func v0SandboxesRequest(items string) expectedRequest {
	return expectedRequest{method: http.MethodGet, path: "/migration/v0/sandboxes", query: "limit=1", status: http.StatusOK, response: `{"sandboxes":[` + items + `],"next_cursor":null}`}
}

func withRequests(requests []expectedRequest, more ...expectedRequest) []expectedRequest {
	return append(append([]expectedRequest{}, requests...), more...)
}

// noHintStdout is the empty list's stdout in a format, when the organization
// has no Daytona v0 sandboxes.
func noHintStdout(t *testing.T, format string) string {
	t.Helper()
	stdout, stderr, err := runCLIWithOutput(t, format, []string{"sandbox", "list"}, withRequests(sandboxListRequests(""), v0SummaryRequest(false)))
	require.NoError(t, err)
	require.NotContains(t, stderr, "Daytona v0")
	return stdout
}

func TestSandboxList_emptyWithV0SandboxesHintsOnStderr(t *testing.T) {
	// Given: no Daytona v2 sandboxes, and an organization with one on Daytona v0.
	want := noHintStdout(t, "table")
	// When
	stdout, stderr, err := runCLIWithOutput(t, "table", []string{"sandbox", "list"},
		withRequests(sandboxListRequests(""), v0SummaryRequest(true), v0SandboxesRequest(v0SandboxFixture)))
	// Then: the hint goes to stderr only; stdout and the exit are unchanged.
	require.NoError(t, err)
	require.Equal(t, want, stdout)
	require.Equal(t, v0SandboxesHint+"\n", stderr)
	require.Contains(t, stderr, "no Daytona v2 sandboxes in this project")
	require.Contains(t, stderr, "`daytona-v0 sandbox list`")
	require.Contains(t, stderr, "the API route `GET /migration/v0/sandboxes`")
}

func TestSandboxList_emptySearchPageHintsOnStderr(t *testing.T) {
	// Given: a deployment with search serves the empty list.
	// When
	stdout, stderr, err := runCLI(t, []string{"sandbox", "list"}, []expectedRequest{
		{method: http.MethodGet, path: "/sandboxes/search", query: "limit=100", status: http.StatusOK, response: withSearchTotals(t, `{"sandboxes":[],"next_cursor":null}`)},
		v0SummaryRequest(true),
		v0SandboxesRequest(v0SandboxFixture),
	})
	// Then
	require.NoError(t, err)
	require.Empty(t, requireJSONStdout(t, stdout)["items"])
	require.Equal(t, v0SandboxesHint+"\n", stderr)
}

func TestSandboxList_allWithAnEmptyListHintsOnStderr(t *testing.T) {
	// When
	stdout, stderr, err := runCLI(t, []string{"sandbox", "list", "--all"},
		withRequests(sandboxListRequests(""), v0SummaryRequest(true), v0SandboxesRequest(v0SandboxFixture)))
	// Then
	require.NoError(t, err)
	require.Empty(t, requireJSONStdout(t, stdout)["items"])
	require.Equal(t, v0SandboxesHint+"\n", stderr)
}

func TestSandboxList_emptyPageWithANextCursorSkipsTheV0Check(t *testing.T) {
	// Given: an empty page that is not the last one.
	requests := sandboxListRequests("")
	requests[2].response = `{"sandboxes":[],"next_cursor":"n1"}`
	// When: runCLI fails on any /migration request.
	stdout, stderr, err := runCLI(t, []string{"sandbox", "list"}, requests)
	// Then
	require.NoError(t, err)
	require.NotEmpty(t, requireJSONStdout(t, stdout)["next_cursor"])
	require.Empty(t, stderr)
}

func TestHasV0Sandboxes_forbiddenNeverExchangesTheCredential(t *testing.T) {
	// Given: a login-profile client, which retries a 403 through the exchange hook.
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"code":"V0_MIGRATION_DEFAULT_PROJECT_ONLY","message":"use a credential of the default project","source":"DAYTONA_API"}`)
	}))
	defer server.Close()
	home := api.New(server.URL, "cached-key", "test")
	home.RetryForbidden = true
	var exchanged atomic.Int32
	home.OnUnauthorized = func(context.Context, string) (string, error) {
		exchanged.Add(1)
		return "fresh-key", nil
	}
	// When
	found := hasV0Sandboxes(context.Background(), home)
	// Then: one refused request, no exchange, and the caller's client is untouched.
	require.False(t, found)
	require.Equal(t, int32(1), requests.Load())
	require.Equal(t, int32(0), exchanged.Load())
	require.True(t, home.RetryForbidden)
	require.NotNil(t, home.OnUnauthorized)
}

func TestSandboxList_notFromV0SkipsTheV0SandboxList(t *testing.T) {
	// Given: an organization that was not imported from Daytona v0.
	// When: runCLI fails on any request beyond the summary.
	_, stderr, err := runCLI(t, []string{"sandbox", "list"}, withRequests(sandboxListRequests(""), v0SummaryRequest(false)))
	// Then
	require.NoError(t, err)
	require.Empty(t, stderr)
}

func TestSandboxList_v0CheckFailuresAreSilent(t *testing.T) {
	want := noHintStdout(t, "json")
	for name, migration := range map[string][]expectedRequest{
		"summary refused outside the default project": {
			{method: http.MethodGet, path: "/migration/v0/summary", status: http.StatusForbidden,
				response: `{"code":"V0_MIGRATION_DEFAULT_PROJECT_ONLY","message":"use a credential of the default project","source":"DAYTONA_API"}`},
		},
		"v0 sandbox list unavailable": {
			v0SummaryRequest(true),
			{method: http.MethodGet, path: "/migration/v0/sandboxes", query: "limit=1", status: http.StatusServiceUnavailable,
				response: `{"code":"V0_BRIDGE_UNAVAILABLE","message":"try again later","source":"DAYTONA_API"}`},
		},
	} {
		t.Run(name, func(t *testing.T) {
			// When
			stdout, stderr, err := runCLI(t, []string{"sandbox", "list"}, withRequests(sandboxListRequests(""), migration...))
			// Then: no hint, no error output, same stdout and exit.
			require.NoError(t, err)
			require.Equal(t, want, stdout)
			require.Empty(t, stderr)
		})
	}
}

func TestSandboxList_fromV0WithoutV0SandboxesPrintsNoHint(t *testing.T) {
	// Given: imported from Daytona v0, but nothing left there.
	// When
	_, stderr, err := runCLI(t, []string{"sandbox", "list"},
		withRequests(sandboxListRequests(""), v0SummaryRequest(true), v0SandboxesRequest("")))
	// Then
	require.NoError(t, err)
	require.Empty(t, stderr)
}

func TestSandboxList_nonEmptyListSkipsTheV0Check(t *testing.T) {
	// When: runCLI fails on any /migration request.
	stdout, stderr, err := runCLI(t, []string{"sandbox", "list"}, sandboxListRequests(v2SandboxListItemFixture))
	// Then
	require.NoError(t, err)
	require.Len(t, requireJSONStdout(t, stdout)["items"], 1)
	require.Empty(t, stderr)
}

func TestSandboxList_cursorOrRegionSkipsTheV0Check(t *testing.T) {
	for name, tc := range map[string]struct {
		args     []string
		requests []expectedRequest
	}{
		"cursor": {
			args: []string{"sandbox", "list", "--cursor", "region-b:page-two"},
			requests: []expectedRequest{
				searchNotConfiguredRequest("/sandboxes/search"),
				{method: http.MethodGet, path: "/regions", status: http.StatusOK, response: regionsFixture()},
				{method: http.MethodGet, path: "/sandboxes", query: "limit=100&cursor=page-two", status: http.StatusOK, response: `{"sandboxes":[],"next_cursor":null}`},
			},
		},
		"region": {
			args: []string{"--region", "region-b", "sandbox", "list"},
			requests: []expectedRequest{
				{method: http.MethodGet, path: "/regions", status: http.StatusOK, response: regionsFixture()},
				searchNotConfiguredRequest("/sandboxes/search"),
				{method: http.MethodGet, path: "/sandboxes", query: "limit=100", status: http.StatusOK, response: `{"sandboxes":[],"next_cursor":null}`},
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			// When: runCLI fails on any /migration request.
			stdout, stderr, err := runCLI(t, tc.args, tc.requests)
			// Then
			require.NoError(t, err)
			require.Empty(t, requireJSONStdout(t, stdout)["items"])
			require.Empty(t, stderr)
		})
	}
}

func TestSandboxList_partialListSkipsTheV0Check(t *testing.T) {
	// Given: the home API lists no sandboxes and another region's API fails.
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer bad.Close()
	var migration atomic.Int32
	home := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if writeSearchNotConfigured(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/regions":
			_, _ = io.WriteString(w, regionsFixture(regionalAPIRow("region-c", bad.URL)))
		case r.URL.Path == "/sandboxes":
			_, _ = io.WriteString(w, `{"sandboxes":[],"next_cursor":null}`)
		case strings.HasPrefix(r.URL.Path, "/migration/"):
			migration.Add(1)
			_, _ = io.WriteString(w, `{"from_v0":true,"api_keys":1,"registries":0,"images_to_convert":0,"images_converted":0,"sandboxes_imported":0,"personal":false}`)
		default:
			t.Errorf("unexpected home path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer home.Close()
	t.Setenv("DAYTONA_CONFIG_DIR", t.TempDir())
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	root := NewRoot(stdout, stderr)
	root.SetArgs([]string{"--api-url", home.URL, "--api-key", "k", "-o", "json", "sandbox", "list"})
	// When
	err := root.ExecuteContext(context.Background())
	// Then: an empty page from a partial list is not "no sandboxes on Daytona v2".
	require.Equal(t, cerr.ExitPartial, cerr.ExitCode(err))
	require.Equal(t, int32(0), migration.Load())
	require.NotContains(t, stderr.String(), "Daytona v0")
}

func TestSandboxList_jsonStdoutIsUnchangedByTheV0Hint(t *testing.T) {
	want := noHintStdout(t, "json")
	// When
	stdout, stderr, err := runCLI(t, []string{"sandbox", "list"},
		withRequests(sandboxListRequests(""), v0SummaryRequest(true), v0SandboxesRequest(v0SandboxFixture)))
	// Then: stdout is the same valid JSON envelope; the hint is on stderr.
	require.NoError(t, err)
	require.Equal(t, want, stdout)
	require.Empty(t, requireJSONStdout(t, stdout)["items"])
	require.Equal(t, v0SandboxesHint+"\n", stderr)
	require.NotContains(t, stdout, "Daytona v0")
}

func TestSandboxList_quietSuppressesTheV0Hint(t *testing.T) {
	// When
	_, stderr, err := runCLI(t, []string{"--quiet", "sandbox", "list"},
		withRequests(sandboxListRequests(""), v0SummaryRequest(true), v0SandboxesRequest(v0SandboxFixture)))
	// Then
	require.NoError(t, err)
	require.Empty(t, stderr)
}

func TestSandboxList_slowV0CheckGivesUpPromptly(t *testing.T) {
	// Given: a migration bridge slower than the check's bound.
	saved := v0HintTimeout
	v0HintTimeout = 100 * time.Millisecond
	t.Cleanup(func() { v0HintTimeout = saved })
	stall := v0SummaryRequest(true)
	stall.check = func(_ *testing.T, r *http.Request, _ []byte) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}
	// When
	start := time.Now()
	stdout, stderr, err := runCLIWithOptions(t, runCLIOptions{output: "json", contextTimeout: 10 * time.Second}, []string{"sandbox", "list"},
		withRequests(sandboxListRequests(""), stall))
	// Then: no hint, and the list does not wait for the bridge.
	require.NoError(t, err)
	require.Less(t, time.Since(start), 3*time.Second)
	require.Empty(t, requireJSONStdout(t, stdout)["items"])
	require.Empty(t, stderr)
}
