// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"encoding/json"
	"maps"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestImageCopy(t *testing.T) {
	key := randomIdempotencyKey()
	f := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /orgs/org/image-copies": func(w http.ResponseWriter, r *http.Request) {
			var body map[string]string
			expected := map[string]string{
				"source_image_id":        "img_src",
				"source_project_id":      "stage",
				"destination_project_id": "prod",
				"region_id":              "us",
				"name":                   "app",
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !maps.Equal(body, expected) {
				t.Errorf("unexpected copy request %v (%v)", body, err)
			}
			if r.Header.Get("Idempotency-Key") != key {
				t.Error("missing retry key")
			}
			jsonHandler(t, map[string]string{"id": "img_dst", "status": "pending"})(w, r)
		},
		"GET /orgs/org/image-copies/img_dst": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.RawQuery != "destination_project_id=prod&region_id=us&timeout_ms=0&wait=ready" {
				t.Errorf("query %s", r.URL.RawQuery)
			}
			jsonHandler(t, map[string]string{"id": "img_dst", "status": "failed", "error": "copy failed"})(w, r)
		},
	})
	images := newTestClient(t, f.Server).Images()
	copy, err := images.CreateCopy(t.Context(), "img_src", CreateImageCopyOptions{OrganizationID: "org", SourceProjectID: "stage", DestinationProjectID: "prod", Name: "app", RegionID: "us", IdempotencyKey: key})
	require.NoError(t, err)
	require.Equal(t, "pending", copy.Status)
	var zero time.Duration
	opts := GetImageCopyOptions{OrganizationID: "org", DestinationProjectID: "prod", RegionID: "us", Wait: "ready", Timeout: &zero}
	result, err := images.GetCopy(t.Context(), copy.ID, opts)
	require.NoError(t, err)
	require.Equal(t, "copy failed", result.Error)
	negative := -time.Second
	opts.Timeout = &negative
	_, err = images.GetCopy(t.Context(), copy.ID, opts)
	require.ErrorIs(t, err, ErrBadRequest)
	opts.Wait = "invalid"
	_, err = images.GetCopy(t.Context(), copy.ID, opts)
	require.ErrorIs(t, err, ErrBadRequest)
}
