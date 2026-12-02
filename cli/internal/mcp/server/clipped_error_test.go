// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/daytona/clients/cli/internal/app"
	"github.com/daytona/clients/cli/internal/mcp/creds"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestProjectToolErrorNeverShowsPartOfAnEchoedCredential(t *testing.T) {
	key := "dtn_" + strings.Repeat("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789", 2)
	for name, tc := range map[string]struct {
		padding  string
		redacted bool
	}{
		"echo across the clip": {strings.Repeat("x", 9970), false},
		"echo after prose":     {strings.Repeat("y ", 4985), false},
		"echo within budget":   {"upstream failed for ", true},
	} {
		t.Run(name, func(t *testing.T) {
			// Given: the API's failure echoes the caller's key.
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusInternalServerError)
				if err := json.NewEncoder(w).Encode(map[string]string{
					"source": "DAYTONA_API", "code": "INTERNAL", "message": tc.padding + key,
				}); err != nil {
					t.Error(err)
				}
			}))
			defer upstream.Close()
			dir := t.TempDir()
			loaded, err := app.Load(app.Globals{APIURL: upstream.URL, APIKey: key, APIKeySet: true}, io.Discard, io.Discard,
				func(name string) string {
					if name == "DAYTONA_CONFIG_DIR" {
						return dir
					}
					return ""
				})
			require.NoError(t, err)
			releases := &ResultReleases{}
			defer releases.Close()
			client := modeClient(t, New(Options{Credentials: creds.NewProfile(loaded), Transport: Stdio, Results: releases}))
			// When
			result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "sandbox_list", Arguments: map[string]string{}})
			// Then: the key is redacted whole, or dropped whole by the clip;
			// no part of it reaches the model.
			require.NoError(t, err)
			require.True(t, result.IsError)
			content, ok := result.Content[0].(*mcp.TextContent)
			require.True(t, ok)
			require.NotContains(t, content.Text, key[:2], content.Text)
			require.Equal(t, tc.redacted, strings.Contains(content.Text, "[redacted]"), content.Text)
		})
	}
}
