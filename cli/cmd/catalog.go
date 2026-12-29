// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/cli/internal/output"
	"github.com/daytona/clients/cli/internal/regions"
	"github.com/daytona/clients/cli/internal/workload"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"github.com/spf13/cobra"
)

type pageFlags struct {
	limit  int64
	cursor string
	all    bool
}

// maxPageLimit is the largest page the API serves.
const maxPageLimit = 200

func addPageFlags(cmd *cobra.Command, flags *pageFlags) {
	flags.limit = 100
	cmd.Flags().Var(&limitFlag{target: &flags.limit, max: maxPageLimit}, "limit", fmt.Sprintf("max items to return, 1 to %d", maxPageLimit))
	cmd.Flags().StringVar(&flags.cursor, "cursor", "", "opaque continuation token")
	cmd.Flags().BoolVar(&flags.all, "all", false, "follow every page until exhausted")
}

// limitFlag is an integer page size validated while flags are parsed, so an
// out-of-range --limit is a usage error (exit 2) before anything is sent.
type limitFlag struct {
	target *int64
	max    int64
}

func (f *limitFlag) String() string { return strconv.FormatInt(*f.target, 10) }

func (f *limitFlag) Type() string { return "int" }

func (f *limitFlag) Set(raw string) error {
	n, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		return fmt.Errorf("want an integer from 1 to %d", f.max)
	}
	if n < 1 || n > f.max {
		return fmt.Errorf("must be between 1 and %d", f.max)
	}
	*f.target = n
	return nil
}

func wholeList[T any](items []T) output.List[T] {
	return output.List[T]{Items: items}
}

func jsonCell(v any) string {
	if v == nil {
		return ""
	}
	return strings.TrimSpace(marshalJSONCell(v))
}

func marshalJSONCell(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func formatPtr[T ~string](value *T) string {
	if value == nil {
		return ""
	}
	return string(*value)
}

func formatTimePtr(value *time.Time) string {
	if value == nil {
		return ""
	}
	return value.Format(time.RFC3339)
}

func formatUUIDPtr(value *openapi_types.UUID) string {
	if value == nil {
		return ""
	}
	return value.String()
}

func init() {
	Register(newCPUTypeListCommand)
	Register(newMacModelListCommand)
}

func newCPUTypeListCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "cpu-type",
		Short:   "Inspect the CPU type catalog",
		GroupID: GroupWorkload,
	}
	list := &cobra.Command{
		Use:   "list",
		Short: "List CPU types",
		Long: "List CPU types from the CPU catalog.\n\n" +
			"With --region, also show which types are available in that region:\n" +
			"AVAILABLE is \"exact\" when the requested type is available, \"fallback\" when a\n" +
			"higher tier of the same architecture serves it, and \"-\" when nothing does.\n\n" +
			"Under the table, each covered region's default architecture and type for a create\n" +
			"that names no CPU type; JSON and YAML carry the catalog's regions and arches next to items.\n" +
			"Examples:\n" +
			"  daytona cpu-type list\n" +
			"  daytona cpu-type list --region region-a",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var slug string
			// Gate on flag presence, not on the value: `--region ""` is a usage
			// error like `--region "  "`, never a silent fall-through to the
			// unscoped catalog listing.
			if cmd.Flags().Changed("region") {
				var err error
				if slug, err = catalogRegionSlug(regionFlag(cmd)); err != nil {
					return err
				}
			}
			a := FromContext(cmd.Context())
			home, _, err := a.WorkloadClient(cmd.Context(), pickProject(a))
			if err != nil {
				return err
			}
			client := home
			var query url.Values
			if slug != "" {
				if client, err = catalogClient(cmd.Context(), home, workload.NewCatalogCache(), slug); err != nil {
					return err
				}
				query = url.Values{"region_ids": {slug}}
			}
			var body json.RawMessage
			if err := client.Do(cmd.Context(), http.MethodGet, "/cpu-catalog", query, nil, &body); err != nil {
				return err
			}
			resp, err := decodeRaw[gen.CpuCatalog]("GET /cpu-catalog", body)
			if err != nil {
				return err
			}
			if slug != "" {
				if err := requireCatalogRegion("/cpu-catalog", cpuCatalogRegionIDs(resp), slug); err != nil {
					return err
				}
			}
			out, err := newCPUCatalogOutput(body)
			if err != nil {
				return err
			}
			items := api.Values(out.Items)
			table := cpuCatalogTable(items, slug)
			if slug == "" {
				rows := make([][]string, 0, len(items))
				for _, item := range items {
					rows = append(rows, []string{item.Id, item.Name, string(item.CpuArch), strconv.Itoa(int(item.Tier))})
				}
				table = output.Table{Headers: []string{"ID", "NAME", "ARCH", "TIER"}, Rows: rows}
			}
			p := a.Printer()
			if err := p.TableOf(out, table); err != nil {
				return err
			}
			if p.Format == output.FormatTable {
				printCPURegionDefaults(p.W, resp.Regions)
			}
			return nil
		},
	}
	addRegionFlag(list, "region slug: show availability from GET /cpu-catalog")
	cmd.AddCommand(list)
	return cmd
}

func newMacModelListCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "mac-model",
		Short:   "Inspect the Mac model catalog",
		GroupID: GroupWorkload,
	}
	list := &cobra.Command{
		Use:   "list",
		Short: "List registered Mac models",
		Long: "List registered Mac models.\n" +
			"Find regions with daytona region list (GET /regions).\n" +
			"With --region, also show availability and prices per model and the maximum reservation periods per request.\n" +
			"Examples:\n" +
			"  daytona mac-model list\n" +
			"  daytona mac-model list --region '<region>'",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var slug string
			// As in `cpu-type list`: `--region ""` is a usage error, never the
			// registry listing.
			if cmd.Flags().Changed("region") {
				var err error
				if slug, err = catalogRegionSlug(regionFlag(cmd)); err != nil {
					return err
				}
			}
			a := FromContext(cmd.Context())
			client, _, err := a.WorkloadClient(cmd.Context(), pickProject(a))
			if err != nil {
				return err
			}
			if slug != "" {
				entries, regionCatalog, err := fetchMacCatalog(cmd.Context(), client, slug)
				if err != nil {
					return err
				}
				out := struct {
					output.List[json.RawMessage]
					MaxReservationPeriods *int32 `json:"max_reservation_periods,omitempty"`
				}{wholeList(entries), regionCatalog.MaxReservationPeriods}
				return a.Printer().TableOf(out, macCatalogTable(regionCatalog))
			}
			list, err := getRawWhole[gen.MacModel](cmd.Context(), client, "/mac-models", nil, "mac_models")
			if err != nil {
				return err
			}
			return listOutRaw(a.Printer(), list, func(items []gen.MacModel) output.Table {
				rows := make([][]string, 0, len(items))
				for _, item := range items {
					rows = append(rows, macModelRow(item))
				}
				return output.Table{Headers: macModelHeaders, Rows: rows}
			})
		},
	}
	addRegionFlag(list, "region slug: also show availability, prices and the reservation period limit")
	cmd.AddCommand(list)
	return cmd
}

var macModelHeaders = []string{"ID", "NAME", "CORES", "MEMORY_MIB", "DISK_MIB", "SANDBOX_DISK_MIB", "MAX_SANDBOXES", "DEFAULT_SIZE"}

func macModelRow(item gen.MacModel) []string {
	return []string{
		item.Id, item.Name, strconv.Itoa(int(item.Cores)), strconv.Itoa(int(item.MemoryMib)), strconv.Itoa(int(item.DiskMib)),
		strconv.Itoa(int(item.SandboxDiskMib)), strconv.Itoa(int(item.MaxSandboxes)), macDefaultSizeCell(item),
	}
}

func macDefaultSizeCell(item gen.MacModel) string {
	if item.DefaultSize != nil {
		return fmt.Sprintf("%d cores / %d MiB / %d MiB disk", item.DefaultSize.Cores, item.DefaultSize.MemoryMib, item.DefaultSize.DiskMib)
	}
	return "-"
}

