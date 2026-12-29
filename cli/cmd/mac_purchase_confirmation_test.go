// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const macPurchaseCreated = `{"toolbox_proxy_url":"https://proxy.example/test-tools","id":"33333333-3333-3333-3333-333333333333","name":"macbox","status":"pending","wait_cap_seconds":3,"reservation_id":null}`

func macPurchaseCommands() [][]string {
	return [][]string{
		{"sandbox", "create-macos", "--image", "base-macos", "--no-wait"},
		{"sandbox", "create-macos", "--image", "base-macos", "--reservation", "new", "--no-wait"},
		{"sandbox", "create-macos", "--image", "base-macos", "--reservation", "", "--no-wait"},
		{"reservation", "create", "--region", "region-a"},
		{"reservation", "create", "--region", "region-a", "--count", "2"},
	}
}

// Only automatic creates may read the catalog before confirmation.
func requireMacConsentReads(t *testing.T, args []string, requests []recorded) {
	t.Helper()
	if args[0] == "sandbox" && !slices.Contains(args, "new") {
		require.Equal(t, []recorded{{Method: http.MethodGet, Path: "/mac-catalog", Auth: "Bearer k"}}, requests)
	} else {
		require.Empty(t, requests)
	}
}

func macStartCatalog(response string) expectedRequest {
	return expectedRequest{method: http.MethodGet, path: "/mac-catalog", query: "region_ids=region-b", status: 200, response: response}
}

const includedMacB = `{"id":"region-b","included":true,"default_model":"m4-10c-16g","models":[]}`
const includedMacA = `{"id":"region-a","included":true,"default_model":"m4-10c-16g","models":[]}`
const excludedMacB = `{"id":"region-b","included":false,"default_model":"m4-10c-16g","models":[]}`

func TestMacPurchase_includedCreatePinsRegionAndProject(t *testing.T) {
	dir := cfgDir(t)
	f := macPurchaseAPI(t)
	f.handle(http.MethodGet, "/mac-catalog", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer included" {
			_, _ = io.WriteString(w, `{"regions":[`+includedMacB+`]}`)
		} else {
			_, _ = io.WriteString(w, macCatalogFixture())
		}
	})
	f.handle(http.MethodPost, "/sandboxes/macos", func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "region-b", r.Header.Get("X-Daytona-Region"))
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, macPurchaseCreated)
	})
	env := map[string]string{"DAYTONA_V2_API_URL": f.srv.URL, "DAYTONA_API_KEY": "included"}
	args := []string{"sandbox", "create-macos", "--image", "base-macos", "--no-wait"}
	_, stderr, code := run(t, dir, env, args...)
	require.Zero(t, code, stderr)
	require.Len(t, f.requests, 3)
	require.Equal(t, recorded{Method: http.MethodGet, Path: "/mac-catalog", Auth: "Bearer included"}, f.requests[0])
	require.Equal(t, recorded{Method: http.MethodPost, Path: "/sandboxes/macos", Auth: "Bearer included", Body: map[string]any{"image": "base-macos", "region_id": "region-b"}}, f.requests[1])

	// With the same config, neither a new project key nor another endpoint
	// inherits the first project's inclusion.
	env["DAYTONA_API_KEY"] = "other"
	_, _, code = run(t, dir, env, args...)
	require.Equal(t, cerr.ExitUsage, code)
	require.Equal(t, []recorded{{Method: http.MethodGet, Path: "/mac-catalog", Auth: "Bearer other"}}, f.requests[3:])
	other := macPurchaseAPI(t)
	env["DAYTONA_API_KEY"] = "included"
	env["DAYTONA_V2_API_URL"] = other.srv.URL
	_, _, code = run(t, dir, env, args...)
	require.Equal(t, cerr.ExitUsage, code)
	require.Equal(t, []recorded{{Method: http.MethodGet, Path: "/mac-catalog", Auth: "Bearer included"}}, other.requests)
}

