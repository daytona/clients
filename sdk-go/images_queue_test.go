// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseImage_readsTheBuildQueueFields(t *testing.T) {
	// Given a build a builder took after a 42-second queue wait.
	image := buildImageFixture("queued")
	image["build_started_at"], image["queue_wait_seconds"] = "2026-01-01T00:00:42Z", 42
	data, err := json.Marshal(image)
	require.NoError(t, err)
	// When
	parsed, err := parseImage(data)
	// Then
	require.NoError(t, err)
	require.Equal(t, ImageStatusQueued, parsed.Status)
	require.Equal(t, "2026-01-01T00:00:42Z", parsed.BuildStartedAt.Format(time.RFC3339))
	require.NotNil(t, parsed.QueueWait)
	require.Equal(t, 42*time.Second, *parsed.QueueWait)

	// And a queued build reports neither.
	data, err = json.Marshal(buildImageFixture("queued"))
	require.NoError(t, err)
	parsed, err = parseImage(data)
	require.NoError(t, err)
	require.True(t, parsed.BuildStartedAt.IsZero())
	require.Nil(t, parsed.QueueWait)

	// And a negative wait breaks the contract.
	image["queue_wait_seconds"] = -1
	data, err = json.Marshal(image)
	require.NoError(t, err)
	_, err = parseImage(data)
	require.ErrorIs(t, err, ErrBadRequest)
}

func TestBuild_sendsCreateTimeoutOnlyWhenSet(t *testing.T) {
	seconds := func(d time.Duration) *time.Duration { return &d }
	for name, test := range map[string]struct {
		timeout *time.Duration
		want    any
	}{
		"unset":   {nil, nil},
		"seconds": {seconds(30 * time.Second), float64(30)},
		"forever": {seconds(WaitForever), float64(-1)},
	} {
		t.Run(name, func(t *testing.T) {
			// Given
			var body map[string]any
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"POST /images": func(w http.ResponseWriter, r *http.Request) {
					data, err := io.ReadAll(r.Body)
					assert.NoError(t, err)
					assert.NoError(t, json.Unmarshal(data, &body))
					writeJSON(t, w, map[string]string{"id": "img-build"})
				},
				"GET /images/img-build": jsonHandler(t, buildImageFixture("queued")),
			})
			// When
			_, err := newTestClient(t, fake.Server).Images().Build(t.Context(), ImageFromDockerfile("FROM alpine"),
				&BuildImageOptions{CreateTimeout: test.timeout})
			// Then
			require.NoError(t, err)
			value, sent := body["create_timeout_seconds"]
			require.Equal(t, test.want != nil, sent)
			require.Equal(t, test.want, value)
		})
	}
}

func TestBuild_whenCreateTimeoutIsNotWholeSeconds_refusesWithoutARequest(t *testing.T) {
	fake := newFakeServer(t, map[string]http.HandlerFunc{})
	timeout := 1500 * time.Millisecond
	_, err := newTestClient(t, fake.Server).Images().Build(t.Context(), ImageFromDockerfile("FROM alpine"),
		&BuildImageOptions{CreateTimeout: &timeout})
	require.ErrorIs(t, err, ErrBadRequest)
	require.Empty(t, fake.requests())
}

// queueTimedOutBuild serves a build that is queued, then failed because no
// builder took it; creates counts sandbox creates.
func queueTimedOutBuild(t *testing.T, creates *int) *Client {
	t.Helper()
	reads := 0
	handler := func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /images":
			writeJSON(t, w, map[string]string{"id": "img-build"})
		case "GET /images/img-build":
			reads++
			image := buildImageFixture("queued")
			if reads > 1 {
				image["status"], image["error"] = "failed", "queue_timed_out"
			}
			writeJSON(t, w, image)
		case "POST /sandboxes":
			*creates++
			writeJSON(t, w, map[string]string{"id": "sbx", "status": "running"})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}
	return newTestClient(t, &httptest.Server{URL: "http://build.example"},
		WithHTTPClient(&http.Client{Transport: rawBatchTransport{handler: handler}}))
}

