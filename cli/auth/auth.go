// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package auth

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/daytona/clients/cli/config"
	"github.com/daytona/clients/cli/internal"
	"golang.org/x/oauth2"
)

//go:embed auth_success.html
var successHTML []byte

// callbackResult is how a login callback ended: an authorization code, or the reason there is none.
type callbackResult struct {
	code string
	err  error
}

/*
StartCallbackServer waits for the identity provider to redirect the browser back to the
registered redirect URI and returns the authorization code it carries.

The receiver listens on the loopback interface only, on both 127.0.0.1 and ::1, because
the redirect URI names localhost and some hosts resolve that to ::1 first. A request whose
state does not match expectedState cannot be told apart from a stray one, so it is refused
and the receiver keeps waiting. The first request with the expected state ends the login,
with its code or with the provider's error; later requests cannot change that outcome.
*/
func StartCallbackServer(expectedState string) (string, error) {
	port := config.GetAuth0CallbackPort()

	listeners, err := listenLoopback(port)
	if err != nil {
		return "", fmt.Errorf("failed to listen for the login callback on port %s: %w", port, err)
	}

	results := make(chan callbackResult, 1)
	deliver := func(result callbackResult) {
		// The first result is kept; any later one is dropped.
		select {
		case results <- result:
		default:
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if query.Get("state") != expectedState {
			http.Error(w, "State invalid", http.StatusBadRequest)
			return
		}

		// An identity provider that refuses the login (e.g. an Auth0 post-login deny)
		// redirects back with an error and no code; show its reason instead of "no code".
		if providerError := query.Get("error"); providerError != "" {
			description := query.Get("error_description")
			http.Error(w, description, http.StatusUnauthorized)
			deliver(callbackResult{err: fmt.Errorf("%s: %s", providerError, description)})
			return
		}

		code := query.Get("code")
		if code == "" {
			http.Error(w, "No code", http.StatusBadRequest)
			deliver(callbackResult{err: errors.New("no code in callback")})
			return
		}

		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write(successHTML)
		deliver(callbackResult{code: code})
	})

	server := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	for _, listener := range listeners {
		go func() {
			if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
				deliver(callbackResult{err: fmt.Errorf("login callback server failed: %w", err)})
			}
		}()
	}

	result := <-results

	// Shutdown lets in-flight responses, such as the success page, reach the browser, and
	// releases the port so a retried login can bind it again.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := server.Shutdown(ctx); err != nil {
		_ = server.Close()
	}

	if result.err != nil {
		return "", result.err
	}
	return result.code, nil
}

/*
listenLoopback listens on port on the IPv4 and the IPv6 loopback address. The IPv6
listener is skipped only on a host without IPv6 loopback; when the port is taken on
either address, the login fails rather than leaving the browser to reach another process.
*/
func listenLoopback(port string) ([]net.Listener, error) {
	ipv4, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", port))
	if err != nil {
		return nil, err
	}

	ipv6, err := net.Listen("tcp", net.JoinHostPort("::1", port))
	if err != nil {
		if !ipv6LoopbackAvailable() {
			return []net.Listener{ipv4}, nil
		}
		_ = ipv4.Close()
		return nil, err
	}

	return []net.Listener{ipv4, ipv6}, nil
}

func ipv6LoopbackAvailable() bool {
	listener, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		return false
	}
	_ = listener.Close()
	return true
}

func GenerateRandomState() (string, error) {
	b := make([]byte, 32)
	_, err := rand.Read(b)
	if err != nil {
		return "", err
	}

	return base64.URLEncoding.EncodeToString(b), nil
}

// callbackURL is the redirect URI registered with both identity providers.
func callbackURL() string {
	return fmt.Sprintf("http://localhost:%s/callback", config.GetAuth0CallbackPort())
}

// Auth0Config is the Auth0 public client, built in at release time. Public clients send
// client_id in the token-request body; forcing it keeps oauth2 from probing Basic auth
// first and burning the single-use code or the rotating refresh token on a failed retry.
func Auth0Config(ctx context.Context) (oauth2.Config, *oidc.Provider, error) {
	provider, err := oidc.NewProvider(ctx, config.GetAuth0Domain())
	if err != nil {
		return oauth2.Config{}, nil, fmt.Errorf("failed to initialize OIDC provider: %w", err)
	}

	endpoint := provider.Endpoint()
	endpoint.AuthStyle = oauth2.AuthStyleInParams

	return oauth2.Config{
		ClientID:    config.GetAuth0ClientId(),
		RedirectURL: callbackURL(),
		Endpoint:    endpoint,
		Scopes:      []string{oidc.ScopeOpenID, oidc.ScopeOfflineAccess, "profile"},
	}, provider, nil
}

