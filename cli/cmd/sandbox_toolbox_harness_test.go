// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type toolboxExpectedRequest struct {
	method              string
	path                string
	query               url.Values
	status              int
	response            string
	responseContentType string
	auth                bool
	check               func(*testing.T, *http.Request, []byte)
}

type runToolboxCLIOptions struct {
	output string
	// mints, when set, receives the body of every sandbox access token mint.
	mints *[]map[string]any
}

var toolboxEnvMu sync.Mutex

func runToolboxCLI(t *testing.T, args []string, expected []toolboxExpectedRequest) (string, string, error) {
	t.Helper()
	return runToolboxCLIWithOptions(t, runToolboxCLIOptions{output: "json"}, args, expected)
}

func runToolboxCLIWithOutput(t *testing.T, output string, args []string, expected []toolboxExpectedRequest) (string, string, error) {
	t.Helper()
	return runToolboxCLIWithOptions(t, runToolboxCLIOptions{output: output}, args, expected)
}

func runToolboxCLIWithOptions(t *testing.T, opts runToolboxCLIOptions, args []string, expected []toolboxExpectedRequest) (string, string, error) {
	t.Helper()
	var index int
	serverURL := ""
	// Load the contracts here, on the test goroutine: the handler below calls
	// helpers that would otherwise reach t.Fatalf from the server goroutine.
	loadContracts(t)
	// The handler runs on the server's goroutine: use assert (t.Errorf), never
	// require (FailNow is only valid on the test goroutine). An unexpected
	// request answers 500 so the CLI side fails too and the test goroutine's
	// own assertions report the mismatch.
	// Sandbox access token mints are answered here, outside the declared
	// requests: each mint returns a new token, and the toolbox requests that
	// follow must carry the latest one, never the API key. The run must mint
	// exactly one token when it expects authenticated toolbox requests, and
	// none otherwise (a copy over pre-signed URLs only, a local refusal).
	var mintedToken string
	var mintCount int
	wantMints := 0
	for _, exp := range expected {
		if exp.auth && strings.HasPrefix(exp.path, "/test-tools/") {
			wantMints = 1
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isSandboxAccessTokenMint(r) {
			body, err := io.ReadAll(r.Body)
			assert.NoError(t, err)
			assert.Equal(t, "Bearer k", r.Header.Get("Authorization"), "the mint is authorized by the API credential")
			validateRequestAgainstContract(t, r, body)
			if opts.mints != nil {
				var request map[string]any
				assert.NoError(t, json.Unmarshal(body, &request))
				*opts.mints = append(*opts.mints, request)
			}
			mintCount++
			mintedToken = fmt.Sprintf("sandbox-access-token-%d", mintCount)
			response := sandboxAccessTokenResponse(mintedToken, time.Now().Add(5*time.Minute), body)
			w.Header().Set("Content-Type", "application/json")
			validateAgainstContractRequest(t, r, http.StatusCreated, []byte(response), "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, response)
			return
		}
		if index >= len(expected) {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		exp := expected[index]
		index++
		assert.Equal(t, exp.method, r.Method)
		assert.Equal(t, exp.path, r.URL.Path)
		if exp.query != nil {
			assert.Equal(t, exp.query, r.URL.Query())
		}
		switch {
		case exp.auth && strings.HasPrefix(r.URL.Path, "/test-tools/"):
			assert.NotEmpty(t, mintedToken, "a toolbox request before any sandbox access token mint")
			assert.Equal(t, "Bearer "+mintedToken, r.Header.Get("Authorization"), "toolbox requests carry the sandbox access token")
		case exp.auth:
			assert.Equal(t, "Bearer k", r.Header.Get("Authorization"))
		default:
			assert.Empty(t, r.Header.Get("Authorization"))
		}
		body, err := io.ReadAll(r.Body)
		if !assert.NoError(t, err) {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if exp.check != nil {
			exp.check(t, r, body)
		}
		// Same contract harness as the fakeAPI, for both API and toolbox requests.
		validateRequestAgainstContract(t, r, body)
		rendered := strings.ReplaceAll(exp.response, "__SERVER__", serverURL)
		if exp.response != "" {
			contentType := exp.responseContentType
			if contentType == "" {
				contentType = "application/json"
			}
			w.Header().Set("Content-Type", contentType)
			validateAgainstContractRequest(t, r, exp.status, []byte(rendered), contentType)
		}
		w.WriteHeader(exp.status)
		_, _ = io.WriteString(w, rendered)
	}))
	defer server.Close()
	serverURL = server.URL

	toolboxEnvMu.Lock()
	defer toolboxEnvMu.Unlock()
	for _, key := range []string{"DAYTONA_API_URL", "DAYTONA_V2_API_URL", "DAYTONA_API_KEY", "DAYTONA_PROFILE", "DAYTONA_ORG", "DAYTONA_PROJECT", "DAYTONA_REGION", "DAYTONA_OIDC_CLIENT_ID", "DAYTONA_YES"} {
		t.Setenv(key, "")
	}
	t.Setenv("DAYTONA_CONFIG_DIR", t.TempDir())

	stdout := &bytes.Buffer{}
	stderr := &bytes.Buffer{}
	root := NewRoot(stdout, stderr)
	output := opts.output
	if output == "" {
		output = "json"
	}
	root.SetArgs(append([]string{"--api-url", server.URL, "--api-key", "k", "-o", output}, args...))
	// Cold contract loading under the race detector can exceed two seconds;
	// command-specific wait budgets are still exercised by their own flags.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := root.ExecuteContext(ctx)
	// A timed-out request can leave its handler running after the CLI returns.
	// Join those handlers before reading their request counters.
	server.Close()
	require.Equal(t, len(expected), index, "declared requests not made (err: %v)", err)
	require.Equal(t, wantMints, mintCount, "sandbox access token mints (err: %v)", err)
	return stdout.String(), stderr.String(), err
}
