// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package toolbox

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	apiclient "github.com/daytona/clients/api-client-go"
	"github.com/daytona/clients/cli/config"
	toolboxclient "github.com/daytona/clients/toolbox-api-client-go"
)

// redirectingProxy answers every request under /toolbox/sbx123/ with status
// and a Location under the same host, and records every request that reaches
// any other path.
func redirectingProxy(t *testing.T, status int) (*httptest.Server, *pathRecorder) {
	t.Helper()

	followed := &pathRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/toolbox/sbx123/") {
			w.Header().Set("Location", "/toolbox/other/capture")
			w.WriteHeader(status)
			return
		}
		followed.record(fmt.Sprintf("%s %s auth=%q", r.Method, r.URL.Path, r.Header.Get("Authorization")))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"exitCode":0,"result":"ok"}`))
	}))
	t.Cleanup(server.Close)

	return server, followed
}

func newGeneratedTestClient(t *testing.T, proxyURL, apiURL string) (*toolboxclient.APIClient, error) {
	t.Helper()

	sandbox := &apiclient.Sandbox{Id: "sbx123", Target: "us", ToolboxProxyUrl: proxyURL}
	return NewAPIClientWithProfileProvider(context.Background(), nil, sandbox, "", staticProfileProvider{
		profile: config.Profile{Api: config.ServerApi{Url: apiURL, Key: strPtr("test-api-key")}},
	})
}

func TestToolboxClientsDoNotFollowRedirects(t *testing.T) {
	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		t.Run(fmt.Sprintf("generated client GET %d", status), func(t *testing.T) {
			server, followed := redirectingProxy(t, status)
			client, err := newGeneratedTestClient(t, server.URL+"/toolbox", "https://api.example.test")
			if err != nil {
				t.Fatalf("NewAPIClientWithProfileProvider() error = %v", err)
			}

			_, _, err = client.FileSystemAPI.ListFiles(context.Background()).Path("/").Execute()
			if err == nil || !strings.Contains(err.Error(), fmt.Sprint(status)) {
				t.Fatalf("error = %v, want one naming status %d", err, status)
			}
			if got := followed.snapshot(); len(got) != 0 {
				t.Fatalf("redirect was followed: %q", got)
			}
		})

		t.Run(fmt.Sprintf("generated client POST %d", status), func(t *testing.T) {
			server, followed := redirectingProxy(t, status)
			client, err := newGeneratedTestClient(t, server.URL+"/toolbox", "https://api.example.test")
			if err != nil {
				t.Fatalf("NewAPIClientWithProfileProvider() error = %v", err)
			}

			_, _, err = client.ProcessAPI.ExecuteCommand(context.Background()).
				Request(*toolboxclient.NewExecuteRequest("id")).Execute()
			if err == nil || !strings.Contains(err.Error(), fmt.Sprint(status)) {
				t.Fatalf("error = %v, want one naming status %d", err, status)
			}
			if got := followed.snapshot(); len(got) != 0 {
				t.Fatalf("redirect was followed: %q", got)
			}
		})

		t.Run(fmt.Sprintf("exec %d", status), func(t *testing.T) {
			seedProfileConfig(t)
			server, followed := redirectingProxy(t, status)
			sandbox := &apiclient.Sandbox{Id: "sbx123", Target: "us", ToolboxProxyUrl: server.URL + "/toolbox"}

			_, err := NewClient(nil).ExecuteCommand(context.Background(), sandbox, ExecuteRequest{Command: "id"})
			if err == nil || !strings.Contains(err.Error(), fmt.Sprint(status)) {
				t.Fatalf("error = %v, want one naming status %d", err, status)
			}
			if got := followed.snapshot(); len(got) != 0 {
				t.Fatalf("redirect was followed: %q", got)
			}
		})
	}
}

const publicHTTPToolbox = "http://192.0.2.1/toolbox"

func assertRefused(t *testing.T, err error) {
	t.Helper()

	if !errors.Is(err, errRefusedToolboxURL) {
		t.Fatalf("error = %v, want the refused toolbox URL error", err)
	}
	if strings.Contains(err.Error(), "192.0.2.1") || strings.Contains(err.Error(), "test-api-key") {
		t.Fatalf("error names the URL or the credential: %v", err)
	}
}

func TestPlainHTTPToolboxURLIsRefused(t *testing.T) {
	t.Run("generated client", func(t *testing.T) {
		client, err := newGeneratedTestClient(t, publicHTTPToolbox, "https://api.example.test")
		if client != nil {
			t.Fatal("a client was returned for a refused toolbox URL")
		}
		assertRefused(t, err)
	})

	t.Run("generated client, no API URL", func(t *testing.T) {
		_, err := newGeneratedTestClient(t, publicHTTPToolbox, "")
		assertRefused(t, err)
	})

	t.Run("exec", func(t *testing.T) {
		seedProfileConfig(t)
		sandbox := &apiclient.Sandbox{Id: "sbx123", Target: "us", ToolboxProxyUrl: publicHTTPToolbox}

		// Nothing listens at the documentation address, so a request that was
		// sent would fail with a connection error instead of the refusal.
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, err := NewClient(nil).ExecuteCommand(ctx, sandbox, ExecuteRequest{Command: "id"})
		assertRefused(t, err)
	})

	t.Run("exec, URL from the toolbox-proxy-url endpoint", func(t *testing.T) {
		seedProfileConfig(t)
		apiServer := newAPIServer(t, &pathRecorder{}, publicHTTPToolbox)
		sandbox := &apiclient.Sandbox{Id: "sbx123", Target: "us"}

		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, err := NewClient(newTestAPIClient(apiServer.URL)).
			ExecuteCommand(ctx, sandbox, ExecuteRequest{Command: "id"})
		assertRefused(t, err)
	})
}

func TestToolboxURLsAccepted(t *testing.T) {
	for _, tc := range []struct{ name, proxyURL, apiURL string }{
		{"https", "https://proxy.example.test/toolbox", "https://api.example.test"},
		{"http loopback", "http://127.0.0.1:4000/toolbox", "https://api.example.test"},
		{"http under an http API URL", publicHTTPToolbox, "http://api.example.test"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, err := newGeneratedTestClient(t, tc.proxyURL, tc.apiURL)
			if err != nil {
				t.Fatalf("NewAPIClientWithProfileProvider() error = %v", err)
			}
			if got, want := client.GetConfig().Servers[0].URL, tc.proxyURL+"/sbx123"; got != want {
				t.Fatalf("server URL = %q, want %q", got, want)
			}
		})
	}

	t.Run("exec over http to a loopback port", func(t *testing.T) {
		seedProfileConfig(t)
		proxyPaths := &pathRecorder{}
		proxyServer := newProxyServer(t, proxyPaths)
		if !strings.HasPrefix(proxyServer.URL, "http://127.0.0.1:") {
			t.Fatalf("test server URL = %q, want http://127.0.0.1:<port>", proxyServer.URL)
		}
		sandbox := &apiclient.Sandbox{Id: "sbx123", Target: "us", ToolboxProxyUrl: proxyServer.URL}

		response, err := NewClient(nil).ExecuteCommand(context.Background(), sandbox, ExecuteRequest{Command: "id"})
		if err != nil {
			t.Fatalf("ExecuteCommand() error = %v", err)
		}
		if response.Result != "ok" {
			t.Fatalf("result = %q, want ok", response.Result)
		}
	})

	t.Run("exec over https", func(t *testing.T) {
		seedProfileConfig(t)
		tlsServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"exitCode":0,"result":"ok"}`))
		}))
		t.Cleanup(tlsServer.Close)
		// Trust the test server's certificate for this test only.
		original := http.DefaultTransport
		http.DefaultTransport = tlsServer.Client().Transport
		t.Cleanup(func() { http.DefaultTransport = original })

		sandbox := &apiclient.Sandbox{Id: "sbx123", Target: "us", ToolboxProxyUrl: tlsServer.URL}
		response, err := NewClient(nil).ExecuteCommand(context.Background(), sandbox, ExecuteRequest{Command: "id"})
		if err != nil {
			t.Fatalf("ExecuteCommand() error = %v", err)
		}
		if response.Result != "ok" {
			t.Fatalf("result = %q, want ok", response.Result)
		}
	})
}

