// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"log/slog"
	"net/netip"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/daytona/clients/cli/internal/app"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/cli/internal/config"
	"github.com/daytona/clients/cli/internal/mcp/httpserve"
	"github.com/daytona/clients/cli/internal/mcp/toolbox"
	"github.com/daytona/clients/cli/internal/output"
)

func init() { RegisterMCPSubcommand(newMCPServeCommand) }

func newMCPServeCommand() *cobra.Command {
	var listen, publicURL, metrics string
	var origins, proxies, private []string
	command := &cobra.Command{
		Use: "serve", Short: "Serve the Daytona MCP over HTTP using each request's bearer",
		Long: "Serve stateless Streamable HTTP. Every request supplies its own API key or hosted OAuth token; the local sign-in is never used.\n\n" +
			"Hosted operator settings (outside the client stability promise): DAYTONA_MCP_OAUTH_ISSUER, DAYTONA_MCP_OAUTH_CLIENT_ID, DAYTONA_MCP_OAUTH_CLIENT_SECRET, DAYTONA_MCP_API_RESOURCE, DAYTONA_MCP_RELAY_SECRET.\n\n" + mcpSetup,
		Args: cobra.NoArgs,
		// The root hook opens a writable credential store and installs sign-in
		// hooks. HTTP serving needs neither, including on a read-only rootfs.
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			if err := validateFlagRules(cmd); err != nil {
				return err
			}
			if err := checkFlagCombinations(cmd); err != nil {
				return err
			}
			for _, flag := range []string{"api-key", "project", "org"} {
				if cmd.Flags().Changed(flag) {
					return cerr.Usage("--%s does not configure HTTP connections; use a request bearer and connection URL options", flag)
				}
			}
			if cmd.Flags().Changed("debug") {
				return cerr.Usage("--debug does not apply to daytona mcp serve, which logs one line per tool call; use --quiet to log only warnings")
			}
			if cmd.Flags().Changed("output") {
				if _, err := output.ParseFormat(flagValue(cmd.Flags(), "output")); err != nil {
					return cerr.Usage("%v", err)
				}
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(listen) == "" {
				return cerr.Usage("--listen must not be blank")
			}
			trusted, err := mcpPrefixes(proxies)
			if err != nil {
				return err
			}
			allowed, err := mcpPrivateDial(private)
			if err != nil {
				return err
			}
			apiURL, err := mcpServeAPIURL(cmd)
			if err != nil {
				return err
			}
			level := slog.LevelInfo
			if flagValue(cmd.Flags(), "quiet") == "true" {
				level = slog.LevelWarn
			}
			config := httpserve.Config{
				Policy: httpserve.PolicyConfig{
					Listen: listen, PublicURL: publicURL,
					PublicURLExplicit: cmd.Flags().Changed("public-url"), AllowedOrigins: origins, TrustedProxies: trusted,
				},
				APIURL: apiURL, Version: app.Version, AllowPrivateDial: allowed,
				OAuth: httpserve.OAuthConfig{
					Issuer:       strings.TrimSpace(os.Getenv("DAYTONA_MCP_OAUTH_ISSUER")),
					ClientID:     strings.TrimSpace(os.Getenv("DAYTONA_MCP_OAUTH_CLIENT_ID")),
					ClientSecret: strings.TrimSpace(os.Getenv("DAYTONA_MCP_OAUTH_CLIENT_SECRET")),
					APIResource:  strings.TrimSpace(os.Getenv("DAYTONA_MCP_API_RESOURCE")),
				},
				RelaySecret: strings.TrimSpace(os.Getenv("DAYTONA_MCP_RELAY_SECRET")),
				Logger:      slog.New(slog.NewJSONHandler(cmd.ErrOrStderr(), &slog.HandlerOptions{Level: level})),
			}
			handler, err := httpserve.New(cmd.Context(), config)
			if err != nil {
				return err
			}
			defer handler.Close()
			soft, reserve, source := httpserve.SetMemoryLimit()
			config.Logger.InfoContext(cmd.Context(), "Go soft memory limit",
				slog.Int64("bytes", soft), slog.Int64("reserve", reserve), slog.String("source", source))
			return handler.Run(cmd.Context(), httpserve.ListenConfig{HTTP: listen, Metrics: metrics})
		},
	}
	command.Flags().StringVar(&listen, "listen", "127.0.0.1:8080", "HTTP listen address")
	command.Flags().StringVar(&publicURL, "public-url", "", "public resource URL ending in /mcp (default from --listen)")
	command.Flags().StringArrayVar(&origins, "allowed-origin", nil, "browser origin to admit on a local listener (repeatable)")
	command.Flags().StringArrayVar(&private, "allow-private-dial", nil, "private toolbox proxy CIDR to admit (repeatable)")
	command.Flags().StringVar(&metrics, "metrics-listen", "", "separate metrics listen address (off when unset)")
	command.Flags().StringArrayVar(&proxies, "trusted-proxy", nil, "load balancer CIDR whose appended address is trusted (repeatable)")
	return command
}

