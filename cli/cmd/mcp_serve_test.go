// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/cli/internal/app"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/cli/internal/mcp/httpserve"
)

func TestMCPServeCommandAcceptsDeploymentFlags(t *testing.T) {
	// Given: parsing help exercises the command's actual registered flags
	// without binding a listener or requiring local credentials.
	root := NewRoot(&bytes.Buffer{}, &bytes.Buffer{})
	root.SetArgs([]string{
		"mcp", "serve", "--listen", "0.0.0.0:8098",
		"--metrics-listen", "0.0.0.0:9098", "--public-url", "https://mcp.example/mcp",
		"--trusted-proxy", "10.0.0.0/24", "--allow-private-dial", "10.1.0.0/16", "--help",
	})
	// When.
	err := root.ExecuteContext(t.Context())
	// Then.
	require.NoError(t, err)
}

func TestMCPServeRejectsIncompleteHostedOAuthConfiguration(t *testing.T) {
	// Given.
	t.Setenv("DAYTONA_CONFIG_DIR", t.TempDir())
	t.Setenv("DAYTONA_MCP_OAUTH_ISSUER", "https://auth.example")
	for _, variable := range []string{"DAYTONA_PROFILE", "DAYTONA_API_KEY", "DAYTONA_MCP_OAUTH_CLIENT_ID", "DAYTONA_MCP_OAUTH_CLIENT_SECRET", "DAYTONA_MCP_API_RESOURCE", "DAYTONA_MCP_RELAY_SECRET"} {
		t.Setenv(variable, "")
	}
	root := NewRoot(&bytes.Buffer{}, &bytes.Buffer{})
	root.SetArgs([]string{"mcp", "serve", "--listen", "127.0.0.1:0", "--public-url", "https://mcp.example/mcp"})
	// When.
	err := root.ExecuteContext(t.Context())
	// Then.
	require.Error(t, err)
	require.Contains(t, err.Error(), "OAuth")
}

func TestMCPServeRefusesMalformedTrustedProxy(t *testing.T) {
	// Given.
	t.Setenv("DAYTONA_CONFIG_DIR", t.TempDir())
	t.Setenv("DAYTONA_PROFILE", "")
	root := NewRoot(&bytes.Buffer{}, &bytes.Buffer{})
	root.SetArgs([]string{"mcp", "serve", "--trusted-proxy", "not-a-prefix"})
	// When.
	err := root.ExecuteContext(t.Context())
	// Then.
	require.ErrorContains(t, err, "--trusted-proxy")
}

func TestMCPServeNeedsNoWritableLocalConfiguration(t *testing.T) {
	// Given: the deployment supplies its API URL, but no config directory can
	// be created at this path. Hosted configuration validation ends the test
	// before a listener or network request is started.
	path := filepath.Join(t.TempDir(), "not-a-directory")
	require.NoError(t, os.WriteFile(path, []byte("fixture"), 0o600))
	t.Setenv("DAYTONA_CONFIG_DIR", path)
	t.Setenv("DAYTONA_V2_API_URL", "https://api.example")
	t.Setenv("DAYTONA_MCP_OAUTH_ISSUER", "https://auth.example")
	t.Setenv("DAYTONA_MCP_RELAY_SECRET", "")
	root := NewRoot(&bytes.Buffer{}, &bytes.Buffer{})
	root.SetArgs([]string{"mcp", "serve", "--listen", "127.0.0.1:0", "--public-url", "https://mcp.example/mcp"})
	// When.
	err := root.ExecuteContext(t.Context())
	// Then: reached hosted configuration without touching local state.
	require.ErrorIs(t, err, httpserve.ErrConfiguration)
	require.ErrorContains(t, err, "DAYTONA_MCP_RELAY_SECRET")
}

