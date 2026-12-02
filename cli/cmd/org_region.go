// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/app"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/cli/internal/mgmt"
	"github.com/daytona/clients/cli/internal/output"
	"github.com/spf13/cobra"
)

// The organization-region commands manage regions an organization runs on
// its own infrastructure, and their runners. Their routes admit a login
// session or an organization API key (login_only.go exempts `org region`).
// A token's secret is printed once, by the command that creates it; the API
// never returns it again, and the lists drop a `token` field should one
// appear.

const orgRegionCredentialHelp = "Needs a `daytona login` session or an organization API key (with --org)."

// tokenFields are the response fields that carry a region token's secret.
var tokenFields = []string{"token"}

func newOrgRegionCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "region",
		Short: "Regions the organization runs on its own infrastructure, and their runners",
		Long: "Manage the selected organization's own regions: create and update them, read what an installation needs, " +
			"mint the tokens runners enroll with and the region's proxy authenticates with, and manage the enrolled runners. " +
			"`daytona region list` lists the regions you can create sandboxes in.\n\n" + orgRegionCredentialHelp,
		Args: rejectUnknownSubcommand,
		RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	cmd.AddCommand(newOrgRegionListCmd(), newOrgRegionGetCmd(), newOrgRegionCreateCmd(), newOrgRegionUpdateCmd(), newOrgRegionDeleteCmd(), newOrgRegionInstallationCmd(),
		newRegistrationTokenCmd(), newProxyTokenCmd(), newRegionRunnerCmd())
	withOrgRegionHints(cmd)
	return cmd
}

// orgRegionRejectedHint replaces the generic 401 hint on the
// organization-region commands, which also take an organization API key.
const orgRegionRejectedHint = "credential rejected — run `daytona login`, or pass an organization API key (--api-key or DAYTONA_API_KEY) with --org; a project API key is not accepted here"

// withOrgRegionHints gives a 401 from the API on every command under c
// orgRegionRejectedHint.
func withOrgRegionHints(c *cobra.Command) {
	for _, sub := range c.Commands() {
		withOrgRegionHints(sub)
	}
	if c.HasSubCommands() || c.RunE == nil {
		return
	}
	run := c.RunE
	c.RunE = func(cmd *cobra.Command, args []string) error {
		err := run(cmd, args)
		var ce *cerr.Error
		var ae *api.APIError
		if errors.As(err, &ce) && errors.As(err, &ae) && ae.Status == http.StatusUnauthorized {
			ce.Hint = orgRegionRejectedHint
		}
		return err
	}
}

// orgRegionScope is the organization and client every organization-region
// command starts from.
func orgRegionScope(cmd *cobra.Command) (string, *mgmtClient, error) {
	a := FromContext(cmd.Context())
	orgID, err := a.RequireOrg(cmd.Context(), pickOrg(a))
	if err != nil {
		return "", nil, err
	}
	mc, err := a.Client(cmd.Context())
	if err != nil {
		return "", nil, err
	}
	return orgID, mc, nil
}

func orgRegionTable(items []gen.OrganizationRegion) output.Table {
	rows := make([][]string, 0, len(items))
	for _, r := range items {
		rows = append(rows, []string{r.Id, r.Name, r.ParentRegionId, string(r.Status), strconv.FormatInt(r.RunnerCount, 10), r.SandboxCidr})
	}
	return output.Table{Headers: []string{"ID", "NAME", "PARENT", "STATUS", "RUNNERS", "SANDBOX_CIDR"}, Rows: rows}
}

