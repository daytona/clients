// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/stretchr/testify/require"
)

func TestReservationCreate_sendsModelRegionAndKey(t *testing.T) {
	stdout, _, err := runCLIWithOutput(t, "table", []string{
		"reservation", "create", "--yes", "--region", "region-a", "--model", "m4pro-12c-24g", "--auto-renew=false",
		"--periods", "2", "--auto-renew-when-empty=false", "--idempotency-key", "nightly-mac",
	}, []expectedRequest{{
		method:   http.MethodPost,
		path:     "/reservations",
		status:   201,
		bodyJSON: `{"region_id":"region-a","model":"m4pro-12c-24g","auto_renew":false,"periods":2,"auto_renew_when_empty":false}`,
		response: macReservationFixture(`"m4pro-12c-24g"`, m4proCapacity),
		check: func(t *testing.T, r *http.Request, _ []byte) {
			require.Equal(t, "nightly-mac", r.Header.Get("Idempotency-Key"))
		},
	}})
	require.NoError(t, err)
	rows := objectRows(t, stdout)
	require.Equal(t, "m4pro-12c-24g", rows["model"])
	require.Equal(t, "5", rows["cores_used"])
	require.Equal(t, "12", rows["cores_total"])
	require.Equal(t, "8192", rows["memory_mib_used"])
	require.Equal(t, "24576", rows["memory_mib_total"])
	require.Equal(t, "81920", rows["disk_mib_used"])
	require.Equal(t, "122880", rows["disk_mib_total"])
}

// Without --model the body omits it (the region's default model); without
// --idempotency-key each invocation sends one fresh key.
func TestReservationCreate_defaultsAndFileRegion(t *testing.T) {
	bodyPath := filepath.Join(t.TempDir(), "reservation.json")
	require.NoError(t, os.WriteFile(bodyPath, []byte(`{"region_id":"region-a"}`), 0o600))
	var key string
	_, _, err := runCLI(t, []string{"reservation", "create", "--yes", "--file", bodyPath}, []expectedRequest{{
		method:   http.MethodPost,
		path:     "/reservations",
		status:   201,
		bodyJSON: `{"region_id":"region-a"}`,
		response: macReservationFixture(`"m4-10c-16g"`, m4Capacity),
		check: func(t *testing.T, r *http.Request, _ []byte) {
			key = r.Header.Get("Idempotency-Key")
		},
	}})
	require.NoError(t, err)
	require.NotEmpty(t, key)

	// An explicit --region wins over the file's.
	_, _, err = runCLI(t, []string{"reservation", "create", "--yes", "--file", bodyPath, "--region", "region-b"}, []expectedRequest{{
		method:   http.MethodPost,
		path:     "/reservations",
		status:   201,
		bodyJSON: `{"region_id":"region-b"}`,
		response: macReservationFixture(`"m4-10c-16g"`, m4Capacity),
		check: func(t *testing.T, r *http.Request, _ []byte) {
			require.NotEmpty(t, r.Header.Get("Idempotency-Key"))
			require.NotEqual(t, key, r.Header.Get("Idempotency-Key"))
		},
	}})
	require.NoError(t, err)
}

func TestReservationCreate_needsRegion(t *testing.T) {
	_, _, err := runCLI(t, []string{"reservation", "create", "--model", "m4-10c-16g"}, nil)
	require.Error(t, err)
	require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
	require.Equal(t, "error: reservation create needs --region (the region whose Macs to reserve); example: daytona reservation create --region '<region>'\n", stderrOf(err))
}

