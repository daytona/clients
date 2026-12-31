// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

/*
identityProvider is a fixture authorization server. Its authorize endpoint approves at once:
it redirects the browser back to the redirect URI with userCode and the state. Its token
endpoint checks the PKCE verifier against the challenge it was sent and answers with an
access token named after the code, so a test can tell whose code was exchanged.
*/
type identityProvider struct {
	server    *httptest.Server
	userCode  string
	mu        sync.Mutex
	challenge string
	// onToken runs when the code is exchanged, before the token endpoint answers.
	onToken func()
}

func newIdentityProvider(t *testing.T) *identityProvider {
	t.Helper()

	idp := &identityProvider{userCode: "user-code"}
	mux := http.NewServeMux()
	mux.HandleFunc("/authorize", func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		idp.mu.Lock()
		idp.challenge = query.Get("code_challenge")
		idp.mu.Unlock()
		back := url.Values{"code": {idp.userCode}, "state": {query.Get("state")}}
		http.Redirect(w, r, query.Get("redirect_uri")+"?"+back.Encode(), http.StatusFound)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		idp.mu.Lock()
		challenge, onToken := idp.challenge, idp.onToken
		idp.mu.Unlock()
		if onToken != nil {
			onToken()
		}
		if base64.RawURLEncoding.EncodeToString(sum[:]) != challenge {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "token-for-" + r.PostForm.Get("code"),
			"token_type":   "Bearer",
			"expires_in":   3600,
		})
	})
	idp.server = httptest.NewServer(mux)
	t.Cleanup(idp.server.Close)

	return idp
}

// loginCallbackPort makes a port that is free on both loopback addresses the login's
// callback port.
func loginCallbackPort(t *testing.T) string {
	t.Helper()

	for range 20 {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
		ipv6, err := net.Listen("tcp", net.JoinHostPort("::1", port))
		freeOnIPv6 := err == nil || !strings.Contains(err.Error(), "address already in use")
		if err == nil {
			_ = ipv6.Close()
		}
		_ = listener.Close()
		if freeOnIPv6 {
			t.Setenv("DAYTONA_AUTH0_CALLBACK_PORT", port)
			return port
		}
	}

	t.Fatal("found no port free on both loopback addresses")
	return ""
}

func (idp *identityProvider) oauth2Config(port string) oauth2.Config {
	return oauth2.Config{
		ClientID:    "client",
		RedirectURL: "http://localhost:" + port + "/callback",
		Endpoint: oauth2.Endpoint{
			AuthURL:   idp.server.URL + "/authorize",
			TokenURL:  idp.server.URL + "/token",
			AuthStyle: oauth2.AuthStyleInParams,
		},
	}
}

// userBrowser follows every redirect with its own cookies, as the user's browser does
// when it opens the URL the CLI handed to the opener.
func userBrowser(t *testing.T, opened string) {
	t.Helper()

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Error(err)
		return
	}
	browser := &http.Client{Jar: jar, Timeout: 5 * time.Second}
	response, err := browser.Get(opened)
	if err != nil {
		t.Errorf("browser: %v", err)
		return
	}
	_ = response.Body.Close()
}