func orgRegionKV(r gen.OrganizationRegion) [][2]string {
	return [][2]string{
		{"id", r.Id},
		{"name", r.Name},
		{"parent_region_id", r.ParentRegionId},
		{"status", string(r.Status)},
		{"sandbox_cidr", r.SandboxCidr},
		{"subnet_prefix_length", strconv.FormatInt(int64(r.SubnetPrefixLength), 10)},
		{"runner_count", strconv.FormatInt(r.RunnerCount, 10)},
		{"toolbox_proxy_url", formatPtr(r.ToolboxProxyUrl)},
		{"preview_domain", formatPtr(r.PreviewDomain)},
		{"created_at", r.CreatedAt.Format(time.RFC3339)},
		{"updated_at", r.UpdatedAt.Format(time.RFC3339)},
	}
}

func newOrgRegionListCmd() *cobra.Command {
	var flags pageFlags
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the organization's own regions",
		Long:  "List the selected organization's own regions.\n" + orgRegionCredentialHelp + "\nExamples:\n  daytona org region list\n  daytona org region list --all -o json",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			orgID, mc, err := orgRegionScope(cmd)
			if err != nil {
				return err
			}
			items, err := mgmtListPage(cmd.Context(), flags, func(ctx context.Context, cursor string, limit int64) (mgmt.Page[gen.OrganizationRegion], error) {
				return mgmt.OrgRegionsPage(ctx, mc, orgID, cursor, limit)
			})
			if err != nil {
				return err
			}
			return listOutRaw(FromContext(cmd.Context()).Printer(), items, orgRegionTable)
		},
	}
	addPageFlags(cmd, &flags)
	return cmd
}

func newOrgRegionGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "get <region-id>",
		Short: "Show one of the organization's own regions",
		Long:  "Show one of the selected organization's own regions.\n" + orgRegionCredentialHelp,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			orgID, mc, err := orgRegionScope(cmd)
			if err != nil {
				return err
			}
			region, err := mgmt.GetOrgRegion(cmd.Context(), mc, orgID, args[0])
			if err != nil {
				return err
			}
			return FromContext(cmd.Context()).Printer().Object(region, orgRegionKV(region.V))
		},
	}
}

func newOrgRegionCreateCmd() *cobra.Command {
	var name, parent, cidr string
	var prefix int32
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a region on the organization's own infrastructure",
		Long: "Create a region under one of the organization's parent regions. --sandbox-cidr is the private IPv4 range sandbox addresses come from " +
			"(a prefix length between 12 and 20; default 10.213.0.0/16) and --subnet-prefix-length the prefix length of each runner's subnet " +
			"(22 to 28 and longer than the range's; default 24). The server picks the defaults when the flags are omitted.\n" +
			orgRegionCredentialHelp + "\nExamples:\n  daytona org region create --name factory-1 --parent us\n" +
			"  daytona org region create --name lab --parent eu --sandbox-cidr 10.40.0.0/16 --subnet-prefix-length 26",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(name) == "" {
				return cerr.Usage("--name is required")
			}
			if strings.TrimSpace(parent) == "" {
				return cerr.Usage("--parent is required")
			}
			req := gen.CreateOrganizationRegionRequest{Name: name, ParentRegionId: parent}
			if cmd.Flags().Changed("sandbox-cidr") {
				if strings.TrimSpace(cidr) == "" {
					return cerr.Usage("--sandbox-cidr must not be blank")
				}
				req.SandboxCidr = &cidr
			}
			if cmd.Flags().Changed("subnet-prefix-length") {
				req.SubnetPrefixLength = &prefix
			}
			orgID, mc, err := orgRegionScope(cmd)
			if err != nil {
				return err
			}
			region, err := mgmt.CreateOrgRegion(cmd.Context(), mc, orgID, req)
			if err != nil {
				return err
			}
			return FromContext(cmd.Context()).Printer().Object(region, orgRegionKV(region.V))
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "display name, 1 to 100 characters (required)")
	cmd.Flags().StringVar(&parent, "parent", "", "id of the parent region to create it under (required)")
	cmd.Flags().StringVar(&cidr, "sandbox-cidr", "", "private IPv4 range sandbox addresses are allocated from")
	cmd.Flags().Int32Var(&prefix, "subnet-prefix-length", 0, "prefix length of each runner's subnet")
	return cmd
}

