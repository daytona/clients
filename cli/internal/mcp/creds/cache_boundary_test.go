// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/daytona/clients/cli/internal/app"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
	"github.com/stretchr/testify/require"
)

func TestProfileMissingProjectDoesNotWriteProtocolOutput(t *testing.T) {
	// Given: a sign-in with no project and no interactive picker.
	a := profileApp(t, "https://api.example.test")
	var stdout bytes.Buffer
	a.Stdout = &stdout
	a.CredentialSource = "profile-oidc"
	a.WorkloadCredentialFn = func(context.Context, string, string) (string, error) { return "project", nil }
	profile := NewProfile(a)

	// When.
	_, err := profile.API(t.Context())

	// Then: configuration is reported as an error instead of corrupting stdio.
	require.Error(t, err)
	var usage *cerr.Error
	require.ErrorAs(t, err, &usage)
	require.Equal(t, cerr.ExitUsage, usage.Code)
	require.Contains(t, usage.Hint, "--project")
	require.Empty(t, stdout.String())
}

func TestProfileRefusesMismatchedStaticKeyProject(t *testing.T) {
	// Given: --project names a project different from the key's binding.
	directory := t.TempDir()
	a, err := app.Load(app.Globals{APIURL: "https://api.example.test", APIKey: "static-key", APIKeySet: true, Project: "other"},
		io.Discard, io.Discard, func(key string) string {
			if key == "DAYTONA_CONFIG_DIR" {
				return directory
			}
			return ""
		})
	require.NoError(t, err)
	a.StaticKeyProjectFn = func(context.Context) (app.StaticKeyProject, bool, error) {
		return app.StaticKeyProject{ID: "bound", Name: "bound", OrgID: "org"}, true, nil
	}

	// When.
	_, err = NewProfile(a).API(t.Context())

	// Then: the caller cannot mistake which project receives the operation.
	require.Error(t, err)
	require.Contains(t, err.Error(), "--project")
}

func TestProfileBoundsAPIResponseBodies(t *testing.T) {
	// Given: a response which would otherwise grow the JSON decoder without bound.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"value":"`)
		chunk := strings.Repeat("x", 64<<10)
		for range 160 {
			if _, err := io.WriteString(w, chunk); err != nil {
				return
			}
		}
		_, _ = io.WriteString(w, `"}`)
	}))
	defer server.Close()
	profile := NewProfile(profileApp(t, server.URL))
	client, err := profile.API(t.Context())
	require.NoError(t, err)
	var body struct {
		Value string `json:"value"`
	}

	// When.
	err = client.Do(t.Context(), http.MethodGet, "/resource", nil, nil, &body)

	// Then: the configured API bound is an error rather than a truncated success.
	require.ErrorIs(t, err, sandboxtools.ErrBodyLimit)
}
