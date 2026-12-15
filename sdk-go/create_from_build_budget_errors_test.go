// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCreateFromBuild_whenCreateTimeoutIsExplicitZero(t *testing.T) {
	for _, builder := range []*ImageBuilder{ImageFromDockerfile("FROM alpine"), NewImageBuilder("alpine")} {
		// Given either build source and a transport recording every request.
		var requests int
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests++
			http.Error(w, "unexpected request", http.StatusBadRequest)
		}))
		t.Cleanup(server.Close)
		client := newTestClient(t, server)
		timeout := time.Duration(0)

		// When an explicit zero create timeout is supplied.
		sandbox, err := client.CreateFromBuild(t.Context(), builder, &CreateFromBuildOptions{
			CreateOptions: CreateOptions{CreateTimeout: &timeout},
		})

		// Then the SDK refuses it without submitting a billed build or any request.
		require.Nil(t, sandbox)
		require.ErrorIs(t, err, ErrBadRequest)
		var failure *Error
		require.ErrorAs(t, err, &failure)
		require.Equal(t, SourceSDK, failure.Source)
		require.Zero(t, requests)
	}
}

func TestCreateFromBuild_whenPendingLagsANonPendingObservation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given a pending image followed by build_queued, then a lagging pending report.
		steps := []struct {
			at     time.Duration
			status string
		}{
			{0, "pending"},
			{10 * time.Second, "build_queued"},
			{70 * time.Second, "pending"},
			{130 * time.Second, "building"},
			{190 * time.Second, "building"},
			{250 * time.Second, "building"},
			{310 * time.Second, "ready"},
		}
		var began time.Time
		var reads, creates int
		var sentTimeout int64
		handler := func(w http.ResponseWriter, r *http.Request) {
			switch r.Method + " " + r.URL.Path {
			case "POST /images":
				writeJSON(t, w, map[string]string{"id": "img-build"})
			case "GET /images/img-build":
				if began.IsZero() {
					began = time.Now()
				}
				step := steps[min(reads, len(steps)-1)]
				reads++
				if delay := step.at - time.Since(began); delay > 0 {
					timer := time.NewTimer(delay)
					defer timer.Stop()
					select {
					case <-r.Context().Done():
						return
					case <-timer.C:
					}
				}
				image := buildImageFixture(step.status)
				if step.status == "ready" {
					image["last_build"] = imageBuildFixture(map[string]any{"duration_seconds": 300})
				}
				writeJSON(t, w, image)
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

		// When that lagging pending report arrives after the create budget.
		sandbox, err := client.CreateFromBuild(t.Context(), ImageFromDockerfile("FROM alpine"),
			&CreateFromBuildOptions{
				CreateOptions: CreateOptions{CreateTimeout: &timeout, Wait: NoWait},
				BuildTimeout:  10 * time.Minute,
			})

		// Then the lifted deadline stays lifted and only queue time is deducted.
		require.NoError(t, err)
		require.NotNil(t, sandbox)
		require.Equal(t, len(steps), reads)
		require.Equal(t, 1, creates)
		require.Equal(t, int64(50), sentTimeout)
		require.Equal(t, 310*time.Second, time.Since(began))
	})
}

func TestImageCreateTimeoutError_whenQueueDeadlineAlreadyExpired(t *testing.T) {
	for _, tt := range []struct {
		name    string
		failure *Error
	}{
		{"server unauthorized", &Error{StatusCode: 401, Code: CodeUnauthorized, Source: SourceAPI}},
		{"server timeout", &Error{StatusCode: 408, Code: CodeRequestTimeout, Source: SourceAPI}},
		{"SDK validation", newSDKError(CodeBadRequest, 400, "invalid response")},
		{"SDK authentication", newSDKError(CodeUnauthorized, 401, "refused credential")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Given a queue deadline already spent alongside an unrelated failure.
			budget := imageCreateBudget{started: time.Now().Add(-2 * time.Second), timeout: time.Second}
			ctx, cancel := budget.pendingContext(t.Context(), &Image{ID: "img-build", Status: ImageStatusPending})
			defer cancel()
			require.ErrorIs(t, ctx.Err(), context.DeadlineExceeded)

			// When classifying the failure at that boundary.
			err := imageCreateTimeoutError(ctx, tt.failure)

			// Then its original provenance and identity survive without a build timeout.
			require.Same(t, tt.failure, err)
			var timeout *ImageBuildTimeoutError
			require.NotErrorAs(t, err, &timeout)
		})
	}
}

func TestCreateFromBuild_whenBudgetTimeoutFollowsTransientFailure(t *testing.T) {
	for _, tt := range []struct {
		name         string
		buildTimeout time.Duration
		wantElapsed  time.Duration
		wantMessage  string
	}{
		{"earlier build deadline", 30 * time.Second, 30 * time.Second, buildTimeoutMessage},
		{
			"pending deadline", 2 * time.Minute, time.Minute,
			"image build did not start within CreateTimeout (60 s); no sandbox was created",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given an accepted pending build whose first hold drops.
				var holds, creates int
				handler := func(w http.ResponseWriter, r *http.Request) {
					switch r.Method + " " + r.URL.Path {
					case "POST /images":
						writeJSON(t, w, map[string]string{"id": "img-build"})
					case "GET /images/img-build":
						writeJSON(t, w, buildImageFixture("pending"))
					case "POST /sandboxes":
						creates++
					default:
						t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					}
				}
				wire := rawBatchTransport{handler: handler}
				transport := buildLogsRoundTrip(func(r *http.Request) (*http.Response, error) {
					if r.URL.Query().Get("wait") == "ready" {
						holds++
						if holds == 1 {
							return nil, io.ErrUnexpectedEOF
						}
						<-r.Context().Done()
						return nil, r.Context().Err()
					}
					return wire.RoundTrip(r)
				})
				client := newTestClient(t, &httptest.Server{URL: "http://build.example"},
					WithHTTPClient(&http.Client{Transport: transport}))
				timeout := time.Minute
				began := time.Now()

				// When the earlier readiness or builder-queue deadline expires.
				sandbox, err := client.CreateFromBuild(t.Context(), ImageFromDockerfile("FROM alpine"),
					&CreateFromBuildOptions{
						CreateOptions: CreateOptions{CreateTimeout: &timeout},
						BuildTimeout:  tt.buildTimeout,
					})

				// Then its provenance and the dropped read survive on the typed timeout.
				require.Nil(t, sandbox)
				require.Zero(t, creates)
				require.Equal(t, tt.wantElapsed, time.Since(began))
				require.ErrorIs(t, err, io.ErrUnexpectedEOF)
				require.ErrorIs(t, err, ErrRequestTimeout)
				var failure *ImageBuildTimeoutError
				require.ErrorAs(t, err, &failure)
				require.Equal(t, "img-build", failure.ImageID)
				require.Equal(t, tt.wantMessage, failure.SDKError.Message)
				require.Equal(t, 408, failure.SDKError.StatusCode)
				require.Equal(t, CodeRequestTimeout, failure.SDKError.Code)
				require.Equal(t, SourceSDK, failure.SDKError.Source)
			})
		})
	}
}