func newOrgRegionUpdateCmd() *cobra.Command {
	var name, previewDomain, proxyURL string
	var clearPreviewDomain, clearProxyURL bool
	cmd := &cobra.Command{
		Use:   "update <region-id>",
		Short: "Rename a region, or set its proxy URL and preview domain",
		Long: "Change one of the organization's own regions. Only the flags given change; --clear-toolbox-proxy-url and --clear-preview-domain remove the value.\n" +
			orgRegionCredentialHelp + "\nExamples:\n  daytona org region update <region-id> --toolbox-proxy-url https://proxy.example.com --preview-domain preview.example.com\n" +
			"  daytona org region update <region-id> --clear-preview-domain",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			flags := cmd.Flags()
			body := map[string]any{}
			if flags.Changed("name") {
				if strings.TrimSpace(name) == "" {
					return cerr.Usage("--name must not be blank")
				}
				body["name"] = name
			}
			for _, field := range []struct {
				flag, clearFlag, key string
				value                string
				clear                bool
			}{
				{"toolbox-proxy-url", "clear-toolbox-proxy-url", "toolbox_proxy_url", proxyURL, clearProxyURL},
				{"preview-domain", "clear-preview-domain", "preview_domain", previewDomain, clearPreviewDomain},
			} {
				switch {
				case field.clear && flags.Changed(field.flag):
					return cerr.Usage("--%s and --%s both set %s; pass one", field.clearFlag, field.flag, field.key)
				case field.clear:
					body[field.key] = nil
				case flags.Changed(field.flag):
					if strings.TrimSpace(field.value) == "" {
						return cerr.Usage("--%s must not be blank; use --%s to remove it", field.flag, field.clearFlag)
					}
					body[field.key] = field.value
				}
			}
			if len(body) == 0 {
				return cerr.Usage("nothing to update: pass --name, --toolbox-proxy-url, --preview-domain, --clear-toolbox-proxy-url or --clear-preview-domain")
			}
			orgID, mc, err := orgRegionScope(cmd)
			if err != nil {
				return err
			}
			region, err := mgmt.UpdateOrgRegion(cmd.Context(), mc, orgID, args[0], body)
			if err != nil {
				return err
			}
			return FromContext(cmd.Context()).Printer().Object(region, orgRegionKV(region.V))
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "new display name")
	cmd.Flags().StringVar(&proxyURL, "toolbox-proxy-url", "", "base URL of the region's proxy (https://)")
	cmd.Flags().StringVar(&previewDomain, "preview-domain", "", "base domain of the region's preview URLs")
	cmd.Flags().BoolVar(&clearProxyURL, "clear-toolbox-proxy-url", false, "remove the region's proxy URL")
	cmd.Flags().BoolVar(&clearPreviewDomain, "clear-preview-domain", false, "remove the region's preview domain")
	return cmd
}

func newOrgRegionDeleteCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "delete <region-id>",
		Short: "Delete one of the organization's own regions",
		Long:  "Delete one of the organization's own regions. The server refuses while the region still has runners or sandboxes.\n" + orgRegionCredentialHelp + "\nExample:\n  daytona org region delete <region-id> --yes",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return confirmedOrgRegionDelete(cmd, "region "+args[0], func(ctx context.Context, mc *mgmtClient, orgID string) error {
				return mgmt.DeleteOrgRegion(ctx, mc, orgID, args[0])
			}, "id", args[0])
		},
	}
}

// confirmedOrgRegionDelete runs a delete under the organization: refused
// off a terminal without --yes before any request, confirmed at a terminal,
// then acknowledged as {idField: id, "deleted": true}.
func confirmedOrgRegionDelete(cmd *cobra.Command, target string, del func(context.Context, *mgmtClient, string) error, idField, id string) error {
	a := FromContext(cmd.Context())
	if err := a.PreflightConfirm("delete", target); err != nil {
		return err
	}
	orgID, mc, err := orgRegionScope(cmd)
	if err != nil {
		return err
	}
	if err := a.Confirm("delete", target); err != nil {
		return err
	}
	if err := del(cmd.Context(), mc, orgID); err != nil {
		return err
	}
	return printAck(a, idField, id, "deleted", "")
}

func newOrgRegionInstallationCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "installation <region-id>",
		Short: "Show what an installation of the region's runners needs",
		Long: "Show the non-secret values an installation in the region needs: the Helm chart and its version, the images, the Terraform module, " +
			"and the addresses the runners connect to (allow them in your firewall). The secrets are the registration and proxy tokens.\n" + orgRegionCredentialHelp,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			orgID, mc, err := orgRegionScope(cmd)
			if err != nil {
				return err
			}
			inst, err := mgmt.GetOrgRegionInstallation(cmd.Context(), mc, orgID, args[0])
			if err != nil {
				return err
			}
			v := inst.V
			return FromContext(cmd.Context()).Printer().Object(inst, [][2]string{
				{"region_id", v.RegionId},
				{"chart", v.Chart},
				{"chart_version", formatPtr(v.ChartVersion)},
				{"api_url", formatPtr(v.ApiUrl)},
				{"bus_url", formatPtr(v.BusUrl)},
				{"usage_reporting_url", formatPtr(v.UsageReportingUrl)},
				{"installer_image", formatPtr(v.InstallerImage)},
				{"proxy_image", formatPtr(v.ProxyImage)},
				{"bootstrap_image", formatPtr(v.BootstrapImage)},
				{"terraform_module", formatPtr(v.TerraformModule)},
			})
		},
	}
}

// printCreatedToken prints a just-created token: its secret once on its own
// line, then its fields, in a table; JSON and YAML print the API's response,
// the secret included. It is the only output that carries the secret.
func printCreatedToken[T any](a *app.App, resp *api.Raw[T], token string, kv [][2]string) error {
	if a.Format == output.FormatTable {
		if _, err := a.Stdout.Write([]byte(formatTokenOnce(token) + "\n")); err != nil {
			return err
		}
		return a.Printer().Object(resp, kv)
	}
	return a.Printer().Object(resp, nil)
}

func newRegistrationTokenCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "registration-token",
		Short: "Tokens runners enroll into a region with",
		Args:  rejectUnknownSubcommand,
		RunE:  func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	cmd.AddCommand(newRegistrationTokenListCmd(), newRegistrationTokenCreateCmd(), newRegistrationTokenDeleteCmd())
	return cmd
}

func newRegistrationTokenListCmd() *cobra.Command {
	var flags pageFlags
	cmd := &cobra.Command{
		Use:   "list <region-id>",
		Short: "List a region's live registration tokens (never their secrets)",
		Long:  "List a region's live registration tokens, newest first. A token's secret is shown only when it is created.\n" + orgRegionCredentialHelp,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			orgID, mc, err := orgRegionScope(cmd)
			if err != nil {
				return err
			}
			items, err := mgmtListPage(cmd.Context(), flags, func(ctx context.Context, cursor string, limit int64) (mgmt.Page[gen.RegistrationToken], error) {
				return mgmt.RegistrationTokensPage(ctx, mc, orgID, args[0], cursor, limit)
			})
			if err != nil {
				return err
			}
			return listOutRaw(FromContext(cmd.Context()).Printer(), listWithoutWriteOnly(items, tokenFields), func(items []gen.RegistrationToken) output.Table {
				rows := make([][]string, 0, len(items))
				for _, t := range items {
					rows = append(rows, []string{t.Id.String(), t.Name, strconv.FormatInt(int64(t.Uses), 10), strconv.FormatInt(int64(t.MaxUses), 10), t.ExpiresAt.Format(time.RFC3339), t.CreatedAt.Format(time.RFC3339)})
				}
				return output.Table{Headers: []string{"ID", "NAME", "USES", "MAX_USES", "EXPIRES_AT", "CREATED_AT"}, Rows: rows}
			})
		},
	}
	addPageFlags(cmd, &flags)
	return cmd
}

