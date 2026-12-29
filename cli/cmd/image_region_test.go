// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	imageRegionID     = "11111111-1111-1111-1111-111111111111"
	capturedSandboxID = "22222222-2222-2222-2222-222222222222"
)

// imageRegionRun runs `image create` or `image build` with args and a --file
// holding fields, and returns the region_id the request carried.
func imageRegionRun(t *testing.T, build bool, fields string, args []string, refused bool) (region any, stderr string, err error) {
	t.Helper()
	body := map[string]any{}
	require.NoError(t, json.Unmarshal([]byte(fields), &body))
	request := expectedRequest{method: http.MethodPost, path: "/images", status: 202, response: `{"id":"` + imageRegionID + `","status":"pending"}`}
	command := []string{"image", "create", "img", "--no-wait"}
	if build {
		command = []string{"image", "build", "img", "--no-wait"}
		body["context"] = writeContextFile(t, []byte("tar-bytes"))
		request.contentType = "multipart/form-data"
		request.check = func(t *testing.T, r *http.Request, sent []byte) {
			parts := readMultipartParts(t, r.Header.Get("Content-Type"), sent)
			require.NotContains(t, parts, "builder_sandbox")
			if value, ok := parts["region_id"]; ok {
				region = value
			}
		}
	} else {
		body["source"] = map[string]any{"type": "registry", "ref": "python:3.12"}
		request.check = func(t *testing.T, _ *http.Request, sent []byte) {
			var decoded map[string]any
			require.NoError(t, json.Unmarshal(sent, &decoded))
			require.NotContains(t, decoded, "builder_sandbox")
			region = decoded["region_id"]
		}
	}
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "body.json")
	require.NoError(t, os.WriteFile(path, raw, 0o600))
	expected := []expectedRequest{request}
	if refused {
		expected = nil
	}
	_, stderr, err = runCLI(t, append(append(command, "--file", path), args...), expected)
	return region, stderr, err
}

func TestImageCreateAndBuild_selectTheBuilderRegion(t *testing.T) {
	for _, tc := range []struct {
		name   string
		file   string
		args   []string
		region any
		warns  bool
	}{
		{"nothing", `{}`, nil, nil, false},
		{"new flag", `{}`, []string{"--builder-region", "eu"}, "eu", false},
		{"new file field", `{"builder_sandbox":{"region_id":"eu"}}`, nil, "eu", false},
		{"empty builder sandbox", `{"builder_sandbox":{}}`, nil, nil, false},
		{"null builder sandbox", `{"builder_sandbox":null}`, nil, nil, false},
		{"null builder region", `{"builder_sandbox":{"region_id":null}}`, nil, nil, false},
		{"deprecated flag", `{}`, []string{"--region", "eu"}, "eu", true},
		{"deprecated file field", `{"region_id":"eu"}`, nil, "eu", true},
		{"equal flags", `{}`, []string{"--region", "eu", "--builder-region", "eu"}, "eu", true},
		{"equal file fields", `{"region_id":"eu","builder_sandbox":{"region_id":"eu"}}`, nil, "eu", true},
		{"both default", `{"region_id":"local","builder_sandbox":{"region_id":" "}}`, nil, nil, true},
		{"local flag", `{}`, []string{"--builder-region", "local"}, nil, false},
		{"local deprecated flag", `{}`, []string{"--region", " LOCAL "}, nil, true},
		{"local file field", `{"builder_sandbox":{"region_id":"Local"}}`, nil, nil, false},
		{"equal but for padding, as the API reads them", `{}`, []string{"--region", "eu", "--builder-region", " eu "}, " eu ", true},
		{"new flag over the new file field", `{"builder_sandbox":{"region_id":"us"}}`, []string{"--builder-region", "eu"}, "eu", false},
		{"new flag over the deprecated file field", `{"region_id":"us"}`, []string{"--builder-region", "eu"}, "eu", true},
		{"deprecated flag over the new file field", `{"builder_sandbox":{"region_id":"us"}}`, []string{"--region", "eu"}, "eu", true},
	} {
		for _, build := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/build=%t", tc.name, build), func(t *testing.T) {
				// When the region is named by those flags and that file.
				region, stderr, err := imageRegionRun(t, build, tc.file, tc.args, false)
				// Then the request carries it in one field, and a deprecated name warns once.
				require.NoError(t, err)
				require.Equal(t, tc.region, region)
				want := 0
				if tc.warns {
					want = 1
				}
				require.Equal(t, want, strings.Count(stderr, "Image region is deprecated. Use --builder-region or builder_sandbox.region_id."), stderr)
			})
		}
	}
}