// waitForPort waits until something accepts connections on localhost:port.
func waitForPort(port string) {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if conn, err := net.DialTimeout("tcp", net.JoinHostPort("localhost", port), 100*time.Millisecond); err == nil {
			_ = conn.Close()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// runAuthorize runs the browser login with opener as the OS opener.
func runAuthorize(t *testing.T, oauth2Config oauth2.Config, opener func(string) error) (*oauth2.Token, error) {
	t.Helper()

	previous := openBrowser
	openBrowser = opener
	t.Cleanup(func() { openBrowser = previous })

	type outcome struct {
		token *oauth2.Token
		err   error
	}
	done := make(chan outcome, 1)
	go func() {
		token, err := authorize(context.Background(), oauth2Config)
		done <- outcome{token, err}
	}()

	select {
	case result := <-done:
		return result.token, result.err
	case <-time.After(10 * time.Second):
		t.Fatal("the login did not end")
		return nil, nil
	}
}

func TestAuthorizeOpensALocalSignInLinkThatCompletesTheLogin(t *testing.T) {
	// Given an identity provider that approves the login at once.
	idp := newIdentityProvider(t)
	port := loginCallbackPort(t)

	// When the CLI opens the browser and the browser follows the login through.
	var opened string
	token, err := runAuthorize(t, idp.oauth2Config(port), func(u string) error {
		opened = u
		go userBrowser(t, u)
		return nil
	})

	// Then the opener got a local link without the authorization parameters, and the
	// login exchanged the code the browser was given.
	if err != nil {
		t.Fatal(err)
	}
	if token.AccessToken != "token-for-user-code" {
		t.Errorf("access token = %q, want the user's", token.AccessToken)
	}
	if !strings.HasPrefix(opened, "http://localhost:"+port+"/start/") {
		t.Errorf("opened %q, want the local sign-in link", opened)
	}
	for _, leaked := range []string{"state", "code_challenge", idp.server.URL} {
		if strings.Contains(opened, leaked) {
			t.Errorf("opened URL %q contains %q", opened, leaked)
		}
	}
}

func TestAuthorizeIgnoresACallbackBuiltFromTheOpenedURL(t *testing.T) {
	// Given an identity provider that approves the login at once.
	idp := newIdentityProvider(t)
	port := loginCallbackPort(t)

	// When, before the user's browser, a client that read the opened URL (as any local
	// process can read the opener's command line) sends a callback with everything that
	// URL carries and a code of its own.
	var otherStatus atomic.Int32
	token, err := runAuthorize(t, idp.oauth2Config(port), func(u string) error {
		go func() {
			waitForPort(port)
			opened, err := url.Parse(u)
			if err != nil {
				t.Error(err)
				return
			}
			// The other client signs in to its own account with the challenge the URL
			// carries, if any.
			if challenge := opened.Query().Get("code_challenge"); challenge != "" {
				idp.mu.Lock()
				idp.challenge = challenge
				idp.mu.Unlock()
			}
			back := url.Values{"code": {"other-account-code"}, "state": {opened.Query().Get("state")}}
			response, err := http.Get("http://localhost:" + port + "/callback?" + back.Encode())
			if err == nil {
				otherStatus.Store(int32(response.StatusCode))
				_ = response.Body.Close()
			}
			userBrowser(t, u)
		}()
		return nil
	})

	// Then that callback is refused, and the login completes with the user's code.
	if err != nil {
		t.Fatal(err)
	}
	if token.AccessToken != "token-for-user-code" {
		t.Errorf("access token = %q, want the user's", token.AccessToken)
	}
	if status := otherStatus.Load(); status != http.StatusBadRequest {
		t.Errorf("the other client's callback got %d, want %d", status, http.StatusBadRequest)
	}
}

func TestAuthorizeFailsWhenASecondBrowserOpensTheLinkDuringTheExchange(t *testing.T) {
	// Given the user's browser completes the sign-in.
	idp := newIdentityProvider(t)
	port := loginCallbackPort(t)
	var opened atomic.Value
	var secondStatus atomic.Int32
	idp.onToken = func() {
		// When another browser opens the sign-in link while the code is exchanged.
		response, err := http.Get(opened.Load().(string))
		if err == nil {
			secondStatus.Store(int32(response.StatusCode))
			_ = response.Body.Close()
		}
	}

	token, err := runAuthorize(t, idp.oauth2Config(port), func(u string) error {
		opened.Store(u)
		go userBrowser(t, u)
		return nil
	})

	// Then that browser is told, and the login ends without a token.
	if status := secondStatus.Load(); status != http.StatusConflict {
		t.Errorf("the second browser got %d, want %d", status, http.StatusConflict)
	}
	if err == nil || !strings.Contains(err.Error(), "another browser") || token != nil {
		t.Fatalf("login = %v, %v; want an error about another browser and no token", token, err)
	}
}
