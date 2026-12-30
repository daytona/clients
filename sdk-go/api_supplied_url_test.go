// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

const publicHTTPHost = "192.0.2.1"

// The refusal messages, written out: the Python and TypeScript tests hold the
// same text.
const (
	toolboxRefusal = "the toolbox URL the API returned for this sandbox is not a usable https URL; " +
		"plain http is accepted only for a loopback host or when the client's API URL uses http"
	partRefusal = "build context upload response has a part URL that is not a usable https URL; " +
		"plain http is accepted only for a loopback host or when the client's API URL uses http"
)

func TestAPISuppliedURLAllowed(t *testing.T) {
	cases := []struct {
		raw, apiURL string
		want        bool
	}{
		{"https://" + publicHTTPHost + "/proxy", "https://api.example", true},
		{"https://storage.example:8443/part?sig=1", "https://api.example", true},
		{"http://" + publicHTTPHost + "/proxy", "https://api.example", false},
		{"HTTP://" + publicHTTPHost + "/proxy", "https://api.example", false},
		{"http://127.0.0.1:8080/proxy", "https://api.example", true},
		{"http://localhost/proxy", "https://api.example", true},
		{"http://LOCALHOST:1/proxy", "https://api.example", true},
		{"http://[::1]:9/proxy", "https://api.example", true},
		{"http://127.0.0.1@" + publicHTTPHost + "/proxy", "https://api.example", false},
		{"http://localhost.example/proxy", "https://api.example", false},
		{"http://" + publicHTTPHost + "/proxy", "http://api.internal:3000", true},
		{"ftp://" + publicHTTPHost + "/proxy", "http://api.internal", false},
		{"ws://127.0.0.1/proxy", "https://api.example", false},
		// Checked exactly as given: surrounding spaces, control characters and
		// a missing host are refused, whatever the scheme.
		{"https://storage.example/part ", "https://api.example", false},
		{" https://storage.example/part", "https://api.example", false},
		{"https://storage.example/part\t", "https://api.example", false},
		{"\thttps://storage.example/part", "https://api.example", false},
		{"https://storage.example/pa\nrt", "https://api.example", false},
		{"https://storage.example/part\x7f", "https://api.example", false},
		{"https://", "https://api.example", false},
		{"https:///part", "https://api.example", false},
		{"http:/part", "http://api.internal", false},
		{"https://user@/part", "https://api.example", false},
		{"https://:443/part", "https://api.example", false},
		// A backslash anywhere: URL parsers disagree on the host of such a URL.
		{`http://127.0.0.2:4000\@127.0.0.1/proxy`, "https://api.example", false},
		{`http://evil.example\@127.0.0.1/proxy`, "https://api.example", false},
		{`http://evil.example\@127.0.0.1/proxy`, "http://api.internal", false},
		{`http://127.0.0.1\@` + publicHTTPHost + "/proxy", "https://api.example", false},
		{`https://evil.example\@storage.example/part`, "https://api.example", false},
		{`http://127.0.0.1:4000/pro\xy`, "https://api.example", false},
		{`https://storage.example/part?sig=a\b`, "https://api.example", false},
		// The loopback exception needs a URL the HTTP client reads with the same host.
		{"http://localhost:abc/proxy", "https://api.example", false},
		// Any https host, an internationalized label anywhere in it included.
		{"https://www.b\u00fccher.example/part", "https://api.example", true},
		{"https://storage.\u043f\u0440\u0438\u043c\u0435\u0440.example/part", "https://api.example", true},
		{"https://xn--bcher-kva.example/part", "https://api.example", true},
	}
	for _, tc := range cases {
		t.Run(tc.raw+" under "+tc.apiURL, func(t *testing.T) {
			require.Equal(t, tc.want, apiSuppliedURLAllowed(tc.raw, tc.apiURL))
		})
	}
}

// httpsAPI serves the fake's routes over TLS, so the client's API URL is https,
// and returns a client whose transport refuses (and counts) any request to the
// public http host.
func httpsAPI(t *testing.T, fake *fakeServer) (*Client, *atomic.Int64) {
	t.Helper()
	server := httptest.NewUnstartedServer(fake.Server.Config.Handler)
	server.StartTLS()
	t.Cleanup(server.Close)
	var public atomic.Int64
	transport := contextTestTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Hostname() == publicHTTPHost {
			public.Add(1)
			return nil, errors.New("unexpected request to the public host")
		}
		return server.Client().Transport.RoundTrip(r)
	})
	return newTestClient(t, server, WithHTTPClient(&http.Client{Transport: transport})), &public
}

func signRoute(t *testing.T) map[string]http.HandlerFunc {
	return map[string]http.HandlerFunc{"POST /sandboxes/sbx/files/sign": jsonHandler(t,
		map[string]string{"signature": "signed", "expires_at": "2030-01-01T00:00:00Z"})}
}