func TestImageCreateAndBuild_refuseRegionsBeforeAnyRequest(t *testing.T) {
	for _, tc := range []struct {
		name, file string
		args       []string
		message    string
	}{
		{"flags disagree", `{}`, []string{"--region", "us", "--builder-region", "eu"}, "--region and --builder-region name different regions"},
		{"flags disagree on the default", `{}`, []string{"--region", "us", "--builder-region", "local"}, "--region and --builder-region name different regions"},
		{"empty new flag", `{}`, []string{"--builder-region", " "}, "--builder-region is empty"},
		{"file disagrees", `{"region_id":"us","builder_sandbox":{"region_id":"eu"}}`, nil, "region_id and builder_sandbox.region_id name different regions"},
		{"file disagrees under a flag", `{"region_id":"us","builder_sandbox":{"region_id":"eu"}}`, []string{"--builder-region", "eu"}, "region_id and builder_sandbox.region_id name different regions"},
		{"unknown builder field", `{"builder_sandbox":{"region":"eu"}}`, nil, `unknown field "region" (in "builder_sandbox")`},
		{"builder region type", `{"builder_sandbox":{"region_id":5}}`, nil, `"builder_sandbox.region_id" must be a string`},
		{"builder type", `{"builder_sandbox":"eu"}`, nil, `"builder_sandbox" must be an object`},
		{"region type", `{"region_id":5}`, nil, `"region_id" must be a string`},
		{"region type beside a builder region, under a flag", `{"region_id":5,"builder_sandbox":{"region_id":"eu"}}`, []string{"--builder-region", "eu"}, `"region_id" must be a string`},
	} {
		for _, build := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/build=%t", tc.name, build), func(t *testing.T) {
				_, stderr, err := imageRegionRun(t, build, tc.file, tc.args, true)
				require.ErrorContains(t, err, tc.message)
				require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
				require.NotContains(t, stderr, "Image region is deprecated")
			})
		}
	}
}

func TestImageCreateAndBuild_showTheBuilderSandboxOfAFile(t *testing.T) {
	for _, file := range []string{`{"builder_sandbox":{"region":"eu"}}`, `{"builder_sandbox":"eu"}`} {
		for _, build := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/build=%t", file, build), func(t *testing.T) {
				_, _, err := imageRegionRun(t, build, file, nil, true)
				var usage *cerr.Error
				require.ErrorAs(t, err, &usage)
				require.Contains(t, usage.Hint, `{"builder_sandbox": {"region_id": "<region>"}}`)
			})
		}
	}
}

func TestImageCreate_flagsOverrideAFileRegionOfAnotherType(t *testing.T) {
	for _, flag := range []string{"--region", "--builder-region"} {
		t.Run(flag, func(t *testing.T) {
			region, stderr, err := imageRegionRun(t, false, `{"region_id":5}`, []string{flag, "eu"}, false)
			require.NoError(t, err)
			require.Equal(t, "eu", region)
			require.Equal(t, 1, strings.Count(stderr, "Image region is deprecated."), stderr)
		})
	}
}

var regionFieldPattern = regexp.MustCompile(`"region_id":"[^"]*",|"region_ids":\[[^\]]*\],`)

// withoutRegionFields drops region_id and region_ids from an image or snapshot
// fixture.
func withoutRegionFields(fixture string) string {
	return regionFieldPattern.ReplaceAllString(fixture, "")
}

// forEachRegionShape runs test on items as the API sends them today, and on
// items without region fields.
func forEachRegionShape(t *testing.T, test func(t *testing.T, items func(string) string)) {
	t.Helper()
	t.Run("with regions", func(t *testing.T) { test(t, func(page string) string { return page }) })
	t.Run("without regions", func(t *testing.T) {
		test(t, func(page string) string {
			page = withoutRegionFields(page)
			assert.NotContains(t, page, `"region_id`)
			return page
		})
	})
}

