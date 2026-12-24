// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package toolbox

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	apiinternal "github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSingleFileLocalDestination_treatsTrailingSlashAsDirectoryIntent(t *testing.T) {
	got, err := SingleFileLocalDestination("/tmp/newdir/", "/remote/demo.txt")
	require.NoError(t, err)
	require.Equal(t, filepath.Join("/tmp/newdir", "demo.txt"), got)
}

// Directory intent follows the platform's separators only: on Windows `C:\`
// is the drive root and the download lands at `C:\demo.txt`; on POSIX a
// trailing backslash is part of the file name, so `/tmp/name\` is the
// requested file, not a directory.
func TestSingleFileLocalDestination_volumeRootAndBackslashFollowThePlatform(t *testing.T) {
	destination := func(rawPath string) string {
		got, err := SingleFileLocalDestination(rawPath, "/remote/demo.txt")
		require.NoError(t, err)
		return got
	}
	if runtime.GOOS == "windows" {
		require.Equal(t, `C:\demo.txt`, destination(`C:\`))
		return
	}
	require.Equal(t, `/tmp/name\`, destination(`/tmp/name\`))
	require.Equal(t, `C:\`, destination(`C:\`))
}

func TestPlainLocalName(t *testing.T) {
	plain := []string{"report.txt", ".env", "a b", "x..y", "...txt", "-n", "x'y;#.txt", "console.log", "com10", "nul-x.txt", "lpt"}
	refused := []string{"", ".", "..", "a/b", "/", "a\x00b"}
	pathsOnWindows := []string{`q3\..\..\.git\hooks\pre-commit`, `C:x`, `C:\x`, `\\host\share\x`, `x.txt:stream`, `\x`, "...", ".. ", " ", ". .", "a*b", "a?b", `a"b`, "a<b", "a>b", "a|b", "CON", "nul.txt", "Com1.tar.gz", "lpt¹", "aux .log", "conin$"}
	for _, name := range plain {
		assert.True(t, PlainLocalName(name, false), "%q on POSIX", name)
		assert.True(t, PlainLocalName(name, true), "%q on Windows", name)
	}
	for _, name := range refused {
		assert.False(t, PlainLocalName(name, false), "%q on POSIX", name)
		assert.False(t, PlainLocalName(name, true), "%q on Windows", name)
	}
	for _, name := range pathsOnWindows {
		assert.True(t, PlainLocalName(name, false), "%q on POSIX", name)
		assert.False(t, PlainLocalName(name, true), "%q on Windows", name)
	}
}

func TestSingleFileLocalDestination_refusesWindowsPathNamesUnderWindowsRules(t *testing.T) {
	saved := localNamesFollowWindows
	localNamesFollowWindows = true
	t.Cleanup(func() { localNamesFollowWindows = saved })
	dir := t.TempDir()
	for _, name := range []string{`q3\..\..\.git\hooks\pre-commit`, `C:x`, `x:stream`, `..`} {
		_, err := SingleFileLocalDestination(dir+string(os.PathSeparator), "/remote/"+name)
		require.Error(t, err, name)
		assert.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
		assert.Contains(t, err.Error(), "not a plain local file name")
	}
	// An explicit local file name does not use the remote name.
	explicit := dir + string(os.PathSeparator) + "out.txt"
	got, err := SingleFileLocalDestination(explicit, `/remote/q3\..\x`)
	require.NoError(t, err)
	assert.Equal(t, explicit, got)
}

func TestSignFileURL_rejectsInvalidPayloadShapes(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{name: "null", body: `null`},
		{name: "non_object", body: `"nope"`},
		{name: "missing_fields", body: `{}`},
		{name: "missing_url", body: `{"method":"GET","path":"/tmp/demo.txt","expires_at":"2026-06-12T00:42:47Z","signature":"v1_sig"}`},
		{name: "non_string_url", body: `{"url":123,"method":"GET","path":"/tmp/demo.txt","expires_at":"2026-06-12T00:42:47Z","signature":"v1_sig"}`},
		{name: "null_url", body: `{"url":null,"method":"GET","path":"/tmp/demo.txt","expires_at":"2026-06-12T00:42:47Z","signature":"v1_sig"}`},
		{name: "empty_url", body: `{"url":"","method":"GET","path":"/tmp/demo.txt","expires_at":"2026-06-12T00:42:47Z","signature":"v1_sig"}`},
		{name: "relative_url", body: `{"url":"/test-tools/sbx/files/download?path=%2Ftmp%2Fdemo.txt","method":"GET","path":"/tmp/demo.txt","expires_at":"2026-06-12T00:42:47Z","signature":"v1_sig"}`},
		{name: "missing_signature", body: `{"url":"https://tb.example/test-tools/sbx/files/download","method":"GET","path":"/tmp/demo.txt","expires_at":"2026-06-12T00:42:47Z"}`},
		{name: "empty_signature", body: `{"url":"https://tb.example/test-tools/sbx/files/download","method":"GET","path":"/tmp/demo.txt","expires_at":"2026-06-12T00:42:47Z","signature":""}`},
		{name: "missing_expires_at", body: `{"url":"https://tb.example/test-tools/sbx/files/download","method":"GET","path":"/tmp/demo.txt","signature":"v1_sig"}`},
		{name: "invalid_expires_at", body: `{"url":"https://tb.example/test-tools/sbx/files/download","method":"GET","path":"/tmp/demo.txt","expires_at":"soon","signature":"v1_sig"}`},
		{name: "zero_expires_at", body: `{"url":"https://tb.example/test-tools/sbx/files/download","method":"GET","path":"/tmp/demo.txt","expires_at":"0001-01-01T00:00:00Z","signature":"v1_sig"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodPost, r.Method)
				assert.Equal(t, "/sandboxes/sbx/files/sign", r.URL.Path)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tt.body))
			}))
			defer server.Close()
			apiClient := apiinternal.New(server.URL, "k", "test")
			_, err := SignFileURL(context.Background(), apiClient, "linux", "sbx", http.MethodGet, "/tmp/demo.txt", time.Hour)
			require.Error(t, err)
			require.Equal(t, cerr.ExitFailure, cerr.ExitCode(err))
			require.EqualError(t, err, "API returned an invalid signed file URL payload")
		})
	}
}

// A signed file URL with plain http is used only for a loopback host or when
// the configured API URL uses http; a refused one is named in no error.
func TestSignFileURL_acceptsPlainHTTPOnlyForLoopbackOrHTTPDeployment(t *testing.T) {
	tests := []struct {
		signed, configured string
		ok                 bool
	}{
		{"http://192.0.2.1/test-tools/sbx/files/download?signature=v1_sig", "https://api.example", false},
		{"http://tb.example/test-tools/sbx/files/download?signature=v1_sig", "https://api.example", false},
		{"ws://tb.example/test-tools/sbx/files/download?signature=v1_sig", "https://api.example", false},
		{"https://tb.example/test-tools/sbx/files/download?signature=v1_sig", "https://api.example", true},
		{"http://127.0.0.1:43123/test-tools/sbx/files/download?signature=v1_sig", "https://api.example", true},
		{"http://192.0.2.1/test-tools/sbx/files/download?signature=v1_sig", "http://api.dev.example:3000", true},
	}
	for _, tt := range tests {
		t.Run(tt.signed+" via "+tt.configured, func(t *testing.T) {
			t.Parallel()
			// Given an API that returns the signed URL.
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"url": tt.signed, "method": "GET", "path": "/tmp/demo.txt", "expires_at": "2026-06-12T00:42:47Z", "signature": "v1_sig"})
			}))
			defer server.Close()
			apiClient := apiinternal.New(server.URL, "k", "test")
			apiClient.ConfiguredURL = tt.configured
			// When the CLI signs a transfer.
			got, err := SignFileURL(context.Background(), apiClient, "linux", "sbx", http.MethodGet, "/tmp/demo.txt", time.Hour)
			// Then only https, a loopback host or an http deployment is used.
			if tt.ok {
				require.NoError(t, err)
				require.Equal(t, tt.signed, got)
				return
			}
			require.Error(t, err)
			require.Equal(t, cerr.ExitFailure, cerr.ExitCode(err))
			require.Contains(t, err.Error(), "signed file URL that does not use https")
			require.NotContains(t, err.Error(), "v1_sig")
			require.NotContains(t, err.Error(), "192.0.2.1")
			require.NotContains(t, err.Error(), "tb.example")
		})
	}
}

// The sign request carries exactly the contract's three fields; the response
// URL is used verbatim for the requested sandbox.
func TestSignFileURL_postsTheContractBodyAndReturnsTheURLVerbatim(t *testing.T) {
	now := time.Unix(1781230967, 0)
	oldNow := signedFileNow
	signedFileNow = func() time.Time { return now }
	t.Cleanup(func() { signedFileNow = oldNow })

	cases := []struct {
		name     string
		class    string
		method   string
		wantPath string
	}{
		{name: "linux download", class: "linux", method: http.MethodGet, wantPath: "/sandboxes/sbx/files/sign"},
		{name: "macOS upload", class: "macos", method: http.MethodPost, wantPath: "/sandboxes/sbx/files/sign"},
		{name: "GPU download", class: "gpu", method: http.MethodGet, wantPath: "/sandboxes/sbx/files/sign"},
		{name: "lowercase method is normalized", class: "linux", method: "post", wantPath: "/sandboxes/sbx/files/sign"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotBody map[string]any
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodPost, r.Method)
				assert.Equal(t, tc.wantPath, r.URL.Path)
				assert.Equal(t, "Bearer k", r.Header.Get("Authorization"))
				body, err := io.ReadAll(r.Body)
				assert.NoError(t, err)
				assert.NoError(t, json.Unmarshal(body, &gotBody))
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"url":"https://tb.example/test-tools/sbx/files/x?path=%2Ftmp%2Fa%20b.txt&expires=1781234567&signature=v1_sig","method":"GET","path":"/tmp/a b.txt","expires_at":"2026-06-12T00:42:47Z","signature":"v1_sig"}`)
			}))
			defer server.Close()
			apiClient := apiinternal.New(server.URL, "k", "test")
			got, err := SignFileURL(context.Background(), apiClient, tc.class, "sbx", tc.method, "/tmp/a b.txt", time.Hour)
			require.NoError(t, err)
			require.Equal(t, "https://tb.example/test-tools/sbx/files/x?path=%2Ftmp%2Fa%20b.txt&expires=1781234567&signature=v1_sig", got)
			require.Equal(t, map[string]any{
				"method":     strings.ToUpper(tc.method),
				"path":       "/tmp/a b.txt",
				"expires_at": now.Add(time.Hour).Format(time.RFC3339),
			}, gotBody)
		})
	}
}