// --count buys through POST /reservations/bulk: the table is the
// `reservation list` table, the count line goes to stderr, and JSON is the
// API body.
func TestReservationCreate_countBuysInBulk(t *testing.T) {
	// The second reservation carries an explicit null, which JSON output keeps.
	batch := `{"requested":3,"reserved":2,"reservations":[` + macReservationFixture(`"m4pro-12c-24g"`, m4proCapacity) + `,` +
		strings.Replace(macReservationFixture(`"m4pro-12c-24g"`, m4proCapacity), `"model":`, `"ended_at":null,"model":`, 1) + `]}`
	bulk := expectedRequest{
		method:   http.MethodPost,
		path:     "/reservations/bulk",
		status:   201,
		bodyJSON: `{"region_id":"region-a","model":"m4pro-12c-24g","count":3,"min_count":2,"periods":30,"auto_renew_when_empty":true}`,
		response: batch,
		check: func(t *testing.T, r *http.Request, _ []byte) {
			require.Equal(t, "nightly-macs", r.Header.Get("Idempotency-Key"))
		},
	}
	args := []string{"reservation", "create", "--yes", "--region", "region-a", "--model", "m4pro-12c-24g", "--count", "3", "--min-count", "2",
		"--periods", "30", "--auto-renew-when-empty", "--idempotency-key", "nightly-macs"}
	stdout, stderr, err := runCLIWithOutput(t, "table", args, []expectedRequest{bulk})
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	require.Len(t, lines, 3)
	require.Equal(t, []string{"ID", "REGION", "MODEL", "STATUS", "CORES_USED", "CORES_TOTAL", "MEMORY_MIB_USED", "MEMORY_MIB_TOTAL", "DISK_MIB_USED", "DISK_MIB_TOTAL", "AUTO_RENEW", "AUTO_RENEW_WHEN_EMPTY", "PERIOD_END"}, strings.Fields(lines[0]))
	require.Equal(t, []string{"region-a:res-1", "region-a", "m4pro-12c-24g", "active", "5", "12", "8192", "24576", "81920", "122880", "true", "-", "2026-10-02T00:00:00Z"}, strings.Fields(lines[1]))
	require.Equal(t, "reserved 2 of 3 Macs\n", stderr)

	stdout, _, err = runCLI(t, args, []expectedRequest{bulk})
	require.NoError(t, err)
	require.JSONEq(t, batch, stdout)

	// Without --idempotency-key each invocation sends one fresh key.
	var keys []string
	fresh := expectedRequest{
		method: http.MethodPost, path: "/reservations/bulk", status: 201, bodyJSON: `{"region_id":"region-a","count":3}`, response: batch,
		check: func(t *testing.T, r *http.Request, _ []byte) { keys = append(keys, r.Header.Get("Idempotency-Key")) },
	}
	for range 2 {
		_, _, err = runCLI(t, []string{"reservation", "create", "--yes", "--region", "region-a", "--count", "3"}, []expectedRequest{fresh})
		require.NoError(t, err)
	}
	require.Len(t, keys, 2)
	require.NotEmpty(t, keys[0])
	require.NotEqual(t, keys[0], keys[1])
}

func TestReservationCreate_refusesBadCounts(t *testing.T) {
	for _, tc := range []struct {
		args   []string
		stderr string
	}{
		{[]string{"--min-count", "2"}, "error: --min-count needs --count; example: daytona reservation create --region '<region>' --count 5 --min-count 2\n"},
		{[]string{"--count", "0"}, "error: --count must be between 1 and 100; example: daytona reservation create --region '<region>' --count 3\n"},
		{[]string{"--count", "101"}, "error: --count must be between 1 and 100; example: daytona reservation create --region '<region>' --count 3\n"},
		{[]string{"--count", "5", "--min-count", "6"}, "error: --min-count must be between 1 and --count (5); example: daytona reservation create --region '<region>' --count 5 --min-count 2\n"},
		{[]string{"--count", "5", "--min-count", "0"}, "error: --min-count must be between 1 and --count (5); example: daytona reservation create --region '<region>' --count 5 --min-count 2\n"},
		{[]string{"--periods", "31"}, "error: periods must be an integer from 1 to 30\n"},
	} {
		args := append([]string{"reservation", "create", "--region", "region-a"}, tc.args...)
		_, _, err := runCLI(t, args, nil)
		require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err), "%v", tc.args)
		require.Equal(t, tc.stderr, stderrOf(err), "%v", tc.args)
	}
}

