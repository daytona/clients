// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Image build history: Images.ListBuilds / ListBuildsAll and Image.LastBuild.
// Python's twin is tests/test_image_builds.py, TypeScript's
// tests/image-builds.test.ts.

func imageBuildFixture(changes map[string]any) map[string]any {
	return merged(map[string]any{
		"id": "6f1c2d9e-8b3a-4f57-9c1e-2a7d5b4e0c13", "image_id": "img_1", "status": "failed",
		"cause": "build_command", "charge_status": "sent", "billable": true, "cpu": 2, "memory_mib": 4096,
		"region_id": "region-a", "started_at": "2026-01-01T00:00:00Z", "ended_at": "2026-01-01T00:03:12Z",
		"duration_seconds": 192, "error": "RUN make exited with code 2",
		"created_at": "2026-01-01T00:00:00Z", "updated_at": "2026-01-01T00:03:12Z",
	}, changes)
}

func runningImageBuildFixture(changes map[string]any) map[string]any {
	return imageBuildFixture(merged(map[string]any{
		"status": "running", "cause": nil, "error": nil, "ended_at": nil, "billable": nil, "charge_status": "pending",
	}, changes))
}

func expectedFailedImageBuild() ImageBuild {
	billable := true
	return ImageBuild{
		ID: "6f1c2d9e-8b3a-4f57-9c1e-2a7d5b4e0c13", ImageID: "img_1",
		Status: ImageBuildStatusFailed, RawStatus: "failed", CPU: 2, MemoryMiB: 4096, Region: "region-a",
		StartedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Duration: 192 * time.Second,
		ChargeStatus: ImageBuildChargeStatusSent, RawChargeStatus: "sent",
		CreatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), UpdatedAt: time.Date(2026, 1, 1, 0, 3, 12, 0, time.UTC),
		Cause: ImageBuildCauseBuildCommand, RawCause: "build_command", Error: "RUN make exited with code 2",
		EndedAt: time.Date(2026, 1, 1, 0, 3, 12, 0, time.UTC), Billable: &billable,
	}
}

func requireSameBuild(t *testing.T, want, got ImageBuild) {
	t.Helper()
	require.True(t, want.StartedAt.Equal(got.StartedAt))
	require.True(t, want.CreatedAt.Equal(got.CreatedAt))
	require.True(t, want.UpdatedAt.Equal(got.UpdatedAt))
	require.True(t, want.EndedAt.Equal(got.EndedAt))
	want.StartedAt, want.CreatedAt, want.UpdatedAt, want.EndedAt = got.StartedAt, got.CreatedAt, got.UpdatedAt, got.EndedAt
	require.Equal(t, want, got)
}

func TestImagesListBuilds_readsOnePageByName(t *testing.T) {
	// Given a page with a running and a failed build.
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"GET /images/{id}/builds": jsonHandler(t, map[string]any{
			"image_builds": []any{runningImageBuildFixture(map[string]any{"id": "b2"}), imageBuildFixture(nil)},
			"next_cursor":  "c2",
		}),
	})
	client := newTestClient(t, fake.Server)

	// When listing the builds of an image by its name.
	page, err := client.Images().ListBuilds(t.Context(), "my image", &ListImageBuildsOptions{Cursor: "c1", Limit: 2})

	// Then one GET of the builds route maps to SDK models.
	require.NoError(t, err)
	requests := fake.requests()
	require.Len(t, requests, 1)
	require.Equal(t, http.MethodGet, requests[0].Method)
	require.Equal(t, "/images/my%20image/builds", requests[0].Path)
	require.Equal(t, url.Values{"cursor": {"c1"}, "limit": {"2"}}, requests[0].Query)
	require.Equal(t, "c2", page.NextCursor)
	require.Len(t, page.Items, 2)
	requireSameBuild(t, expectedFailedImageBuild(), page.Items[1])
	running := page.Items[0]
	require.Equal(t, "b2", running.ID)
	require.Equal(t, ImageBuildStatusRunning, running.Status)
	require.Equal(t, ImageBuildChargeStatusPending, running.ChargeStatus)
	require.Empty(t, running.Cause)
	require.Empty(t, running.RawCause)
	require.Empty(t, running.Error)
	require.True(t, running.EndedAt.IsZero())
	require.Nil(t, running.Billable)
}

