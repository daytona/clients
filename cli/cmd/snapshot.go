// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/app"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/cli/internal/input"
	"github.com/daytona/clients/cli/internal/output"
	"github.com/daytona/clients/cli/internal/workload"
	"github.com/spf13/cobra"
)

func init() {
	Register(newSnapshotCommand)
}

func newSnapshotCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "snapshot",
		Short:   "Manage snapshots",
		Long:    "Manage snapshots.\nExamples:\n  daytona snapshot create <sandbox> --name before-upgrade\n  daytona snapshot list --all",
		GroupID: GroupWorkload,
	}
	cmd.AddCommand(newSnapshotCreateCommand(), newSnapshotListCommand(), newSnapshotGetCommand(), newSnapshotDeleteCommand())
	return cmd
}

func newSnapshotCreateCommand() *cobra.Command {
	name := ""
	cmd := &cobra.Command{
		Use:   "create <sandbox>",
		Short: "Create a snapshot",
		Long:  "Create a Linux memory snapshot with memory and disk. For disk-only capture, use `daytona image capture`.\nA sandbox still starting is retried for up to 30 seconds before the snapshot is accepted.\nRequires write:snapshots and write:sandboxes.\nExamples:\n  daytona snapshot create <sandbox> --name before-upgrade",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a := FromContext(cmd.Context())
			home, _, err := a.WorkloadClient(cmd.Context(), pickProject(a))
			if err != nil {
				return err
			}
			resolved, err := workload.ResolveSandbox(cmd.Context(), home, workload.NewCatalogCache(), args[0])
			if err != nil {
				return err
			}
			body, err := input.Load(a.Globals.File, os.Stdin, false)
			if err != nil {
				return err
			}
			workload.SetIfChanged(body, cmd.Flags(), "name", "name", name)
			req, err := workload.DecodeBody[gen.CreateSandboxSnapshotRequest](body)
			if err != nil {
				return err
			}
			if body["name"] == nil {
				return cerr.Usage("--name is required")
			}
			var created api.Raw[gen.AsyncOperation]
			if err := retrySandboxTransition(cmd.Context(), func() error {
				return resolved.Client.Do(cmd.Context(), http.MethodPost, fmt.Sprintf("/sandboxes/%s/snapshots", url.PathEscape(resolved.Detail.Id)), nil, req, &created)
			}); err != nil {
				return err
			}
			return printCreatedSnapshot(cmd.Context(), a, resolved.Client, created)
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "snapshot name")
	// Not MarkFlagRequired: `name` may come from --file (the RunE checks the
	// merged body), and cobra would reject the command before RunE runs.
	addFileFlag(cmd, "")
	addWaitFlags(cmd)
	return cmd
}

func newSnapshotListCommand() *cobra.Command {
	var flags pageFlags
	var name, sandboxID string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List snapshots",
		Long:  "List snapshots.\nExamples:\n  daytona snapshot list --limit 20\n  daytona snapshot list --sandbox <sandbox-id>\n  daytona snapshot list --region us",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			a := FromContext(cmd.Context())
			if cmd.Flags().Changed("sandbox") && strings.TrimSpace(sandboxID) == "" {
				return cerr.Usage("--sandbox is empty").WithHint("pass a sandbox id, or omit --sandbox")
			}
			regionTokens, err := parseSnapshotRegions(a.Globals.Region)
			if err != nil {
				return err
			}
			client, _, err := a.WorkloadClient(cmd.Context(), pickProject(a))
			if err != nil {
				return err
			}
			regionIDs, err := resolveSnapshotRegions(cmd.Context(), client, regionTokens)
			if err != nil {
				return err
			}
			query := func(cursor string) url.Values {
				q := listQuery(flags, cursor)
				// An explicit --name '' is sent as name=, as the Python and TypeScript SDKs send it.
				if cmd.Flags().Changed("name") {
					q.Set("name", name)
				}
				if id := strings.TrimSpace(sandboxID); id != "" {
					q.Set("sandbox_id", id)
				}
				if regionIDs != "" {
					q.Set("region_ids", regionIDs)
				}
				return q
			}
			probe := &searchProbe{}
			fetch := func(ctx context.Context, cursor string) (output.List[api.Raw[gen.SnapshotListItem]], error) {
				if regionIDs != "" {
					return getRawList[gen.SnapshotListItem](ctx, client, "/snapshots/search", query(cursor), "snapshots")
				}
				// A deployment with search serves the list from it.
				if list, served, err := getRawSearchPage[gen.SnapshotListItem](ctx, probe, client, "/snapshots/search", query(cursor), "snapshots"); served {
					return list, err
				}
				return getRawList[gen.SnapshotListItem](ctx, client, "/snapshots", query(cursor), "snapshots")
			}
			var list output.List[api.Raw[gen.SnapshotListItem]]
			if flags.all {
				list, err = collectPaged(cmd.Context(), flags.cursor, fetch)
			} else {
				list, err = fetch(cmd.Context(), flags.cursor)
			}
			if err != nil {
				return err
			}
			return listOutRaw(a.Printer(), list, func(items []gen.SnapshotListItem) output.Table {
				rows := make([][]string, 0, len(items))
				for _, item := range items {
					rows = append(rows, []string{item.Id, item.Name, string(item.Kind), item.Status, item.RegionId, item.CreatedAt.Format(time.RFC3339)})
				}
				return output.Table{Headers: []string{"ID", "NAME", "KIND", "STATUS", "REGION", "CREATED"}, Rows: rows}
			})
		},
	}
	addPageFlags(cmd, &flags)
	addRegionFlag(cmd, "filter by snapshot home region (comma-separated for multiple; a broader region such as earth matches every region inside it); requires search")
	cmd.Flags().StringVar(&name, "name", "", "filter by exact snapshot name (an explicit empty name is sent as name=, as the Python and TypeScript SDKs send it)")
	cmd.Flags().StringVar(&sandboxID, "sandbox", "", "filter by source sandbox id")
	return cmd
}

