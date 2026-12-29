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
	wire["disk_bytes"] = 4096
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
	require.Equal(t, new(int64(4096)), snapshot.DiskBytes)
	require.Equal(t, "sbx", snapshot.SandboxID)
	require.Equal(t, "saved", snapshot.Name)
	require.Equal(t, "region-a", snapshot.Region)
	require.Equal(t, []string{"region-a", "region-b"}, snapshot.AvailableIn)
	require.Equal(t, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), snapshot.CreatedAt)
}

func TestSnapshotsGet_whenOptionalFieldsAreNull(t *testing.T) {
	// Given explicit nulls in optional metadata.
	wire := snapshotFixture("snap", "ready")
	for _, field := range []string{"bytes", "memory_bytes", "disk_bytes", "sandbox_id", "error"} {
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
	require.Nil(t, snapshot.DiskBytes)
	require.Empty(t, snapshot.SandboxID)
	require.Empty(t, snapshot.Error)
	require.Equal(t, SnapshotKindFull, snapshot.Kind)
	require.Equal(t, SnapshotClassLinux, snapshot.Class)
}

func TestSnapshotsGet_whenRequiredFieldIsMissing(t *testing.T) {
	for field := range snapshotFixture("snap", "ready") {
		if field == "region_id" || field == "region_ids" {
			continue // Read as optional: TestSnapshotsGet_whenRegionsAreNotReturned.
		}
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
		{"region_ids", "us"},
		{"region_ids", []any{nil}},
		{"region_ids", []any{false}},
		{"created_at", false},
		{"updated_at", "invalid"},
		{"bytes", "1"},
		{"memory_bytes", "4096"},
		{"memory_bytes", 1.25},
		{"disk_bytes", "4096"},
		{"disk_bytes", 1.25},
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
			var detail *Error
			require.ErrorAs(t, err, &detail)
			require.Equal(t, http.StatusBadRequest, detail.StatusCode)
			require.Equal(t, CodeBadRequest, detail.Code)
			require.Equal(t, SourceSDK, detail.Source)
			require.Contains(t, detail.Message, tt.field)
		})
	}
}

func TestSnapshotsGet_whenDiskMeasurementIsOptional(t *testing.T) {
	for _, tt := range []struct {
		id                  string
		bytes, memory, disk *int64
	}{
		{"measured", nil, new(int64(1024)), new(int64(4096))},
		{"missing", new(int64(2048)), new(int64(1024)), nil},
		{"null", new(int64(2048)), new(int64(1024)), nil},
		{"zero", new(int64(2048)), nil, new(int64(0))},
		{"large", nil, nil, new(int64(4294967297))},
	} {
		t.Run(tt.id, func(t *testing.T) {
			wire := snapshotFixture(tt.id, "ready")
			wire["bytes"], wire["memory_bytes"] = tt.bytes, tt.memory
			if tt.id != "missing" {
				wire["disk_bytes"] = tt.disk
			}
			fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /snapshots/" + tt.id: jsonHandler(t, wire)})
			client := newTestClient(t, fake.Server)
			snapshot, err := client.Snapshots().Get(t.Context(), tt.id, nil)
			require.NoError(t, err)
			require.Len(t, fake.requests(), 1)
			require.Equal(t, tt.bytes, snapshot.Bytes)
			require.Equal(t, tt.memory, snapshot.MemoryBytes)
			require.Equal(t, tt.disk, snapshot.DiskBytes)
		})
	}
}

func TestSnapshotsList_whenFiltersAreSet(t *testing.T) {
	// Given one snapshot page with distinct measurements and a continuation.
	first, second := snapshotFixture("one", "ready"), snapshotFixture("two", "ready")
	first["cursor"], second["cursor"] = "c1", "c2"
	first["bytes"], first["memory_bytes"], first["disk_bytes"] = nil, 1024, 4096
	second["bytes"], second["memory_bytes"], second["disk_bytes"] = 2048, nil, 0
	for _, tt := range []struct {
		status int
		code   string
	}{
		{200, ""},
		{404, "NOT_FOUND"},
		{501, "SEARCH_NOT_CONFIGURED"},
	} {
		t.Run(http.StatusText(tt.status), func(t *testing.T) {
			body := map[string]any{"snapshots": []any{first, second}, "next_cursor": "c2"}
			paths := []string{"/snapshots/search"}
			routes := map[string]http.HandlerFunc{}
			if tt.status == 200 {
				body["total"], body["total_relation"] = 4, "eq"
				routes["GET /snapshots/search"] = jsonHandler(t, body)
			} else {
				routes["GET /snapshots/search"] = func(w http.ResponseWriter, _ *http.Request) {
					writeCodedError(t, w, tt.status, tt.code)
				}
				routes["GET /snapshots"] = jsonHandler(t, body)
				paths = append(paths, "/snapshots")
			}
			fake := newFakeServer(t, routes)
			client := newTestClient(t, fake.Server)
			// When requesting a filtered page.
			page, err := client.Snapshots().List(t.Context(), &ListSnapshotsOptions{
				Cursor: "first", Limit: 2, Name: "saved", SandboxID: "sbx",
			})
			// Then each route receives the same filters and returns the same sizes.
			require.NoError(t, err)
			require.Len(t, page.Items, 2)
			require.Equal(t, "one", page.Items[0].ID)
			require.Nil(t, page.Items[0].Bytes)
			require.Equal(t, new(int64(1024)), page.Items[0].MemoryBytes)
			require.Equal(t, new(int64(4096)), page.Items[0].DiskBytes)
			require.Equal(t, "two", page.Items[1].ID)
			require.Equal(t, new(int64(2048)), page.Items[1].Bytes)
			require.Nil(t, page.Items[1].MemoryBytes)
			require.Equal(t, new(int64(0)), page.Items[1].DiskBytes)
			require.Equal(t, "c2", page.NextCursor)
			requests := fake.requests()
			require.Len(t, requests, len(paths))
			for i, path := range paths {
				require.Equal(t, path, requests[i].Path)
				require.Equal(t, url.Values{
					"cursor": {"first"}, "limit": {"2"}, "name": {"saved"}, "sandbox_id": {"sbx"},
				}, requests[i].Query)
			}
		})
	}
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
