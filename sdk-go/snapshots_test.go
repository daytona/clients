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

func snapshotFixture(id, status string) map[string]any {
	return map[string]any{
		"id": id, "name": "saved", "status": status, "class": "linux", "kind": "full",
		"region_id": "region-a", "region_ids": []string{"region-a", "region-b"},
		"created_at": "2026-01-01T00:00:00Z", "updated_at": "2026-01-02T00:00:00Z",
	}
}

func TestSnapshotsGet_whenFutureMetadataArrives(t *testing.T) {
	// Given unknown variants with distinct snapshot sizes and source identity.
	wire := snapshotFixture("snap", "future-status")
	wire["class"], wire["kind"], wire["future_field"] = "future-class", "future-kind", true
	wire["bytes"], wire["memory_bytes"], wire["sandbox_id"] = 2048, 1024, "sbx"
	fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /snapshots/snap": jsonHandler(t, wire)})
	client := newTestClient(t, fake.Server)
	// When reading the snapshot.
	snapshot, err := client.Snapshots().Get(t.Context(), "snap", nil)
	// Then normalized variants preserve their raw values and sizes stay distinct.
	require.NoError(t, err)
	require.Equal(t, SnapshotClassUnknown, snapshot.Class)
	require.Equal(t, "future-class", snapshot.RawClass)
	require.Equal(t, SnapshotKindUnknown, snapshot.Kind)
	require.Equal(t, "future-kind", snapshot.RawKind)
	require.Equal(t, SnapshotStatusUnknown, snapshot.Status)
	require.Equal(t, "future-status", snapshot.RawStatus)
	require.NotNil(t, snapshot.Bytes)
	require.NotNil(t, snapshot.MemoryBytes)
	require.Equal(t, int64(2048), *snapshot.Bytes)
	require.Equal(t, int64(1024), *snapshot.MemoryBytes)
	require.Equal(t, "sbx", snapshot.SandboxID)
	require.Equal(t, "saved", snapshot.Name)
	require.Equal(t, "region-a", snapshot.Region)
	require.Equal(t, []string{"region-a", "region-b"}, snapshot.AvailableIn)
	require.Equal(t, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), snapshot.CreatedAt)
}

func TestSnapshotsGet_whenOptionalFieldsAreNull(t *testing.T) {
	// Given explicit nulls in optional metadata.
	wire := snapshotFixture("snap", "ready")
	for _, field := range []string{"bytes", "memory_bytes", "sandbox_id", "error"} {
		wire[field] = nil
	}
	fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /snapshots/snap": jsonHandler(t, wire)})
	client := newTestClient(t, fake.Server)
	// When reading.
	snapshot, err := client.Snapshots().Get(t.Context(), "snap", nil)
	// Then absence stays distinct from a reported size of zero.
	require.NoError(t, err)
	require.Nil(t, snapshot.Bytes)
	require.Nil(t, snapshot.MemoryBytes)
	require.Empty(t, snapshot.SandboxID)
	require.Empty(t, snapshot.Error)
	require.Equal(t, SnapshotKindFull, snapshot.Kind)
	require.Equal(t, SnapshotClassLinux, snapshot.Class)
}

func TestSnapshotsGet_whenRequiredFieldIsMissing(t *testing.T) {
	for field := range snapshotFixture("snap", "ready") {
		t.Run(field, func(t *testing.T) {
			// Given one absent required field.
			wire := snapshotFixture("snap", "ready")
			delete(wire, field)
			fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /snapshots/snap": jsonHandler(t, wire)})
			client := newTestClient(t, fake.Server)
			// When reading.
			_, err := client.Snapshots().Get(t.Context(), "snap", nil)
			// Then the SDK identifies the malformed field.
			require.ErrorIs(t, err, ErrBadRequest)
			var detail *Error
			require.ErrorAs(t, err, &detail)
			require.Equal(t, SourceSDK, detail.Source)
			require.Contains(t, detail.Message, field)
		})
	}
}