func TestToolboxURL_whenAPIReturnsPlainHTTPToPublicHost_refusesBeforeAnyRequest(t *testing.T) {
	// Given an https API that returned a plain http toolbox URL for a public host.
	fake := newFakeServer(t, signRoute(t))
	client, public := httpsAPI(t, fake)
	sb, err := client.newSandbox(sandboxInit{Info: SandboxInfo{ID: "sbx"}, ToolboxURL: "http://" + publicHTTPHost + "/proxy"})
	require.NoError(t, err)

	// When the toolbox, a signed file URL and the MCP endpoint are used.
	_, readErr := sb.FS().ReadText(t.Context(), "/a", nil)
	_, signErr := sb.FS().PresignedDownloadURL(t.Context(), "/a", nil)
	_, mcpErr := sb.MCPEndpoint(t.Context(), nil)

	// Then each is refused, naming neither the URL nor a credential, and
	// nothing is sent to the toolbox host or the API.
	for _, err := range []error{readErr, signErr, mcpErr} {
		require.ErrorIs(t, err, ErrBadRequest)
		var detail *Error
		require.ErrorAs(t, err, &detail)
		require.Equal(t, toolboxRefusal, detail.Message)
		require.NotContains(t, err.Error(), publicHTTPHost)
		require.NotContains(t, err.Error(), "test-key")
	}
	require.Zero(t, public.Load())
	require.Empty(t, fake.requests())
	require.Equal(t, "sbx", sb.ID())
}

func TestToolboxURL_whenHTTPSOrLoopbackOrCallerOverride_signsLinks(t *testing.T) {
	for _, tc := range []struct {
		name    string
		init    sandboxInit
		wantURL string
	}{
		{"https", sandboxInit{ToolboxURL: "https://" + publicHTTPHost + "/proxy"}, "https://" + publicHTTPHost + "/proxy/sbx/files/download"},
		{"loopback http", sandboxInit{ToolboxURL: "http://127.0.0.1:9/proxy"}, "http://127.0.0.1:9/proxy/sbx/files/download"},
		{
			"caller override",
			sandboxInit{Options: GetSandboxOptions{ToolboxURL: "http://" + publicHTTPHost + "/sandboxes/sbx"}},
			"http://" + publicHTTPHost + "/sandboxes/sbx/files/download",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given an https API and an accepted toolbox URL.
			fake := newFakeServer(t, signRoute(t))
			client, public := httpsAPI(t, fake)
			tc.init.Info = SandboxInfo{ID: "sbx"}
			sb, err := client.newSandbox(tc.init)
			require.NoError(t, err)

			// When a signed link is minted.
			link, err := sb.FS().PresignedDownloadURL(t.Context(), "/a", nil)

			// Then it is built on the toolbox URL.
			require.NoError(t, err)
			require.True(t, strings.HasPrefix(link, tc.wantURL+"?"), link)
			require.Len(t, fake.requests(), 1)
			require.Zero(t, public.Load())
		})
	}
}

func TestToolboxURL_whenAPIURLIsPlainHTTP_acceptsPlainHTTPToolbox(t *testing.T) {
	// Given a plain http API (a local deployment) and a plain http toolbox URL.
	fake := newFakeServer(t, signRoute(t))
	client := newTestClient(t, fake.Server)
	sb, err := client.newSandbox(sandboxInit{Info: SandboxInfo{ID: "sbx"}, ToolboxURL: "http://" + publicHTTPHost + "/proxy"})
	require.NoError(t, err)

	// When a signed link is minted.
	link, err := sb.FS().PresignedDownloadURL(t.Context(), "/a", nil)

	// Then it is accepted.
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(link, "http://"+publicHTTPHost+"/proxy/sbx/files/download?"), link)
}

func TestContextUpload_whenPartURLIsPlainHTTPToPublicHost_refusesBeforeAnyPart(t *testing.T) {
	// Given an https API whose upload declaration names a plain http part URL.
	endpoint := "http://" + publicHTTPHost + "/part?signature=secret"
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /build-contexts": jsonHandler(t, contextTestDeclaration([]map[string]any{contextTestPart(1, 3, endpoint)})),
	})
	client, public := httpsAPI(t, fake)

	// When the context is uploaded.
	_, err := contextTestUploader(t, client, []byte("abc")).upload(t.Context(), nil)

	// Then it is refused before any part is sent, without naming the URL.
	require.ErrorIs(t, err, ErrBadRequest)
	var detail *Error
	require.ErrorAs(t, err, &detail)
	require.Equal(t, partRefusal, detail.Message)
	require.NotContains(t, err.Error(), publicHTTPHost)
	require.NotContains(t, err.Error(), "secret")
	require.Zero(t, public.Load())
	require.Len(t, fake.requests(), 1)
}

func TestContextUpload_whenPartURLIsLoopbackHTTPOrHTTPS_uploads(t *testing.T) {
	// Given an https API that also serves storage, and storage over loopback http.
	var puts atomic.Int64
	storage := func(w http.ResponseWriter, r *http.Request) {
		contextDrainRequest(t, r)
		puts.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}
	plain := contextStorageServer(t, storage)
	var apiURL atomic.Pointer[string]
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /build-contexts": func(w http.ResponseWriter, r *http.Request) {
			jsonHandler(t, contextTestDeclaration([]map[string]any{
				contextTestPart(1, 1, plain.URL+"/part/1"),
				contextTestPart(2, 2, *apiURL.Load()+"/part/2"),
			}))(w, r)
		},
		"PUT /part/2":                       storage,
		"POST /build-contexts/ctx/complete": jsonHandler(t, map[string]string{"state": "ready"}),
	})
	client, public := httpsAPI(t, fake)
	apiURL.Store(&client.config.baseURL)
	require.True(t, strings.HasPrefix(client.config.baseURL, "https://"))

	// When the context is uploaded.
	_, err := contextTestUploader(t, client, []byte("abc")).upload(t.Context(), nil)

	// Then both parts are sent and the upload completes.
	require.NoError(t, err)
	require.EqualValues(t, 2, puts.Load())
	require.Zero(t, public.Load())
}
