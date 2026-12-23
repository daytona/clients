// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/cli/internal/mcp/creds"
	"github.com/daytona/clients/cli/internal/workload"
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

// restoreAPI answers a restore of snapshot "snap" as sandbox s1 holding a
// secret that permits any host, or the domains in scoped. hold, when it
// returns true for a request, makes the stub cancel the call first; a held
// restore is then answered only once its request ends.
type restoreAPI struct {
	scoped  string
	mu      sync.Mutex
	cancel  context.CancelFunc
	done    chan struct{}
	hold    func(*http.Request, int) bool
	posts   []string
	deletes int
	restore func(w http.ResponseWriter, attempt int) bool
}

func (a *restoreAPI) serve(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		a.mu.Lock()
		if req.URL.Path == "/sandboxes/from-snapshot" {
			a.posts = append(a.posts, req.Header.Get("Idempotency-Key"))
		}
		if req.Method == http.MethodDelete {
			a.deletes++
		}
		attempt := len(a.posts)
		held := a.hold != nil && a.hold(req, attempt)
		a.mu.Unlock()
		if held {
			a.cancel()
			if req.URL.Path == "/sandboxes/from-snapshot" {
				select {
				case <-req.Context().Done():
				case <-a.done:
				}
				return
			}
		}
		switch req.URL.Path {
		case "/orgs/org/limits":
			_, _ = io.WriteString(w, `{"sandbox_timeout":{"max_seconds":86400}}`)
		case "/sandboxes/from-snapshot":
			if a.restore != nil && a.restore(w, attempt) {
				return
			}
			_, _ = io.WriteString(w, `{"id":"s1","status":"running"}`)
		case "/sandboxes/s1":
			if req.Method == http.MethodDelete {
				w.WriteHeader(http.StatusAccepted)
				return
			}
			_, _ = io.WriteString(w, `{"id":"s1","class":"linux","status":"running"}`)
		case "/sandboxes/s1/secrets":
			_, _ = io.WriteString(w, `{"bindings":[{"name":"key"}]}`)
		case "/secrets/key":
			if a.scoped != "" {
				_, _ = io.WriteString(w, `{"name":"key","allowed_domains":["`+a.scoped+`"]}`)
				return
			}
			_, _ = io.WriteString(w, `{"name":"key","allowed_domains":["*"]}`)
		default:
			t.Errorf("unexpected %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
		}
	}
}

func (a *restoreAPI) create(t *testing.T) (*mcp.CallToolResult, *Runtime) {
	t.Helper()
	runtime := testRuntime(t, a.serve(t))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	a.cancel, a.done = cancel, make(chan struct{})
	snapshot := "snap"
	result, _, err := runtime.create(ctx, nil, createInput{Snapshot: &snapshot})
	close(a.done)
	require.NoError(t, err)
	return result, runtime
}

func TestRestoreCheckFinishesAfterTheCallIsCancelled(t *testing.T) {
	for _, path := range []string{"/sandboxes/s1", "/sandboxes/s1/secrets", "/secrets/key"} {
		for _, scoped := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/scoped=%t", path, scoped), func(t *testing.T) {
				// Given: the client cancels the call while the restored sandbox
				// is looked up or its secrets are read.
				api := &restoreAPI{hold: func(req *http.Request, _ int) bool {
					return req.Method == http.MethodGet && req.URL.Path == path
				}}
				if scoped {
					api.scoped = "api.example.com"
				}
				// When
				result, _ := api.create(t)
				// Then: the check still decides, as it would for a live call: an
				// unrestricted secret is deleted, a scoped one is kept.
				if scoped {
					require.Zero(t, api.deletes)
					return
				}
				require.True(t, result.IsError)
				require.Equal(t, "FORBIDDEN", result.Meta["com.daytona/error_code"])
				require.Equal(t, 1, api.deletes)
			})
		}
	}
}