func TestMacPurchase_requiresMatchingIncludedRegion(t *testing.T) {
	for _, tc := range []struct {
		name, region, catalog string
	}{
		{"wrong region", "region-b", `{"regions":[` + includedMacA + `]}`},
		{"ambiguous", "", `{"regions":[` + includedMacA + `,` + includedMacB + `]}`},
		{"conflicting entries", "region-b", `{"regions":[` + includedMacB + `,` + excludedMacB + `]}`},
		{"older server", "", macCatalogFixture()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := []string{"sandbox", "create-macos", "--image", "base-macos", "--no-wait"}
			read := expectedRequest{method: http.MethodGet, path: "/mac-catalog", status: 200, response: tc.catalog}
			if tc.region != "" {
				args = append(args, "--region", tc.region)
				read.query = "region_ids=" + tc.region
			}
			_, _, err := runCLIAllRequests(t, args, []expectedRequest{read})
			require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
			require.ErrorContains(t, err, "24-hour Mac reservation")
		})
	}
}

func TestMacPurchase_projectExclusionDoesNotOfferPurchase(t *testing.T) {
	id := testMacSandboxID
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"create", []string{"sandbox", "create-macos", "--image", "base-macos", "--no-wait"}},
		{"selected region", []string{"sandbox", "create-macos", "--image", "base-macos", "--region", "region-b", "--no-wait"}},
		{"start", []string{"sandbox", "start", id, "--no-wait"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests []expectedRequest
			if tc.name == "start" {
				requests = append(requests, expectedRequest{method: http.MethodGet, path: "/sandboxes/" + id, status: 200, response: sandboxDetailFixture(id, "macos", "stopped")})
			}
			read := macStartCatalog(`{"regions":[` + excludedMacB + `]}`)
			if tc.name == "create" {
				read.query = ""
			}
			_, _, err := runCLIAllRequests(t, tc.args, append(requests, read))
			require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
			message := stderrOf(err)
			require.Contains(t, message, "Macs are not included in this project")
			require.Contains(t, message, "use a project that includes Macs")
			require.NotContains(t, message, "--yes")
			require.NotContains(t, message, "reservation")
		})
	}
}

func TestMacPurchase_catalogPermissionErrorDoesNotOfferPurchase(t *testing.T) {
	_, _, err := runCLIAllRequests(t, []string{"sandbox", "create-macos", "--image", "base-macos", "--no-wait"}, []expectedRequest{
		{method: http.MethodGet, path: "/mac-catalog", status: 403, response: `{"code":"FORBIDDEN","message":"permission denied","source":"DAYTONA_API"}`},
	})
	require.Equal(t, cerr.ExitForbidden, cerr.ExitCode(err))
	require.NotContains(t, stderrOf(err), "--yes")
}

