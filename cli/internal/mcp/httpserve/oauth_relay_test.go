// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHTTPOAuthExchangesAndRelaysWithoutPassingThroughBearer(t *testing.T) {
	// Given: real signed OAuth tokens and a relay-verifying API peer.
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	now := time.Now().Truncate(time.Second)
	sign := func(claims map[string]any) string {
		header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","kid":"key"}`))
		body, err := json.Marshal(claims)
		require.NoError(t, err)
		input := header + "." + base64.RawURLEncoding.EncodeToString(body)
		digest := sha256.Sum256([]byte(input))
		signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
		require.NoError(t, err)
		return input + "." + base64.RawURLEncoding.EncodeToString(signature)
	}
	var calls atomic.Int32
	project := sign(map[string]any{"aud": "daytona:api", "project_id": "11111111-1111-4111-8111-111111111111",
		"org_id": "22222222-2222-4222-8222-222222222222", "exp": now.Add(time.Hour).Unix()})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		assert.Empty(t, req.Header.Get("X-Daytona-Client-IP"))
		hash := sha256.Sum256([]byte(req.Header.Get("Authorization")))
		mac := hmac.New(sha256.New, make([]byte, 32))
		_, _ = fmt.Fprintf(mac, "v1\n%d\n%s\n%s\n\n%x", now.Unix(), req.Method, req.RequestURI, hash)
		assert.Equal(t, fmt.Sprintf("v1;t=%d;mac=%s", now.Unix(), hex.EncodeToString(mac.Sum(nil))), req.Header.Get("X-Daytona-Relay"))
		w.Header().Set("Content-Type", "application/json")
		switch req.URL.Path {
		case "/auth/token":
			_, _ = fmt.Fprintf(w, `{"access_token":%q,"token_type":"Bearer","issued_token_type":"urn:ietf:params:oauth:token-type:access_token","expires_in":3600}`, project)
		case "/sandboxes/search":
			assert.Equal(t, "Bearer "+project, req.Header.Get("Authorization"))
			_, _ = fmt.Fprint(w, `{"sandboxes":[],"total":0,"total_relation":"eq"}`)
		default:
			t.Errorf("unexpected API request: %s", req.URL.Path)
		}
	}))
	defer upstream.Close()
	var issuer, inbound string
	auth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		assert.Empty(t, req.Header.Get("X-Daytona-Relay"))
		assert.Empty(t, req.Header.Get("X-Daytona-Client-IP"))
		w.Header().Set("Content-Type", "application/json")
		switch req.URL.Path {
		case "/oauth2/jwks":
			n := base64.RawURLEncoding.EncodeToString(key.N.Bytes())
			e := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes())
			_, _ = fmt.Fprintf(w, `{"keys":[{"kty":"RSA","kid":"key","n":%q,"e":%q}]}`, n, e)
		case "/oauth2/token":
			assert.NoError(t, req.ParseForm())
			assert.Equal(t, inbound, req.Form.Get("subject_token"))
			exchanged := sign(map[string]any{"iss": issuer, "aud": upstream.URL, "sub": "user", "client_id": "client",
				"org_id": "org", "exp": now.Add(time.Hour).Unix(), "iat": now.Add(time.Second).Unix(), "act": map[string]string{"sub": "mcp"}})
			_, _ = fmt.Fprintf(w, `{"access_token":%q,"token_type":"Bearer"}`, exchanged)
		default:
			t.Errorf("unexpected issuer request: %s", req.URL.Path)
		}
	}))
	defer auth.Close()
	issuer = auth.URL
	inbound = sign(map[string]any{"iss": issuer, "aud": "https://mcp.example/mcp", "sub": "user", "client_id": "client",
		"org_id": "org", "exp": now.Add(time.Hour).Unix(), "iat": now.Add(time.Second).Unix()})
	config := testConfig(upstream.URL)
	config.Now = func() time.Time { return now }
	config.RelaySecret = strings.Repeat("00", 32)
	config.OAuth = OAuthConfig{Issuer: issuer, ClientID: "mcp", ClientSecret: "fixture", APIResource: upstream.URL}
	handler, err := New(t.Context(), config)
	require.NoError(t, err)
	defer handler.Close()
	request := toolRequest("https://mcp.example/mcp", "sandbox_list", `{}`)
	request.Header.Set("Authorization", "Bearer "+inbound)
	recorder := httptest.NewRecorder()
	// When: the HTTP tool uses inbound and exchanged tokens with minor clock skew.
	handler.ServeHTTP(recorder, request)
	// Then: the tool executes through the signed API path, without caller/bearer passthrough.
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.NotContains(t, recorder.Body.String(), `"isError":true`)
	require.Equal(t, int32(2), calls.Load())
}