func TestRestoreCleanupFindsTheRegionAfterTheCheckBudgetRunsOutDuringTheLookup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: the first lookup of the restored sandbox outlasts the check's
		// whole budget.
		lookups, deletes := 0, 0
		transport := projectRoundTrip(func(req *http.Request) (*http.Response, error) {
			if req.URL.Path != "/sandboxes/s1" {
				t.Errorf("unexpected request: %s", req.URL.Path)
			}
			if req.Method == http.MethodDelete {
				assert.NoError(t, req.Context().Err())
				deletes++
				return &http.Response{StatusCode: 202, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
			}
			lookups++
			if lookups == 1 {
				<-req.Context().Done()
				return nil, req.Context().Err()
			}
			body := `{"id":"s1","class":"linux","status":"running"}`
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		runtime := &Runtime{Credentials: projectCredentials{Credentials: transportCredentials{transport: transport}, project: creds.Project{OrgID: "org"}},
			Catalogs: creds.NewCache[string, *workload.CatalogCache](10000)}
		client, err := runtime.Credentials.API(t.Context())
		require.NoError(t, err)
		ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
		defer cancel()
		// When
		err = runtime.checkRestore(ctx, client, "s1")
		// Then: the cleanup looked the sandbox up again and deleted it.
		var toolErr *ToolError
		require.ErrorAs(t, err, &toolErr)
		require.Equal(t, "FORBIDDEN", toolErr.Code)
		require.Equal(t, 2, lookups)
		require.Equal(t, 1, deletes)
	})
}

func TestRestoreWhoseOutcomeWasNotReadIsCheckedAndCleanedUp(t *testing.T) {
	// Given: the client cancels the call while the restore request is in
	// flight, so its outcome is never read.
	api := &restoreAPI{hold: func(req *http.Request, attempt int) bool {
		return req.URL.Path == "/sandboxes/from-snapshot" && attempt == 1
	}}
	// When
	result, _ := api.create(t)
	// Then: the restore was sent again with the same key, which returns the
	// sandbox, and the sandbox was deleted.
	require.True(t, result.IsError)
	require.Equal(t, "FORBIDDEN", result.Meta["com.daytona/error_code"])
	require.Len(t, api.posts, 2)
	require.Equal(t, api.posts[0], api.posts[1])
	require.Equal(t, 1, api.deletes)
}

func TestRestoreAnsweredWithAServerErrorIsRecoveredAndChecked(t *testing.T) {
	// Given: the first restore answer is a server error, which leaves its
	// outcome unknown, and the restored secret is scoped.
	api := &restoreAPI{restore: func(w http.ResponseWriter, attempt int) bool {
		if attempt == 1 {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, `{"code":"BAD_GATEWAY","message":"upstream failed"}`)
			return true
		}
		return false
	}}
	runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/secrets/key" {
			_, _ = io.WriteString(w, `{"name":"key","allowed_domains":["api.example.com"]}`)
			return
		}
		api.serve(t)(w, req)
	})
	snapshot := "snap"
	// When
	result, out, err := runtime.create(t.Context(), nil, createInput{Snapshot: &snapshot})
	// Then: the call returns the sandbox the same key restored, after its check.
	require.NoError(t, err)
	require.Nil(t, result)
	require.Equal(t, "s1", out.ID)
	require.Len(t, api.posts, 2)
	require.Equal(t, api.posts[0], api.posts[1])
	require.Zero(t, api.deletes)
}

func TestRestoreWhoseOutcomeStaysUnknownReportsTheCleanup(t *testing.T) {
	// Given: neither the restore nor its two repeats is answered with an outcome.
	api := &restoreAPI{restore: func(w http.ResponseWriter, _ int) bool {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, `{"code":"BAD_GATEWAY","message":"upstream failed"}`)
		return true
	}}
	// When
	result, _ := api.create(t)
	// Then
	require.True(t, result.IsError)
	require.Equal(t, "SECRET_CLEANUP_FAILED", result.Meta["com.daytona/error_code"])
	require.Contains(t, sandboxText(result), "call sandbox_list and delete it")
	require.Equal(t, []string{api.posts[0], api.posts[0], api.posts[0]}, api.posts)
}

