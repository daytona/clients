// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCreateFromBuild_whenImageBecomesReady(t *testing.T) {
	// Given a build that needs a readiness hold before sandbox creation.
	var reads atomic.Int32
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /images": jsonHandler(t, map[string]string{"id": "img-build"}),
		"GET /images/img-build": func(w http.ResponseWriter, r *http.Request) {
			if reads.Add(1) == 1 {
				writeJSON(t, w, buildImageFixture("future-building-state"))
				return
			}
			if r.URL.Query().Get("wait") != "ready" {
				t.Error("readiness must be awaited")
			}
			writeJSON(t, w, buildImageFixture("ready"))
		},
		"POST /sandboxes": jsonHandler(t, map[string]string{"id": "sbx-built", "status": "running"}),
	})
	client := newTestClient(t, fake.Server)
	builder := NewImageBuilder("python:3.12-slim").PipInstall("six==1.17.0")
	dockerfile, renderErr := builder.Dockerfile()
	require.NoError(t, renderErr)
	persistent := true
	memoryMax, diskMax := int64(2049), int64(8193)
	options := &CreateFromBuildOptions{
		CreateOptions: CreateOptions{
			Name: "build-and-boot", Region: "us", CPUArch: CPUArchARM64, Wait: 73 * time.Second,
			Env: map[string]string{"APP": "demo"},
			Resources: &Resources{
				CPU: 2, MemoryMiB: 1024, DiskMiB: 4097, MemoryMaxMiB: &memoryMax, DiskMaxMiB: &diskMax,
			},
			User: "app", CPUType: "shared", Persistent: &persistent,
			SecretAttachments: []SandboxSecretAttachment{
				{Name: "SERVICE_KEY", Env: "BUILD_TOKEN"},
				{Name: "PLAIN"},
				{Name: "SERVICE_KEY", Env: "SECOND_TOKEN"},
			},
		},
		IdleExpiry: 2 * time.Minute, BuildTimeout: 11 * time.Second,
	}

	// When building and booting in one call.
	sandbox, err := client.CreateFromBuild(t.Context(), builder, options)

	// Then placement reaches both legs and the full create wait is preserved.
	require.NoError(t, err)
	require.Equal(t, "sbx-built", sandbox.ID())
	require.Equal(t, SandboxStateStarted, sandbox.State())
	requests := fake.requests()
	require.Len(t, requests, 4)
	require.Equal(t, []string{"/images", "/images/img-build", "/images/img-build", "/sandboxes"},
		[]string{requests[0].Path, requests[1].Path, requests[2].Path, requests[3].Path})
	var build struct {
		Dockerfile string `json:"dockerfile"`
		Region     string `json:"region_id"`
		Builder    struct {
			Region string `json:"region_id"`
		} `json:"builder_sandbox"`
		CPUArch    string `json:"cpu_arch"`
		IdleExpiry int    `json:"idle_expiry_seconds"`
		Name       string `json:"name"`
	}
	require.NoError(t, json.Unmarshal(requests[0].Body, &build))
	require.Equal(t, dockerfile, build.Dockerfile)
	require.Equal(t, "us", build.Builder.Region)
	require.Empty(t, build.Region)
	// The caller named a sandbox region, not the deprecated image option.
	require.Equal(t, "none", requests[0].Header.Get("X-Daytona-Deprecated"))
	require.Equal(t, "arm64", build.CPUArch)
	require.Equal(t, 120, build.IdleExpiry)
	require.Empty(t, build.Name, "sandbox names must not make the image permanent")
	hold, parseErr := strconv.Atoi(requests[2].Query.Get("timeout_ms"))
	require.NoError(t, parseErr)
	require.Positive(t, hold)
	require.LessOrEqual(t, hold, 11000)
	require.JSONEq(t, `{"image":"img-build","name":"build-and-boot","labels":{"name":"build-and-boot"},
		"region_id":"us","cpu_arch":"arm64","wait_seconds":73,
		"env":{"APP":"demo"},"cpu":2,"memory_mib":1024,"disk_mib":4097,
		"memory_max_mib":2049,"disk_max_mib":8193,"user":"app","cpu_type":"shared","persistent":true,
		"secrets":[{"name":"SERVICE_KEY","env":"BUILD_TOKEN"},{"name":"PLAIN"},
			{"name":"SERVICE_KEY","env":"SECOND_TOKEN"}]}`, string(requests[3].Body))
	require.Equal(t, "us", requests[3].Header.Get("X-Daytona-Region"))
	require.Equal(t, "name:build-and-boot", requests[3].Header.Get("Idempotency-Key"))
}

