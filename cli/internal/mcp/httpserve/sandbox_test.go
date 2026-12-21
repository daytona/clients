// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/cli/internal/mcp/sandboxtoken"
)

const (
	sandboxTestIssuer = "https://api.example.test"
	sandboxTestID     = "7e8f9a0b-aaaa-4bbb-8ccc-dddd11112222"
)

type sandboxRig struct {
	t       *testing.T
	key     *ecdsa.PrivateKey
	handler *Handler
	mu      sync.Mutex
	seen    []*http.Request
	// answer, when set, serves the proxy's requests it reports handled.
	answer func(http.ResponseWriter, *http.Request) bool
}

func newSandboxRig(t *testing.T) *sandboxRig {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	r := &sandboxRig{t: t, key: key}
	coordinate := func(b []byte) string {
		padded := make([]byte, 32)
		copy(padded[32-len(b):], b)
		return base64.RawURLEncoding.EncodeToString(padded)
	}
	jwks := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{{
			"kty": "EC", "crv": "P-256", "kid": "k1", "alg": "ES256",
			"x": coordinate(key.X.Bytes()), "y": coordinate(key.Y.Bytes()),
		}}})
	}))
	t.Cleanup(jwks.Close)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		r.mu.Lock()
		r.seen = append(r.seen, request.Clone(request.Context()))
		answer := r.answer
		r.mu.Unlock()
		if answer != nil && answer(w, request) {
			return
		}
		switch {
		case strings.HasSuffix(request.URL.Path, "/files/download"):
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = io.WriteString(w, "hello from the sandbox\n")
		case strings.HasSuffix(request.URL.Path, "/info"):
			_, _ = io.WriteString(w, `{"workDir":"/home/sandbox"}`)
		default:
			http.Error(w, `{"code":"NOT_FOUND","message":"not found"}`, http.StatusNotFound)
		}
	}))
	t.Cleanup(proxy.Close)
	verifier, err := sandboxtoken.New(sandboxtoken.Config{Issuer: sandboxTestIssuer, JWKSURL: jwks.URL})
	require.NoError(t, err)
	base, err := url.Parse(proxy.URL)
	require.NoError(t, err)
	r.handler, err = New(t.Context(), Config{
		Policy:  PolicyConfig{Listen: "0.0.0.0:8098"},
		Version: "test", AllowPrivateDial: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
		Logger:  slog.New(slog.DiscardHandler),
		Sandbox: &SandboxConfig{Verifier: verifier, Upstreams: map[string]*url.URL{"proxy.ash-1.example.test": base}},
	})
	require.NoError(t, err)
	t.Cleanup(r.handler.Close)
	return r
}

func (r *sandboxRig) token(scope string, change func(map[string]any)) string {
	now := time.Now().Unix()
	claims := map[string]any{
		"iss": sandboxTestIssuer, "aud": sandboxtoken.Audience, "sub": sandboxTestID,
		"org_id": "0c9d5b3a-1111-4222-8333-444455556666", "project_id": "11111111-2222-4333-8444-555566667777",
		"region": "ash-1", "scope": scope, "exp": now + 600, "iat": now, "jti": "22222222-3333-4444-8555-666677778888",
	}
	if change != nil {
		change(claims)
	}
	header, _ := json.Marshal(map[string]any{"alg": "ES256", "typ": "at+jwt", "kid": "k1"})
	payload, _ := json.Marshal(claims)
	input := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(payload)
	digest := sha256.Sum256([]byte(input))
	sr, ss, err := ecdsa.Sign(rand.Reader, r.key, digest[:])
	require.NoError(r.t, err)
	signature := make([]byte, 64)
	sr.FillBytes(signature[:32])
	ss.FillBytes(signature[32:])
	return input + "." + base64.RawURLEncoding.EncodeToString(signature)
}

func (r *sandboxRig) post(token, method, params string) *httptest.ResponseRecorder {
	return r.postAs(sandboxTestID, token, method, params)
}