func newRegistrationTokenCreateCmd() *cobra.Command {
	var name string
	var maxUses int32
	var expiresIn secondsFlag
	cmd := &cobra.Command{
		Use:   "create <region-id>",
		Short: "Create a token runners enroll into the region with",
		Long: "Create a registration token. Its secret is printed once, here: store it now, the API never returns it again. " +
			"The token enrolls runners until it expires (--expires-in, 5m to 30 days; default 7 days) or has enrolled --max-uses runners (1 to 1000; default 100).\n" +
			orgRegionCredentialHelp + "\nExample:\n  daytona org region registration-token create <region-id> --name rack-1 --expires-in 24h --max-uses 10",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(name) == "" {
				return cerr.Usage("--name is required")
			}
			req := gen.CreateRegionRegistrationTokenRequest{Name: name}
			if expiresIn.set {
				req.ExpiresInSeconds = &expiresIn.seconds
			}
			if cmd.Flags().Changed("max-uses") {
				req.MaxUses = &maxUses
			}
			orgID, mc, err := orgRegionScope(cmd)
			if err != nil {
				return err
			}
			resp, err := mgmt.CreateRegistrationToken(cmd.Context(), mc, orgID, args[0], req)
			if err != nil {
				return err
			}
			v := resp.V
			return printCreatedToken(FromContext(cmd.Context()), resp, v.Token, [][2]string{
				{"id", v.Id.String()}, {"name", v.Name}, {"region_id", v.RegionId}, {"max_uses", strconv.FormatInt(int64(v.MaxUses), 10)}, {"expires_at", v.ExpiresAt.Format(time.RFC3339)},
			})
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "display name, 1 to 100 characters (required)")
	addSecondsFlag(cmd.Flags(), &expiresIn, "expires-in", "", "how long the token enrolls runners (default 7 days)")
	cmd.Flags().Int32Var(&maxUses, "max-uses", 0, "how many runners the token may enroll (default 100)")
	return cmd
}

func newRegistrationTokenDeleteCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "delete <region-id> <token-id>",
		Short: "Delete a registration token; runners it enrolled stay enrolled",
		Long:  "Delete a registration token so it enrolls no more runners. Runners it already enrolled stay enrolled.\n" + orgRegionCredentialHelp,
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return confirmedOrgRegionDelete(cmd, "registration token "+args[1]+" of region "+args[0], func(ctx context.Context, mc *mgmtClient, orgID string) error {
				return mgmt.DeleteRegistrationToken(ctx, mc, orgID, args[0], args[1])
			}, "id", args[1])
		},
	}
}

func newProxyTokenCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "proxy-token",
		Short: "Tokens the region's own proxy authenticates with",
		Args:  rejectUnknownSubcommand,
		RunE:  func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	cmd.AddCommand(newProxyTokenListCmd(), newProxyTokenCreateCmd(), newProxyTokenRotateCmd(), newProxyTokenDeleteCmd())
	return cmd
}

func proxyTokenKV(v gen.RegionProxyTokenWithToken) [][2]string {
	return [][2]string{
		{"id", v.Id.String()}, {"name", formatPtr(v.Name)}, {"region_id", v.RegionId}, {"expires_at", formatTimePtr(v.ExpiresAt)}, {"rotated_from", formatUUIDPtr(v.RotatedFrom)},
	}
}

// proxyTokenExpiry reads --expires / --no-expiry: the API needs exactly one.
func proxyTokenExpiry(expires string, noExpiry bool) (*time.Time, *bool, error) {
	if (strings.TrimSpace(expires) == "") == !noExpiry {
		return nil, nil, cerr.Usage("exactly one of --expires or --no-expiry is required")
	}
	if noExpiry {
		return nil, &noExpiry, nil
	}
	at, err := parseOptionalExpiry(expires)
	return at, nil, err
}