func TestImagesListBuilds_whenTheImageHasNoBuilds(t *testing.T) {
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"GET /images/{id}/builds": jsonHandler(t, map[string]any{"image_builds": []any{}}),
	})
	client := newTestClient(t, fake.Server)

	page, err := client.Images().ListBuilds(t.Context(), "img_1", nil)

	require.NoError(t, err)
	require.Empty(t, page.Items)
	require.Empty(t, page.NextCursor)
	require.Empty(t, fake.requests()[0].Query)
}

func TestImagesListBuildsAll_walksEveryPage(t *testing.T) {
	// Given two pages of builds.
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"GET /images/{id}/builds": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("cursor") == "c2" {
				writeJSON(t, w, map[string]any{"image_builds": []any{imageBuildFixture(map[string]any{"id": "b1"})}})
				return
			}
			writeJSON(t, w, map[string]any{
				"image_builds": []any{imageBuildFixture(map[string]any{"id": "b3"}), imageBuildFixture(map[string]any{"id": "b2"})},
				"next_cursor":  "c2",
			})
		},
	})
	client := newTestClient(t, fake.Server)

	// When walking every page.
	var ids []string
	for build, err := range client.Images().ListBuildsAll(t.Context(), "img_1", &ListImageBuildsOptions{Limit: 2}) {
		require.NoError(t, err)
		ids = append(ids, build.ID)
	}

	// Then every build is visited in order, one request per page.
	require.Equal(t, []string{"b3", "b2", "b1"}, ids)
	requests := fake.requests()
	require.Len(t, requests, 2)
	require.Equal(t, url.Values{"limit": {"2"}}, requests[0].Query)
	require.Equal(t, url.Values{"cursor": {"c2"}, "limit": {"2"}}, requests[1].Query)
}

func TestImagesListBuildsAll_whenAPageFailsTransiently(t *testing.T) {
	// Given a builds page that fails once with a gateway error.
	pauses := recordPageRetryPauses(t)
	calls := 0
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"GET /images/{id}/builds": func(w http.ResponseWriter, _ *http.Request) {
			calls++
			if calls == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			writeJSON(t, w, map[string]any{"image_builds": []any{imageBuildFixture(nil)}})
		},
	})
	client := newTestClient(t, fake.Server)

	// When walking the builds.
	var ids []string
	for build, err := range client.Images().ListBuildsAll(t.Context(), "img_1", nil) {
		require.NoError(t, err)
		ids = append(ids, build.ID)
	}

	// Then the page is read again and the walk completes.
	require.Len(t, ids, 1)
	require.Equal(t, 2, calls)
	require.Len(t, *pauses, 1)
}

func TestImagesListBuilds_closesTheBuildVocabularies(t *testing.T) {
	for _, tt := range []struct {
		name   string
		wire   map[string]any
		status ImageBuildStatus
		cause  ImageBuildCause
		charge ImageBuildChargeStatus
	}{
		{"later values", map[string]any{"status": "queued", "cause": "quota", "charge_status": "refunded"}, ImageBuildStatusUnknown, ImageBuildCauseUnknown, ImageBuildChargeStatusUnknown},
		{"known values", map[string]any{"status": "succeeded", "cause": "platform", "charge_status": "not_billable"}, ImageBuildStatusSucceeded, ImageBuildCausePlatform, ImageBuildChargeStatusNotBillable},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"GET /images/{id}/builds": jsonHandler(t, map[string]any{"image_builds": []any{imageBuildFixture(tt.wire)}}),
			})
			client := newTestClient(t, fake.Server)

			page, err := client.Images().ListBuilds(t.Context(), "img_1", nil)

			require.NoError(t, err)
			build := page.Items[0]
			require.Equal(t, tt.status, build.Status)
			require.Equal(t, tt.cause, build.Cause)
			require.Equal(t, tt.charge, build.ChargeStatus)
			require.Equal(t, tt.wire["status"], build.RawStatus)
			require.Equal(t, tt.wire["cause"], build.RawCause)
			require.Equal(t, tt.wire["charge_status"], build.RawChargeStatus)
		})
	}
}