func parseSnapshotRegions(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	tokens := make([]string, 0, len(parts))
	for _, part := range parts {
		token := strings.TrimSpace(part)
		if token == "" {
			return nil, cerr.Usage("--region contains an empty region")
		}
		tokens = append(tokens, token)
	}
	return tokens, nil
}

func resolveSnapshotRegions(ctx context.Context, client *api.Client, tokens []string) (string, error) {
	if len(tokens) == 0 {
		return "", nil
	}
	cat, err := workload.NewCatalogCache().Fetch(ctx, client)
	if err != nil {
		return "", err
	}
	ids := make([]string, 0, len(tokens))
	seen := make(map[string]struct{}, len(tokens))
	for _, token := range tokens {
		selected := cat.Find(token)
		if selected == nil {
			return "", cerr.Usage("unknown region %q", token).WithHint("`daytona region list` shows the regions")
		}
		if _, dup := seen[selected.Id]; dup {
			continue
		}
		seen[selected.Id] = struct{}{}
		ids = append(ids, selected.Id)
	}
	return strings.Join(ids, ","), nil
}

func newSnapshotGetCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "get <id-or-name>",
		Short: "Get one snapshot",
		Long:  "Get one snapshot by its id or its name. The name search is reserved for the search route: read a snapshot named search by its id.\nExamples:\n  daytona snapshot get <id>\n  daytona snapshot get saved-state",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			// A usage error, so before any credential or profile work.
			if err := refuseSearchName("snapshot", args[0]); err != nil {
				return err
			}
			a := FromContext(cmd.Context())
			client, _, err := a.WorkloadClient(cmd.Context(), pickProject(a))
			if err != nil {
				return err
			}
			var snapshot api.Raw[gen.Snapshot]
			if err := client.Do(cmd.Context(), http.MethodGet, "/snapshots/"+url.PathEscape(args[0]), nil, nil, &snapshot); err != nil {
				return err
			}
			return a.Printer().Object(snapshot, snapshotKV(snapshot.V))
		},
	}
}

func newSnapshotDeleteCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "delete <id-or-name>",
		Short: "Delete a snapshot",
		Long:  "Delete a snapshot by id or name; the acknowledgement repeats the reference as given.\nA 409 SANDBOX_TRANSITION_IN_PROGRESS (the only sandboxes still using it are being deleted) is retried for up to 30 seconds; a plain 409 CONFLICT fails at once.\nExample:\n  daytona snapshot delete <id-or-name> --yes",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a := FromContext(cmd.Context())
			if err := a.Confirm("delete", args[0]); err != nil {
				return err
			}
			client, _, err := a.WorkloadClient(cmd.Context(), pickProject(a))
			if err != nil {
				return err
			}
			if err := retrySandboxTransition(cmd.Context(), func() error {
				return client.Do(cmd.Context(), http.MethodDelete, "/snapshots/"+url.PathEscape(args[0]), nil, nil, nil)
			}); err != nil {
				return err
			}
			return printAck(a, "ref", args[0], "deleted", "")
		},
	}
}

func printCreatedSnapshot(ctx context.Context, a *app.App, client *api.Client, raw api.Raw[gen.AsyncOperation]) error {
	created := raw.V
	if a.Globals.NoWait {
		return a.Printer().Object(raw, [][2]string{{"id", created.Id}, {"status", created.Status}})
	}
	timeout, err := workload.ParseTimeout(a.Globals.Timeout)
	if err != nil {
		return err
	}
	snapshot, err := workload.WaitForSnapshot(ctx, client, created.Id, timeout)
	if err != nil {
		return err
	}
	return a.Printer().Object(snapshot, snapshotKV(snapshot.V))
}

func snapshotKV(snapshot gen.Snapshot) [][2]string {
	return [][2]string{{"id", snapshot.Id}, {"name", snapshot.Name}, {"kind", string(snapshot.Kind)}, {"status", snapshot.Status}, {"region", snapshot.RegionId}, {"available_in", strings.Join(snapshot.RegionIds, ",")}}
}
