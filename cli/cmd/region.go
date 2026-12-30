// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/app"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/cli/internal/output"
	"github.com/spf13/cobra"
)

func init() {
	Register(newRegionCommand)
}

// regionListRow is one `region list` row: the catalog row as the API sent it
// plus the price multiplier a create naming the region is billed at, or null
// when the multipliers could not be read.
type regionListRow struct {
	gen.Region
	PriceMultiplier *float64 `json:"price_multiplier"`
	raw             json.RawMessage
}

// MarshalJSON prints the API's region object with price_multiplier added.
func (r regionListRow) MarshalJSON() ([]byte, error) {
	return withField(r.raw, "price_multiplier", r.PriceMultiplier)
}

func newRegionCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "region", Short: "Inspect regions", GroupID: GroupWorkload}
	var classes []string
	list := &cobra.Command{
		Use:   "list",
		Short: "List regions",
		Long:  "List your regions, indenting each region under its parent (not with --class, which can leave out a parent).\nColumns are NAME, ID, PRICE MULTIPLIER, AVAILABLE and CLASSES.\nWhen the project or organization sets a default region, a create that names no region goes there and the table marks it (default); otherwise such a create is placed in a region that accepts automatic placement and no row is marked. JSON and YAML carry default_region_id (null when that region is not listed) and default_region_pinned (whether creates that name no region go to it).\nAVAILABLE says whether a create can name the region; a create can still fail for lack of capacity.\nPRICE MULTIPLIER is the region's rate relative to the base price. It needs a login with read:billing in the selected organization, and shows - otherwise (null in JSON and YAML).\nCLASSES lists the sandbox classes (linux, windows, gpu, macos) a create naming the region can run, as configured, not as currently available; for a region that contains others, the classes of the regions inside it that accept automatic placement. It shows - when the region declares none.\n--class keeps the regions that can run any of the given classes (repeatable or comma-separated), and the regions that declare no classes, which may run any.\nExamples:\n  daytona region list\n  daytona region list --class gpu\n  daytona region list --class gpu,linux",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var wanted []string
			if cmd.Flags().Changed("class") {
				if len(classes) == 0 {
					return cerr.New(cerr.ExitUsage, "--class takes a sandbox class, such as gpu")
				}
				for _, class := range classes {
					class = strings.ToLower(strings.TrimSpace(class))
					if class == "" {
						return cerr.New(cerr.ExitUsage, "--class takes a sandbox class, such as gpu")
					}
					wanted = append(wanted, class)
				}
			}
			a := FromContext(cmd.Context())
			client, _, err := a.WorkloadClient(cmd.Context(), pickProject(a))
			if err != nil {
				return err
			}
			var body json.RawMessage
			if err := client.Do(cmd.Context(), http.MethodGet, "/regions", nil, nil, &body); err != nil {
				return err
			}
			page, err := api.DecodePage[gen.Region](body, "regions")
			if err != nil {
				return fmt.Errorf("decode GET /regions response: %w", err)
			}
			var envelope struct {
				DefaultRegionID     *string `json:"default_region_id"`
				DefaultRegionPinned *bool   `json:"default_region_pinned"`
			}
			if err := json.Unmarshal(body, &envelope); err != nil {
				return fmt.Errorf("decode GET /regions response: %w", err)
			}
			multipliers := regionMultipliers(cmd.Context(), a)
			rows := make([]regionListRow, 0, len(page.Items))
			defaultListed := false
			for _, region := range page.Items {
				if wanted != nil && !regionRunsClass(region.V, wanted) {
					continue
				}
				rows = append(rows, regionListRow{Region: region.V, PriceMultiplier: multiplierFor(multipliers, region.V.Id), raw: region.JSON})
				if envelope.DefaultRegionID != nil && region.V.Id == *envelope.DefaultRegionID {
					defaultListed = true
				}
			}
			if !defaultListed {
				envelope.DefaultRegionID = nil
			}
			out := regionListOutput{List: wholeList(rows), DefaultRegionID: envelope.DefaultRegionID, DefaultRegionPinned: envelope.DefaultRegionPinned}
			marked := envelope.DefaultRegionID
			if envelope.DefaultRegionPinned != nil && !*envelope.DefaultRegionPinned {
				marked = nil
			}
			return a.Printer().TableOf(out, regionListTable(rows, marked, wanted == nil))
		},
	}
	list.Flags().StringSliceVar(&classes, "class", nil, "only regions that can run one of these sandbox classes, client-side (linux, windows, gpu, macos; repeatable or comma-separated)")
	flagPlaceholder(list.Flags(), "class", "CLASS")
	list.Flags().Lookup("class").DefValue = ""
	cmd.AddCommand(list)
	return cmd
}