func TestCreateFromBuild_whenBuildFails(t *testing.T) {
	for _, status := range []string{"failed", "error"} {
		t.Run(status, func(t *testing.T) {
			// Given a failed build.
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"POST /images":          jsonHandler(t, map[string]string{"id": "img-build"}),
				"GET /images/img-build": jsonHandler(t, buildImageFixture(status)),
			})
			client := newTestClient(t, fake.Server)

			// When building a sandbox.
			sandbox, err := client.CreateFromBuild(t.Context(), NewImageBuilder("alpine"), nil)

			// Then the build error identifies the image and no create is submitted.
			require.Nil(t, sandbox)
			var failure *ImageBuildFailedError
			require.ErrorAs(t, err, &failure)
			require.ErrorIs(t, err, ErrImageBuildFailed)
			require.Equal(t, "img-build", failure.ImageID)
			require.Equal(t, "build detail", failure.BuildError)
			require.Len(t, fake.requests(), 2)
		})
	}
}

func TestCreateFromBuild_whenBuildBudgetExpires(t *testing.T) {
	// Given a pending build and a budget that expires before another hold.
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /images":          jsonHandler(t, map[string]string{"id": "img-build"}),
		"GET /images/img-build": jsonHandler(t, buildImageFixture("building")),
	})
	client := newTestClient(t, fake.Server)

	// When waiting with an exhausted readiness budget.
	sandbox, err := client.CreateFromBuild(t.Context(), NewImageBuilder("alpine"), &CreateFromBuildOptions{
		BuildTimeout: time.Nanosecond,
	})

	// Then the SDK timeout is returned without creating a sandbox.
	require.Nil(t, sandbox)
	require.ErrorIs(t, err, ErrRequestTimeout)
	var detail *Error
	require.ErrorAs(t, err, &detail)
	require.Equal(t, "SDK", detail.Source)
	require.Len(t, fake.requests(), 2)
	// And it names the image the server keeps building.
	var timeout *ImageBuildTimeoutError
	require.ErrorAs(t, err, &timeout)
	require.Equal(t, "img-build", timeout.ImageID)
	require.Equal(t, "image build did not finish before timeout", timeout.SDKError.Message)
}

func TestBuildAndWait_whenCallerContextEnds(t *testing.T) {
	// Given an accepted build whose readiness hold outlasts the caller's
	// deadline, which is shorter than the build budget.
	caller, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /images": jsonHandler(t, map[string]string{"id": "img-build"}),
		"GET /images/img-build": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("wait") == "ready" {
				// The hold is reached only after the submission was accepted;
				// the caller's deadline then passes while it is held.
				<-caller.Done()
				<-r.Context().Done()
				return
			}
			writeJSON(t, w, buildImageFixture("building"))
		},
	})
	client := newTestClient(t, fake.Server)

	// When the caller's context ends first.
	_, err := client.Images().BuildAndWait(caller, NewImageBuilder("alpine"), &BuildImageWaitOptions{Timeout: time.Minute})

	// Then it is the caller's deadline, reached during the readiness wait,
	// not a build timeout.
	require.ErrorIs(t, err, context.DeadlineExceeded)
	var timeout *ImageBuildTimeoutError
	require.NotErrorAs(t, err, &timeout)
	requests := fake.requests()
	require.Len(t, requests, 3)
	require.Equal(t, http.MethodPost, requests[0].Method)
	require.Equal(t, "/images", requests[0].Path)
	require.Equal(t, "/images/img-build", requests[1].Path)
	require.Empty(t, requests[1].Query.Get("wait"))
	require.Equal(t, "/images/img-build", requests[2].Path)
	require.Equal(t, "ready", requests[2].Query.Get("wait"))
}