func requireImageQueueTimeout(t *testing.T, err error, message string) {
	t.Helper()
	var timeout *ImageBuildTimeoutError
	require.ErrorAs(t, err, &timeout)
	require.Equal(t, "img-build", timeout.ImageID)
	require.Equal(t, "queue_timed_out", timeout.Reason)
	require.ErrorIs(t, err, ErrRequestTimeout)
	require.EqualError(t, err, "daytona: "+message+" (REQUEST_TIMEOUT, HTTP 408)")
}

func TestBuildAndWait_whenNoBuilderTookTheBuild_returnsImageBuildTimeoutError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given
		client := queueTimedOutBuild(t, new(int))
		// When
		_, err := client.Images().BuildAndWait(t.Context(), ImageFromDockerfile("FROM alpine"), nil)
		// Then
		requireImageQueueTimeout(t, err, "image build of img-build timed out waiting for a builder (queue_timed_out)")
	})
}

func TestCreateFromBuild_whenNoBuilderTookTheBuild_createsNoSandbox(t *testing.T) {
	budget := time.Hour
	for name, timeout := range map[string]*time.Duration{"server default": nil, "create budget": &budget} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given
				creates := 0
				client := queueTimedOutBuild(t, &creates)
				// When
				sandbox, err := client.CreateFromBuild(t.Context(), ImageFromDockerfile("FROM alpine"),
					&CreateFromBuildOptions{CreateOptions: CreateOptions{CreateTimeout: timeout}})
				// Then
				require.Nil(t, sandbox)
				requireImageQueueTimeout(t, err,
					"image build of img-build timed out waiting for a builder (queue_timed_out); no sandbox was created")
				require.Zero(t, creates)
			})
		})
	}
}

func TestCreateFromBuild_whenTheBuildWaitsForABuilder_spendsTheCreateBudget(t *testing.T) {
	for _, status := range []string{"queued", "pending"} {
		t.Run(status, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given a build that never leaves the builder queue.
				handler := func(w http.ResponseWriter, r *http.Request) {
					switch r.Method + " " + r.URL.Path {
					case "POST /images":
						writeJSON(t, w, map[string]string{"id": "img-build"})
					case "GET /images/img-build":
						writeJSON(t, w, buildImageFixture(status))
					default:
						t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					}
				}
				client := newTestClient(t, &httptest.Server{URL: "http://build.example"},
					WithHTTPClient(&http.Client{Transport: rawBatchTransport{handler: handler}}))
				timeout := time.Minute
				started := time.Now()
				// When
				_, err := client.CreateFromBuild(t.Context(), ImageFromDockerfile("FROM alpine"),
					&CreateFromBuildOptions{CreateOptions: CreateOptions{CreateTimeout: &timeout}})
				// Then the create budget ended the wait, not a queue timeout.
				var budget *ImageBuildTimeoutError
				require.ErrorAs(t, err, &budget)
				require.Empty(t, budget.Reason)
				require.Contains(t, err.Error(), "image build did not start within CreateTimeout (60 s)")
				require.Equal(t, time.Minute, time.Since(started))
			})
		})
	}
}

func TestBuild_whenCreateTimeoutIsZero_refusesWithoutARequest(t *testing.T) {
	fake := newFakeServer(t, map[string]http.HandlerFunc{})
	timeout := time.Duration(0)
	_, err := newTestClient(t, fake.Server).Images().Build(t.Context(), ImageFromDockerfile("FROM alpine"),
		&BuildImageOptions{CreateTimeout: &timeout})
	require.ErrorIs(t, err, ErrBadRequest)
	require.ErrorContains(t, err, "CreateTimeout must not be 0")
	require.Empty(t, fake.requests())
}