func TestSnapshotsGet_whenFieldTypesAreMalformed(t *testing.T) {
	for _, tt := range []struct {
		field string
		value any
	}{
		{"id", true},
		{"name", 1},
		{"class", 1},
		{"kind", []any{}},
		{"status", nil},
		{"region_id", 1},
		{"region_ids", nil},
		{"region_ids", []any{nil}},
		{"region_ids", []any{false}},
		{"created_at", false},
		{"updated_at", "invalid"},
		{"bytes", "1"},
		{"memory_bytes", 1.25},
		{"sandbox_id", false},
		{"error", map[string]any{}},
	} {
		t.Run(tt.field, func(t *testing.T) {
			// Given a complete snapshot with a single malformed field.
			wire := snapshotFixture("snap", "ready")
			wire[tt.field] = tt.value
			fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /snapshots/snap": jsonHandler(t, wire)})
			client := newTestClient(t, fake.Server)
			// When mapping it.
			_, err := client.Snapshots().Get(t.Context(), "snap", nil)
			// Then no invalid snapshot is returned.
			require.ErrorIs(t, err, ErrBadRequest)
		})
	}
}

func TestSnapshotsList_whenFiltersAreSet(t *testing.T) {
	// Given one snapshot page with a continuation.
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"GET /snapshots/search": jsonHandler(t, map[string]any{
			"snapshots": []any{snapshotFixture("snap", "ready")}, "next_cursor": "next",
		}),
	})
	client := newTestClient(t, fake.Server)
	// When requesting a filtered page.
	page, err := client.Snapshots().List(t.Context(), &ListSnapshotsOptions{
		Cursor: "first", Limit: 2, Name: "saved", SandboxID: "sbx",
	})
	// Then every filter reaches the server without fetching the continuation.
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.Equal(t, "snap", page.Items[0].ID)
	require.Equal(t, "next", page.NextCursor)
	requests := fake.requests()
	require.Len(t, requests, 1)
	require.Equal(t, url.Values{
		"cursor": {"first"}, "limit": {"2"}, "name": {"saved"}, "sandbox_id": {"sbx"},
	}, requests[0].Query)
}

func TestSnapshotsList_whenPageIsMalformed(t *testing.T) {
	for _, body := range []any{
		nil,
		[]any{},
		map[string]any{},
		map[string]any{"snapshots": nil},
		map[string]any{"snapshots": []any{nil}},
		map[string]any{"snapshots": []any{true}},
		map[string]any{"snapshots": []any{}, "next_cursor": false},
	} {
		t.Run("malformed page", func(t *testing.T) {
			// Given a malformed envelope or element.
			fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /snapshots/search": jsonHandler(t, body)})
			client := newTestClient(t, fake.Server)
			// When listing snapshots.
			_, err := client.Snapshots().List(t.Context(), nil)
			// Then the bad response is classified consistently.
			require.ErrorIs(t, err, ErrBadRequest)
		})
	}
}

func TestSnapshotsList_whenRegionsFilterIsSet(t *testing.T) {
	for _, tt := range []struct {
		name    string
		options ListSnapshotsOptions
		want    url.Values
	}{
		{
			name:    "single region",
			options: ListSnapshotsOptions{Regions: []string{"us"}},
			want:    url.Values{"region_ids": {"us"}},
		},
		{
			name:    "local region verbatim",
			options: ListSnapshotsOptions{Regions: []string{"local"}},
			want:    url.Values{"region_ids": {"local"}},
		},
		{
			name: "multiple regions with other filters",
			options: ListSnapshotsOptions{
				Cursor: "first", Limit: 5, Name: "saved", SandboxID: "sbx", Regions: []string{"us", "eu"},
			},
			want: url.Values{
				"cursor": {"first"}, "limit": {"5"}, "name": {"saved"}, "sandbox_id": {"sbx"}, "region_ids": {"us,eu"},
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Given a search endpoint returning one snapshot page.
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"GET /snapshots/search": jsonHandler(t, map[string]any{
					"snapshots": []any{snapshotFixture("snap", "ready")},
				}),
			})
			client := newTestClient(t, fake.Server)
			// When listing snapshots with region filters.
			page, err := client.Snapshots().List(t.Context(), &tt.options)
			// Then GET /snapshots/search receives the exact query parameters.
			require.NoError(t, err)
			require.Len(t, page.Items, 1)
			requests := fake.requests()
			require.Len(t, requests, 1)
			require.Equal(t, http.MethodGet, requests[0].Method)
			require.Equal(t, "/snapshots/search", requests[0].Path)
			require.Equal(t, tt.want, requests[0].Query)
		})
	}
}

