// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/cli/internal/mcp/creds"
)

func TestRestoreReportsCleanupFailureWhenRegionCannotBeResolved(t *testing.T) {
	// Given: the home API cannot see a restored sandbox and regional discovery fails.
	deletes := 0
	runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodDelete {
			deletes++
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if req.URL.Path == "/regions" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})
	home, err := runtime.Credentials.API(t.Context())
	require.NoError(t, err)
	// When.
	err = runtime.checkRestore(t.Context(), home, "s1")
	// Then: an unverified home 404 cannot be reported as deletion.
	var failure *ToolError
	require.ErrorAs(t, err, &failure)
	require.Equal(t, "SECRET_CLEANUP_FAILED", failure.Code)
	require.Zero(t, deletes)
}

type kindCredentials struct {
	creds.Credentials
	kind creds.Kind
}

func (c kindCredentials) Kind() creds.Kind { return c.kind }

func TestRestoreSecretAdmissionAndCleanup(t *testing.T) {
	for _, kind := range []creds.Kind{creds.KindAPIKey, creds.KindOAuth} {
		for _, test := range []struct {
			name, bindings, secret, code                      string
			bindStatus, secretStatus, deleteFailures, deletes int
			writes                                            bool
		}{
			{name: "unrestricted", bindings: `{"bindings":[{"name":"key"}]}`, secret: `{"name":"key","allowed_domains":["*"]}`, deletes: 1, code: "FORBIDDEN"},
			{name: "scope unreadable", bindings: `{"bindings":[{"name":"key"}]}`, secretStatus: 503, deletes: 1, code: "FORBIDDEN"},
			{name: "scope omitted", bindings: `{"bindings":[{"name":"key"}]}`, secret: `{"name":"key"}`, deletes: 1, code: "FORBIDDEN"},
			{name: "binding denied", bindStatus: 403, bindings: `{"code":"FORBIDDEN","message":"read:secrets"}`},
			{name: "other permission", bindStatus: 403, bindings: `{"code":"FORBIDDEN","message":"read:sandboxes"}`, deletes: 1, code: "FORBIDDEN"},
			{name: "delete retry", bindings: `{"bindings":[{"name":"key"}]}`, secret: `{"name":"key","allowed_domains":["*"]}`, deleteFailures: 1, deletes: 2, code: "FORBIDDEN"},
			{name: "delete fails twice", bindings: `{"bindings":[{"name":"key"}]}`, secret: `{"name":"key","allowed_domains":["*"]}`, deleteFailures: 2, deletes: 2, code: "SECRET_CLEANUP_FAILED"},
			{name: "scoped", bindings: `{"bindings":[{"name":"key"}]}`, secret: `{"name":"key","allowed_domains":["api.example.com"]}`},
			{name: "no domains", bindings: `{"bindings":[{"name":"key"}]}`, secret: `{"name":"key","allowed_domains":[]}`},
			{name: "writes enabled", writes: true},
		} {
			t.Run(string(kind)+"/"+test.name, func(t *testing.T) {
				// Given.
				deletes := 0
				runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
					switch req.URL.Path {
					case "/orgs/org/limits":
						_, _ = io.WriteString(w, `{"sandbox_timeout":{"max_seconds":86400}}`)
					case "/sandboxes/from-snapshot":
						_, _ = io.WriteString(w, `{"id":"s1","status":"running"}`)
					case "/sandboxes/s1":
						if req.Method == http.MethodDelete {
							deletes++
							if deletes <= test.deleteFailures {
								w.WriteHeader(503)
							} else {
								w.WriteHeader(202)
							}
							return
						}
						_, _ = io.WriteString(w, `{"id":"s1","class":"linux","status":"running"}`)
					case "/sandboxes/s1/secrets":
						assert.False(t, test.writes)
						if test.bindStatus != 0 {
							w.WriteHeader(test.bindStatus)
						}
						_, _ = io.WriteString(w, test.bindings)
					case "/secrets/key":
						if test.secretStatus != 0 {
							w.WriteHeader(test.secretStatus)
						}
						_, _ = io.WriteString(w, test.secret)
					default:
						t.Errorf("unexpected %s", req.URL.Path)
						w.WriteHeader(500)
					}
				})
				runtime.Credentials = kindCredentials{Credentials: runtime.Credentials, kind: kind}
				runtime.APIWrites = test.writes
				client, definitions := projectClient(t, runtime)
				// When.
				result := callProject(t, client, definitions["sandbox_create"], map[string]any{"snapshot": "snap"})
				// Then.
				require.Equal(t, test.code != "", result.IsError)
				require.Equal(t, test.deletes, deletes)
				if test.code != "" {
					require.Equal(t, test.code, result.Meta["com.daytona/error_code"])
				}
			})
		}
	}
}

func TestCreateChecksNamedSecretsBeforeImport(t *testing.T) {
	for _, test := range []struct {
		name, body string
		status     int
	}{
		{"wildcard", `{"name":"key","allowed_domains":["*"]}`, 200},
		{"unreadable", `{"code":"FORBIDDEN","message":"read:secrets"}`, 403},
		{"missing scope", `{"name":"key"}`, 200},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given: importing or creating is forbidden until the secret is checked.
			runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
				switch req.URL.Path {
				case "/orgs/org/limits":
					_, _ = io.WriteString(w, `{"sandbox_timeout":{"max_seconds":86400}}`)
				case "/secrets/key":
					w.WriteHeader(test.status)
					_, _ = io.WriteString(w, test.body)
				default:
					t.Errorf("unexpected side effect: %s", req.URL.Path)
					w.WriteHeader(500)
				}
			})
			client, definitions := projectClient(t, runtime)
			// When.
			result := callProject(t, client, definitions["sandbox_create"], map[string]any{"image": "python:3.12", "secrets": []string{"key"}})
			// Then.
			require.True(t, result.IsError)
		})
	}
}
