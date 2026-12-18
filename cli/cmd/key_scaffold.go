// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/app"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/cli/internal/mgmt"
	"github.com/daytona/clients/cli/internal/output"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"github.com/spf13/cobra"
)

// keyMintInput is what every mint command parses from its common flags.
type keyMintInput struct {
	name           string
	permissions    []string
	expiresAt      *time.Time
	serviceAccount string
	// assignableProjectPermissions is set by an org-key mint's checkMint.
	assignableProjectPermissions []string
}

type keyCommandSpec[CreatedResp any, ListItem any] struct {
	use               string
	short             string
	mintShort         string
	requireName       bool
	listShort         string
	revokeShort       string
	permissionHelp    string
	revokeTargetLabel string
	listHeaders       []string
	allowServiceAcct  bool
	serviceAcctHelp   string
	requireScope      func(*app.App, context.Context) (string, error)
	// mintFlags and revokeFlags register a family's own flags; checkMint
	// runs its local checks before any request is sent.
	mintFlags   func(*cobra.Command)
	checkMint   func(*cobra.Command, *keyMintInput) error
	revokeFlags func(*cobra.Command)
	buildMint   func(context.Context, *app.App, *mgmtClient, string, keyMintInput) (*api.Raw[CreatedResp], error)
	list        func(context.Context, *mgmtClient, string, string, int64) (mgmt.Page[ListItem], error)
	// listTable, when set, renders the list table instead of listHeaders and listRow.
	listTable func([]ListItem) output.Table
	revoke    func(context.Context, *mgmtClient, string, string) error
	// revokeTarget, when set, names what revoke confirms instead of revokeTargetLabel and the id.
	revokeTarget func(id string) string
	// getShort, get and detailKV add a `get <id>` command when get is set.
	getShort  string
	get       func(context.Context, *mgmtClient, string, string) (*api.Raw[ListItem], error)
	detailKV  func(ListItem) [][2]string
	token     func(*CreatedResp) string
	createdKV func(*CreatedResp) [][2]string
	listRow   func(ListItem) []string
}

func newKeyCommand[CreatedResp any, ListItem any](spec keyCommandSpec[CreatedResp, ListItem]) *cobra.Command {
	cmd := &cobra.Command{Use: spec.use, Short: spec.short, GroupID: GroupManagement}
	cmd.AddCommand(newKeyMintCommand(spec), newKeyListCommand(spec), newKeyRevokeCommand(spec))
	if spec.get != nil {
		cmd.AddCommand(newKeyGetCommand(spec))
	}
	return cmd
}

func newKeyMintCommand[CreatedResp any, ListItem any](spec keyCommandSpec[CreatedResp, ListItem]) *cobra.Command {
	var name, permissionCSV, expires, expiresAt, serviceAccount string
	cmd := &cobra.Command{Use: "mint", Short: spec.mintShort, Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if spec.requireName && strings.TrimSpace(name) == "" {
			return cerr.Usage("--name is required")
		}
		permissions, err := splitCSV(permissionCSV, "--permission")
		if err != nil {
			return err
		}
		expiry, err := parseMintExpiry(cmd, expires, expiresAt)
		if err != nil {
			return err
		}
		input := keyMintInput{name: name, permissions: permissions, expiresAt: expiry, serviceAccount: serviceAccount}
		if spec.checkMint != nil {
			if err := spec.checkMint(cmd, &input); err != nil {
				return err
			}
		}
		a := FromContext(cmd.Context())
		ctx := cmd.Context()
		scopeID, err := spec.requireScope(a, ctx)
		if err != nil {
			return err
		}
		mc, err := a.Client(ctx)
		if err != nil {
			return err
		}
		resp, err := spec.buildMint(ctx, a, mc, scopeID, input)
		if err != nil {
			return err
		}
		if a.Format == output.FormatTable {
			if _, err := fmt.Fprintln(a.Stdout, formatTokenOnce(spec.token(&resp.V))); err != nil {
				return err
			}
			return a.Printer().Object(resp, spec.createdKV(&resp.V))
		}
		return a.Printer().Object(resp, nil)
	}}
	cmd.Flags().StringVar(&name, "name", "", "key name")
	addCSVListFlag(cmd.Flags(), &permissionCSV, "permission", spec.permissionHelp)
	cmd.Flags().StringVar(&expires, "expires", "", "expiry as a whole-second Go duration (e.g. 720h) or an RFC3339 timestamp")
	flagPlaceholder(cmd.Flags(), "expires", "DURATION|RFC3339")
	cmd.Flags().StringVar(&expiresAt, "expires-at", "", "same as --expires: an RFC3339 timestamp or a whole-second Go duration from now")
	flagPlaceholder(cmd.Flags(), "expires-at", "RFC3339|DURATION")
	if spec.allowServiceAcct {
		help := spec.serviceAcctHelp
		if help == "" {
			help = "service account id or name to mint this key for"
		}
		cmd.Flags().StringVar(&serviceAccount, "service-account", "", help)
	}
	if spec.mintFlags != nil {
		spec.mintFlags(cmd)
	}
	return cmd
}