// --term-days buys one term per Mac instead of periods, on both the single and
// the bulk purchase, and the reservation's term_days is printed.
func TestReservationCreate_termDays(t *testing.T) {
	termed := strings.TrimSuffix(macReservationFixture(`"m4-10c-16g"`, m4Capacity), "}") + `,"term_days":30}`
	stdout, _, err := runCLIWithOutput(t, "table", []string{"reservation", "create", "--yes", "--region", "region-a", "--term-days", "30"}, []expectedRequest{{
		method: http.MethodPost, path: "/reservations", status: 201, bodyJSON: `{"region_id":"region-a","term_days":30}`, response: termed,
	}})
	require.NoError(t, err)
	require.Equal(t, "30", objectRows(t, stdout)["term_days"])

	daily := strings.Replace(termed, `"term_days":30`, `"term_days":1`, 1)
	batch := `{"requested":2,"reserved":2,"reservations":[` + daily + `,` + daily + `]}`
	stdout, stderr, err := runCLIWithOutput(t, "table", []string{"reservation", "create", "--yes", "--region", "region-a", "--count", "2", "--term-days", "1"}, []expectedRequest{{
		method: http.MethodPost, path: "/reservations/bulk", status: 201, bodyJSON: `{"region_id":"region-a","count":2,"term_days":1}`, response: batch,
	}})
	require.NoError(t, err)
	require.Len(t, strings.Split(strings.TrimSpace(stdout), "\n"), 3)
	require.Equal(t, "reserved 2 of 2 Macs\n", stderr)

	// A reservation bought with periods has no term.
	stdout, _, err = runCLIWithOutput(t, "table", []string{"reservation", "create", "--yes", "--region", "region-a"}, []expectedRequest{{
		method: http.MethodPost, path: "/reservations", status: 201, bodyJSON: `{"region_id":"region-a"}`, response: macReservationFixture(`"m4-10c-16g"`, m4Capacity),
	}})
	require.NoError(t, err)
	require.Equal(t, "-", objectRows(t, stdout)["term_days"])

	for _, args := range [][]string{{"--term-days", "0"}, {"--term-days", "-1"}, {"--term-days", "7"}, {"--term-days", "31"}} {
		_, _, err = runCLI(t, append([]string{"reservation", "create", "--yes", "--region", "region-a"}, args...), nil)
		require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err), "%v", args)
		require.Equal(t, "error: term_days must be 1 or 30\n", stderrOf(err), "%v", args)
	}
	// A --file body is checked the same way before the confirmation: an
	// explicit null (which would buy the default period), a term beside
	// periods, and a term that is not 1 or 30.
	dir := t.TempDir()
	for body, message := range map[string]string{
		`{"region_id":"region-a","term_days":null}`:           "error: term_days must be 1 or 30\n",
		`{"region_id":"region-a","term_days":2}`:              "error: term_days must be 1 or 30\n",
		`{"region_id":"region-a","term_days":30,"periods":2}`: "error: periods and term_days do not combine: a term purchase buys one term per Mac\n",
	} {
		path := filepath.Join(dir, "body.json")
		require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
		_, _, err = runCLI(t, []string{"reservation", "create", "--file", path}, nil)
		require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err), body)
		require.Equal(t, message, stderrOf(err), body)
	}
	// A null periods beside a term is no periods.
	path := filepath.Join(dir, "body.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"region_id":"region-a","term_days":1,"periods":null}`), 0o600))
	_, _, err = runCLI(t, []string{"reservation", "create", "--yes", "--file", path}, []expectedRequest{{
		method: http.MethodPost, path: "/reservations", status: 201, bodyJSON: `{"region_id":"region-a","term_days":1}`, response: daily,
	}})
	require.NoError(t, err)
	_, _, err = runCLI(t, []string{"reservation", "create", "--yes", "--region", "region-a", "--term-days", "30", "--periods", "2"}, nil)
	require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
	require.ErrorContains(t, err, "[periods term-days] were all set")
}