// macCatalogTable renders one region of `GET /mac-catalog`: the registry
// columns plus AVAILABLE and the prices, `-` when pricing is unavailable.
func macCatalogTable(region gen.MacCatalogRegion) output.Table {
	rows := make([][]string, 0, len(region.Models))
	maxPeriods := "-"
	if region.MaxReservationPeriods != nil {
		maxPeriods = strconv.Itoa(int(*region.MaxReservationPeriods))
	}
	for _, entry := range region.Models {
		perHour, perPeriod, perTerm := "-", "-", "-"
		if entry.Price != nil {
			perHour = formatCentsPerHour(float64(entry.Price.CentsPerHour))
			perPeriod = formatCents(entry.Price.PeriodCents)
			perTerm = formatTermPrices(entry.Price.TermPrices)
		}
		rows = append(rows, append(macModelRow(entry.Model), strconv.FormatInt(int64(entry.Available), 10), perHour, perPeriod, maxPeriods, perTerm))
	}
	return output.Table{Headers: append(slices.Clone(macModelHeaders), "AVAILABLE", "PRICE_PER_HOUR", "PRICE_PER_PERIOD", "MAX_RESERVATION_PERIODS", "PRICE_PER_TERM"), Rows: rows}
}

// formatTermPrices prints the price of each term on sale as `<days>d:<price>`,
// comma-separated (`1d:$32.39,30d:$971.43`); `-` when no term is on sale.
func formatTermPrices(prices *[]gen.MacTermPrice) string {
	if prices == nil || len(*prices) == 0 {
		return "-"
	}
	cells := make([]string, 0, len(*prices))
	for _, price := range *prices {
		cells = append(cells, fmt.Sprintf("%dd:%s", price.Days, formatCents(price.TermCents)))
	}
	return strings.Join(cells, ",")
}

// includedMacRegion checks the project on the exact endpoint that will receive
// the create or start. An unavailable or older catalog grants no exemption.
func includedMacRegion(ctx context.Context, client *api.Client, requested *string) (string, error) {
	var query url.Values
	if requested != nil {
		query = url.Values{"region_ids": {*requested}}
	}
	var catalog gen.MacCatalog
	if err := client.Do(ctx, http.MethodGet, "/mac-catalog", query, nil, &catalog); err != nil {
		switch cerr.ExitCode(err) {
		case cerr.ExitAuth, cerr.ExitForbidden:
			return "", err
		}
		return "", nil
	}
	var included string
	excluded := false
	for _, region := range catalog.Regions {
		if requested != nil && region.Id != *requested {
			continue
		}
		if region.Included == nil {
			continue
		}
		if region.Id == "" {
			return "", nil
		}
		if !*region.Included {
			excluded = true
			continue
		}
		if included != "" {
			return "", nil
		}
		included = region.Id
	}
	if included == "" && excluded {
		return "", cerr.Usage("Macs are not included in this project").WithHint("use a project that includes Macs")
	}
	if included != "" {
		for _, region := range catalog.Regions {
			if region.Id == included && (region.Included == nil || !*region.Included) {
				return "", nil
			}
		}
	}
	return included, nil
}

// A replacement login credential must prove inclusion before the transport
// replays the write. Restore ordinary refresh for subsequent detail reads.
func submitWithMacInclusion(client *api.Client, region string, submit func() error) error {
	exchange := client.OnUnauthorized
	if region == "" || exchange == nil {
		return submit()
	}
	var checkErr error
	client.OnUnauthorized = func(ctx context.Context, rejected string) (string, error) {
		fresh, err := exchange(ctx, rejected)
		if err != nil || fresh == "" || fresh == rejected {
			return fresh, err
		}
		replacement := client.WithoutExchange()
		replacement.Credential = fresh
		checked, err := includedMacRegion(ctx, replacement, &region)
		if err != nil {
			checkErr = err
		} else if checked != region {
			checkErr = cerr.Usage("could not confirm that Macs are included in %s after refreshing your login", region).
				WithHint("check your project and region before retrying")
		}
		if checkErr != nil {
			return "", checkErr
		}
		return fresh, nil
	}
	defer func() { client.OnUnauthorized = exchange }()
	client.RearmUnauthorized()
	err := submit()
	// The transport otherwise returns the original 401 or 403 on exchange failure.
	if checkErr != nil {
		return checkErr
	}
	return err
}