// parseMintExpiry reads --expires or --expires-at, which set the same
// expiry: passing both is a usage error.
func parseMintExpiry(cmd *cobra.Command, expires, expiresAt string) (*time.Time, error) {
	if cmd.Flags().Changed("expires") && cmd.Flags().Changed("expires-at") {
		return nil, cerr.Usage("--expires and --expires-at both set the expiry; pass one")
	}
	if cmd.Flags().Changed("expires-at") {
		return parseExpiryFlag("--expires-at", expiresAt)
	}
	return parseOptionalExpiry(expires)
}

func newKeyListCommand[CreatedResp any, ListItem any](spec keyCommandSpec[CreatedResp, ListItem]) *cobra.Command {
	var flags pageFlags
	cmd := &cobra.Command{Use: "list", Short: spec.listShort, Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		a := FromContext(cmd.Context())
		ctx := cmd.Context()
		scopeID, err := spec.requireScope(a, ctx)
		if err != nil {
			return err
		}
		mc, err := a.Client(ctx)
		if err != nil {
			return err
		}
		items, err := mgmtListPage(ctx, flags, func(ctx context.Context, cursor string, limit int64) (mgmt.Page[ListItem], error) {
			return spec.list(ctx, mc, scopeID, cursor, limit)
		})
		if err != nil {
			return err
		}
		return listOutRaw(a.Printer(), items, func(rows []ListItem) output.Table {
			if spec.listTable != nil {
				return spec.listTable(rows)
			}
			tableRows := make([][]string, 0, len(rows))
			for _, row := range rows {
				tableRows = append(tableRows, spec.listRow(row))
			}
			return output.Table{Headers: spec.listHeaders, Rows: tableRows}
		})
	}}
	addPageFlags(cmd, &flags)
	return cmd
}

func newKeyRevokeCommand[CreatedResp any, ListItem any](spec keyCommandSpec[CreatedResp, ListItem]) *cobra.Command {
	cmd := &cobra.Command{Use: "revoke <id>", Short: spec.revokeShort, Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		a := FromContext(cmd.Context())
		target := spec.revokeTargetLabel + " " + args[0]
		if spec.revokeTarget != nil {
			target = spec.revokeTarget(args[0])
		}
		if err := a.Confirm("revoke", target); err != nil {
			return err
		}
		scopeID, err := spec.requireScope(a, cmd.Context())
		if err != nil {
			return err
		}
		mc, err := a.Client(cmd.Context())
		if err != nil {
			return err
		}
		if err := spec.revoke(cmd.Context(), mc, scopeID, args[0]); err != nil {
			return err
		}
		return printAck(a, "id", args[0], "revoked", "")
	}}
	if spec.revokeFlags != nil {
		spec.revokeFlags(cmd)
	}
	return cmd
}

func newKeyGetCommand[CreatedResp any, ListItem any](spec keyCommandSpec[CreatedResp, ListItem]) *cobra.Command {
	return &cobra.Command{Use: "get <id>", Short: spec.getShort, Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		a := FromContext(cmd.Context())
		scopeID, err := spec.requireScope(a, cmd.Context())
		if err != nil {
			return err
		}
		mc, err := a.Client(cmd.Context())
		if err != nil {
			return err
		}
		resp, err := spec.get(cmd.Context(), mc, scopeID, args[0])
		if err != nil {
			return err
		}
		return a.Printer().Object(resp, spec.detailKV(resp.V))
	}}
}

func resolveKeyServiceAccountID(ctx context.Context, a *app.App, mc *mgmtClient, ref string) (*openapi_types.UUID, error) {
	if strings.TrimSpace(ref) == "" {
		return nil, nil
	}
	orgID, err := a.RequireOrg(ctx, pickOrg(a))
	if err != nil {
		return nil, err
	}
	items, err := mgmt.ListServiceAccounts(ctx, mc, orgID)
	if err != nil {
		return nil, err
	}
	acct, err := resolveServiceAccountRef(items, ref)
	if err != nil {
		return nil, err
	}
	return &acct.Id, nil
}