func TestImagesAndSnapshots_areReadWithoutRegions(t *testing.T) {
	image, snapshot := withoutRegionFields(imageFixture(imageRegionID, "ready")), withoutRegionFields(snapshotFixture(imageRegionID, "full", "ready"))
	sandbox := expectedRequest{method: http.MethodGet, path: "/sandboxes/" + capturedSandboxID, status: 200, response: sandboxDetailFixture(capturedSandboxID, "linux", "running")}
	accepted := func(path string) expectedRequest {
		return expectedRequest{method: http.MethodPost, path: path, status: 202, response: `{"id":"` + imageRegionID + `","status":"pending"}`, check: func(*testing.T, *http.Request, []byte) {}}
	}
	read := func(path, response string) expectedRequest {
		return expectedRequest{method: http.MethodGet, path: path, status: 200, response: response, skipResponseContract: true}
	}
	contextFile := writeContextFile(t, []byte("tar-bytes"))
	images, snapshots := withSearchTotals(t, withoutRegionFields(imagePageFixture(imageRegionID))), withSearchTotals(t, withoutRegionFields(snapshotPageFixture(imageRegionID)))
	for _, fixture := range []string{image, snapshot, images, snapshots} {
		require.NotContains(t, fixture, "region")
	}
	for _, tc := range []struct {
		args     []string
		expected []expectedRequest
	}{
		{[]string{"image", "get", imageRegionID}, []expectedRequest{read("/images/"+imageRegionID, image)}},
		{[]string{"image", "list"}, []expectedRequest{read("/images/search", images)}},
		{[]string{"image", "create", "img", "--ref", "python:3.12"}, []expectedRequest{accepted("/images"), read("/images/"+imageRegionID, image)}},
		{[]string{"image", "build", "img", "--dockerfile", "Dockerfile", "--context", contextFile}, []expectedRequest{accepted("/images"), read("/images/"+imageRegionID, image)}},
		{[]string{"image", "capture", capturedSandboxID, "--name", "img"}, []expectedRequest{sandbox, accepted("/sandboxes/" + capturedSandboxID + "/images"), read("/images/"+imageRegionID, image)}},
		{[]string{"image", "promote", imageRegionID, "img"}, []expectedRequest{{method: http.MethodPatch, path: "/images/" + imageRegionID, status: 200, bodyJSON: `{"name":"img"}`, response: image, skipResponseContract: true}}},
		{[]string{"snapshot", "get", imageRegionID}, []expectedRequest{read("/snapshots/"+imageRegionID, snapshot)}},
		{[]string{"snapshot", "list"}, []expectedRequest{read("/snapshots/search", snapshots)}},
		{[]string{"snapshot", "create", capturedSandboxID, "--name", "snap"}, []expectedRequest{sandbox, accepted("/sandboxes/" + capturedSandboxID + "/snapshots"), read("/snapshots/"+imageRegionID, snapshot)}},
	} {
		for _, format := range []string{"json", "yaml", "table"} {
			t.Run(strings.Join(tc.args[:2], " ")+"/"+format, func(t *testing.T) {
				// When reading an item that has no region fields.
				stdout, stderr, err := runCLIWithOutput(t, format, tc.args, tc.expected)
				// Then it is printed, with no region and no warning.
				require.NoError(t, err)
				require.Contains(t, stdout, imageRegionID)
				require.NotContains(t, stdout, "region-b")
				require.NotContains(t, stderr, "deprecated")
			})
		}
	}
}

func TestImageList_warnsOnceWhenFilteringByRegion(t *testing.T) {
	regions := expectedRequest{method: http.MethodGet, path: "/regions", status: 200, response: `{"regions":[{"id":"region-b","name":"Region B","available":true,"parent_region_ids":[]}],"default_region_id":null,"default_region_pinned":false}`}
	last := strings.Replace(imagePageFixture("22222222-2222-2222-2222-222222222222"), `"next_cursor":"n1"`, `"next_cursor":null`, 1)
	for name, expected := range map[string][]expectedRequest{
		"search": {
			regions,
			{method: http.MethodGet, path: "/images/search", status: 200, response: withSearchTotals(t, imagePageFixture(imageRegionID))},
			{method: http.MethodGet, path: "/images/search", status: 200, response: withSearchTotals(t, last)},
		},
		"list route": {
			regions,
			searchNotConfiguredRequest("/images/search"),
			{method: http.MethodGet, path: "/images", status: 200, response: imagePageFixture(imageRegionID)},
			{method: http.MethodGet, path: "/images", status: 200, response: last},
		},
	} {
		t.Run(name, func(t *testing.T) {
			// When every page is listed with the deprecated filter.
			stdout, stderr, err := runCLI(t, []string{"image", "list", "--all", "--region", "region-b"}, expected)
			// Then the filter still works and warns once for all the pages.
			require.NoError(t, err)
			require.Len(t, requireJSONStdout(t, stdout)["items"], 2)
			require.Equal(t, 1, strings.Count(stderr, "Filtering images by region is deprecated and will stop working."), stderr)
		})
	}
}

func TestImageList_refusesToFilterImagesWithoutRegions(t *testing.T) {
	regions := expectedRequest{method: http.MethodGet, path: "/regions", status: 200, response: `{"regions":[{"id":"region-b","name":"Region B","available":true,"parent_region_ids":[]}],"default_region_id":null,"default_region_pinned":false}`}
	// Given an API that no longer returns image regions.
	page := expectedRequest{method: http.MethodGet, path: "/images/search", status: 200, response: withSearchTotals(t, withoutRegionFields(imagePageFixture(imageRegionID))), skipResponseContract: true}
	// When filtering by region.
	stdout, _, err := runCLI(t, []string{"image", "list", "--region", "region-b"}, []expectedRequest{regions, page})
	// Then the command says why instead of printing an empty list.
	require.EqualError(t, err, "The API no longer returns image regions, so image list cannot filter by region. Remove --region.")
	require.Empty(t, stdout)
	// And an empty page is still an empty list.
	page.response = withSearchTotals(t, `{"images":[],"next_cursor":null}`)
	stdout, _, err = runCLI(t, []string{"image", "list", "--region", "region-b"}, []expectedRequest{regions, page})
	require.NoError(t, err)
	require.Empty(t, requireJSONStdout(t, stdout)["items"])
}
