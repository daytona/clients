// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/stretchr/testify/require"
)

const failedImageBuildFixture = `{"id":"6f1c2d9e-8b3a-4f57-9c1e-2a7d5b4e0c13","image_id":"img_1","status":"failed","cause":"build_command","charge_status":"sent","billable":true,"cpu":2,"memory_mib":4096,"region_id":"region-a","started_at":"2026-01-01T00:00:00Z","ended_at":"2026-01-01T00:03:12Z","duration_seconds":192,"error":"RUN make exited with code 2","created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:03:12Z"}`

const runningImageBuildFixture = `{"id":"7a2d3e0f-9c4b-4a68-8d2f-3b8e6c5f1d24","image_id":"img_1","status":"running","cause":null,"charge_status":"pending","billable":null,"cpu":1,"memory_mib":2048,"region_id":"region-a","started_at":"2026-01-02T00:00:00Z","ended_at":null,"duration_seconds":30,"error":null,"created_at":"2026-01-02T00:00:00Z","updated_at":"2026-01-02T00:00:30Z"}`

func TestImageBuilds_listsOnePageAsJSON(t *testing.T) {
	// Given an image, named with a space, whose builds the API pages.
	page := `{"image_builds":[` + runningImageBuildFixture + `,` + failedImageBuildFixture + `],"next_cursor":"c2"}`

	// When listing its builds as JSON.
	stdout, _, err := runCLI(t, []string{"image", "builds", "my app", "--limit", "2", "--cursor", "c1"}, []expectedRequest{
		{method: http.MethodGet, path: "/images/my app/builds", query: "cursor=c1&limit=2", status: 200, response: page},
	})

	// Then the API's items and the next cursor are printed as given.
	require.NoError(t, err)
	var got struct {
		Items      []map[string]any `json:"items"`
		NextCursor string           `json:"next_cursor"`
	}
	require.NoError(t, json.Unmarshal([]byte(stdout), &got), stdout)
	require.Equal(t, "c2", got.NextCursor)
	require.Len(t, got.Items, 2)
	require.Equal(t, "running", got.Items[0]["status"])
	require.Equal(t, "build_command", got.Items[1]["cause"])
	require.Equal(t, "sent", got.Items[1]["charge_status"])
}

func TestImageBuilds_refusesAnImageReferenceThatIsNoPathSegment(t *testing.T) {
	for _, ref := range []string{"", "   ", ".", ".."} {
		// When the reference is blank, `.` or `..`, no request is made.
		_, _, err := runCLI(t, []string{"image", "builds", ref}, nil)

		// Then it is a usage error naming what is wrong.
		require.Error(t, err, "%q", ref)
		require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err), "%q", ref)
		if strings.TrimSpace(ref) == "" {
			require.Contains(t, err.Error(), "argument <id-or-name> is empty")
		} else {
			require.Contains(t, err.Error(), "image id or name must not be . or ..", "%q", ref)
		}
	}
}

func TestImageBuilds_followsEveryPageWithAll(t *testing.T) {
	stdout, _, err := runCLI(t, []string{"image", "builds", "img_1", "--all"}, []expectedRequest{
		{method: http.MethodGet, path: "/images/img_1/builds", query: "limit=100", status: 200, response: `{"image_builds":[` + runningImageBuildFixture + `],"next_cursor":"c2"}`},
		{method: http.MethodGet, path: "/images/img_1/builds", query: "cursor=c2&limit=100", status: 200, response: `{"image_builds":[` + failedImageBuildFixture + `],"next_cursor":null}`},
	})

	require.NoError(t, err)
	var got struct {
		Items []map[string]any `json:"items"`
	}
	require.NoError(t, json.Unmarshal([]byte(stdout), &got), stdout)
	require.Len(t, got.Items, 2)
}

func TestImageBuilds_rendersATable(t *testing.T) {
	stdout, _, err := runCLIWithOutput(t, "table", []string{"image", "builds", "img_1"}, []expectedRequest{
		{method: http.MethodGet, path: "/images/img_1/builds", query: "limit=100", status: 200, response: `{"image_builds":[` + runningImageBuildFixture + `,` + failedImageBuildFixture + `]}`},
	})

	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	require.Len(t, lines, 3, stdout)
	headers := []string{"ID", "STATUS", "CAUSE", "STARTED", "DURATION", "CPU", "MEMORY_MIB", "REGION", "BILLABLE", "CHARGE", "ERROR"}
	require.Equal(t, headers, strings.Fields(lines[0]))
	// Cells are read by column position, so an empty cell is checked too.
	require.Equal(t, []string{"7a2d3e0f-9c4b-4a68-8d2f-3b8e6c5f1d24", "running", "", "2026-01-02T00:00:00Z", "30s", "1", "2048", "region-a", "", "pending", ""}, tableCells(lines[0], lines[1]))
	require.Equal(t, []string{"6f1c2d9e-8b3a-4f57-9c1e-2a7d5b4e0c13", "failed", "build_command", "2026-01-01T00:00:00Z", "3m12s", "2", "4096", "region-a", "true", "sent", "RUN make exited with code 2"}, tableCells(lines[0], lines[2]))
}

func TestImageBuilds_whenTheImageHasNoBuilds(t *testing.T) {
	stdout, _, err := runCLIWithOutput(t, "table", []string{"image", "builds", "img_1"}, []expectedRequest{
		{method: http.MethodGet, path: "/images/img_1/builds", query: "limit=100", status: 200, response: `{"image_builds":[]}`},
	})

	require.NoError(t, err)
	require.Equal(t, "No results.", strings.TrimSpace(stdout))
}

func TestImageGet_showsTheLastBuild(t *testing.T) {
	image := strings.TrimSuffix(imageFixture("img_1", "failed"), "}") + `,"last_build":` + failedImageBuildFixture + `}`

	stdout, _, err := runCLIWithOutput(t, "table", []string{"image", "get", "img_1"}, []expectedRequest{
		{method: http.MethodGet, path: "/images/img_1", status: 200, response: image},
	})

	require.NoError(t, err)
	require.Regexp(t, `(?m)^last_build\s+failed \(build_command\)$`, stdout)
}

// tableCells splits a plain table row into its cells at the column starts of
// the header line, keeping empty cells.
func tableCells(header, row string) []string {
	var starts []int
	for i := range header {
		if header[i] != ' ' && (i == 0 || header[i-1] == ' ') {
			starts = append(starts, i)
		}
	}
	cells := make([]string, len(starts))
	for i, start := range starts {
		end := len(row)
		if i+1 < len(starts) && starts[i+1] < end {
			end = starts[i+1]
		}
		if start < end {
			cells[i] = strings.TrimSpace(row[start:end])
		}
	}
	return cells
}