// Unsupported sandbox classes, methods and URL lifetimes are rejected locally.
func TestSignFileURL_refusesLocallyBeforeAnyRequest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s %s", r.Method, r.URL.String())
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	apiClient := apiinternal.New(server.URL, "k", "test")

	_, err := SignFileURL(context.Background(), apiClient, "unsupported", "sbx", http.MethodGet, "/tmp/demo.txt", time.Hour)
	require.EqualError(t, err, "signed file transfers are not available for sandbox class \"unsupported\"")
	require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))

	_, err = SignFileURL(context.Background(), apiClient, "linux", "sbx", http.MethodPut, "/tmp/demo.txt", time.Hour)
	require.EqualError(t, err, `unsupported signing operation "PUT"`)

	for _, ttl := range []time.Duration{0, -time.Second, 500 * time.Millisecond, SignedFileMaxTTL + time.Second} {
		_, err = SignFileURL(context.Background(), apiClient, "linux", "sbx", http.MethodGet, "/tmp/demo.txt", ttl)
		require.Error(t, err, "ttl %s", ttl)
		require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
		require.Contains(t, err.Error(), "signed URL ttl must be between 1s and 168h0m0s (7 days)")
	}
	require.Equal(t, 7*24*time.Hour, SignedFileMaxTTL)
}