/*
WorkOSConfig is the WorkOS AuthKit User Management surface, the one the Daytona
dashboard logs in through. The API accepts a WorkOS token only when its client_id
equals the advertised client id and its iss equals the advertised issuer exactly,
and WorkOS derives iss from the host that served /user_management/authenticate,
so both endpoints live on the issuer's host.
*/
func WorkOSConfig(client config.WorkOSClient) (oauth2.Config, error) {
	issuer, err := url.Parse(client.Issuer)
	if err != nil || issuer.Scheme == "" || issuer.Host == "" {
		return oauth2.Config{}, fmt.Errorf("invalid WorkOS issuer %q", client.Issuer)
	}

	// The user's credentials and refresh token travel to this host, so only a local
	// development issuer may skip TLS.
	plainLocal := issuer.Scheme == "http" && isLoopback(issuer.Hostname())
	if issuer.Scheme != "https" && !plainLocal {
		return oauth2.Config{}, fmt.Errorf("WorkOS issuer %q must use https", client.Issuer)
	}

	host := issuer.Scheme + "://" + issuer.Host

	return oauth2.Config{
		ClientID:    client.ClientId,
		RedirectURL: callbackURL(),
		Endpoint: oauth2.Endpoint{
			AuthURL:   host + "/user_management/authorize",
			TokenURL:  host + "/user_management/authenticate",
			AuthStyle: oauth2.AuthStyleInParams,
		},
	}, nil
}

func isLoopback(hostname string) bool {
	if hostname == "localhost" {
		return true
	}

	ip := net.ParseIP(hostname)

	return ip != nil && ip.IsLoopback()
}

// NewToken converts an OAuth token into the stored form. WorkOS answers without
// expires_in, so the expiry falls back to the access token's own exp claim.
func NewToken(token *oauth2.Token, workos *config.WorkOSClient) (*config.Token, error) {
	expiresAt := token.Expiry
	if expiresAt.IsZero() {
		var err error
		expiresAt, err = accessTokenExpiry(token.AccessToken)
		if err != nil {
			return nil, err
		}
	}

	return &config.Token{
		AccessToken:  token.AccessToken,
		RefreshToken: token.RefreshToken,
		ExpiresAt:    expiresAt,
		WorkOS:       workos,
	}, nil
}

// accessTokenExpiry reads exp from a JWT without verifying it. It only schedules the
// next refresh; the API verifies the token.
func accessTokenExpiry(accessToken string) (time.Time, error) {
	parts := strings.Split(accessToken, ".")
	if len(parts) != 3 {
		return time.Time{}, errors.New("access token is not a JWT")
	}

	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}, fmt.Errorf("decoding access token: %w", err)
	}

	var claims struct {
		Exp int64 `json:"exp"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return time.Time{}, fmt.Errorf("decoding access token: %w", err)
	}
	if claims.Exp == 0 {
		return time.Time{}, errors.New("access token has no exp claim")
	}

	return time.Unix(claims.Exp, 0), nil
}

// refreshError tells a dead session apart from a transient failure. Only an
// invalid_grant (RFC 6749 §5.2: revoked, expired, or already-rotated refresh token)
// means the user has to log in again; a timeout or a 5xx from the provider does
// not, and telling the user to re-login for those would discard a working session.
func refreshError(err error) error {
	var retrieveErr *oauth2.RetrieveError
	if errors.As(err, &retrieveErr) && retrieveErr.ErrorCode == "invalid_grant" {
		return fmt.Errorf("use '%s login' to reauthenticate: %w", internal.BinaryName, err)
	}

	return fmt.Errorf("failed to refresh the access token, please retry: %w", err)
}

/*
rotatedByAnotherProcess reports whether the stored refresh token changed since
spentRefreshToken was read. Daytona processes share the config file, and WorkOS
rotates refresh tokens: when another one (e.g. the MCP server) refreshed first,
ours is already spent and fails with invalid_grant, while the token it stored is
valid and can be used as is.
*/
func rotatedByAnotherProcess(spentRefreshToken string) bool {
	c, err := config.GetConfig()
	if err != nil {
		return false
	}

	activeProfile, err := c.GetActiveProfile()
	if err != nil || activeProfile.Api.Token == nil {
		return false
	}

	return activeProfile.Api.Token.RefreshToken != spentRefreshToken
}

func RefreshTokenIfNeeded(ctx context.Context) error {
	c, err := config.GetConfig()
	if err != nil {
		return err
	}

	activeProfile, err := c.GetActiveProfile()
	if err != nil {
		return err
	}

	if activeProfile.Api.Key != nil {
		return nil
	}

	storedToken := activeProfile.Api.Token
	if storedToken == nil {
		return fmt.Errorf("no valid token found, use '%s login' to reauthenticate", internal.BinaryName)
	}

	// Check if token is about to expire (within 5 minutes)
	if time.Until(storedToken.ExpiresAt) > 5*time.Minute {
		return nil
	}

	var oauth2Config oauth2.Config
	if storedToken.WorkOS != nil {
		oauth2Config, err = WorkOSConfig(*storedToken.WorkOS)
	} else {
		oauth2Config, _, err = Auth0Config(ctx)
	}
	if err != nil {
		return err
	}

	// WorkOS rotates refresh tokens, so the returned one replaces the stored one.
	newToken, err := oauth2Config.TokenSource(ctx, &oauth2.Token{RefreshToken: storedToken.RefreshToken}).Token()
	if err != nil {
		if rotatedByAnotherProcess(storedToken.RefreshToken) {
			return nil
		}

		return refreshError(err)
	}

	activeProfile.Api.Token, err = NewToken(newToken, storedToken.WorkOS)
	if err != nil {
		return err
	}

	return c.EditProfile(activeProfile)
}