func newProxyTokenListCmd() *cobra.Command {
	var flags pageFlags
	cmd := &cobra.Command{
		Use:   "list <region-id>",
		Short: "List a region's live proxy tokens (never their secrets)",
		Long:  "List a region's live proxy tokens, newest first. A token's secret is shown only when it is created or rotated.\n" + orgRegionCredentialHelp,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			orgID, mc, err := orgRegionScope(cmd)
			if err != nil {
				return err
			}
			items, err := mgmtListPage(cmd.Context(), flags, func(ctx context.Context, cursor string, limit int64) (mgmt.Page[gen.RegionProxyToken], error) {
				return mgmt.ProxyTokensPage(ctx, mc, orgID, args[0], cursor, limit)
			})
			if err != nil {
				return err
			}
			return listOutRaw(FromContext(cmd.Context()).Printer(), listWithoutWriteOnly(items, tokenFields), func(items []gen.RegionProxyToken) output.Table {
				rows := make([][]string, 0, len(items))
				for _, t := range items {
					rows = append(rows, []string{t.Id.String(), formatPtr(t.Name), formatTimePtr(t.ExpiresAt), formatTimePtr(t.LastUsedAt), formatUUIDPtr(t.RotatedFrom), t.CreatedAt.Format(time.RFC3339)})
				}
				return output.Table{Headers: []string{"ID", "NAME", "EXPIRES_AT", "LAST_USED_AT", "ROTATED_FROM", "CREATED_AT"}, Rows: rows}
			})
		},
	}
	addPageFlags(cmd, &flags)
	return cmd
}

func newProxyTokenCreateCmd() *cobra.Command {
	var name, expires string
	var noExpiry bool
	cmd := &cobra.Command{
		Use:   "create <region-id>",
		Short: "Create a token for the region's own proxy",
		Long: "Create a proxy token. Its secret is printed once, here: store it now, the API never returns it again. " +
			"Pass --expires (a whole-second duration such as 720h, or an RFC3339 timestamp) or --no-expiry.\n" +
			orgRegionCredentialHelp + "\nExample:\n  daytona org region proxy-token create <region-id> --name edge --expires 720h",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			expiresAt, never, err := proxyTokenExpiry(expires, noExpiry)
			if err != nil {
				return err
			}
			req := gen.CreateRegionProxyTokenRequest{ExpiresAt: expiresAt, NoExpiry: never}
			if cmd.Flags().Changed("name") {
				if strings.TrimSpace(name) == "" {
					return cerr.Usage("--name must not be blank")
				}
				req.Name = &name
			}
			orgID, mc, err := orgRegionScope(cmd)
			if err != nil {
				return err
			}
			resp, err := mgmt.CreateProxyToken(cmd.Context(), mc, orgID, args[0], req)
			if err != nil {
				return err
			}
			return printCreatedToken(FromContext(cmd.Context()), resp, resp.V.Token, proxyTokenKV(resp.V))
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "display name, 1 to 100 characters")
	cmd.Flags().StringVar(&expires, "expires", "", "expiry as a whole-second Go duration (e.g. 720h) or an RFC3339 timestamp")
	flagPlaceholder(cmd.Flags(), "expires", "DURATION|RFC3339")
	cmd.Flags().BoolVar(&noExpiry, "no-expiry", false, "the token never expires")
	return cmd
}