func TestMacPurchase_rechecksLoginBeforeReplayingIncludedWrite(t *testing.T) {
	const included = `{"regions":[` + includedMacB + `]}`
	const unauthorized = `{"code":"UNAUTHORIZED","message":"expired","source":"DAYTONA_API"}`
	const forbidden = `{"code":"FORBIDDEN","message":"permission denied","source":"DAYTONA_API"}`
	id := testMacSandboxID
	for _, cmd := range []struct {
		args           []string
		path, response string
	}{
		{[]string{"sandbox", "create-macos", "--image", "base-macos", "--no-wait"}, "/sandboxes/macos", macPurchaseCreated},
		{[]string{"sandbox", "start", id, "--no-wait"}, "/sandboxes/" + id + "/start", wakeAck(id)},
	} {
		for _, tc := range []struct {
			name, catalog string
			status, exit  int
		}{
			{"included", included, 200, 0},
			{"cached key forbidden", included, 200, 0},
			{"other region", `{"regions":[` + includedMacA + `]}`, 200, cerr.ExitUsage},
			{"excluded", `{"regions":[` + excludedMacB + `]}`, 200, cerr.ExitUsage},
			{"no inclusion", macCatalogFixture(), 200, cerr.ExitUsage},
			{"catalog forbidden", forbidden, 403, cerr.ExitForbidden},
			{"catalog unauthorized", unauthorized, 401, cerr.ExitAuth},
			{"catalog unavailable", `{"code":"SERVICE_UNAVAILABLE","message":"try again"}`, 503, cerr.ExitUsage},
			{"write rejected twice", included, 200, cerr.ExitAuth},
		} {
			t.Run(cmd.args[1]+"/"+tc.name, func(t *testing.T) {
				f := macPurchaseAPI(t)
				f.on("GET", "/sandboxes/"+id, 200, sandboxDetailFixture(id, "macos", "stopped"))
				dir := cfgDir(t)
				oidcProfile(t, dir, f.srv.URL, time.Hour)
				old, fresh := "Bearer pt_x", "Bearer pt_xx"
				if tc.name == "cached key forbidden" {
					old, fresh = "Bearer dtn_old", "Bearer dtn_fresh"
					f.on("GET", "/orgs", 200, organizationsFixture())
					mint := "/projects/" + testProjP1 + "/api-keys"
					f.on("POST", mint, 201, apiKeyFixture("8", testProjP1, "dtn_old", []string{"read:sandboxes"}))
					_, stderr, code := run(t, dir, nil, "sandbox", "get", id)
					require.Zero(t, code, stderr)
					f.on("POST", mint, 201, apiKeyFixture("9", testProjP1, "dtn_fresh", []string{"read:sandboxes", "write:sandboxes"}))
				} else {
					installIssuer(t, f, 300)
				}
				f.handle("GET", "/mac-catalog", func(w http.ResponseWriter, r *http.Request) {
					if r.Header.Get("Authorization") == old {
						_, _ = io.WriteString(w, included)
						return
					}
					assert.Equal(t, "region_ids=region-b", r.URL.RawQuery)
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, tc.catalog)
				})
				f.handle("POST", cmd.path, func(w http.ResponseWriter, r *http.Request) {
					if cmd.args[1] == "create-macos" {
						assert.Equal(t, "region-b", r.Header.Get("X-Daytona-Region"))
					}
					switch {
					case r.Header.Get("Authorization") == fresh && tc.name != "write rejected twice":
						w.WriteHeader(http.StatusAccepted)
						_, _ = io.WriteString(w, cmd.response)
					case tc.name == "cached key forbidden":
						w.WriteHeader(http.StatusForbidden)
						_, _ = io.WriteString(w, forbidden)
					default:
						w.WriteHeader(http.StatusUnauthorized)
						_, _ = io.WriteString(w, unauthorized)
					}
				})

				_, stderr, code := run(t, dir, nil, cmd.args...)
				require.Equal(t, tc.exit, code, stderr)
				require.NotContains(t, stderr, "--yes")
				if tc.name == "excluded" {
					require.Contains(t, stderr, "use a project that includes Macs")
				}
				var calls []string
				for _, r := range f.requests {
					switch r.Path {
					case "/mac-catalog":
						calls = append(calls, "catalog "+r.Auth)
					case cmd.path:
						calls = append(calls, "write "+r.Auth)
					case "/reservations":
						t.Fatal("unexpected rental fallback")
					}
				}
				want := []string{"catalog " + old, "write " + old, "catalog " + fresh}
				if tc.catalog == included {
					want = append(want, "write "+fresh)
				}
				require.Equal(t, want, calls)
			})
		}
	}
}