func TestMCPServeAPIURLPreservesPrecedenceWithoutReadingCredentials(t *testing.T) {
	for _, input := range []struct{ name, flag, env, profile, want string }{
		{"flag", "https://flag.example", "https://env.example", "https://profile.example", "https://flag.example"},
		{"environment", "", "https://env.example", "https://profile.example", "https://env.example"},
		{"profile", "", "", "https://profile.example", "https://profile.example"},
		{"default", "", "", "", app.DefaultAPIURL},
		{"trim flag", "  https://flag.example/// ", "https://env.example", "https://profile.example", "https://flag.example"},
		{"trim environment", "", " https://env.example/// ", "https://profile.example", "https://env.example"},
		{"trim profile", "", "", "https://profile.example///", "https://profile.example"},
		{"slash flag falls through", " /// ", "https://env.example", "https://profile.example", "https://env.example"},
		{"slash environment falls through", "", " /// ", "https://profile.example", "https://profile.example"},
		{"all slash falls back", "///", "///", "///", app.DefaultAPIURL},
	} {
		t.Run(input.name, func(t *testing.T) {
			// Given: the credential path cannot be read as a credential file.
			dir := t.TempDir()
			t.Setenv("DAYTONA_CONFIG_DIR", dir)
			t.Setenv("DAYTONA_V2_API_URL", input.env)
			t.Setenv("DAYTONA_PROFILE", "")
			require.NoError(t, os.WriteFile(filepath.Join(dir, "config.yaml"),
				[]byte("active_profile: saved\nprofiles:\n  - name: saved\n    api_url: "+input.profile+"\n"), 0o600))
			require.NoError(t, os.Mkdir(filepath.Join(dir, "credentials.yaml"), 0o700))
			root := NewRoot(&bytes.Buffer{}, &bytes.Buffer{})
			command, _, err := root.Find([]string{"mcp", "serve"})
			require.NoError(t, err)
			flags := []string{}
			if input.flag != "" {
				flags = []string{"--api-url", input.flag}
			}
			require.NoError(t, command.ParseFlags(flags))
			// When.
			got, err := mcpServeAPIURL(command)
			// Then.
			require.NoError(t, err)
			require.Equal(t, input.want, got)
		})
	}
}

func TestMCPServeAPIURLReportsAMissingProfileAsNotFound(t *testing.T) {
	// Given: a selected profile that is not saved.
	dir := t.TempDir()
	t.Setenv("DAYTONA_CONFIG_DIR", dir)
	t.Setenv("DAYTONA_V2_API_URL", "")
	t.Setenv("DAYTONA_PROFILE", "ghost")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("profiles: []\n"), 0o600))
	root := NewRoot(&bytes.Buffer{}, &bytes.Buffer{})
	command, _, err := root.Find([]string{"mcp", "serve"})
	require.NoError(t, err)
	// When.
	_, err = mcpServeAPIURL(command)
	// Then: the status other commands give for a missing profile.
	require.ErrorContains(t, err, `no profile "ghost"`)
	require.Equal(t, cerr.ExitNotFound, cerr.ExitCode(err))
}

func TestMCPServeRefusesDebug(t *testing.T) {
	// Given.
	root := NewRoot(&bytes.Buffer{}, &bytes.Buffer{})
	root.SetArgs([]string{"mcp", "serve", "--debug"})
	// When.
	err := root.ExecuteContext(t.Context())
	// Then: a flag that would do nothing is refused, not ignored.
	require.ErrorContains(t, err, "--debug does not apply to daytona mcp serve")
	require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
}

func TestMCPServeRefusesLocalCredentialAndScopeFlags(t *testing.T) {
	for _, flag := range []string{"api-key", "project", "org"} {
		t.Run(flag, func(t *testing.T) {
			// Given.
			root := NewRoot(&bytes.Buffer{}, &bytes.Buffer{})
			root.SetArgs([]string{"mcp", "serve", "--" + flag, "fixture"})
			// When.
			err := root.ExecuteContext(t.Context())
			// Then.
			require.ErrorContains(t, err, "--"+flag)
			require.ErrorContains(t, err, "request bearer")
		})
	}
}

