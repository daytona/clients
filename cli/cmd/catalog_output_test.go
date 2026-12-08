// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// `region list` keeps the catalog's default region: JSON and YAML add
// `default_region_id` and `default_region_pinned` next to the list envelope
// (the id null when the API sends null), and the table marks that region
// when it is pinned.
func TestRegionListKeepsTheDefaultRegion(t *testing.T) {
	body := `{"regions":[` +
		`{"id":"earth","name":"Earth","available":true,"parent_region_ids":[]},` +
		`{"id":"region-b","name":"Region-B","available":true,"parent_region_ids":["earth"]}],"default_region_id":"region-b","default_region_pinned":true}`
	list := expectedRequest{method: http.MethodGet, path: "/regions", status: 200, response: body}

	stdout, _, err := runCLI(t, []string{"region", "list"}, []expectedRequest{list})
	require.NoError(t, err)
	var got map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(stdout), &got))
	require.JSONEq(t, `"region-b"`, string(got["default_region_id"]))
	require.JSONEq(t, `true`, string(got["default_region_pinned"]))
	require.JSONEq(t, `false`, string(got["incomplete"]))
	var items []map[string]any
	require.NoError(t, json.Unmarshal(got["items"], &items))
	require.Len(t, items, 2)
	require.Equal(t, "region-b", items[1]["id"])
	require.Contains(t, items[1], "price_multiplier")

	stdout, _, err = runCLIWithOutput(t, "yaml", []string{"region", "list"}, []expectedRequest{list})
	require.NoError(t, err)
	require.Contains(t, stdout, "default_region_id: region-b")
	require.Contains(t, stdout, "default_region_pinned: true")

	stdout, _, err = runCLIWithOutput(t, "table", []string{"region", "list"}, []expectedRequest{list})
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	require.Len(t, lines, 3)
	require.Equal(t, []string{"Earth", "earth", "-", "true"}, strings.Fields(lines[1]))
	require.Equal(t, []string{"Region-B", "(default)", "region-b", "-", "true"}, strings.Fields(lines[2]))

	stdout, _, err = runCLI(t, []string{"region", "list"}, []expectedRequest{{method: http.MethodGet, path: "/regions", status: 200, response: regionsFixture()}})
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal([]byte(stdout), &got))
	require.JSONEq(t, `null`, string(got["default_region_id"]))
	require.JSONEq(t, `false`, string(got["default_region_pinned"]))
}

// With no default region set on the project or organization, a create that
// names no region is placed automatically: `region list` still reports the
// default region's id, but the table marks no row as where such a create goes.
func TestRegionListMarksNoRegionWhenTheDefaultIsNotPinned(t *testing.T) {
	body := `{"regions":[` +
		`{"id":"earth","name":"Earth","available":true,"parent_region_ids":[]},` +
		`{"id":"region-b","name":"Region-B","available":true,"parent_region_ids":["earth"]}],"default_region_id":"region-b","default_region_pinned":false}`
	list := expectedRequest{method: http.MethodGet, path: "/regions", status: 200, response: body}

	stdout, _, err := runCLI(t, []string{"region", "list"}, []expectedRequest{list})
	require.NoError(t, err)
	var got map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(stdout), &got))
	require.JSONEq(t, `"region-b"`, string(got["default_region_id"]))
	require.JSONEq(t, `false`, string(got["default_region_pinned"]))

	stdout, _, err = runCLIWithOutput(t, "table", []string{"region", "list"}, []expectedRequest{list})
	require.NoError(t, err)
	require.NotContains(t, stdout, "(default)")
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	require.Len(t, lines, 3)
	require.Equal(t, []string{"Region-B", "region-b", "-", "true"}, strings.Fields(lines[2]))
}

// `cpu-type list` without --region also carries the catalog's regions and
// arches, as the API sent them, and lists the region defaults under the table.
func TestCPUTypeListKeepsTheCatalogDefaults(t *testing.T) {
	catalog := expectedRequest{method: http.MethodGet, path: "/cpu-catalog", status: 200, response: cpuCatalogFixture()}

	stdout, _, err := runCLI(t, []string{"cpu-type", "list"}, []expectedRequest{catalog})
	require.NoError(t, err)
	var fixture map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(cpuCatalogFixture()), &fixture))
	want, err := json.Marshal(map[string]any{"items": fixture["cpu_types"], "incomplete": false, "regions": fixture["regions"], "arches": fixture["arches"]})
	require.NoError(t, err)
	require.JSONEq(t, string(want), stdout)

	stdout, _, err = runCLIWithOutput(t, "table", []string{"cpu-type", "list"}, []expectedRequest{catalog})
	require.NoError(t, err)
	lines := cpuTableLines(t, stdout, "region-b: amd64, zen5")
	require.Equal(t, []string{"ID", "NAME", "ARCH", "TIER"}, strings.Fields(lines[0]))
	require.Len(t, lines, 4)
}

// A region default is server text: a line break in it cannot add a line of
// its own under the table.
func TestCPUTypeListRegionDefaultsStayOnOneLinePerRegion(t *testing.T) {
	body := `{"regions":[{"id":"region-b\nfake: line","default_arch":"amd64","automatic_placement":true,"default_type":"zen5\nx"}],"arches":[],"cpu_types":[]}`
	stdout, _, err := runCLIWithOutput(t, "table", []string{"cpu-type", "list"}, []expectedRequest{{method: http.MethodGet, path: "/cpu-catalog", status: 200, response: body}})
	require.NoError(t, err)
	require.Equal(t, "No results.\n\nDefaults for a create that names no CPU type:\n  region-b fake: line: amd64, zen5 x\n", stdout)
}
