// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMCPGuidanceRunsWhenConfigurationCannotLoad(t *testing.T) {
	for _, name := range []string{"init", "config"} {
		for _, state := range []string{"missing", "malformed", "unavailable"} {
			t.Run(name+"/"+state, func(t *testing.T) {
				// Given.
				dir := t.TempDir()
				switch state {
				case "missing":
				case "malformed":
					require.NoError(t, os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("profiles: ["), 0o600))
				case "unavailable":
					dir = filepath.Join(dir, "not-a-directory")
					require.NoError(t, os.WriteFile(dir, []byte("fixture"), 0o600))
				}
				t.Setenv("DAYTONA_CONFIG_DIR", dir)
				root := NewRoot(&bytes.Buffer{}, &bytes.Buffer{})
				root.SetArgs([]string{"mcp", name})
				// When.
				err := root.ExecuteContext(t.Context())
				// Then: guidance, not the configuration loading error, is returned.
				require.ErrorContains(t, err, "https://mcp.daytona.com/mcp")
			})
		}
	}
}

func TestMCPServeRejectsBlankListenBeforeConfiguration(t *testing.T) {
	for _, listen := range []string{"", " ", "\t"} {
		t.Run(listen, func(t *testing.T) {
			// Given: an unusable configuration path must not mask the flag error.
			dir := filepath.Join(t.TempDir(), "not-a-directory")
			require.NoError(t, os.WriteFile(dir, []byte("fixture"), 0o600))
			t.Setenv("DAYTONA_CONFIG_DIR", dir)
			root := NewRoot(&bytes.Buffer{}, &bytes.Buffer{})
			root.SetArgs([]string{"mcp", "serve", "--listen=" + listen})
			// When.
			err := root.ExecuteContext(t.Context())
			// Then.
			require.ErrorContains(t, err, "--listen")
		})
	}
}
