// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/stretchr/testify/require"
)

var authTestRSA = sync.OnceValues(func() (*rsa.PrivateKey, error) { return rsa.GenerateKey(rand.Reader, 2048) })

type oauthRig struct {
	t               *testing.T
	a               *Authenticator
	clock           *authClock
	key             *rsa.PrivateKey
	authServer      *httptest.Server
	apiServer       *httptest.Server
	jwksCalls       atomic.Int32
	exchangeCalls   atomic.Int32
	projectCalls    atomic.Int32
	mintCalls       atomic.Int32
	probeCalls      atomic.Int32
	exchangeStatus  atomic.Int32
	projectStatus   atomic.Int32
	projectBody     atomic.Value
	probeRejects    atomic.Int32
	jwksStatus      atomic.Int32
	jwksKeyID       atomic.Value
	projectLifetime time.Duration
	// projectGate and sandboxGate, when set, hold those answers until closed.
	projectGate   chan struct{}
	sandboxGate   chan struct{}
	sandboxStatus atomic.Int32
}

func newOAuthRig(t *testing.T) *oauthRig {
	t.Helper()
	key, err := authTestRSA()
	require.NoError(t, err)
	r := &oauthRig{t: t, key: key, clock: newAuthClock(), projectLifetime: 5 * time.Minute}
	r.jwksKeyID.Store("key-one")
	r.authServer = httptest.NewServer(http.HandlerFunc(r.authHandler))
	t.Cleanup(r.authServer.Close)
	r.apiServer = httptest.NewServer(http.HandlerFunc(r.apiHandler))
	t.Cleanup(r.apiServer.Close)
	r.a, err = NewAuthenticator(AuthenticatorOptions{APIBase: r.apiServer.URL, OAuthIssuer: r.authServer.URL,
		OAuthClientID: "mcp-client", OAuthClientSecret: "fixture-secret", APIResource: r.apiServer.URL,
		MCPAudience: "https://mcp.example.test/mcp", Now: r.clock.now})
	require.NoError(t, err)
	return r
}

func (r *oauthRig) clientToken(changes map[string]any) string {
	claims := map[string]any{"iss": r.authServer.URL, "aud": "https://mcp.example.test/mcp",
		"sub": "user-one", "client_id": "client-one", "org_id": "org-one",
		"exp": r.clock.now().Add(time.Hour).Unix(), "iat": r.clock.now().Unix()}
	for name, value := range changes {
		claims[name] = value
	}
	return r.sign(claims, map[string]any{"alg": "RS256", "kid": "key-one"})
}

func (r *oauthRig) sign(claims, header map[string]any) string {
	r.t.Helper()
	h, err := json.Marshal(header)
	require.NoError(r.t, err)
	c, err := json.Marshal(claims)
	require.NoError(r.t, err)
	input := base64.RawURLEncoding.EncodeToString(h) + "." + base64.RawURLEncoding.EncodeToString(c)
	digest := sha256.Sum256([]byte(input))
	signature, err := rsa.SignPKCS1v15(rand.Reader, r.key, crypto.SHA256, digest[:])
	require.NoError(r.t, err)
	return input + "." + base64.RawURLEncoding.EncodeToString(signature)
}

func (r *oauthRig) authHandler(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if req.Header.Get("X-Daytona-Relay") != "" || req.Header.Get("X-Daytona-Client-IP") != "" {
		r.t.Error("relay headers reached authorization server")
	}
	switch req.URL.Path {
	case "/oauth2/jwks":
		r.jwksCalls.Add(1)
		if status := r.jwksStatus.Load(); status != 0 {
			w.WriteHeader(int(status))
			return
		}
		n := base64.RawURLEncoding.EncodeToString(r.key.N.Bytes())
		e := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(r.key.E)).Bytes())
		_, _ = fmt.Fprintf(w, `{"keys":[{"kty":"RSA","kid":%q,"alg":"RS256","use":"sig","n":%q,"e":%q}]}`, r.jwksKeyID.Load().(string), n, e)
	case "/oauth2/token":
		r.exchangeCalls.Add(1)
		if status := r.exchangeStatus.Load(); status != 0 {
			w.WriteHeader(int(status))
			_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
			return
		}
		if req.ParseForm() != nil || req.Form.Get("client_id") != "mcp-client" ||
			req.Form.Get("client_secret") != "fixture-secret" || req.Form.Get("grant_type") != exchangeGrant ||
			req.Form.Get("subject_token_type") != accessType || req.Form.Get("resource") != r.apiServer.URL {
			r.t.Error("invalid authorization exchange envelope")
			w.WriteHeader(400)
			return
		}
		parts := strings.Split(req.Form.Get("subject_token"), ".")
		raw, err := base64.RawURLEncoding.DecodeString(parts[1])
		var claims map[string]any
		if err != nil || json.Unmarshal(raw, &claims) != nil {
			r.t.Error("invalid subject token")
			w.WriteHeader(400)
			return
		}
		claims["aud"], claims["act"] = r.apiServer.URL, map[string]any{"sub": "mcp-client"}
		token := r.sign(claims, map[string]any{"alg": "RS256", "kid": r.jwksKeyID.Load().(string)})
		_, _ = fmt.Fprintf(w, `{"access_token":%q,"token_type":"bearer"}`, token)
	default:
		w.WriteHeader(404)
	}
}