func TestSnapshotsList_whenRegionsAreInvalid(t *testing.T) {
	for _, tt := range []struct {
		name    string
		regions []string
		message string
	}{
		{"empty slice", []string{}, "regions must name at least one value"},
		{"empty entry", []string{""}, "regions entries must be non-empty strings without commas"},
		{"mixed empty entry", []string{"us", ""}, "regions entries must be non-empty strings without commas"},
		{"comma in entry", []string{"a,b"}, "regions entries must be non-empty strings without commas"},
		{"invalid utf8", []string{"\xff"}, "regions entries must be non-empty strings without commas"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Given invalid Regions options.
			fake := newFakeServer(t, nil)
			client := newTestClient(t, fake.Server)
			// When listing snapshots.
			_, err := client.Snapshots().List(t.Context(), &ListSnapshotsOptions{Regions: tt.regions})
			// Then validation fails locally with the expected SDK bad-request message.
			require.ErrorIs(t, err, ErrBadRequest)
			var detail *Error
			require.ErrorAs(t, err, &detail)
			require.Equal(t, SourceSDK, detail.Source)
			require.Equal(t, tt.message, detail.Message)
			require.Empty(t, fake.requests())
		})
	}
}

func TestSnapshotsListAll_whenRegionsFilterIsCloned(t *testing.T) {
	// Given two snapshot pages served from search.
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"GET /snapshots/search": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("cursor") == "" {
				writeJSON(t, w, map[string]any{
					"snapshots":   []any{snapshotFixture("first", "ready")},
					"next_cursor": "page-2",
				})
				return
			}
			writeJSON(t, w, map[string]any{
				"snapshots": []any{snapshotFixture("second", "ready")},
			})
		},
	})
	client := newTestClient(t, fake.Server)
	regions := []string{"us", "eu"}
	// When mutating the caller's slice after constructing ListAll and between pages.
	seq := client.Snapshots().ListAll(t.Context(), &ListSnapshotsOptions{Regions: regions})
	regions[0] = "ap"
	var ids []string
	for snapshot, err := range seq {
		require.NoError(t, err)
		ids = append(ids, snapshot.ID)
		regions[1] = "mutated"
	}
	// Then every page still receives the original region_ids.
	require.Equal(t, []string{"first", "second"}, ids)
	requests := fake.requests()
	require.Len(t, requests, 2)
	require.Equal(t, url.Values{"region_ids": {"us,eu"}}, requests[0].Query)
	require.Equal(t, url.Values{"cursor": {"page-2"}, "region_ids": {"us,eu"}}, requests[1].Query)

	// And a non-nil empty slice stays invalid when cloned by ListAll.
	var emptyErr error
	for _, err := range client.Snapshots().ListAll(t.Context(), &ListSnapshotsOptions{Regions: []string{}}) {
		emptyErr = err
	}
	require.ErrorIs(t, emptyErr, ErrBadRequest)
	var detail *Error
	require.ErrorAs(t, emptyErr, &detail)
	require.Equal(t, SourceSDK, detail.Source)
	require.Equal(t, "regions must name at least one value", detail.Message)
	require.Len(t, fake.requests(), 2)
}
