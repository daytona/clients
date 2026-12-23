// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/app"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/cli/internal/input"
	"github.com/daytona/clients/cli/internal/workload"
	"github.com/google/uuid"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

func newReservationCreateCommand() *cobra.Command {
	var model, idempotencyKey string
	var count, minCount int
	var periods int32
	var autoRenew, autoRenewWhenEmpty, dryRun bool
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Reserve a Mac",
		Long: "Reserve a Mac of one model in a region (POST /reservations). The SDK twin is reservations.create(…).\n" +
			"Find regions with daytona region list (GET /regions), and models and prices with daytona mac-model list --region '<region>'.\n" +
			"With --count, reserve several Macs of one model in one request (POST /reservations/bulk). The SDK twin is reservations.createBulk(…).\n" +
			"Without --model the region's default model is reserved; an unavailable model is never upgraded to another one.\n" +
			"Without --idempotency-key the CLI sends a fresh key; pass your own to retry without buying a second Mac.\n" +
			"Purchases require confirmation; use --yes to consent without a prompt. --dry-run reserves nothing and needs no confirmation.\n" +
			"Examples:\n" +
			"  " + reservationCreateExample + "\n" +
			"  " + reservationBulkExample + "\n" +
			"  " + reservationMinCountExample + "\n" +
			"  " + reservationDryRunExample,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			a := FromContext(cmd.Context())
			flags := cmd.Flags()
			if err := validateReservationCreateFlags(flags, count, minCount); err != nil {
				return err
			}
			body, err := input.Load(a.Globals.File, os.Stdin, false)
			if err != nil {
				return err
			}
			region, err := reservationRegion(a, body)
			if err != nil {
				return err
			}
			body.Set("region_id", region)
			workload.SetIfChanged(body, flags, "model", "model", model)
			workload.SetIfChanged(body, flags, "auto-renew", "auto_renew", autoRenew)
			workload.SetIfChanged(body, flags, "auto-renew-when-empty", "auto_renew_when_empty", autoRenewWhenEmpty)
			workload.SetIfChanged(body, flags, "periods", "periods", periods)
			requestedPeriods, err := reservationPurchasePeriods(body["periods"])
			if err != nil {
				return err
			}
			if !dryRun {
				quantity := 1
				if flags.Changed("count") {
					quantity = count
				}
				description := fmt.Sprintf("%d 24-hour Mac reservation(s) in %s billed to the organization", quantity, region)
				if requestedPeriods != 1 {
					description = fmt.Sprintf("%d Mac reservation(s) in %s for %d periods each, billed to the organization", quantity, region, requestedPeriods)
				}
				if err := a.Confirm("buy", description); err != nil {
					return err
				}
			}
			client, _, err := a.WorkloadClient(cmd.Context(), pickProject(a))
			if err != nil {
				return err
			}
			if dryRun {
				if !flags.Changed("count") {
					count = 1
				}
				return reservationDryRun(cmd, a, client, body, region, count, requestedPeriods)
			}
			if !flags.Changed("idempotency-key") {
				idempotencyKey = uuid.NewString()
			}
			headers := http.Header{"Idempotency-Key": {idempotencyKey}}
			if flags.Changed("count") {
				workload.SetIfChanged(body, flags, "count", "count", count)
				workload.SetIfChanged(body, flags, "min-count", "min_count", minCount)
				req, err := workload.DecodeBody[gen.CreateReservationsBulkRequest](body)
				if err != nil {
					return err
				}
				var raw json.RawMessage
				if err := client.DoWithHeaders(cmd.Context(), http.MethodPost, "/reservations/bulk", nil, headers, req, &raw); err != nil {
					return withPurchaseKeyHint(err, idempotencyKey)
				}
				batch, err := decodeRaw[gen.MacReservationBatch]("POST /reservations/bulk", raw)
				if err != nil {
					return err
				}
				if err := a.Printer().TableOf(raw, reservationTable(batch.Reservations)); err != nil {
					return err
				}
				if _, err := fmt.Fprintf(a.Stderr, "reserved %d of %d Macs\n", batch.Reserved, batch.Requested); err != nil {
					return err
				}
				return warnChargePending(a, idempotencyKey, batch.Reservations...)
			}
			req, err := workload.DecodeBody[gen.CreateReservationRequest](body)
			if err != nil {
				return err
			}
			var reservation api.Raw[gen.MacReservation]
			if err := client.DoWithHeaders(cmd.Context(), http.MethodPost, "/reservations", nil, headers, req, &reservation); err != nil {
				return withPurchaseKeyHint(err, idempotencyKey)
			}
			if err := a.Printer().Object(reservation, reservationKV(reservation.V)); err != nil {
				return err
			}
			return warnChargePending(a, idempotencyKey, reservation.V)
		},
	}
	f := cmd.Flags()
	f.StringVar(&model, "model", "", "Mac model slug from mac-model list (default: the region's default model; no upgrade)")
	f.IntVar(&count, "count", 0, "how many Macs to reserve, 1 to 100 (calls POST /reservations/bulk; default: one Mac through POST /reservations)")
	f.IntVar(&minCount, "min-count", 0, "the fewest Macs to accept when fewer than --count are free or fit under the organization's Mac reservation limit (default: --count, all or nothing)")
	f.BoolVar(&autoRenew, "auto-renew", false, autoRenewUsage)
	f.BoolVar(&autoRenewWhenEmpty, "auto-renew-when-empty", false, autoRenewWhenEmptyUsage)
	f.Int32Var(&periods, "periods", 1, "how many periods to buy per Mac, up to the region's limit (default: one)")
	f.StringVar(&idempotencyKey, "idempotency-key", "", "a retry with the same key returns the first reservation instead of buying another (default: a fresh key per invocation)")
	f.BoolVar(&dryRun, "dry-run", false, "print the price and the free Macs from GET /mac-catalog and reserve nothing")
	flagPlaceholder(f, "model", "MODEL")
	flagPlaceholder(f, "count", "N")
	flagPlaceholder(f, "min-count", "M")
	flagPlaceholder(f, "periods", "N")
	flagPlaceholder(f, "idempotency-key", "KEY")
	addRegionFlag(cmd, "region whose Macs to reserve (required unless region_id is in --file)")
	addFileFlag(cmd, "")
	return cmd
}