// postAs sends the request to the Sandbox MCP path of one spelling of the
// sandbox ID.
func (r *sandboxRig) postAs(pathID, token, method, params string) *httptest.ResponseRecorder {
	_, rest, _ := strings.Cut(params, `"name":"`)
	tool, _, _ := strings.Cut(rest, `"`)
	meta := `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{},"io.modelcontextprotocol/clientInfo":{"name":"test","version":"1"}}`
	if params == "" {
		params = "{" + meta + "}"
	} else {
		params = strings.Replace(params, "{", "{"+meta+",", 1)
	}
	body := `{"jsonrpc":"2.0","id":1,"method":"` + method + `","params":` + params + `}`
	request := httptest.NewRequest(http.MethodPost, "https://proxy.ash-1.example.test/toolbox/"+pathID+"/mcp", strings.NewReader(body))
	request.RemoteAddr = "192.0.2.10:12345"
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	request.Header.Set("Mcp-Protocol-Version", "2026-07-28")
	request.Header.Set("Mcp-Method", method)
	if method == "tools/call" {
		request.Header.Set("Mcp-Name", tool)
	}
	recorder := httptest.NewRecorder()
	r.handler.ServeHTTP(recorder, request)
	return recorder
}

func TestSandboxModeListsOnlyTheToolsTheTokenGrants(t *testing.T) {
	// Given: a token with only the file operations.
	r := newSandboxRig(t)
	// When
	recorder := r.post(r.token("toolbox:fs", nil), "tools/list", "")
	// Then: the file tools, and no exec or process tool.
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	var reply struct {
		Result struct {
			Tools []struct{ Name string } `json:"tools"`
		} `json:"result"`
	}
	require.NoError(t, json.Unmarshal(rpcBody(t, recorder), &reply))
	var names []string
	for _, tool := range reply.Result.Tools {
		names = append(names, tool.Name)
	}
	require.Contains(t, names, "sandbox_read_file")
	require.NotContains(t, names, "sandbox_exec")
	require.NotContains(t, names, "sandbox_process_list")
}

func TestSandboxModeForwardsTheCallersTokenToItsProxy(t *testing.T) {
	// Given
	r := newSandboxRig(t)
	token := r.token("toolbox:exec toolbox:fs", nil)
	// When
	recorder := r.post(token, "tools/call", `{"name":"sandbox_read_file","arguments":{"path":"/tmp/notes.txt"}}`)
	// Then: the proxy's toolbox route was called for this sandbox with the
	// caller's own token, and its answer reached the client.
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Contains(t, string(rpcBody(t, recorder)), "hello from the sandbox")
	r.mu.Lock()
	defer r.mu.Unlock()
	require.NotEmpty(t, r.seen)
	for _, request := range r.seen {
		require.Equal(t, "Bearer "+token, request.Header.Get("Authorization"))
		require.True(t, strings.HasPrefix(request.URL.Path, "/toolbox/"+sandboxTestID+"/"), request.URL.Path)
	}
}

func TestSandboxModeSharesSandboxMetadataAcrossIDSpellings(t *testing.T) {
	// Given: the same sandbox addressed by its UUID and by its sbx_ forms.
	r := newSandboxRig(t)
	token := r.token("toolbox:exec toolbox:fs", nil)
	call := `{"name":"sandbox_read_file","arguments":{"path":"notes.txt"}}`
	// When: each spelling reads a relative path.
	for _, id := range []string{sandboxTestID, "sbx_GdSYwEvZ9D65GPVU7YgXBX", "sbx_GdSYwEvZ9D65GPVU7YgXBX-ash-1"} {
		recorder := r.postAs(id, token, "tools/call", call)
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		require.Contains(t, string(rpcBody(t, recorder)), "hello from the sandbox")
	}
	// Then: one working-directory read serves all of them.
	r.mu.Lock()
	defer r.mu.Unlock()
	reads := 0
	for _, request := range r.seen {
		if strings.HasSuffix(request.URL.Path, "/info") {
			reads++
		}
	}
	require.Equal(t, 1, reads)
}