func TestCreateFromBuild_whenCallerCancelsReadiness(t *testing.T) {
	// Given a build whose readiness hold cancels the caller.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /images": jsonHandler(t, map[string]string{"id": "img-build"}),
		"GET /images/img-build": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("wait") == "ready" {
				cancel()
				<-r.Context().Done()
				return
			}
			writeJSON(t, w, buildImageFixture("building"))
		},
	})
	client := newTestClient(t, fake.Server)

	// When waiting for readiness.
	sandbox, err := client.CreateFromBuild(ctx, NewImageBuilder("alpine"), nil)

	// Then cancellation is preserved and no sandbox is created.
	require.Nil(t, sandbox)
	require.ErrorIs(t, err, context.Canceled)
	require.Len(t, fake.requests(), 3)
}

func TestCreateFromBuild_whenCreateWaitEndsInTerminalState(t *testing.T) {
	// Given an image already ready, followed by an accepted but failed sandbox.
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /images":          jsonHandler(t, map[string]string{"id": "img-build"}),
		"GET /images/img-build": jsonHandler(t, buildImageFixture("ready")),
		"POST /sandboxes": jsonHandler(t, map[string]any{
			"id": "sbx-built", "status": "failed", "wait_cap_seconds": 60,
			"image": map[string]string{"id": "img-build"},
		}),
	})
	client := newTestClient(t, fake.Server)

	// When using default create options.
	sandbox, err := client.CreateFromBuild(t.Context(), NewImageBuilder("alpine"), nil)

	// Then accepted-create semantics return the handle and a sandbox failure, not a build error.
	var terminal *SandboxTerminalStateError
	require.ErrorAs(t, err, &terminal)
	require.Equal(t, "create", terminal.Operation)
	require.Equal(t, "sbx-built", terminal.SandboxID)
	require.Equal(t, SandboxStateError, sandbox.State())
	require.Equal(t, "img-build", sandbox.Info().Image.ID)
	require.Len(t, fake.requests(), 3)
}

func TestBuildTimeoutError_whenCallerCancelsAfterTheBudget(t *testing.T) {
	// Given a build budget that has run out, then a caller cancellation.
	caller, cancelCaller := context.WithCancel(t.Context())
	waitCtx, cancel := artifactWaitContext(caller, time.Millisecond, buildTimeoutMessage)
	defer cancel()
	<-waitCtx.Done()
	cancelCaller()
	// When the wait reports the budget's timeout.
	err := buildTimeoutError(waitCtx, artifactWaitError(waitCtx, transportError(waitCtx, waitCtx.Err())), "img-build")
	// Then the image is still named: the budget, not the caller, ended the wait.
	var timeout *ImageBuildTimeoutError
	require.ErrorAs(t, err, &timeout)
	require.Equal(t, "img-build", timeout.ImageID)
	require.ErrorIs(t, err, ErrRequestTimeout)
}

func TestBuildTimeoutError_whenCallerEndsFirst(t *testing.T) {
	// Given a caller context that ends before the build budget.
	caller, cancelCaller := context.WithCancel(t.Context())
	waitCtx, cancel := artifactWaitContext(caller, time.Hour, buildTimeoutMessage)
	defer cancel()
	cancelCaller()
	// When the wait reports the cancellation.
	err := buildTimeoutError(waitCtx, artifactWaitError(waitCtx, transportError(waitCtx, waitCtx.Err())), "img-build")
	// Then it is not a build timeout.
	var timeout *ImageBuildTimeoutError
	require.NotErrorAs(t, err, &timeout)
}