// warnChargePending tells the buyer on stderr not to replace a purchase whose
// payment is still pending, and names the key that repeats it, which the CLI may
// have generated.
func warnChargePending(a *app.App, key string, reservations ...gen.MacReservation) error {
	if !slices.ContainsFunc(reservations, chargePending) {
		return nil
	}
	message := "payment is still pending: do not buy again with a new key; repeat this command later with --idempotency-key " + shellQuote(key)
	if slices.ContainsFunc(reservations, func(r gen.MacReservation) bool {
		return r.Status == gen.MacReservationStatusFailed && !chargePending(r)
	}) {
		message += ", which also tries the failed purchases again"
	}
	_, err := fmt.Fprintln(a.Stderr, message)
	return err
}

// validateReservationCreateFlags refuses flag values the API would answer
// with a 400, before any request. --min-count alone is refused rather than
// read as a bulk purchase of one Mac: the floor only means something below a
// --count.
func validateReservationCreateFlags(flags *pflag.FlagSet, count, minCount int) error {
	if flags.Changed("min-count") && !flags.Changed("count") {
		return cerr.Usage("--min-count needs --count; example: " + reservationMinCountExample)
	}
	if flags.Changed("count") && (count < 1 || count > maxReservationCount) {
		return cerr.Usage("--count must be between 1 and 100; example: daytona reservation create --region '<region>' --count 3")
	}
	if flags.Changed("min-count") && (minCount < 1 || minCount > count) {
		return cerr.Usage("--min-count must be between 1 and --count (%d); example: %s", count, reservationMinCountExample)
	}
	return nil
}

func reservationPurchasePeriods(raw any) (int64, error) {
	var periods int64
	switch value := raw.(type) {
	case nil:
		return 1, nil
	case int32:
		periods = int64(value)
	case json.Number:
		periods, _ = value.Int64()
	}
	if periods < 1 || periods > maxReservationPeriods {
		return 0, cerr.Usage("periods must be an integer from 1 to 30")
	}
	return periods, nil
}