// fetchMacCatalog reads `GET /mac-catalog` from a regional API endpoint,
// as `cpu-type list --region` reads `GET /cpu-catalog`, and returns that
// region's model entries as received (JSON output keeps their nulls) with the
// typed region for the table.
func fetchMacCatalog(ctx context.Context, home *api.Client, slug string) ([]json.RawMessage, gen.MacCatalogRegion, error) {
	client, err := catalogClient(ctx, home, workload.NewCatalogCache(), slug)
	if err != nil {
		return nil, gen.MacCatalogRegion{}, err
	}
	var raw json.RawMessage
	if err := client.Do(ctx, http.MethodGet, "/mac-catalog", url.Values{"region_ids": {slug}}, nil, &raw); err != nil {
		return nil, gen.MacCatalogRegion{}, err
	}
	resp, err := decodeRaw[gen.MacCatalog]("GET /mac-catalog", raw)
	if err != nil {
		return nil, gen.MacCatalogRegion{}, err
	}
	var rawRegions struct {
		Regions []struct {
			ID     string            `json:"id"`
			Models []json.RawMessage `json:"models"`
		} `json:"regions"`
	}
	if err := json.Unmarshal(raw, &rawRegions); err != nil {
		return nil, gen.MacCatalogRegion{}, cerr.Wrap(cerr.ExitFailure, err, "GET /mac-catalog: decode response: %v", err)
	}
	ids := make([]string, 0, len(resp.Regions))
	for i, r := range resp.Regions {
		if r.Id == slug {
			if limit := r.MaxReservationPeriods; limit != nil && (*limit < 1 || *limit > maxReservationPeriods) {
				return nil, gen.MacCatalogRegion{}, cerr.New(cerr.ExitFailure, "Mac catalog response max_reservation_periods must be between 1 and %d", maxReservationPeriods)
			}
			entries := []json.RawMessage{}
			if i < len(rawRegions.Regions) && rawRegions.Regions[i].ID == slug {
				entries = append(entries, rawRegions.Regions[i].Models...)
			}
			return entries, r, nil
		}
		ids = append(ids, r.Id)
	}
	return nil, gen.MacCatalogRegion{}, requireCatalogRegion("/mac-catalog", ids, slug)
}

// decodeRaw types a response body read as json.RawMessage. Commands whose
// JSON output is the API body verbatim print the raw body and render tables
// from the typed value: re-encoding the generated type drops null fields.
func decodeRaw[T any](what string, raw json.RawMessage) (T, error) {
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		return v, cerr.Wrap(cerr.ExitFailure, err, "%s: decode response: %v", what, err)
	}
	return v, nil
}

// formatCents prints whole cents as dollars: 1234 is `$12.34`.
func formatCents(cents int64) string {
	return fmt.Sprintf("$%d.%02d", cents/100, cents%100)
}

// formatCentsPerHour prints billing's fractional cents-per-hour rate as
// dollars without rounding it: 123.45 is `$1.2345`. It moves the decimal
// point in the rate's shortest decimal form, since dividing the float by 100
// can print digits the rate does not have.
func formatCentsPerHour(cents float64) string {
	whole, frac, _ := strings.Cut(strconv.FormatFloat(cents, 'f', -1, 64), ".")
	whole = strings.Repeat("0", max(0, 3-len(whole))) + whole
	frac = whole[len(whole)-2:] + frac
	return "$" + whole[:len(whole)-2] + "." + frac
}

// catalogRegionSlug trims and lowercases --region so the query and AVAILABLE
// comparison use the same slug. The AVAILABLE column describes one region,
// so a comma-separated list is a usage error.
func catalogRegionSlug(raw string) (string, error) {
	if strings.Contains(raw, ",") {
		return "", cerr.New(cerr.ExitUsage, "--region takes one region slug")
	}
	slug := strings.ToLower(strings.TrimSpace(raw))
	if slug == "" {
		return "", cerr.New(cerr.ExitUsage, "--region takes one region slug")
	}
	return slug, nil
}

// catalogClient picks the regional API endpoint that answers a catalog (`GET
// /cpu-catalog`, `GET /mac-catalog`) for `slug` the way sandbox routing does
// (`regions.BaseFor` over the `GET /regions` catalog): an API endpoint answers
// 409 for a region it does not serve. A region
// that publishes no `api_base_url` is served by the default API and keeps
// the home client. A slug the catalog does not list is refused here with the
// same exit code the server's 400 would carry, before any catalog request.
func catalogClient(ctx context.Context, home *api.Client, cache *workload.CatalogCache, slug string) (*api.Client, error) {
	cat, err := cache.Fetch(ctx, home)
	if err != nil {
		return nil, err
	}
	selected := cat.Find(slug)
	if selected == nil {
		return nil, cerr.New(cerr.ExitUsage, "unknown region %q (see `daytona region list`)", slug)
	}
	return home.WithBaseURL(regions.BaseFor(*selected, home.BaseURL)), nil
}

