// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestMCPServeHonorsQuietFlag(t *testing.T) {
	for _, quiet := range []bool{false, true} {
		t.Run(map[bool]string{false: "informational", true: "quiet"}[quiet], func(t *testing.T) {
			// Given: a local ephemeral listener with no hosted OAuth configuration.
			t.Setenv("DAYTONA_CONFIG_DIR", t.TempDir())
			for _, name := range []string{"DAYTONA_PROFILE", "DAYTONA_MCP_OAUTH_ISSUER",
				"DAYTONA_MCP_OAUTH_CLIENT_ID", "DAYTONA_MCP_OAUTH_CLIENT_SECRET",
				"DAYTONA_MCP_API_RESOURCE", "DAYTONA_MCP_RELAY_SECRET"} {
				t.Setenv(name, "")
			}
			var stdout, stderr bytes.Buffer
			root := NewRoot(&stdout, &stderr)
			args := []string{"--api-url", "https://api.example.test", "mcp", "serve", "--listen", "127.0.0.1:0",
				"--public-url", "http://127.0.0.1/mcp"}
			if quiet {
				args = append(args, "--quiet")
			}
			root.SetArgs(args)
			// The timeout only ends the server; no timing measurement decides the assertion.
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			// When.
			err := root.ExecuteContext(ctx)
			// Then: normal startup is observable, but quiet startup emits no info log.
			require.NoError(t, err)
			if quiet {
				require.Empty(t, stderr.String())
			} else {
				decoder := json.NewDecoder(&stderr)
				entries := 0
				for decoder.More() {
					var entry struct {
						Level string `json:"level"`
					}
					require.NoError(t, decoder.Decode(&entry))
					require.Equal(t, "INFO", entry.Level)
					entries++
				}
				require.NotZero(t, entries)
			}
		})
	}
}