func TestSandboxModeRefusesACallTheTokenDoesNotGrant(t *testing.T) {
	// Given: a file-only token.
	r := newSandboxRig(t)
	// When
	recorder := r.post(r.token("toolbox:fs", nil), "tools/call", `{"name":"sandbox_exec","arguments":{"command":"id"}}`)
	// Then: refused before reaching the proxy.
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Contains(t, string(rpcBody(t, recorder)), "FORBIDDEN")
	require.Empty(t, r.seen)
}

func TestSandboxModeRefusesRequestsBeforeReadingTheirBody(t *testing.T) {
	r := newSandboxRig(t)
	cases := []struct {
		name   string
		token  string
		mutate func(*http.Request)
		status int
	}{
		{"api key", "dtn_" + strings.Repeat("a", 40), nil, http.StatusUnauthorized},
		{"expired token", r.token("toolbox", func(c map[string]any) {
			c["iat"], c["exp"] = time.Now().Unix()-600, time.Now().Unix()-120
		}), nil, http.StatusUnauthorized},
		{"another sandbox's token", r.token("toolbox", func(c map[string]any) { c["sub"] = "00000000-0000-4000-8000-000000000001" }), nil, http.StatusUnauthorized},
		{"wrong audience", r.token("toolbox", func(c map[string]any) { c["aud"] = "daytona:api" }), nil, http.StatusUnauthorized},
		{"browser", r.token("toolbox", nil), func(request *http.Request) { request.Header.Set("Origin", "https://evil.example") }, http.StatusForbidden},
		{"query", r.token("toolbox", nil), func(request *http.Request) { request.URL.RawQuery = "daytona_token=x" }, http.StatusBadRequest},
		{"unknown host", r.token("toolbox", nil), func(request *http.Request) { request.Host = "other.example.test" }, http.StatusNotFound},
		{"get", r.token("toolbox", nil), func(request *http.Request) { request.Method = http.MethodGet }, http.StatusMethodNotAllowed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := &countingBody{}
			request := httptest.NewRequest(http.MethodPost, "https://proxy.ash-1.example.test/toolbox/"+sandboxTestID+"/mcp", body)
			request.Header.Set("Authorization", "Bearer "+tc.token)
			if tc.mutate != nil {
				tc.mutate(request)
			}
			recorder := httptest.NewRecorder()
			r.handler.ServeHTTP(recorder, request)
			require.Equal(t, tc.status, recorder.Code, recorder.Body.String())
			require.Zero(t, body.read)
			if tc.status == http.StatusUnauthorized {
				require.Equal(t, `Bearer error="invalid_token"`, recorder.Header().Get("WWW-Authenticate"))
			}
			require.Equal(t, "sandbox", recorder.Header().Get("Content-Security-Policy"))
		})
	}
	require.Empty(t, r.seen)
}

type countingBody struct{ read int }

func (b *countingBody) Read(p []byte) (int, error) {
	b.read++
	return 0, io.EOF
}

func TestSandboxModeServesNothingOfTheDaytonaMCP(t *testing.T) {
	r := newSandboxRig(t)
	request := httptest.NewRequest(http.MethodPost, "https://proxy.ash-1.example.test/mcp", strings.NewReader("{}"))
	recorder := httptest.NewRecorder()
	r.handler.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusNotFound, recorder.Code)
}

func TestParseUpstream(t *testing.T) {
	host, base, err := ParseUpstream("Proxy.Ash-1.example.test=http://proxy.internal.example:9000")
	require.NoError(t, err)
	require.Equal(t, "proxy.ash-1.example.test", host)
	require.Equal(t, "http://proxy.internal.example:9000", base.String())
	host, base, err = ParseUpstream("http://proxy.internal.example:9000/")
	require.NoError(t, err)
	require.Empty(t, host)
	require.Equal(t, "http://proxy.internal.example:9000", base.String())
	for _, bad := range []string{"", "ftp://x", "http://x/toolbox", "http://u@x", "h:1=http://x", "http://x?q=1"} {
		_, _, err := ParseUpstream(bad)
		require.Error(t, err, bad)
	}
}