func TestMacPurchase_includedRegionSkipsOnlyAutomaticPurchases(t *testing.T) {
	f := macPurchaseAPI(t)
	f.on(http.MethodGet, "/mac-catalog", 200, `{"regions":[`+includedMacA+`,`+includedMacB+`]}`)
	env := map[string]string{"DAYTONA_V2_API_URL": f.srv.URL, "DAYTONA_API_KEY": "k"}
	args := []string{"sandbox", "create-macos", "--image", "base-macos", "--region", "region-b", "--no-wait"}
	dir := cfgDir(t)
	_, stderr, code := run(t, dir, env, args...)
	require.Zero(t, code, stderr)
	require.Len(t, f.requests, 3)
	require.Equal(t, "region_ids=region-b", f.requests[0].Query)
	require.Equal(t, "region-b", f.requests[1].Body["region_id"])
	_, _, code = run(t, dir, env, append(args, "--reservation", "new")...)
	require.Equal(t, cerr.ExitUsage, code)
	require.Len(t, f.requests, 3)
}

func TestMacPurchase_includedStartUsesSandboxRegion(t *testing.T) {
	id := testMacSandboxID
	_, _, err := runCLI(t, []string{"sandbox", "start", id, "--no-wait"}, []expectedRequest{
		{method: http.MethodGet, path: "/sandboxes/" + id, status: 200, response: sandboxDetailFixture(id, "macos", "stopped")},
		macStartCatalog(`{"regions":[` + includedMacB + `]}`),
		{method: http.MethodPost, path: "/sandboxes/" + id + "/start", status: 202, response: wakeAck(id)},
		{method: http.MethodGet, path: "/sandboxes/" + id, status: 200, response: sandboxDetailFixture(id, "macos", "pending")},
	})
	require.NoError(t, err)
}

func macPurchaseAPI(t *testing.T) *fakeAPI {
	t.Helper()
	f := newFakeAPI(t)
	f.on(http.MethodPost, "/sandboxes/macos", 202, macPurchaseCreated)
	f.on(http.MethodGet, "/sandboxes/33333333-3333-3333-3333-333333333333", 200, sandboxDetailFixture("33333333-3333-3333-3333-333333333333", "macos", "pending"))
	f.on(http.MethodPost, "/reservations", 201, macReservationFixture(`"m4-10c-16g"`, m4Capacity))
	f.on(http.MethodPost, "/reservations/bulk", 200, `{"requested":2,"reserved":2,"reservations":[`+macReservationFixture(`"m4-10c-16g"`, m4Capacity)+`,`+macReservationFixture(`"m4-10c-16g"`, m4Capacity)+`]}`)
	return f
}

func TestMacPurchase_refuses_when_offTTYWithoutConsent(t *testing.T) {
	for _, args := range macPurchaseCommands() {
		t.Run(args[0]+args[len(args)-1], func(t *testing.T) {
			// Given
			f := macPurchaseAPI(t)
			t.Setenv("DAYTONA_YES", "")
			env := map[string]string{"DAYTONA_V2_API_URL": f.srv.URL, "DAYTONA_API_KEY": "k"}
			// When
			_, _, code := run(t, cfgDir(t), env, args...)
			// Then
			require.Equal(t, cerr.ExitUsage, code)
			requireMacConsentReads(t, args, f.requests)
		})
	}
}

// `config set confirm false` turns prompts off at a terminal only; off a
// terminal a purchase still needs --yes or DAYTONA_YES=1.
func TestMacPurchase_refuses_when_onlyConfigConfirmIsOff(t *testing.T) {
	for _, args := range macPurchaseCommands() {
		t.Run(args[0]+args[len(args)-1], func(t *testing.T) {
			f := macPurchaseAPI(t)
			dir := cfgDir(t)
			t.Setenv("DAYTONA_YES", "")
			_, _, code := run(t, dir, nil, "config", "set", "confirm", "false")
			require.Zero(t, code)
			_, _, code = run(t, dir, map[string]string{"DAYTONA_V2_API_URL": f.srv.URL, "DAYTONA_API_KEY": "k"}, args...)
			require.Equal(t, cerr.ExitUsage, code)
			requireMacConsentReads(t, args, f.requests)
		})
	}
}