func (r *oauthRig) apiHandler(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch req.URL.Path {
	case "/auth/token":
		count := r.projectCalls.Add(1)
		if r.projectGate != nil {
			<-r.projectGate
		}
		if status := r.projectStatus.Load(); status != 0 {
			w.WriteHeader(int(status))
			body := `{"code":"NOT_FOUND","message":"Project not found","source":"API"}`
			if custom, ok := r.projectBody.Load().(string); ok {
				// {authorization} repeats the request's own bearer.
				body = strings.ReplaceAll(custom, "{authorization}", req.Header.Get("Authorization"))
			}
			_, _ = io.WriteString(w, body)
			return
		}
		var body gen.ExchangeTokenRequest
		if json.NewDecoder(req.Body).Decode(&body) != nil || body.SubjectToken != strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ") ||
			body.GrantType != exchangeGrant || body.SubjectTokenType != accessType || body.Audience == nil || *body.Audience != "daytona:api" ||
			body.OrgId != nil || body.Resource != nil || body.Scope != nil {
			r.t.Error("invalid project exchange envelope")
			w.WriteHeader(400)
			return
		}
		project := testProject
		if body.ProjectId != nil {
			project = body.ProjectId.String()
		}
		expires := r.clock.now().Add(r.projectLifetime)
		token := r.sign(map[string]any{"aud": "daytona:api", "project_id": project, "org_id": testOrg,
			"exp": expires.Unix(), "jti": count}, map[string]any{"alg": "RS256", "kid": "api-key"})
		_, _ = fmt.Fprintf(w, `{"access_token":%q,"token_type":"Bearer","issued_token_type":%q,"expires_in":%d}`,
			token, accessType, int64(r.projectLifetime/time.Second))
	case "/sandboxes/s1":
		if r.sandboxGate != nil {
			<-r.sandboxGate
		}
		if status := r.sandboxStatus.Load(); status != 0 {
			w.WriteHeader(int(status))
			_, _ = fmt.Fprintf(w, `{"code":"FORBIDDEN","message":%q,"source":"API","trace_id":%q}`,
				"saw "+req.Header.Get("Authorization"), req.Header.Get("Authorization"))
			return
		}
		_, _ = io.WriteString(w, `{"id":"s1","class":"linux","status":"running","toolbox_proxy_url":"https://proxy.example.test"}`)
	case "/sandboxes/s1/access-token":
		var body struct {
			Operations []string `json:"operations"`
			Ports      []int    `json:"ports"`
			TTL        *int     `json:"ttl_seconds"`
		}
		if json.NewDecoder(req.Body).Decode(&body) != nil || strings.Join(body.Operations, ",") != "toolbox:exec,toolbox:fs" ||
			body.Ports == nil || len(body.Ports) != 0 || body.TTL != nil {
			r.t.Error("sandbox mint widened its grants")
			w.WriteHeader(400)
			return
		}
		_, _ = fmt.Fprintf(w, `{"access_token":"sandbox-%d","expires_at":%q}`,
			r.mintCalls.Add(1), time.Now().Add(time.Hour).Format(time.RFC3339))
	case "/probe":
		r.probeCalls.Add(1)
		if r.probeRejects.Add(-1) >= 0 {
			w.WriteHeader(401)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	default:
		w.WriteHeader(404)
	}
}