// The API's refusals keep the CLI's usual exit codes: 400 (expires outside
// the window) is a usage error, 403 (missing write:sandboxes or an unseated
// member) is forbidden, 404 (other project) is not found.
func TestSignFileURL_mapsAPIErrors(t *testing.T) {
	cases := []struct {
		status   int
		code     string
		wantExit int
	}{
		{status: http.StatusBadRequest, code: "BAD_REQUEST", wantExit: cerr.ExitUsage},
		{status: http.StatusForbidden, code: "FORBIDDEN", wantExit: cerr.ExitForbidden},
		{status: http.StatusNotFound, code: "NOT_FOUND", wantExit: cerr.ExitNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.code, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/sandboxes/sbx/files/sign", r.URL.Path)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, `{"code":"`+tc.code+`","message":"refused","trace_id":"t1"}`)
			}))
			defer server.Close()
			apiClient := apiinternal.New(server.URL, "k", "test")
			_, err := SignFileURL(context.Background(), apiClient, "linux", "sbx", http.MethodGet, "/tmp/demo.txt", time.Hour)
			require.Error(t, err)
			require.Equal(t, tc.wantExit, cerr.ExitCode(err))
			require.Contains(t, err.Error(), "POST /sandboxes/sbx/files/sign")
			require.Contains(t, err.Error(), "refused")
		})
	}
}