func TestMacPurchase_posts_when_consentIsExplicit(t *testing.T) {
	for _, consent := range []string{"flag", "environment"} {
		for _, args := range macPurchaseCommands() {
			t.Run(consent+args[0]+args[len(args)-1], func(t *testing.T) {
				// Given
				f := macPurchaseAPI(t)
				dir := cfgDir(t)
				t.Setenv("DAYTONA_YES", "")
				env := map[string]string{"DAYTONA_V2_API_URL": f.srv.URL, "DAYTONA_API_KEY": "k"}
				switch consent {
				case "flag":
					args = append(append([]string{}, args...), "--yes")
				case "environment":
					env["DAYTONA_YES"] = "1"
				}
				// When
				_, stderr, code := run(t, dir, env, args...)
				// Then
				require.Zero(t, code, stderr)
				if args[0] == "sandbox" {
					require.Len(t, f.requests, 2)
					require.Equal(t, http.MethodGet, f.requests[1].Method)
				} else {
					require.Len(t, f.requests, 1)
				}
				require.Equal(t, http.MethodPost, f.requests[0].Method)
			})
		}
	}
}

func TestMacPurchase_postsWithoutConsent_when_existingReservation(t *testing.T) {
	for _, source := range []string{"flag", "file", "flag-over-file"} {
		t.Run(source, func(t *testing.T) {
			// Given
			f := macPurchaseAPI(t)
			t.Setenv("DAYTONA_YES", "")
			args := []string{"sandbox", "create-macos", "--image", "base-macos", "--no-wait"}
			if source != "flag" {
				body := `{"reservation":"region-a:res-1"}`
				if source == "flag-over-file" {
					body = `{"reservation":"new"}`
				}
				file := filepath.Join(t.TempDir(), "body.json")
				require.NoError(t, os.WriteFile(file, []byte(body), 0o600))
				args = append(args, "--file", file)
			}
			if source != "file" {
				args = append(args, "--reservation", "region-a:res-1")
			}
			// When
			_, stderr, code := run(t, cfgDir(t), map[string]string{"DAYTONA_V2_API_URL": f.srv.URL, "DAYTONA_API_KEY": "k"}, args...)
			// Then
			require.Zero(t, code, stderr)
			require.Len(t, f.requests, 2)
			require.Equal(t, http.MethodGet, f.requests[1].Method)
			require.Equal(t, "region-a:res-1", f.requests[0].Body["reservation"])
		})
	}
}

func TestMacPurchase_dryRunReadsOnly_when_withoutConsent(t *testing.T) {
	// Given
	t.Setenv("DAYTONA_YES", "")
	requests := []expectedRequest{
		{method: http.MethodGet, path: "/regions", status: 200, response: regionsFixture()},
		{method: http.MethodGet, path: "/mac-catalog", query: "region_ids=region-b", status: 200, response: macCatalogFixture()},
	}
	// When
	_, _, err := runCLI(t, []string{"reservation", "create", "--region", "region-b", "--dry-run"}, requests)
	// Then
	require.NoError(t, err)
}

func TestMacPurchase_refuses_when_fileMayBuy(t *testing.T) {
	for _, reservation := range []string{`"new"`, `null`, `""`} {
		t.Run(reservation, func(t *testing.T) {
			// Given
			f := macPurchaseAPI(t)
			t.Setenv("DAYTONA_YES", "")
			file := filepath.Join(t.TempDir(), "body.json")
			require.NoError(t, os.WriteFile(file, []byte(`{"image":"base-macos","reservation":`+reservation+`}`), 0o600))
			// When
			_, _, code := run(t, cfgDir(t), map[string]string{"DAYTONA_V2_API_URL": f.srv.URL, "DAYTONA_API_KEY": "k"},
				"sandbox", "create-macos", "--file", file, "--no-wait")
			// Then
			require.Equal(t, cerr.ExitUsage, code)
			if reservation == `"new"` {
				require.Empty(t, f.requests)
			} else {
				require.Equal(t, []recorded{{Method: http.MethodGet, Path: "/mac-catalog", Auth: "Bearer k"}}, f.requests)
			}
		})
	}
}