// --dry-run --term-days prices the purchase from the model's term price.
func TestReservationCreate_dryRunPricesATerm(t *testing.T) {
	routing := expectedRequest{method: http.MethodGet, path: "/regions", status: 200, response: regionsFixture()}
	catalog := expectedRequest{method: http.MethodGet, path: "/mac-catalog", query: "region_ids=region-b", status: 200, response: macCatalogFixture()}

	stdout, _, err := runCLIWithOutput(t, "table", []string{"reservation", "create", "--region", "region-b", "--term-days", "30", "--dry-run"}, []expectedRequest{routing, catalog})
	require.NoError(t, err)
	require.Equal(t, "would reserve 1 x m4-10c-16g in region-b: $971.36 per Mac per 30-day term, $971.36 in total; 4 available now\n", stdout)

	// Two Macs: the rate times every Mac-hour, rounded up once (134.91 x 1440 h).
	stdout, _, err = runCLI(t, []string{"reservation", "create", "--region", "region-b", "--count", "2", "--term-days", "30", "--dry-run"}, []expectedRequest{routing, catalog})
	require.NoError(t, err)
	require.JSONEq(t, `{"region":"region-b","model":"m4-10c-16g","count":2,"available":4,"term_days":30,"term_cents":97136,"period_cents":null,"total_cents":194271}`, stdout)

	stdout, _, err = runCLI(t, []string{"reservation", "create", "--region", "region-b", "--model", "m4pro-12c-24g", "--term-days", "1", "--dry-run"}, []expectedRequest{routing, catalog})
	require.NoError(t, err)
	require.JSONEq(t, `{"region":"region-b","model":"m4pro-12c-24g","count":1,"available":0,"term_days":1,"period_cents":null,"total_cents":null}`, stdout)

	daily := catalog
	daily.response = strings.Replace(catalog.response, `,{"days":30,"cents_per_hour":134.91,"term_cents":97136}`, "", 1)
	_, _, err = runCLI(t, []string{"reservation", "create", "--region", "region-b", "--term-days", "30", "--dry-run"}, []expectedRequest{routing, daily})
	require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
	require.Equal(t, "error: Mac model m4-10c-16g in region region-b has no 30-day term on sale (see `daytona mac-model list --region region-b`)\n", stderrOf(err))
}

