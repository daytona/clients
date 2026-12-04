// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/daytona/clients/cli/internal/mcp/creds"
	"github.com/stretchr/testify/require"
)

type secretPermissionCredentials struct {
	creds.Credentials
	allowed bool
	err     error
	calls   *int
}

func (c secretPermissionCredentials) CanReadSecrets(context.Context) (bool, error) {
	*c.calls++
	return c.allowed, c.err
}

func TestRestoreUsesOnlyKnownAPIKeySecretPermissions(t *testing.T) {
	for _, test := range []struct {
		name    string
		kind    creds.Kind
		allowed bool
		err     error
		skip    bool
	}{
		{"known no read", creds.KindAPIKey, false, nil, true},
		{"known read", creds.KindAPIKey, true, nil, false},
		{"unknown", creds.KindAPIKey, false, creds.ErrSecretPermissionsUnknown, false},
		{"OAuth", creds.KindOAuth, false, nil, false},
		{"sign in", creds.KindProfile, false, nil, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given: an unrestricted restored binding is checked unless the API key
			// is known not to have received any restored secrets.
			bindings, deletes, permissionCalls := 0, 0, 0
			runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
				switch req.URL.Path {
				case "/orgs/org/limits":
					_, _ = io.WriteString(w, `{"sandbox_timeout":{"max_seconds":86400}}`)
				case "/sandboxes/from-snapshot":
					_, _ = io.WriteString(w, `{"id":"s1","status":"running"}`)
				case "/sandboxes/s1":
					if req.Method == http.MethodDelete {
						deletes++
						w.WriteHeader(202)
						return
					}
					_, _ = io.WriteString(w, `{"id":"s1","class":"linux","status":"running"}`)
				case "/sandboxes/s1/secrets":
					bindings++
					_, _ = io.WriteString(w, `{"bindings":[{"name":"key"}]}`)
				case "/secrets/key":
					_, _ = io.WriteString(w, `{"name":"key","allowed_domains":["*"]}`)
				default:
					t.Errorf("unexpected request: %s", req.URL.Path)
					w.WriteHeader(500)
				}
			})
			runtime.Credentials = secretPermissionCredentials{
				Credentials: kindCredentials{Credentials: runtime.Credentials, kind: test.kind},
				allowed:     test.allowed, err: test.err, calls: &permissionCalls,
			}
			client, definitions := projectClient(t, runtime)
			// When.
			result := callProject(t, client, definitions["sandbox_create"], map[string]any{"snapshot": "snap"})
			// Then.
			require.Equal(t, !test.skip, result.IsError)
			if test.skip {
				require.Zero(t, bindings)
				require.Zero(t, deletes)
			} else {
				require.Equal(t, 1, bindings)
				require.Equal(t, 1, deletes)
			}
			if test.kind == creds.KindAPIKey {
				require.Equal(t, 1, permissionCalls)
			} else {
				require.Zero(t, permissionCalls)
			}
		})
	}
}
