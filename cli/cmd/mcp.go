// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"fmt"
	"io"

	"github.com/daytona/clients/mcp/v2/sandboxtools"
	"github.com/spf13/cobra"

	"github.com/daytona/clients/cli/internal/app"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/cli/internal/mcp/creds"
	"github.com/daytona/clients/cli/internal/mcp/server"
)

const mcpSetup = `Connect with:
  Claude Code: claude mcp add --transport http daytona https://mcp.daytona.com/mcp
  Codex: codex mcp add daytona --url https://mcp.daytona.com/mcp
  OpenCode: opencode mcp add daytona --url https://mcp.daytona.com/mcp
  Claude Desktop / claude.ai: Connectors → Add custom connector → https://mcp.daytona.com/mcp
  ChatGPT: Add custom MCP server → https://mcp.daytona.com/mcp
  VS Code: MCP: Add Server → HTTP → https://mcp.daytona.com/mcp
  Cursor: {"mcpServers":{"daytona":{"url":"https://mcp.daytona.com/mcp"}}}
  Local clients: command daytona, arguments mcp`

func init() { Register(newMCPCommand) }

var mcpSubcommands []func() *cobra.Command

// RegisterMCPSubcommand lets independently built transports attach a subcommand
// without inheriting the stdio-only scope and API-write flags.
func RegisterMCPSubcommand(build func() *cobra.Command) {
	mcpSubcommands = append(mcpSubcommands, build)
}

func newMCPCommand() *cobra.Command {
	var writes, noAPI bool
	var sandbox string
	var privateRanges []string
	run := func(cmd *cobra.Command, _ []string) error {
		a := FromContext(cmd.Context())
		prefixes, err := mcpPrivateDial(privateRanges)
		if err != nil {
			return err
		}
		var profile creds.Credentials
		if a.CredentialSource != "" {
			profile = creds.NewProfile(a)
		}
		state := sandboxtools.NewState(sandboxtools.StateConfig{})
		defer state.Close()
		results := &server.ResultReleases{}
		defer results.Close()
		configurationError := ""
		if writes && sandbox != "" {
			configurationError = "--api-writes and --sandbox cannot be used together"
		}
		s := server.New(server.Options{Credentials: profile, APIWrites: writes, NoAPI: noAPI,
			State: state, Results: results,
			Sandbox: sandbox, Transport: server.Stdio, AllowPrivateDial: prefixes,
			APIURL: a.APIURL(), Version: app.Version, ConfigurationError: configurationError})
		input := io.NopCloser(cmd.InOrStdin())
		output := mcpWriter{cmd.OutOrStdout()}
		return s.Run(cmd.Context(), results.IOTransport(input, output))
	}
	cmd := &cobra.Command{Use: "mcp", Short: "Serve the Daytona MCP over stdio", GroupID: GroupOther,
		Long: "Serve the Daytona MCP using the CLI's sign-in or API key. Stdout carries the protocol; diagnostics use stderr only.\n\n" + mcpSetup,
		Args: cobra.NoArgs, RunE: run}
	start := &cobra.Command{Use: "start", Short: "Deprecated alias for daytona mcp", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if _, err := fmt.Fprintln(cmd.ErrOrStderr(), "daytona mcp start is deprecated; use daytona mcp"); err != nil {
				return err
			}
			return run(cmd, args)
		}}
	for _, command := range []*cobra.Command{cmd, start} {
		command.Flags().BoolVar(&writes, "api-writes", false, "offer API operations that change resources")
		command.Flags().BoolVar(&noAPI, "no-api", false, "leave out the API tools: daytona_api_search and daytona_api_read")
		command.Flags().StringVar(&sandbox, "sandbox", "", "serve only this sandbox's tools and links")
		command.Flags().StringArrayVar(&privateRanges, "allow-private-dial", nil, "private proxy CIDR to admit (repeatable)")
	}
	cmd.AddCommand(start)
	for _, name := range []string{"init", "config"} {
		cmd.AddCommand(&cobra.Command{Use: name, Short: "Show MCP setup guidance", Args: cobra.ArbitraryArgs,
			Annotations: map[string]string{annotationRunsWithoutConfig: "true"},
			RunE: func(*cobra.Command, []string) error {
				return cerr.Usage("client configuration is not edited by daytona mcp; " + mcpSetup)
			}})
	}
	for _, build := range mcpSubcommands {
		cmd.AddCommand(build())
	}
	return cmd
}

type mcpWriter struct{ io.Writer }

func (mcpWriter) Close() error { return nil }