// --dry-run reads the region's GET /mac-catalog and buys nothing: the model
// defaults to the region's default model.
func TestReservationCreate_dryRunPricesFromTheCatalog(t *testing.T) {
	routing := expectedRequest{method: http.MethodGet, path: "/regions", status: 200, response: regionsFixture()}
	catalog := expectedRequest{method: http.MethodGet, path: "/mac-catalog", query: "region_ids=region-b", status: 200, response: macCatalogFixture()}

	stdout, _, err := runCLIWithOutput(t, "table", []string{"reservation", "create", "--region", "region-b", "--count", "3", "--dry-run"}, []expectedRequest{routing, catalog})
	require.NoError(t, err)
	require.Equal(t, "would reserve 3 x m4-10c-16g in region-b: $32.43 per Mac per 24 h, $97.29 for the first period; 4 available now\n", stdout)

	stdout, _, err = runCLIWithOutput(t, "table", []string{"reservation", "create", "--region", "region-b", "--model", "m4pro-12c-24g", "--dry-run"}, []expectedRequest{routing, catalog})
	require.NoError(t, err)
	require.Equal(t, "would reserve 1 x m4pro-12c-24g in region-b: no price in this region; 0 available now\n", stdout)

	stdout, _, err = runCLI(t, []string{"reservation", "create", "--region", "region-b", "--model", "m4-10c-16g", "--count", "3", "--dry-run"}, []expectedRequest{routing, catalog})
	require.NoError(t, err)
	require.JSONEq(t, `{"region":"region-b","model":"m4-10c-16g","count":3,"available":4,"period_cents":3243,"total_cents":9729}`, stdout)

	fractional := catalog
	fractional.response = strings.NewReplacer(`"cents_per_hour":135.12`, `"cents_per_hour":120.01`, `"period_cents":3243`, `"period_cents":2881`).Replace(catalog.response)
	stdout, _, err = runCLI(t, []string{"reservation", "create", "--region", "region-b", "--count", "3", "--periods", "2", "--dry-run"}, []expectedRequest{routing, fractional})
	require.NoError(t, err)
	require.JSONEq(t, `{"region":"region-b","model":"m4-10c-16g","count":3,"available":4,"period_cents":2881,"total_cents":17282}`, stdout)

	limited := catalog
	limited.response = strings.Replace(catalog.response, `"max_reservation_periods":30`, `"max_reservation_periods":1`, 1)
	_, _, err = runCLI(t, []string{"reservation", "create", "--region", "region-b", "--periods", "2", "--dry-run"}, []expectedRequest{routing, limited})
	require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
	require.ErrorContains(t, err, "supports at most 1 reservation period")

	oldCatalog := catalog
	oldCatalog.response = strings.Replace(catalog.response, `"max_reservation_periods":30,`, "", 1)
	oldCatalog.skipResponseContract = true
	_, _, err = runCLI(t, []string{"reservation", "create", "--region", "region-b", "--periods", "2", "--dry-run"}, []expectedRequest{routing, oldCatalog})
	require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
	require.ErrorContains(t, err, "supports at most 1 reservation period")

	stdout, _, err = runCLI(t, []string{"reservation", "create", "--region", "region-b", "--model", "m4pro-12c-24g", "--dry-run"}, []expectedRequest{routing, catalog})
	require.NoError(t, err)
	require.JSONEq(t, `{"region":"region-b","model":"m4pro-12c-24g","count":1,"available":0,"period_cents":null,"total_cents":null}`, stdout)

	_, _, err = runCLI(t, []string{"reservation", "create", "--region", "region-b", "--model", "m9-1c-1g", "--dry-run"}, []expectedRequest{routing, catalog})
	require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
	require.Equal(t, "error: unknown Mac model \"m9-1c-1g\" in region region-b (see `daytona mac-model list --region region-b`)\n", stderrOf(err))
}

// The total is the balance the purchase needs: the hourly rate times the
// Mac-hours of every Mac and period, rounded up to a whole cent once
// (MacPrice.cents_per_hour in contract/api-openapi.json).
func TestReservationCreate_dryRunRoundsTheWholePurchaseOnce(t *testing.T) {
	routing := expectedRequest{method: http.MethodGet, path: "/regions", status: 200, response: regionsFixture()}
	for _, tc := range []struct {
		centsPerHour, periodCents string
		count, periods            string
		totalCents                string
		text                      string
	}{
		{"134.92", "3239", "1", "1", "3239", "$32.39 per Mac per 24 h, $32.39 for the first period"},
		{"134.92", "3239", "3", "1", "9715", "$32.39 per Mac per 24 h, $97.15 for the first period"},
		{"134.92", "3239", "100", "1", "323808", "$32.39 per Mac per 24 h, $3238.08 for the first period"},
		{"134.92", "3239", "1", "2", "6477", "$32.39 per Mac per 24 h, $64.77 for 2 periods"},
		{"134.92", "3239", "3", "2", "19429", "$32.39 per Mac per 24 h, $194.29 for 2 periods"},
		{"134.92", "3239", "3", "30", "291428", "$32.39 per Mac per 24 h, $2914.28 for 30 periods"},
		// 720 hours at 1.1 is exactly 792 cents; the float64 product is above it.
		{"1.1", "27", "1", "30", "792", "$0.27 per Mac per 24 h, $7.92 for 30 periods"},
		{"1.1", "27", "30", "1", "792", "$0.27 per Mac per 24 h, $7.92 for the first period"},
	} {
		t.Run(tc.count+" Macs, "+tc.periods+" periods at "+tc.centsPerHour, func(t *testing.T) {
			catalog := expectedRequest{
				method: http.MethodGet, path: "/mac-catalog", query: "region_ids=region-b", status: 200,
				response: strings.NewReplacer(`"cents_per_hour":135.12`, `"cents_per_hour":`+tc.centsPerHour, `"period_cents":3243`, `"period_cents":`+tc.periodCents).Replace(macCatalogFixture()),
			}
			args := []string{"reservation", "create", "--region", "region-b", "--count", tc.count, "--periods", tc.periods, "--dry-run"}
			stdout, _, err := runCLI(t, args, []expectedRequest{routing, catalog})
			require.NoError(t, err)
			require.JSONEq(t, `{"region":"region-b","model":"m4-10c-16g","count":`+tc.count+`,"available":4,"period_cents":`+tc.periodCents+`,"total_cents":`+tc.totalCents+`}`, stdout)

			stdout, _, err = runCLIWithOutput(t, "table", args, []expectedRequest{routing, catalog})
			require.NoError(t, err)
			require.Equal(t, "would reserve "+tc.count+" x m4-10c-16g in region-b: "+tc.text+"; 4 available now\n", stdout)
		})
	}
}