// reservationDryRunResult is `reservation create --dry-run`'s JSON: what the
// purchase would buy and cost, from the region's GET /mac-catalog. The price
// fields are null when pricing is unavailable.
type reservationDryRunResult struct {
	Region      string `json:"region"`
	Model       string `json:"model"`
	Count       int    `json:"count"`
	Available   int64  `json:"available"`
	PeriodCents *int64 `json:"period_cents"`
	TotalCents  *int64 `json:"total_cents"`
}

// reservationDryRun answers `--dry-run` from the regional API endpoint, reached the
// way `mac-model list --region` reaches it. An omitted model uses the region's default.
func reservationDryRun(cmd *cobra.Command, a *app.App, home *api.Client, body input.Body, region string, count int, periods int64) error {
	slug := strings.ToLower(region)
	_, regionCatalog, err := fetchMacCatalog(cmd.Context(), home, slug)
	if err != nil {
		return err
	}
	limit := int64(1)
	if regionCatalog.MaxReservationPeriods != nil {
		limit = int64(*regionCatalog.MaxReservationPeriods)
	}
	if periods > limit {
		return cerr.Usage("region %s supports at most %d reservation period(s) per request", slug, limit)
	}
	modelID := regionCatalog.DefaultModel
	if requested, ok := body["model"].(string); ok && strings.TrimSpace(requested) != "" {
		modelID = strings.TrimSpace(requested)
	}
	at := slices.IndexFunc(regionCatalog.Models, func(m gen.MacCatalogModel) bool { return m.Model.Id == modelID })
	if at < 0 {
		return cerr.Usage("unknown Mac model %q in region %s (see `daytona mac-model list --region %s`)", modelID, slug, slug)
	}
	entry := regionCatalog.Models[at]
	result := reservationDryRunResult{Region: slug, Model: modelID, Count: count, Available: int64(entry.Available)}
	text := fmt.Sprintf("would reserve %d x %s in %s: no price in this region; %d available now", count, modelID, slug, result.Available)
	if entry.Price != nil {
		period := entry.Price.PeriodCents
		hours := entry.Price.PeriodSeconds / 3600
		total := period
		if macPeriods := periods * int64(count); macPeriods > 1 {
			total = macTimeCents(entry.Price.CentsPerHour, macPeriods*entry.Price.PeriodSeconds)
		}
		result.PeriodCents, result.TotalCents = &period, &total
		scope := "the first period"
		if periods != 1 {
			scope = fmt.Sprintf("%d periods", periods)
		}
		text = fmt.Sprintf("would reserve %d x %s in %s: %s per Mac per %d h, %s for %s; %d available now",
			count, modelID, slug, formatCents(period), hours, formatCents(total), scope, result.Available)
	}
	return a.Printer().Raw(text, result)
}

// macTimeCents is the balance that macSeconds of Mac time needs, as
// MacPrice.cents_per_hour in contract/api-openapi.json defines it: the rate
// times the total Mac-hours, rounded up once to a whole cent. It multiplies
// the rate's decimal digits, because the float64 product 1.1 * 720 is just
// above 792 and would round up to 793.
func macTimeCents(centsPerHour float64, macSeconds int64) int64 {
	total, _ := new(big.Rat).SetString(strconv.FormatFloat(centsPerHour, 'f', -1, 64))
	total.Mul(total, big.NewRat(macSeconds, 3600))
	cents, rest := new(big.Int).QuoRem(total.Num(), total.Denom(), new(big.Int))
	if rest.Sign() > 0 {
		cents.Add(cents, big.NewInt(1))
	}
	return cents.Int64()
}

// reservationRegion resolves the purchase region: the --region flag, then the
// --file body. The region is required and has no server
// default, so a missing one is a usage error before any request.
func reservationRegion(a *app.App, body input.Body) (string, error) {
	region := strings.TrimSpace(a.Globals.Region)
	if region == "" {
		if fromFile, ok := body["region_id"].(string); ok {
			region = strings.TrimSpace(fromFile)
		}
	}
	if region == "" {
		return "", cerr.Usage("reservation create needs --region (the region whose Macs to reserve); example: daytona reservation create --region '<region>'")
	}
	return region, nil
}
