// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCreateFromBuild_whenCreateTimeoutIncludesBuilderQueue(t *testing.T) {
	seconds := func(value int64) *time.Duration {
		duration := time.Duration(value) * time.Second
		return &duration
	}
	duration := func(value int64) *int64 { return &value }
	maximum := WaitForever
	tests := []struct {
		name          string
		timeout       *time.Duration
		pending       time.Duration
		running       time.Duration
		firstStatus   string
		buildSeconds  *int64
		submission    time.Duration
		buildTimeout  time.Duration
		wantTimeout   *int64
		wantMessage   string
		wantElapsed   time.Duration
		wantHolds     []int64
		wantDeadlines []time.Duration
	}{
		{
			name: "subtracts queue but not execution", timeout: seconds(600),
			pending: 100 * time.Second, running: 300 * time.Second, buildSeconds: duration(300),
			wantTimeout: duration(500), wantElapsed: 400 * time.Second, wantDeadlines: []time.Duration{600 * time.Second, 600 * time.Second},
			wantHolds: []int64{60000, 60000, 60000, 60000, 60000, 60000, 60000},
		},
		{
			name: "pending ends exactly at budget", timeout: seconds(60), pending: 100 * time.Second,
			wantMessage: "image build did not start within CreateTimeout (60 s); no sandbox was created",
			wantElapsed: 60 * time.Second, wantHolds: []int64{60000},
			wantDeadlines: []time.Duration{60 * time.Second},
		},
		{
			name: "pending last poll is capped", timeout: seconds(70), pending: 100 * time.Second,
			wantMessage: "image build did not start within CreateTimeout (70 s); no sandbox was created",
			wantElapsed: 70 * time.Second, wantHolds: []int64{60000, 10000},
			wantDeadlines: []time.Duration{70 * time.Second, 70 * time.Second},
		},
		{
			name: "ready has exhausted queue allowance", timeout: seconds(60),
			running: 400 * time.Second, buildSeconds: duration(300),
			wantMessage: "CreateTimeout (60 s) ran out while the image build waited to start; no sandbox was created",
			wantElapsed: 400 * time.Second,
		},
		{
			name: "omitted stays omitted", pending: 100 * time.Second, running: 300 * time.Second,
			buildSeconds: duration(300), wantElapsed: 400 * time.Second,
			wantHolds: []int64{60000, 60000, 60000, 60000, 60000, 60000, 60000},
		},
		{
			name: "server maximum stays unchanged", timeout: &maximum,
			pending: 100 * time.Second, running: 300 * time.Second, buildSeconds: duration(300),
			wantTimeout: duration(-1), wantElapsed: 400 * time.Second,
			wantHolds: []int64{60000, 60000, 60000, 60000, 60000, 60000, 60000},
		},
		{
			name: "explicit zero stays unchanged", timeout: seconds(0), pending: 100 * time.Second,
			wantTimeout: duration(0), wantElapsed: 100 * time.Second, wantHolds: []int64{60000, 60000},
		},
		{
			name: "unknown build queued does not use pending deadline", timeout: seconds(60),
			pending: 100 * time.Second, firstStatus: "build_queued", buildSeconds: duration(100),
			wantTimeout: duration(60), wantElapsed: 100 * time.Second, wantHolds: []int64{60000, 60000},
		},
		{
			name: "missing last build counts all elapsed", timeout: seconds(600),
			running: 100 * time.Second, wantTimeout: duration(500), wantElapsed: 100 * time.Second,
		},
		{
			name: "shorter build deadline wins", timeout: seconds(60), pending: 100 * time.Second,
			buildTimeout: 30 * time.Second, wantMessage: buildTimeoutMessage, wantElapsed: 30 * time.Second,
		},
		{
			name: "unknown state remains bounded by build timeout", timeout: seconds(60),
			pending: 100 * time.Second, firstStatus: "build_queued", buildTimeout: 80 * time.Second,
			wantMessage: buildTimeoutMessage, wantElapsed: 80 * time.Second,
		},
		{
			name: "submission and initial lookup are excluded", timeout: seconds(600),
			pending: 100 * time.Second, running: 300 * time.Second, buildSeconds: duration(300),
			submission: 900 * time.Second, wantTimeout: duration(500), wantElapsed: 400 * time.Second,
			wantDeadlines: []time.Duration{600 * time.Second, 600 * time.Second},
			wantHolds:     []int64{60000, 60000, 60000, 60000, 60000, 60000, 60000},
		},
		{
			name: "fractional queue remainder rounds down", timeout: seconds(600),
			pending: 100*time.Second + 250*time.Millisecond, running: 300 * time.Second,
			buildSeconds: duration(300), wantTimeout: duration(499),
			wantElapsed: 400*time.Second + 250*time.Millisecond, wantDeadlines: []time.Duration{600 * time.Second, 600 * time.Second},
			wantHolds: []int64{60000, 60000, 60000, 60000, 60000, 60000, 60000},
		},
		{
			name: "negative queue wait clamps to zero", timeout: seconds(600),
			running: 100 * time.Second, buildSeconds: duration(200),
			wantTimeout: duration(600), wantElapsed: 100 * time.Second,
		},
		{
			name: "building clears the pending deadline", timeout: seconds(60),
			pending: 30 * time.Second, running: 100 * time.Second, buildSeconds: duration(100),
			wantTimeout: duration(30), wantElapsed: 130 * time.Second, wantHolds: []int64{60000, 60000, 60000},
			wantDeadlines: []time.Duration{60 * time.Second},
		},
		{
			name: "unknown then building is observed past create budget", timeout: seconds(60),
			firstStatus: "build_queued", pending: 10 * time.Second,
			running: 300 * time.Second, buildSeconds: duration(300),
			wantTimeout: duration(50), wantElapsed: 310 * time.Second,
		},
		{
			name: "already ready needs no build wait", timeout: seconds(600),
			buildTimeout: time.Nanosecond, wantTimeout: duration(600),
		},
		{
			name: "fractional remainder under one second refuses create", timeout: seconds(60),
			running: 60*time.Second + 250*time.Millisecond, buildSeconds: duration(1),
			wantMessage: "CreateTimeout (60 s) ran out while the image build waited to start; no sandbox was created",
			wantElapsed: 60*time.Second + 250*time.Millisecond,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given image holds that run on the existing monotonic clock.
				var began time.Time
				var createCalls int
				var sentTimeout *int64
				var holds []int64
				var holdDeadlines []time.Time
				handler := func(w http.ResponseWriter, r *http.Request) {
					switch r.Method + " " + r.URL.Path {
					case "POST /images":
						// Submission has its own request bound, not either readiness budget.
						if tt.submission > 0 {
							<-time.After(tt.submission)
						}
						writeJSON(t, w, map[string]string{"id": "img-build"})
					case "GET /images/img-build":
						if began.IsZero() {
							if tt.submission > 0 {
								<-time.After(tt.submission)
							}
							began = time.Now()
						}
						elapsed := time.Since(began)
						if r.URL.Query().Get("wait") == "ready" {
							hold, err := strconv.ParseInt(r.URL.Query().Get("timeout_ms"), 10, 64)
							if err != nil {
								t.Errorf("invalid hold: %v", err)
								return
							}
							holds = append(holds, hold)
							deadline, _ := r.Context().Deadline()
							holdDeadlines = append(holdDeadlines, deadline)
							until := tt.pending + tt.running
							if elapsed < tt.pending {
								until = tt.pending
							}
							pause := min(time.Duration(hold)*time.Millisecond, until-elapsed)
							timer := time.NewTimer(pause)
							defer timer.Stop()
							select {
							case <-r.Context().Done():
								return
							case <-timer.C:
							}
							elapsed = time.Since(began)
						}
						status := "ready"
						switch {
						case elapsed < tt.pending:
							status = tt.firstStatus
							if status == "" {
								status = "pending"
							}
						case elapsed < tt.pending+tt.running:
							status = "building"
						}
						image := buildImageFixture(status)
						if status == "ready" && tt.buildSeconds != nil {
							image["last_build"] = imageBuildFixture(map[string]any{
								"duration_seconds": *tt.buildSeconds,
							})
						}
						writeJSON(t, w, image)
					case "POST /sandboxes":
						createCalls++
						var body struct {
							Timeout *int64 `json:"create_timeout_seconds"`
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
					WithRequestTimeout(NoTimeout),
					WithHTTPClient(&http.Client{Transport: rawBatchTransport{handler: handler}}))

				// When building with an explicit, omitted, or server-maximum create budget.
				sandbox, err := client.CreateFromBuild(t.Context(), ImageFromDockerfile("FROM alpine"),
					&CreateFromBuildOptions{
						CreateOptions: CreateOptions{CreateTimeout: tt.timeout, Wait: NoWait},
						BuildTimeout:  tt.buildTimeout,
					})

				// Then only builder queue time reduces the sandbox provisioning allowance.
				require.Equal(t, tt.wantElapsed, time.Since(began))
				if tt.wantHolds != nil {
					require.Equal(t, tt.wantHolds, holds)
					for i, deadline := range holdDeadlines {
						want := time.Time{}
						if i < len(tt.wantDeadlines) {
							want = began.Add(tt.wantDeadlines[i])
						}
						require.Equal(t, want, deadline, "hold %d", i)
					}
				}
				if tt.wantMessage == "" {
					require.NoError(t, err)
					require.NotNil(t, sandbox)
					require.Equal(t, 1, createCalls)
					require.Equal(t, tt.wantTimeout, sentTimeout)
					return
				}
				require.Nil(t, sandbox)
				require.Zero(t, createCalls)
				var timeout *ImageBuildTimeoutError
				require.ErrorAs(t, err, &timeout)
				require.Equal(t, "img-build", timeout.ImageID)
				require.Equal(t, 408, timeout.SDKError.StatusCode)
				require.Equal(t, CodeRequestTimeout, timeout.SDKError.Code)
				require.Equal(t, SourceSDK, timeout.SDKError.Source)
				require.Equal(t, tt.wantMessage, timeout.SDKError.Message)
				require.ErrorIs(t, err, ErrRequestTimeout)
			})
		})
	}
}