func TestReservationCommands_rejectMalformedCatalogLimit(t *testing.T) {
	routing := expectedRequest{method: http.MethodGet, path: "/regions", status: 200, response: regionsFixture()}
	for _, limit := range []string{"0", "31"} {
		t.Run(limit, func(t *testing.T) {
			catalog := expectedRequest{
				method: http.MethodGet, path: "/mac-catalog", query: "region_ids=region-b", status: 200,
				response:             strings.Replace(macCatalogFixture(), `"max_reservation_periods":30`, `"max_reservation_periods":`+limit, 1),
				skipResponseContract: true,
			}
			for _, args := range [][]string{
				{"reservation", "create", "--region", "region-b", "--periods", "2", "--dry-run"},
				{"mac-model", "list", "--region", "region-b"},
			} {
				stdout, _, err := runCLI(t, args, []expectedRequest{routing, catalog})
				require.Equal(t, cerr.ExitFailure, cerr.ExitCode(err))
				require.ErrorContains(t, err, "Mac catalog response max_reservation_periods must be between 1 and 30")
				require.Empty(t, stdout)
			}
		})
	}
}

func TestReservationCreate_help(t *testing.T) {
	help, _, err := runCLI(t, []string{"reservation", "create", "--help"}, nil)
	require.NoError(t, err)
	text := squashSpaces(help)
	for _, line := range []string{
		"--count N how many Macs to reserve, 1 to 100 (calls POST /reservations/bulk; default: one Mac through POST /reservations)",
		"--min-count M the fewest Macs to accept when fewer than --count are free or fit under the organization's Mac reservation limit (default: --count, all or nothing)",
		"--dry-run print the price and the free Macs from GET /mac-catalog and reserve nothing",
		"With --count, reserve several Macs of one model in one request (POST /reservations/bulk). The SDK twin is reservations.createBulk(…).",
		"daytona reservation create --region '<region>' --model '<model>' --count 3 --idempotency-key nightly-macs",
		"daytona reservation create --region '<region>' --count 5 --min-count 2",
		"daytona reservation create --region '<region>' --model '<model>' --count 3 --dry-run",
	} {
		require.Contains(t, text, line)
	}
	require.NotContains(t, text, "(default 0)")

	parent, _, err := runCLI(t, []string{"reservation", "--help"}, nil)
	require.NoError(t, err)
	for _, line := range []string{
		"daytona reservation create --region '<region>' --count 3",
		"daytona reservation renew RESERVATION_ID",
		"daytona reservation update RESERVATION_ID --auto-renew=false",
		"Charge and renew a Mac reservation",
		"Change a Mac reservation's renewal settings",
	} {
		require.Contains(t, parent, line)
	}
}
