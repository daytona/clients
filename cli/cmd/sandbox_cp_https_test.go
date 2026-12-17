// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/stretchr/testify/require"
)

// An https API that returns a signed file URL with plain http for a public
// host: `sandbox cp` fails before any request reaches that host, and its
// error names neither the URL nor the credential.
func TestToolboxCP_refusesAPlainHTTPSignedURLFromAnHTTPSAPI(t *testing.T) {
	for _, upload := range []bool{false, true} {
		name := "download"
		if upload {
			name = "upload"
		}
		t.Run(name, func(t *testing.T) {
			// Given an https API whose sign route answers with http://192.0.2.1.
			const signed = "http://192.0.2.1/test-tools/sbx/files/x?path=%2Ftmp%2Fdemo.txt&expires=1781234567&signature=v1_sig"
			var mu sync.Mutex
			var apiPaths, publicHits []string
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				apiPaths = append(apiPaths, r.Method+" "+r.URL.Path)
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/sandboxes/sbx":
					_, _ = io.WriteString(w, strings.ReplaceAll(sandboxDetailFixture("sbx", "linux", "running"), "https://toolbox.example", "https://"+r.Host+"/test-tools"))
				case r.Method == http.MethodGet && r.URL.Path == "/test-tools/sbx/files/info":
					w.WriteHeader(http.StatusNotFound)
					_, _ = io.WriteString(w, `{"code":"FILE_NOT_FOUND","message":"no such file"}`)
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access-token"):
					w.WriteHeader(http.StatusCreated)
					_, _ = io.WriteString(w, `{"access_token":"sandbox-access-token","token_type":"Bearer","expires_at":"2099-01-01T00:00:00Z","operations":["files"]}`)
				case r.Method == http.MethodPost && r.URL.Path == "/sandboxes/sbx/files/sign":
					_, _ = io.WriteString(w, `{"url":"`+signed+`","method":"GET","path":"/tmp/demo.txt","expires_at":"2099-01-01T00:00:00Z","signature":"v1_sig"}`)
				default:
					w.WriteHeader(http.StatusNotFound)
					_, _ = io.WriteString(w, `{"code":"NOT_FOUND","message":"unexpected"}`)
				}
			}))
			defer server.Close()
			// Every request of the CLI goes through a transport that trusts the
			// test server and records any request to the public host.
			trusted := server.Client().Transport
			guard := cpTransportFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Hostname() == "192.0.2.1" {
					mu.Lock()
					publicHits = append(publicHits, r.URL.Path)
					mu.Unlock()
					return nil, errors.New("request to a public plain http host")
				}
				return trusted.RoundTrip(r)
			})
			// The API client and the signed transfers both use the default
			// transport.
			oldDefault := http.DefaultTransport
			http.DefaultTransport = guard
			t.Cleanup(func() { http.DefaultTransport = oldDefault })

			toolboxEnvMu.Lock()
			defer toolboxEnvMu.Unlock()
			for _, key := range []string{"DAYTONA_API_URL", "DAYTONA_V2_API_URL", "DAYTONA_API_KEY", "DAYTONA_PROFILE", "DAYTONA_ORG", "DAYTONA_PROJECT", "DAYTONA_REGION", "DAYTONA_OIDC_CLIENT_ID", "DAYTONA_YES"} {
				t.Setenv(key, "")
			}
			t.Setenv("DAYTONA_CONFIG_DIR", t.TempDir())
			local := filepath.Join(t.TempDir(), "demo.txt")
			args := []string{"sandbox", "cp", "sbx:/tmp/demo.txt", local}
			if upload {
				require.NoError(t, os.WriteFile(local, []byte("payload"), 0o600))
				args = []string{"sandbox", "cp", local, "sbx:/tmp/demo.txt"}
			}
			stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
			root := NewRoot(stdout, stderr)
			root.SetArgs(append([]string{"--api-url", server.URL, "--api-key", "secret-api-key", "-o", "json"}, args...))
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()

			// When the file is copied.
			err := root.ExecuteContext(ctx)
			server.Close()

			// Then the copy fails before any request to the public host.
			require.Error(t, err)
			require.Equal(t, cerr.ExitFailure, cerr.ExitCode(err))
			require.Contains(t, err.Error(), "signed file URL that does not use https")
			for _, secret := range []string{"192.0.2.1", "v1_sig", "secret-api-key", "sandbox-access-token"} {
				require.NotContains(t, err.Error(), secret)
				require.NotContains(t, stderr.String(), secret)
			}
			mu.Lock()
			defer mu.Unlock()
			require.Empty(t, publicHits)
			require.Contains(t, apiPaths, "POST /sandboxes/sbx/files/sign")
			if !upload {
				_, statErr := os.Stat(local)
				require.True(t, os.IsNotExist(statErr))
			}
		})
	}
}

type cpTransportFunc func(*http.Request) (*http.Response, error)

func (f cpTransportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