// regionRunsClass reports whether a create naming region can run any of
// classes. A
// region that declares no classes, whether the list is missing or empty, is
// not filtered out: the API treats both as unconstrained.
func regionRunsClass(region gen.Region, classes []string) bool {
	if region.Classes == nil || len(*region.Classes) == 0 {
		return true
	}
	for _, declared := range *region.Classes {
		for _, class := range classes {
			if strings.EqualFold(strings.TrimSpace(declared), class) {
				return true
			}
		}
	}
	return false
}

// regionClasses renders a region's declared classes, or - when it declares none.
func regionClasses(region gen.Region) string {
	if region.Classes == nil || len(*region.Classes) == 0 {
		return "-"
	}
	return strings.Join(*region.Classes, ",")
}

// regionListOutput is the list envelope plus the catalog's default region
// (null when it is not listed) and whether a create that names no region is
// placed there (false: it is placed in a region that accepts automatic
// placement), as the API sent them.
type regionListOutput struct {
	output.List[regionListRow]
	DefaultRegionID     *string `json:"default_region_id"`
	DefaultRegionPinned *bool   `json:"default_region_pinned"`
}

// regionListTable indents each row under its parents only when indent is set:
// a filtered list can leave a row's parents out.
func regionListTable(items []regionListRow, defaultRegionID *string, indent bool) output.Table {
	table := make([][]string, 0, len(items))
	for _, item := range items {
		name := item.Name
		if indent {
			name = strings.Repeat("  ", len(item.ParentRegionIds)) + name
		}
		if defaultRegionID != nil && item.Id == *defaultRegionID {
			name += " (default)"
		}
		table = append(table, []string{name, item.Id, formatMultiplier(item.PriceMultiplier), strconv.FormatBool(item.Available), regionClasses(item.Region)})
	}
	return output.Table{Headers: []string{"NAME", "ID", "PRICE MULTIPLIER", "AVAILABLE", "CLASSES"}, Rows: table}
}

// regionMultiplierTimeout bounds the optional multiplier lookup, so a slow
// billing route never holds up a list that has already loaded.
var regionMultiplierTimeout = 5 * time.Second

// regionMultipliers reads the selected organization's region price
// multipliers, or nil when they cannot be read. The route admits a login
// session or an organization API key holding read:billing; the CLI reads it
// only with a login session, so a static credential, a missing
// organization, a refusal or a timeout leaves the column empty instead of
// failing the list.
func regionMultipliers(ctx context.Context, a *app.App) map[string]float64 {
	if a.HasExplicitCredential() || a.CredentialSource == "profile-token" || a.CredentialSource == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, regionMultiplierTimeout)
	defer cancel()
	orgID, err := a.RequireOrg(ctx, nil)
	if err != nil {
		return nil
	}
	mc, err := a.Client(ctx)
	if err != nil {
		return nil
	}
	list, err := billingGet[gen.RegionMultiplierList](ctx, mc, billingBasePath(orgID)+"/region-multipliers", nil)
	if err != nil {
		return nil
	}
	out := make(map[string]float64, len(list.RegionMultipliers))
	for _, m := range list.RegionMultipliers {
		out[m.RegionId] = m.Multiplier
	}
	return out
}

// multiplierFor is the multiplier a create naming regionID is billed at: the
// region's own entry, or the base price when no region-specific entry exists.
func multiplierFor(multipliers map[string]float64, regionID string) *float64 {
	if m, ok := multipliers[regionID]; ok {
		return &m
	}
	if m, ok := multipliers["earth"]; ok {
		return &m
	}
	return nil
}

// formatMultiplier renders 1.15 as "1.15" and 1 as "1.0": two decimals at
// most and never a bare integer, matching the dashboard, which also reads a
// non-finite multiplier as the base price.
func formatMultiplier(m *float64) string {
	if m == nil {
		return "-"
	}
	rate := *m
	if math.IsNaN(rate) || math.IsInf(rate, 0) {
		rate = 1
	}
	s := strconv.FormatFloat(rate, 'f', 2, 64)
	return strings.TrimSuffix(s, "0")
}