func TestAPISuppliedURLAllowed(t *testing.T) {
	const httpsAPI = "https://api.example"
	cases := []struct {
		url, apiURL string
		want        bool
	}{
		{"https://proxy.app.daytona.io/toolbox", httpsAPI, true},
		{"HTTPS://proxy.example/toolbox", httpsAPI, true},
		{"https://bücher.example/toolbox", httpsAPI, true},
		{"https://xn--bcher-kva.example/toolbox", httpsAPI, true},
		{"http://bücher.example/toolbox", httpsAPI, false},
		{"http://127.0.0.1:4000/toolbox", httpsAPI, true},
		{"http://localhost:4000/toolbox", httpsAPI, true},
		{"http://LOCALHOST/toolbox", httpsAPI, true},
		{"http://[::1]:4000/toolbox", httpsAPI, true},
		{"http://192.0.2.1/toolbox", "http://api.internal:3000/api", true},
		{"http://192.0.2.1/toolbox", httpsAPI, false},
		{"http://192.0.2.1/toolbox", "", false},
		{"http://127.1/toolbox", httpsAPI, false},
		{"http://localhost.example.com/toolbox", httpsAPI, false},
		{"http://127.0.0.1@192.0.2.1/toolbox", httpsAPI, false},
		{`http://127.0.0.2:4000\@127.0.0.1/toolbox`, httpsAPI, false},
		{`http://evil.example\@127.0.0.1/toolbox`, httpsAPI, false},
		{`http://127.0.0.1\@evil.example/toolbox`, httpsAPI, false},
		{`https://evil.example\@proxy.example/toolbox`, httpsAPI, false},
		{`http://127.0.0.1:4000/tool\box`, httpsAPI, false},
		{`http://evil.example\@127.0.0.1/toolbox`, "http://api.internal", false},
		{"ws://proxy.example/toolbox", httpsAPI, false},
		{"ftp://proxy.example/toolbox", httpsAPI, false},
		{" https://proxy.example/toolbox", httpsAPI, false},
		{"https://proxy.example/tool\nbox", httpsAPI, false},
		{"https:///toolbox", httpsAPI, false},
		{"https://user@/toolbox", httpsAPI, false},
		{"https://:443/toolbox", httpsAPI, false},
		{"http:/toolbox", "http://api.internal", false},
		{"https://proxy.example/tool\tbox", httpsAPI, false},
		{"https://proxy.example/tool\x7fbox", httpsAPI, false},
		{"https://proxy.example/toolbox ", httpsAPI, false},
		{"/toolbox", httpsAPI, false},
		{"", httpsAPI, false},
	}
	for _, tc := range cases {
		if got := apiSuppliedURLAllowed(tc.url, tc.apiURL); got != tc.want {
			t.Errorf("apiSuppliedURLAllowed(%q, %q) = %v, want %v", tc.url, tc.apiURL, got, tc.want)
		}
	}
}