func newProxyTokenRotateCmd() *cobra.Command {
	var name, expires string
	var noExpiry bool
	var overlap secondsFlag
	overlap.allowZero = true
	cmd := &cobra.Command{
		Use:   "rotate <region-id> <token-id>",
		Short: "Replace a proxy token with a new one",
		Long: "Create a successor for a proxy token. The successor's secret is printed once, here: store it now. " +
			"The replaced token keeps working for --overlap (0 to 24h; default 0, it stops at once), so the proxy can switch over. " +
			"With no or a zero overlap the rotation ends the replaced token at once, so it asks first (--yes or DAYTONA_YES=1 off a terminal). " +
			"Pass the successor's --expires or --no-expiry.\n" +
			orgRegionCredentialHelp + "\nExample:\n  daytona org region proxy-token rotate <region-id> <token-id> --expires 720h --overlap 1h",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			expiresAt, never, err := proxyTokenExpiry(expires, noExpiry)
			if err != nil {
				return err
			}
			req := gen.RotateRegionProxyTokenRequest{ExpiresAt: expiresAt, NoExpiry: never}
			if cmd.Flags().Changed("name") {
				if strings.TrimSpace(name) == "" {
					return cerr.Usage("--name must not be blank")
				}
				req.Name = &name
			}
			if overlap.set {
				req.OverlapSeconds = &overlap.seconds
			}
			// Without an overlap the replaced token stops at once: a revoke.
			endsAtOnce := overlap.seconds == 0
			target := "proxy token " + args[1] + " of region " + args[0] + " (the replaced token stops working at once; --overlap keeps it working)"
			a := FromContext(cmd.Context())
			if endsAtOnce {
				if err := a.PreflightConfirm("rotate", target); err != nil {
					return err
				}
			}
			orgID, mc, err := orgRegionScope(cmd)
			if err != nil {
				return err
			}
			if endsAtOnce {
				if err := a.Confirm("rotate", target); err != nil {
					return err
				}
			}
			resp, err := mgmt.RotateProxyToken(cmd.Context(), mc, orgID, args[0], args[1], req)
			if err != nil {
				return err
			}
			return printCreatedToken(a, resp, resp.V.Token, proxyTokenKV(resp.V))
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "the successor's display name")
	cmd.Flags().StringVar(&expires, "expires", "", "the successor's expiry as a whole-second Go duration (e.g. 720h) or an RFC3339 timestamp")
	flagPlaceholder(cmd.Flags(), "expires", "DURATION|RFC3339")
	cmd.Flags().BoolVar(&noExpiry, "no-expiry", false, "the successor never expires")
	addSecondsFlag(cmd.Flags(), &overlap, "overlap", "0s", "how long the replaced token keeps working")
	return cmd
}

func newProxyTokenDeleteCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "delete <region-id> <token-id>",
		Short: "Delete a proxy token; it stops working at once",
		Long:  "Delete a proxy token. A proxy that authenticates with it is refused from then on.\n" + orgRegionCredentialHelp,
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return confirmedOrgRegionDelete(cmd, "proxy token "+args[1]+" of region "+args[0], func(ctx context.Context, mc *mgmtClient, orgID string) error {
				return mgmt.DeleteProxyToken(ctx, mc, orgID, args[0], args[1])
			}, "id", args[1])
		},
	}
}

func newRegionRunnerCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "runner",
		Short: "Runners enrolled in the organization's own regions",
		Args:  rejectUnknownSubcommand,
		RunE:  func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	cmd.AddCommand(newRegionRunnerListCmd(), newRegionRunnerGetCmd(), newRegionRunnerDeleteCmd(), newRegionRunnerCordonCmd(true), newRegionRunnerCordonCmd(false))
	return cmd
}

func regionRunnerTable(items []gen.OrganizationRunner) output.Table {
	rows := make([][]string, 0, len(items))
	for _, r := range items {
		rows = append(rows, []string{r.Id, r.NodeName, string(r.Status), string(r.AdminState), strconv.FormatInt(r.SandboxCount, 10), formatPtr(r.Version), formatTimePtr(r.LastSeenAt)})
	}
	return output.Table{Headers: []string{"ID", "NODE", "STATUS", "ADMIN_STATE", "SANDBOXES", "VERSION", "LAST_SEEN_AT"}, Rows: rows}
}

