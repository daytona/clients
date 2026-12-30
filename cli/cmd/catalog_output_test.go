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
	require.Equal(t, []string{"Earth", "earth", "-", "true", "-"}, strings.Fields(lines[1]))
	require.Equal(t, []string{"Region-B", "(default)", "region-b", "-", "true", "-"}, strings.Fields(lines[2]))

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
	require.Equal(t, []string{"Region-B", "region-b", "-", "true", "-"}, strings.Fields(lines[2]))
}

// `region list` shows each region's declared classes, and --class keeps the
// regions that can run the class plus those that declare none (a missing or
// empty list), in every output format.
func TestRegionListShowsAndFiltersByClass(t *testing.T) {
	body := `{"regions":[` +
		`{"id":"earth","name":"Earth","available":true,"parent_region_ids":[]},` +
		`{"id":"region-b","name":"Region-B","available":true,"parent_region_ids":["earth"],"classes":["linux","macos"]},` +
		`{"id":"region-c","name":"Region-C","available":true,"parent_region_ids":["earth"],"classes":["gpu"]},` +
		`{"id":"region-d","name":"Region-D","available":true,"parent_region_ids":["earth"],"classes":[]}],` +
		`"default_region_id":null,"default_region_pinned":false}`
	list := expectedRequest{method: http.MethodGet, path: "/regions", status: 200, response: body}

	stdout, _, err := runCLIWithOutput(t, "table", []string{"region", "list"}, []expectedRequest{list})
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	require.Len(t, lines, 5)
	require.Equal(t, []string{"NAME", "ID", "PRICE", "MULTIPLIER", "AVAILABLE", "CLASSES"}, strings.Fields(lines[0]))
	require.Equal(t, []string{"Earth", "earth", "-", "true", "-"}, strings.Fields(lines[1]))
	require.Equal(t, []string{"Region-B", "region-b", "-", "true", "linux,macos"}, strings.Fields(lines[2]))
	require.Equal(t, []string{"Region-C", "region-c", "-", "true", "gpu"}, strings.Fields(lines[3]))
	require.Equal(t, []string{"Region-D", "region-d", "-", "true", "-"}, strings.Fields(lines[4]))
	require.True(t, strings.HasPrefix(lines[2], "  Region-B"), lines[2])

	for _, class := range []string{"gpu", " GPU "} {
		stdout, _, err = runCLIWithOutput(t, "table", []string{"region", "list", "--class", class}, []expectedRequest{list})
		require.NoError(t, err)
		lines = strings.Split(strings.TrimSpace(stdout), "\n")
		require.Len(t, lines, 4, class)
		require.Equal(t, "earth", strings.Fields(lines[1])[1])
		require.Equal(t, "region-c", strings.Fields(lines[2])[1])
		require.Equal(t, "region-d", strings.Fields(lines[3])[1])
		require.True(t, strings.HasPrefix(lines[2], "Region-C"), lines[2])
	}

	stdout, _, err = runCLI(t, []string{"region", "list", "--class", "linux"}, []expectedRequest{list})
	require.NoError(t, err)
	var got struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	require.NoError(t, json.Unmarshal([]byte(stdout), &got))
	require.Len(t, got.Items, 3)
	require.JSONEq(t, `"earth"`, string(got.Items[0]["id"]))
	require.NotContains(t, got.Items[0], "classes")
	require.JSONEq(t, `"region-b"`, string(got.Items[1]["id"]))
	require.JSONEq(t, `["linux","macos"]`, string(got.Items[1]["classes"]))
	require.JSONEq(t, `"region-d"`, string(got.Items[2]["id"]))

	withWindows := strings.Replace(body, `"classes":[]}]`, `"classes":[]},{"id":"region-e","name":"Region-E","available":true,"parent_region_ids":["earth"],"classes":["windows"]}]`, 1)
	require.NotEqual(t, body, withWindows)
	listWithWindows := expectedRequest{method: http.MethodGet, path: "/regions", status: 200, response: withWindows}
	for _, args := range [][]string{{"--class", "gpu,windows"}, {"--class", "gpu", "--class", "windows"}, {"--class", " GPU , Windows "}} {
		stdout, _, err = runCLI(t, append([]string{"region", "list"}, args...), []expectedRequest{listWithWindows})
		require.NoError(t, err, args)
		got.Items = nil
		require.NoError(t, json.Unmarshal([]byte(stdout), &got))
		ids := make([]string, 0, len(got.Items))
		for _, item := range got.Items {
			var id string
			require.NoError(t, json.Unmarshal(item["id"], &id))
			ids = append(ids, id)
		}
		require.Equal(t, []string{"earth", "region-c", "region-d", "region-e"}, ids, args)
	}

	for _, class := range []string{"", "  ", "gpu,", "gpu,,linux"} {
		_, _, err = runCLI(t, []string{"region", "list", "--class", class}, nil)
		require.ErrorContains(t, err, "--class takes a sandbox class, such as gpu", class)
	}
}