func cpuCatalogRegionIDs(resp gen.CpuCatalog) []string {
	ids := make([]string, 0, len(resp.Regions))
	for _, r := range resp.Regions {
		ids = append(ids, r.Id)
	}
	return ids
}

// cpuCatalogOutput is the list envelope of `GET /cpu-catalog`'s CPU types plus
// the catalog-level `regions` (each region's default architecture and type)
// and `arches`, as the API sent them.
type cpuCatalogOutput struct {
	output.List[api.Raw[gen.CpuType]]
	Regions json.RawMessage `json:"regions"`
	Arches  json.RawMessage `json:"arches"`
}

func newCPUCatalogOutput(body json.RawMessage) (cpuCatalogOutput, error) {
	page, err := api.DecodePage[gen.CpuType](body, "cpu_types")
	if err != nil {
		return cpuCatalogOutput{}, cerr.Wrap(cerr.ExitFailure, err, "GET /cpu-catalog: decode response: %v", err)
	}
	var catalog struct {
		Regions json.RawMessage `json:"regions"`
		Arches  json.RawMessage `json:"arches"`
	}
	if err := json.Unmarshal(body, &catalog); err != nil {
		return cpuCatalogOutput{}, cerr.Wrap(cerr.ExitFailure, err, "GET /cpu-catalog: decode response: %v", err)
	}
	return cpuCatalogOutput{List: output.List[api.Raw[gen.CpuType]]{Items: page.Items}, Regions: catalog.Regions, Arches: catalog.Arches}, nil
}

// printCPURegionDefaults writes, under the table, what a create that names
// no CPU type gets in each region the catalog covers.
func printCPURegionDefaults(w io.Writer, regionDefaults []gen.CpuCatalogRegion) {
	if len(regionDefaults) == 0 {
		return
	}
	fmt.Fprintln(w, "\nDefaults for a create that names no CPU type:")
	for _, r := range regionDefaults {
		line := fmt.Sprintf("  %s: %s", r.Id, r.DefaultArch)
		if r.DefaultType != nil && *r.DefaultType != "" {
			line += ", " + *r.DefaultType
		}
		fmt.Fprintln(w, output.SanitizeLine(line))
	}
}

// requireCatalogRegion refuses a catalog answer whose regions (`ids`) do not
// include `slug`. The server rejects an unknown or unhosted region before
// answering, so this only fires on a server defect — but a 200 for some
// other region would otherwise render every row as `-` and look like a true
// answer.
func requireCatalogRegion(path string, ids []string, slug string) error {
	if slices.Contains(ids, slug) {
		return nil
	}
	answered := "no regions"
	if len(ids) > 0 {
		answered = strings.Join(ids, ", ")
	}
	return cerr.New(cerr.ExitFailure, "GET %s did not answer for region %s (it covered %s)", path, slug, answered)
}

// cpuCatalogTable renders `GET /cpu-catalog` for one region: the four
// registry columns plus AVAILABLE — `exact` when the type is available in `region`,
// `fallback` when a higher same-arch tier serves it, `-`
// otherwise.
func cpuCatalogTable(items []gen.CpuType, region string) output.Table {
	rows := make([][]string, 0, len(items))
	for _, item := range items {
		rows = append(rows, []string{item.Id, item.Name, string(item.CpuArch), strconv.Itoa(int(item.Tier)), cpuAvailability(item, region)})
	}
	return output.Table{Headers: []string{"ID", "NAME", "ARCH", "TIER", "AVAILABLE"}, Rows: rows}
}

func cpuAvailability(item gen.CpuType, region string) string {
	if slices.Contains(item.ExactRegionIds, region) {
		return "exact"
	}
	if slices.Contains(item.FallbackRegionIds, region) {
		return "fallback"
	}
	return "-"
}

func listQuery(flags pageFlags, cursor string) url.Values {
	query := url.Values{}
	if flags.limit > 0 {
		query.Set("limit", strconv.FormatInt(flags.limit, 10))
	}
	if cursor != "" {
		query.Set("cursor", cursor)
	}
	return query
}

// regionFlag is the --region value as given.
func regionFlag(cmd *cobra.Command) string {
	f := cmd.Flags().Lookup("region")
	if f == nil {
		return ""
	}
	return f.Value.String()
}