func regionRunnerKV(r gen.OrganizationRunner) [][2]string {
	billed := ""
	if r.BilledCores != nil {
		billed = strconv.FormatFloat(*r.BilledCores, 'f', -1, 64)
	}
	return [][2]string{
		{"id", r.Id},
		{"region_id", r.RegionId},
		{"node_name", r.NodeName},
		{"status", string(r.Status)},
		{"admin_state", string(r.AdminState)},
		{"sandbox_count", strconv.FormatInt(r.SandboxCount, 10)},
		{"billed_cores", billed},
		{"version", formatPtr(r.Version)},
		{"last_seen_at", formatTimePtr(r.LastSeenAt)},
		{"enrolled_at", r.EnrolledAt.Format(time.RFC3339)},
		{"updated_at", r.UpdatedAt.Format(time.RFC3339)},
	}
}

func newRegionRunnerListCmd() *cobra.Command {
	var flags pageFlags
	cmd := &cobra.Command{
		Use:   "list <region-id>",
		Short: "List the runners enrolled in a region",
		Long:  "List the runners enrolled in one of the organization's own regions.\n" + orgRegionCredentialHelp,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			orgID, mc, err := orgRegionScope(cmd)
			if err != nil {
				return err
			}
			items, err := mgmtListPage(cmd.Context(), flags, func(ctx context.Context, cursor string, limit int64) (mgmt.Page[gen.OrganizationRunner], error) {
				return mgmt.RegionRunnersPage(ctx, mc, orgID, args[0], cursor, limit)
			})
			if err != nil {
				return err
			}
			return listOutRaw(FromContext(cmd.Context()).Printer(), items, regionRunnerTable)
		},
	}
	addPageFlags(cmd, &flags)
	return cmd
}

func newRegionRunnerGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "get <region-id> <runner-id>",
		Short: "Show one runner of a region",
		Long:  "Show one runner enrolled in one of the organization's own regions.\n" + orgRegionCredentialHelp,
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			orgID, mc, err := orgRegionScope(cmd)
			if err != nil {
				return err
			}
			runner, err := mgmt.GetRegionRunner(cmd.Context(), mc, orgID, args[0], args[1])
			if err != nil {
				return err
			}
			return FromContext(cmd.Context()).Printer().Object(runner, regionRunnerKV(runner.V))
		},
	}
}

func newRegionRunnerDeleteCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "delete <region-id> <runner-id>",
		Short: "Remove a runner from a region",
		Long:  "Remove a runner from one of the organization's own regions. The server refuses while sandboxes still run on it: cordon it and move them first.\n" + orgRegionCredentialHelp,
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return confirmedOrgRegionDelete(cmd, "runner "+args[1]+" of region "+args[0], func(ctx context.Context, mc *mgmtClient, orgID string) error {
				return mgmt.DeleteRegionRunner(ctx, mc, orgID, args[0], args[1])
			}, "id", args[1])
		},
	}
}

func newRegionRunnerCordonCmd(cordon bool) *cobra.Command {
	use, short, long := "uncordon", "Let a runner accept new sandboxes again", "Let a cordoned runner accept new sandboxes again."
	if cordon {
		use, short, long = "cordon", "Stop a runner from accepting new sandboxes", "Stop a runner from accepting new sandboxes; the sandboxes on it keep running."
	}
	return &cobra.Command{
		Use:   use + " <region-id> <runner-id>",
		Short: short,
		Long:  long + "\n" + orgRegionCredentialHelp,
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			orgID, mc, err := orgRegionScope(cmd)
			if err != nil {
				return err
			}
			runner, err := mgmt.SetRegionRunnerCordon(cmd.Context(), mc, orgID, args[0], args[1], cordon)
			if err != nil {
				return err
			}
			return FromContext(cmd.Context()).Printer().Object(runner, regionRunnerKV(runner.V))
		},
	}
}