func TestMCPServeRefusesMisplacedSandboxMCPSettings(t *testing.T) {
	sandbox := []string{"--sandbox-token-issuer", "https://api.example", "--sandbox-token-jwks-url", "https://api.example/jwks"}
	cases := map[string]struct {
		args []string
		want string
	}{
		"key set without issuer":  {[]string{"--sandbox-token-jwks-url", "https://api.example/jwks"}, "need --sandbox-token-issuer"},
		"upstream without issuer": {[]string{"--toolbox-upstream", "http://proxy:9000"}, "need --sandbox-token-issuer"},
		"no upstream":             {sandbox, "at least one --toolbox-upstream"},
		"public url":              {append([]string{"--public-url", "https://mcp.example/mcp", "--toolbox-upstream", "http://proxy:9000"}, sandbox...), "--public-url does not apply"},
		"allowed origin":          {append([]string{"--allowed-origin", "https://app.example", "--toolbox-upstream", "http://proxy:9000"}, sandbox...), "--allowed-origin does not apply"},
		"api url":                 {append([]string{"--api-url", "https://api.example", "--toolbox-upstream", "http://proxy:9000"}, sandbox...), "--api-url does not apply"},
		"same host twice":         {append([]string{"--toolbox-upstream", "a.example=http://p:1", "--toolbox-upstream", "A.example.=http://p:2"}, sandbox...), "twice"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			// Given.
			t.Setenv("DAYTONA_CONFIG_DIR", t.TempDir())
			for _, variable := range []string{"DAYTONA_PROFILE", "DAYTONA_MCP_OAUTH_ISSUER", "DAYTONA_MCP_RELAY_SECRET"} {
				t.Setenv(variable, "")
			}
			root := NewRoot(&bytes.Buffer{}, &bytes.Buffer{})
			root.SetArgs(append([]string{"mcp", "serve", "--listen", "127.0.0.1:0"}, tc.args...))
			// When.
			err := root.ExecuteContext(t.Context())
			// Then.
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestMCPServeRefusesANonBooleanScopeSwitch(t *testing.T) {
	for _, value := range []string{"1", "yes", "TRUE", "on", " true", "true ", " "} {
		t.Run(value, func(t *testing.T) {
			// Given: a spelling that would otherwise be read as off.
			t.Setenv("DAYTONA_CONFIG_DIR", t.TempDir())
			t.Setenv("DAYTONA_PROFILE", "")
			t.Setenv("DAYTONA_V2_API_URL", "https://api.example")
			t.Setenv("DAYTONA_MCP_OAUTH_ADVERTISE_SCOPE", value)
			root := NewRoot(&bytes.Buffer{}, &bytes.Buffer{})
			root.SetArgs([]string{"mcp", "serve", "--listen", "127.0.0.1:0", "--public-url", "https://mcp.example/mcp"})
			// When: a server that wrongly starts stops after the bound and fails the assertion.
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			err := root.ExecuteContext(ctx)
			// Then.
			require.ErrorContains(t, err, "DAYTONA_MCP_OAUTH_ADVERTISE_SCOPE must be true or false")
		})
	}
}

func TestMCPServeRefusesTheScopeSwitchWithoutHostedOAuth(t *testing.T) {
	// Given: the switch on with no authorization server configured.
	t.Setenv("DAYTONA_CONFIG_DIR", t.TempDir())
	for _, variable := range []string{"DAYTONA_PROFILE", "DAYTONA_MCP_OAUTH_ISSUER", "DAYTONA_MCP_RELAY_SECRET"} {
		t.Setenv(variable, "")
	}
	t.Setenv("DAYTONA_V2_API_URL", "https://api.example")
	t.Setenv("DAYTONA_MCP_OAUTH_ADVERTISE_SCOPE", "true")
	root := NewRoot(&bytes.Buffer{}, &bytes.Buffer{})
	root.SetArgs([]string{"mcp", "serve", "--listen", "127.0.0.1:0", "--public-url", "https://mcp.example/mcp"})
	// When: a server that wrongly starts stops after the bound and fails the assertion.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	err := root.ExecuteContext(ctx)
	// Then.
	require.ErrorIs(t, err, httpserve.ErrConfiguration)
	require.ErrorContains(t, err, "DAYTONA_MCP_OAUTH_ADVERTISE_SCOPE")
}

func TestMCPServeRefusesAMalformedAppsChallenge(t *testing.T) {
	// Given: a challenge that cannot be served exactly as one line.
	t.Setenv("DAYTONA_CONFIG_DIR", t.TempDir())
	for _, variable := range []string{"DAYTONA_PROFILE", "DAYTONA_MCP_OAUTH_ISSUER", "DAYTONA_MCP_RELAY_SECRET", "DAYTONA_MCP_OAUTH_ADVERTISE_SCOPE"} {
		t.Setenv(variable, "")
	}
	t.Setenv("DAYTONA_V2_API_URL", "https://api.example")
	t.Setenv("DAYTONA_MCP_OPENAI_APPS_CHALLENGE", "two words")
	root := NewRoot(&bytes.Buffer{}, &bytes.Buffer{})
	root.SetArgs([]string{"mcp", "serve", "--listen", "127.0.0.1:0", "--public-url", "https://mcp.example/mcp"})
	// When: a server that wrongly starts stops after the bound and fails the assertion.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	err := root.ExecuteContext(ctx)
	// Then.
	require.ErrorIs(t, err, httpserve.ErrConfiguration)
	require.ErrorContains(t, err, "DAYTONA_MCP_OPENAI_APPS_CHALLENGE")
}

func TestMCPServeRefusesHostedSettingsInTheSandboxMCP(t *testing.T) {
	hosted := []string{"DAYTONA_MCP_OAUTH_ISSUER", "DAYTONA_MCP_OAUTH_CLIENT_ID", "DAYTONA_MCP_OAUTH_CLIENT_SECRET",
		"DAYTONA_MCP_API_RESOURCE", "DAYTONA_MCP_OAUTH_ADVERTISE_SCOPE", "DAYTONA_MCP_RELAY_SECRET",
		"DAYTONA_MCP_OPENAI_APPS_CHALLENGE"}
	for _, name := range hosted {
		values := []string{"true", "false"}
		if name == "DAYTONA_MCP_OAUTH_ADVERTISE_SCOPE" {
			// The switch is read exactly; the other settings are trimmed.
			values = append(values, " ")
		}
		for _, value := range values {
			t.Run(name+"="+value, func(t *testing.T) {
				// Given: a hosted Daytona MCP setting beside the Sandbox MCP's flags.
				t.Setenv("DAYTONA_CONFIG_DIR", t.TempDir())
				t.Setenv("DAYTONA_PROFILE", "")
				for _, variable := range hosted {
					t.Setenv(variable, "")
				}
				t.Setenv(name, value)
				root := NewRoot(&bytes.Buffer{}, &bytes.Buffer{})
				root.SetArgs([]string{"mcp", "serve", "--listen", "127.0.0.1:0", "--sandbox-token-issuer", "https://api.example",
					"--sandbox-token-jwks-url", "https://api.example/jwks", "--toolbox-upstream", "http://proxy:9000"})
				// When: a server that wrongly starts stops after the bound and fails the assertion.
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				err := root.ExecuteContext(ctx)
				// Then: refused whatever the value, rather than ignored.
				if strings.TrimSpace(value) == "" {
					require.ErrorContains(t, err, "must be true or false")
					return
				}
				require.ErrorContains(t, err, "the Sandbox MCP takes no "+name)
			})
		}
	}
}