func TestImagesListBuilds_whenTheResponseIsMalformed(t *testing.T) {
	for _, tt := range []struct {
		name    string
		payload map[string]any
		field   string
	}{
		{"no builds array", map[string]any{"next_cursor": nil}, "image_builds"},
		{"a build without an id", map[string]any{"image_builds": []any{imageBuildFixture(map[string]any{"id": nil})}}, "id"},
		{"a cpu that is not a number", map[string]any{"image_builds": []any{imageBuildFixture(map[string]any{"cpu": "2"})}}, "cpu"},
		{"a bad started_at", map[string]any{"image_builds": []any{imageBuildFixture(map[string]any{"started_at": "yesterday"})}}, "started_at"},
		{"no charge status", map[string]any{"image_builds": []any{imageBuildFixture(map[string]any{"charge_status": nil})}}, "charge_status"},
		{"a memory above int32", map[string]any{"image_builds": []any{imageBuildFixture(map[string]any{"memory_mib": int64(1) << 40})}}, "memory_mib"},
		{"a fractional duration", map[string]any{"image_builds": []any{imageBuildFixture(map[string]any{"duration_seconds": 1.5})}}, "duration_seconds"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /images/{id}/builds": jsonHandler(t, tt.payload)})
			client := newTestClient(t, fake.Server)

			_, err := client.Images().ListBuilds(t.Context(), "img_1", nil)

			require.ErrorIs(t, err, ErrBadRequest)
			var detail *Error
			require.ErrorAs(t, err, &detail)
			require.Equal(t, SourceSDK, detail.Source)
			require.Contains(t, err.Error(), tt.field)
		})
	}
}

func TestImagesListBuilds_refusesBadInputBeforeAnyRequest(t *testing.T) {
	for _, tt := range []struct {
		name  string
		image string
		opts  *ListImageBuildsOptions
	}{
		{"an empty image", "", nil},
		{"a dot-dot image", "..", nil},
		{"a negative limit", "img_1", &ListImageBuildsOptions{Limit: -1}},
		{"a limit above 200", "img_1", &ListImageBuildsOptions{Limit: 201}},
		{"an invalid UTF-8 cursor", "img_1", &ListImageBuildsOptions{Cursor: "\xff"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fake := newFakeServer(t, map[string]http.HandlerFunc{})
			client := newTestClient(t, fake.Server)

			_, err := client.Images().ListBuilds(t.Context(), tt.image, tt.opts)

			require.ErrorIs(t, err, ErrBadRequest)
			require.Empty(t, fake.requests())
		})
	}
}

func TestImageList_reportsEachImagesLastBuild(t *testing.T) {
	// Given a list page whose image carries its newest build.
	image := imageFixture("img_1", "failed")
	image["last_build"] = imageBuildFixture(nil)
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"GET /images/search": jsonHandler(t, map[string]any{"images": []any{image}, "total": 1, "total_relation": "eq"}),
	})
	client := newTestClient(t, fake.Server)

	// When listing images.
	page, err := client.Images().List(t.Context(), nil)

	// Then the image reports that build.
	require.NoError(t, err)
	require.NotNil(t, page.Items[0].LastBuild)
	requireSameBuild(t, expectedFailedImageBuild(), *page.Items[0].LastBuild)
}

func TestImageGet_whenTheLastBuildIsMalformed(t *testing.T) {
	wire := imageFixture("img", "ready")
	wire["last_build"] = imageBuildFixture(map[string]any{"duration_seconds": "long"})
	fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /images/img": jsonHandler(t, wire)})
	client := newTestClient(t, fake.Server)

	_, err := client.Images().Get(t.Context(), "img", nil)

	require.ErrorIs(t, err, ErrBadRequest)
	require.Contains(t, err.Error(), "duration_seconds")
}
