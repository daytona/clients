// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/daytona/clients/cli/internal/api"
	"github.com/stretchr/testify/require"
)

func TestRedactionTracksOAuthBearerAndBothReadAttempts(t *testing.T) {
	// Given: a verified OAuth bearer with a cached project credential.
	rig := newOAuthRig(t)
	bearer := rig.clientToken(nil)
	provider, _, err := rig.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: bearer})
	require.NoError(t, err)
	initial, err := provider.API(t.Context())
	require.NoError(t, err)
	ctx := WithTokenRedaction(t.Context(), "")
	rig.probeRejects.Store(1)
	// When: a read refreshes the rejected project token.
	err = Do(ctx, provider, func(client *api.Client) error {
		return client.Do(ctx, http.MethodGet, "/probe", nil, nil, nil)
	})
	require.NoError(t, err)
	fresh, err := provider.API(t.Context())
	require.NoError(t, err)
	// Then: all credentials the request used are scrubbed, not just the last.
	require.NotEqual(t, initial.Credential, fresh.Credential)
	require.EqualValues(t, 2, rig.probeCalls.Load())
	require.Equal(t, "[redacted]|[redacted]|[redacted]",
		RedactTokens(ctx, strings.Join([]string{bearer, initial.Credential, fresh.Credential}, "|")))
}

func TestRedactionIsRequestLocal(t *testing.T) {
	// Given: two independent requests using different credentials.
	first := WithTokenRedaction(t.Context(), "first-credential")
	second := WithTokenRedaction(t.Context(), "second-credential")
	// When.
	text := RedactTokens(first, "first-credential second-credential")
	// Then: one request cannot redact another's unrelated content.
	require.Equal(t, "[redacted] second-credential", text)
	require.Equal(t, "first-credential [redacted]", RedactTokens(second, "first-credential second-credential"))
}

func TestRedactionIncludesProfileRefreshCredential(t *testing.T) {
	// Given: a signed-in profile read is rejected once.
	ctx := WithTokenRedaction(t.Context(), "")
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("Authorization") == "Bearer original-credential" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()
	a := profileApp(t, upstream.URL)
	a.CredentialSource = "profile-oidc"
	a.Profile.OrgID = "org"
	a.Profile.ProjectByOrg = map[string]string{"org": "00000000-0000-0000-0000-000000000001"}
	a.WorkloadCredentialFn = func(context.Context, string, string) (string, error) { return "renewed-credential", nil }
	a.PlatformTokenFn = func(_ context.Context, _, rejected string) (string, bool, error) {
		if rejected != "" {
			return "renewed-credential", true, nil
		}
		return "original-credential", true, nil
	}
	profile := NewProfile(a)
	// When.
	err := Do(ctx, profile, func(client *api.Client) error {
		return client.Do(ctx, http.MethodGet, "/probe", nil, nil, nil)
	})
	// Then.
	require.NoError(t, err)
	require.Equal(t, 2, calls)
	require.Equal(t, "[redacted] [redacted]", RedactTokens(ctx, "original-credential renewed-credential"))
}

func TestRedactionIncludesTheProfileCredentialWhenSandboxAccessIsCached(t *testing.T) {
	// Given: one request has minted access to a sandbox with a static key.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sandboxes/s1":
			_, _ = w.Write([]byte(`{"id":"s1","class":"linux","status":"running","toolbox_proxy_url":"https://proxy.example.test"}`))
		case "/sandboxes/s1/access-token":
			_, _ = fmt.Fprintf(w, `{"access_token":"sandbox-credential","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()
	profile := NewProfile(profileApp(t, upstream.URL))
	_, err := profile.Sandbox(WithTokenRedaction(t.Context(), ""), "s1")
	require.NoError(t, err)
	// When: a later request is served from the cached access, with no API
	// request.
	ctx := WithTokenRedaction(t.Context(), "")
	_, err = profile.Sandbox(ctx, "s1")
	// Then: a file holding the key is still scrubbed from its result.
	require.NoError(t, err)
	require.Equal(t, "key=[redacted]", RedactTokens(ctx, "key=static-key"))
}

func TestRedactionMatchesJSONEscapedCredentials(t *testing.T) {
	// Given: a credential holding characters a JSON string escapes, and
	// structured output that carries it.
	token := `tok"en\<a&b>/c`
	ctx := WithTokenRedaction(t.Context(), token)
	marshaled, err := json.Marshal(map[string]string{"echo": token})
	require.NoError(t, err)
	var plain strings.Builder
	encoder := json.NewEncoder(&plain)
	encoder.SetEscapeHTML(false)
	require.NoError(t, encoder.Encode(map[string]string{"echo": token}))
	for name, text := range map[string]string{
		"raw":            "before " + token + " after",
		"go json":        string(marshaled),
		"no html escape": plain.String(),
		"escaped slash":  strings.ReplaceAll(string(marshaled), "/", `\/`),
	} {
		t.Run(name, func(t *testing.T) {
			// When
			redacted := RedactTokens(ctx, text)
			// Then: no form of the credential is left.
			require.Contains(t, redacted, "[redacted]")
			for _, form := range tokenForms(token) {
				require.NotContains(t, redacted, form)
			}
		})
	}
}