// A child kept by --class whose parents are filtered out is not indented
// under rows that are not there.
func TestRegionListClassFilterDoesNotIndentUnderMissingParents(t *testing.T) {
	body := `{"regions":[` +
		`{"id":"earth","name":"Earth","available":true,"parent_region_ids":[],"classes":["linux"]},` +
		`{"id":"geo","name":"Geo","available":true,"parent_region_ids":["earth"],"classes":["linux"]},` +
		`{"id":"macro","name":"Macro","available":true,"parent_region_ids":["earth","geo"],"classes":["linux"]},` +
		`{"id":"edge-gpu","name":"Edge-GPU","available":true,"parent_region_ids":["earth","geo","macro"],"classes":["gpu"]}],` +
		`"default_region_id":null,"default_region_pinned":false}`
	list := expectedRequest{method: http.MethodGet, path: "/regions", status: 200, response: body}

	stdout, _, err := runCLIWithOutput(t, "table", []string{"region", "list", "--class", "gpu"}, []expectedRequest{list})
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	require.Len(t, lines, 2)
	require.True(t, strings.HasPrefix(lines[1], "Edge-GPU "), lines[1])
}

// When --class filters out the default region, JSON and YAML carry a null
// default_region_id, and the table marks no row.
func TestRegionListClassFilterNullsAnUnlistedDefault(t *testing.T) {
	body := `{"regions":[` +
		`{"id":"region-b","name":"Region-B","available":true,"parent_region_ids":[],"classes":["linux"]},` +
		`{"id":"region-c","name":"Region-C","available":true,"parent_region_ids":[],"classes":["gpu"]}],` +
		`"default_region_id":"region-b","default_region_pinned":true}`
	list := expectedRequest{method: http.MethodGet, path: "/regions", status: 200, response: body}

	stdout, _, err := runCLI(t, []string{"region", "list", "--class", "gpu"}, []expectedRequest{list})
	require.NoError(t, err)
	var got map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(stdout), &got))
	require.JSONEq(t, `null`, string(got["default_region_id"]))
	require.JSONEq(t, `true`, string(got["default_region_pinned"]))

	stdout, _, err = runCLIWithOutput(t, "yaml", []string{"region", "list", "--class", "gpu"}, []expectedRequest{list})
	require.NoError(t, err)
	require.Contains(t, stdout, "default_region_id: null")

	stdout, _, err = runCLIWithOutput(t, "table", []string{"region", "list", "--class", "gpu"}, []expectedRequest{list})
	require.NoError(t, err)
	require.NotContains(t, stdout, "(default)")

	stdout, _, err = runCLI(t, []string{"region", "list", "--class", "linux"}, []expectedRequest{list})
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal([]byte(stdout), &got))
	require.JSONEq(t, `"region-b"`, string(got["default_region_id"]))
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
