// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCreateFromBuild_whenRegistryImportOutlastsCreateTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given a registry import pending beyond the sandbox's explicit budget.
		var began time.Time
		var creates int
		var sentTimeout int64
		handler := func(w http.ResponseWriter, r *http.Request) {
			switch r.Method + " " + r.URL.Path {
			case "POST /images":
				writeJSON(t, w, map[string]string{"id": "img-build"})
			case "GET /images/img-build":
				if began.IsZero() {
					began = time.Now()
				}
				if r.URL.Query().Get("wait") == "ready" {
					timer := time.NewTimer(min(time.Minute, 100*time.Second-time.Since(began)))
					defer timer.Stop()
					select {
					case <-r.Context().Done():
						return
					case <-timer.C:
					}
				}
				status := "pending"
				if time.Since(began) >= 100*time.Second {
					status = "ready"
				}
				// Imports need not report LastBuild.
				writeJSON(t, w, buildImageFixture(status))
			case "POST /sandboxes":
				creates++
				var body struct {
					Timeout int64 `json:"create_timeout_seconds"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Errorf("invalid create body: %v", err)
					return
				}
				sentTimeout = body.Timeout
				writeJSON(t, w, map[string]string{"id": "sbx-built", "status": "running"})
			default:
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			}
		}
		client := newTestClient(t, &httptest.Server{URL: "http://build.example"},
			WithHTTPClient(&http.Client{Transport: rawBatchTransport{handler: handler}}))
		timeout := time.Minute

		// When creating from the bare registry builder.
		sandbox, err := client.CreateFromBuild(t.Context(), NewImageBuilder("alpine"),
			&CreateFromBuildOptions{
				CreateOptions: CreateOptions{CreateTimeout: &timeout, Wait: NoWait},
				BuildTimeout:  2 * time.Minute,
			})

		// Then readiness has no create-budget cap or deduction.
		require.NoError(t, err)
		require.NotNil(t, sandbox)
		require.Equal(t, 100*time.Second, time.Since(began))
		require.Equal(t, 1, creates)
		require.Equal(t, int64(60), sentTimeout)
	})
}