func TestRestoreWhoseRepeatIsRefusedStillReportsTheCleanup(t *testing.T) {
	// Given: the first answer is lost, and the repeat is refused, which can
	// happen before the platform looks the key up.
	api := &restoreAPI{restore: func(w http.ResponseWriter, attempt int) bool {
		if attempt == 1 {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, `{"code":"BAD_GATEWAY","message":"upstream failed"}`)
		} else {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"code":"SERVICE_UNAVAILABLE","message":"try later"}`)
		}
		return true
	}}
	// When
	result, _ := api.create(t)
	// Then: the first request may still have restored a sandbox.
	require.True(t, result.IsError)
	require.Equal(t, "SECRET_CLEANUP_FAILED", result.Meta["com.daytona/error_code"])
	require.Contains(t, sandboxText(result), "try later")
	require.Equal(t, []string{api.posts[0], api.posts[0], api.posts[0]}, api.posts)
	require.Zero(t, api.deletes)
}

func TestRestoreRefusalOrAPIWritesSendsTheRestoreOnce(t *testing.T) {
	for _, test := range []struct {
		name   string
		status int
		writes bool
	}{
		{"refused", http.StatusConflict, false},
		{"capacity refusal", http.StatusServiceUnavailable, false},
		{"api writes", http.StatusBadGateway, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given
			api := &restoreAPI{restore: func(w http.ResponseWriter, _ int) bool {
				w.WriteHeader(test.status)
				_, _ = io.WriteString(w, `{"code":"CONFLICT","message":"no"}`)
				return true
			}}
			runtime := testRuntime(t, api.serve(t))
			runtime.APIWrites = test.writes
			snapshot := "snap"
			// When
			result, _, err := runtime.create(t.Context(), nil, createInput{Snapshot: &snapshot})
			// Then: a refusal created nothing, and with API writes no check is due.
			require.NoError(t, err)
			require.True(t, result.IsError)
			require.Len(t, api.posts, 1)
		})
	}
}

func TestRestoreRepeatHeldPastTheCallsDeadlineIsStillCheckedAndCleanedUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: the restore's answer is lost at the end of its hold, and the
		// repeat is held longer than the call has left before it returns the
		// sandbox, which holds a secret that permits any host.
		var posts, deletes int
		var keys []string
		reply := func(status int, body string) *http.Response {
			return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}},
				Body: io.NopCloser(strings.NewReader(body))}
		}
		transport := projectRoundTrip(func(req *http.Request) (*http.Response, error) {
			if err := req.Context().Err(); err != nil {
				return nil, err
			}
			if trace := httptrace.ContextClientTrace(req.Context()); trace != nil && trace.WroteHeaders != nil {
				trace.WroteHeaders()
			}
			hold := func(d time.Duration) error {
				select {
				case <-time.After(d):
					return nil
				case <-req.Context().Done():
					return req.Context().Err()
				}
			}
			switch {
			case req.URL.Path == "/orgs/org/limits":
				return reply(200, `{"sandbox_timeout":{"max_seconds":86400}}`), nil
			case req.URL.Path == "/sandboxes/from-snapshot":
				posts++
				keys = append(keys, req.Header.Get("Idempotency-Key"))
				if posts == 1 {
					if err := hold(30 * time.Second); err != nil {
						return nil, err
					}
					return reply(502, `{"code":"BAD_GATEWAY","message":"upstream failed"}`), nil
				}
				if err := hold(20 * time.Second); err != nil {
					return nil, err
				}
				return reply(202, `{"id":"s1","status":"running"}`), nil
			case req.URL.Path == "/sandboxes/s1" && req.Method == http.MethodDelete:
				assert.NoError(t, req.Context().Err())
				deletes++
				return reply(202, ``), nil
			case req.URL.Path == "/sandboxes/s1":
				return reply(200, `{"id":"s1","class":"linux","status":"running"}`), nil
			case req.URL.Path == "/sandboxes/s1/secrets":
				return reply(200, `{"bindings":[{"name":"key"}]}`), nil
			case req.URL.Path == "/secrets/key":
				return reply(200, `{"name":"key","allowed_domains":["*"]}`), nil
			}
			t.Errorf("unexpected %s %s", req.Method, req.URL.Path)
			return reply(500, `{}`), nil
		})
		runtime := &Runtime{Credentials: projectCredentials{Credentials: transportCredentials{transport: transport}, project: creds.Project{OrgID: "org"}},
			Limits: creds.NewCache[string, int64](10000), Catalogs: creds.NewCache[string, *workload.CatalogCache](10000),
			Workdirs: creds.NewCache[string, WorkingDirectory](10000)}
		snapshot := "snap"
		// When
		result, _, err := runtime.create(t.Context(), nil, createInput{Snapshot: &snapshot})
		// Then: the repeat ran to its answer under the same key, and the
		// sandbox it returned was checked and deleted.
		require.NoError(t, err)
		require.True(t, result.IsError)
		require.Equal(t, "FORBIDDEN", result.Meta["com.daytona/error_code"], "%v", sandboxText(result))
		require.Equal(t, 2, posts)
		require.Equal(t, keys[0], keys[1])
		require.Equal(t, 1, deletes)
	})
}

func TestRestoreRecoveredAfterTheCallsDeadlineKeepsAnAdmissibleSandbox(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: the restore outlasts the call's deadline, and the repeat
		// returns a sandbox whose secret is scoped.
		var posts, deletes int
		reply := func(status int, body string) *http.Response {
			return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}},
				Body: io.NopCloser(strings.NewReader(body))}
		}
		transport := projectRoundTrip(func(req *http.Request) (*http.Response, error) {
			if err := req.Context().Err(); err != nil {
				return nil, err
			}
			if trace := httptrace.ContextClientTrace(req.Context()); trace != nil && trace.WroteHeaders != nil {
				trace.WroteHeaders()
			}
			switch {
			case req.URL.Path == "/orgs/org/limits":
				return reply(200, `{"sandbox_timeout":{"max_seconds":86400}}`), nil
			case req.URL.Path == "/sandboxes/from-snapshot":
				posts++
				if posts == 1 {
					<-req.Context().Done()
					return nil, req.Context().Err()
				}
				return reply(202, `{"id":"s1","status":"running"}`), nil
			case req.URL.Path == "/sandboxes/s1" && req.Method == http.MethodDelete:
				deletes++
				return reply(202, ``), nil
			case req.URL.Path == "/sandboxes/s1":
				return reply(200, `{"id":"s1","class":"linux","status":"running"}`), nil
			case req.URL.Path == "/sandboxes/s1/secrets":
				return reply(200, `{"bindings":[{"name":"key"}]}`), nil
			case req.URL.Path == "/secrets/key":
				return reply(200, `{"name":"key","allowed_domains":["api.example.com"]}`), nil
			}
			t.Errorf("unexpected %s %s", req.Method, req.URL.Path)
			return reply(500, `{}`), nil
		})
		runtime := &Runtime{Credentials: projectCredentials{Credentials: transportCredentials{transport: transport}, project: creds.Project{OrgID: "org"}},
			Limits: creds.NewCache[string, int64](10000), Catalogs: creds.NewCache[string, *workload.CatalogCache](10000),
			Workdirs: creds.NewCache[string, WorkingDirectory](10000)}
		snapshot := "snap"
		// When
		result, out, err := runtime.create(t.Context(), nil, createInput{Snapshot: &snapshot})
		// Then: the check had time to read the scope, so the call succeeded
		// with the sandbox, which was kept.
		require.NoError(t, err)
		require.Nil(t, result)
		require.Equal(t, "s1", out.ID)
		require.Equal(t, 2, posts)
		require.Zero(t, deletes)
	})
}

func TestRestoreWhoseRepeatIsAlsoLostIsRepeatedOnceMore(t *testing.T) {
	// Given: the restore and its first repeat answer 502; the second repeat
	// returns the sandbox, whose secret is scoped.
	api := &restoreAPI{scoped: "api.example.com", restore: func(w http.ResponseWriter, attempt int) bool {
		if attempt <= 2 {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, `{"code":"BAD_GATEWAY","message":"upstream failed"}`)
			return true
		}
		return false
	}}
	runtime := testRuntime(t, api.serve(t))
	snapshot := "snap"
	// When
	result, out, err := runtime.create(t.Context(), nil, createInput{Snapshot: &snapshot})
	// Then: all three carried one key, and the sandbox was checked and kept.
	require.NoError(t, err)
	require.Nil(t, result)
	require.Equal(t, "s1", out.ID)
	require.Equal(t, []string{api.posts[0], api.posts[0], api.posts[0]}, api.posts)
	require.Zero(t, api.deletes)
}

func TestRestoreAnswerWithoutAnIDReportsTheCleanup(t *testing.T) {
	// Given: the restore is accepted, but its answer names no sandbox.
	api := &restoreAPI{restore: func(w http.ResponseWriter, _ int) bool {
		_, _ = io.WriteString(w, `{"status":"pending"}`)
		return true
	}}
	runtime := testRuntime(t, api.serve(t))
	snapshot := "snap"
	// When
	result, _, err := runtime.create(t.Context(), nil, createInput{Snapshot: &snapshot})
	// Then: the unchecked restore is called out, naming the snapshot.
	require.NoError(t, err)
	require.True(t, result.IsError)
	require.Equal(t, "SECRET_CLEANUP_FAILED", result.Meta["com.daytona/error_code"])
	require.Contains(t, sandboxText(result), "snapshot snap")
	require.Len(t, api.posts, 1)
}