func mcpServeAPIURL(cmd *cobra.Command) (string, error) {
	for _, value := range []string{flagValue(cmd.Flags(), "api-url"), os.Getenv("DAYTONA_V2_API_URL")} {
		if value = strings.TrimRight(strings.TrimSpace(value), "/"); value != "" {
			return value, nil
		}
	}
	dir, err := config.Dir(os.Getenv)
	if err != nil {
		return "", err
	}
	// A Store value can read configuration without creating directories or
	// reading credentials. Only the saved API URL is relevant to this command.
	store := &config.Store{Dir: dir}
	saved, err := store.LoadConfig()
	if err != nil {
		return "", err
	}
	name := strings.TrimSpace(flagValue(cmd.Flags(), "profile"))
	if name == "" {
		name = strings.TrimSpace(os.Getenv("DAYTONA_PROFILE"))
	}
	explicit := name != ""
	if name == "" {
		name = saved.ActiveProfile
	}
	if name == "" {
		name = "default"
	}
	profile, found := saved.Profile(name)
	if !found && (explicit || saved.ActiveProfile != "") {
		// The status and hint every other command gives (app.Load).
		return "", cerr.New(cerr.ExitNotFound, "no profile %q", name).
			WithHint("`daytona profile list` shows the saved profiles; `daytona login --profile %s` creates one", name)
	}
	if found {
		if value := strings.TrimRight(strings.TrimSpace(profile.APIURL), "/"); value != "" {
			return value, nil
		}
	}
	return app.DefaultAPIURL, nil
}

// mcpPrivateDial parses --allow-private-dial. A range must hold only addresses
// the dial guard refuses: one with a public address would admit that address
// without TLS.
func mcpPrivateDial(raw []string) ([]netip.Prefix, error) {
	result := make([]netip.Prefix, 0, len(raw))
	for _, value := range raw {
		prefix, err := netip.ParsePrefix(value)
		if err != nil {
			return nil, cerr.Usage("--allow-private-dial requires a CIDR: %s", value)
		}
		if !toolbox.IsNonPublicPrefix(prefix) {
			return nil, cerr.Usage("--allow-private-dial %s includes public addresses; list only private ranges", value)
		}
		// The dial guard compares IPv4 addresses unmapped, so a mapped range
		// is kept as the IPv4 range it holds.
		if prefix.Addr().Is4In6() && prefix.Bits() >= 96 {
			prefix = netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-96)
		}
		result = append(result, prefix.Masked())
	}
	return result, nil
}

func mcpPrefixes(raw []string) ([]netip.Prefix, error) {
	result := make([]netip.Prefix, 0, len(raw))
	for _, value := range raw {
		prefix, err := netip.ParsePrefix(value)
		if err != nil {
			return nil, cerr.Usage("--trusted-proxy requires a CIDR: %s", value)
		}
		// Callers are compared unmapped, so a mapped range is the IPv4 range
		// it holds: ::ffff:0.0.0.0/96 is all of IPv4.
		if prefix.Addr().Is4In6() && prefix.Bits() >= 96 {
			prefix = netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-96)
		}
		if prefix.Bits() == 0 {
			return nil, cerr.Usage("--trusted-proxy %s would trust every address; list the proxy ranges instead", value)
		}
		result = append(result, prefix.Masked())
	}
	return result, nil
}
