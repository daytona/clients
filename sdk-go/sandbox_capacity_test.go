// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"io"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type capacityCall struct {
	name string
	path string
	call func(context.Context, *Sandbox, time.Duration) error
}

func capacityCalls() []capacityCall {
	var calls []capacityCall
	for _, route := range createTestCases() {
		calls = append(calls, capacityCall{route.name, route.path, func(ctx context.Context, s *Sandbox, wait time.Duration) error {
			_, err := route.call(ctx, s.client, &CreateFromSnapshotOptions{Wait: wait})
			return err
		}})
	}
	return append(calls,
		capacityCall{"gpu", "/sandboxes/gpu", func(ctx context.Context, s *Sandbox, wait time.Duration) error {
			_, err := s.client.CreateGPU(ctx, "img_source", &CreateGPUOptions{Wait: wait})
			return err
		}},
		capacityCall{"build", "/sandboxes", func(ctx context.Context, s *Sandbox, wait time.Duration) error {
			_, err := s.client.CreateFromBuild(ctx, NewImageBuilder("alpine"), &CreateFromBuildOptions{
				CreateOptions: CreateOptions{Wait: wait},
			})
			return err
		}},
	)
}

// wakeCalls are the start and resume submissions, which never retry a
// capacity refusal.
func wakeCalls() []capacityCall {
	return []capacityCall{
		{"start", "/sandboxes/sbx/start", func(ctx context.Context, s *Sandbox, wait time.Duration) error {
			return s.Start(ctx, &LifecycleWaitOptions{Timeout: wait})
		}},
		{"resume", "/sandboxes/sbx/resume", func(ctx context.Context, s *Sandbox, wait time.Duration) error {
			return s.Resume(ctx, &LifecycleWaitOptions{Timeout: wait})
		}},
		{"start by id", "/sandboxes/sbx/start", func(ctx context.Context, s *Sandbox, wait time.Duration) error {
			return s.client.Start(ctx, "sbx", &LifecycleWaitOptions{Timeout: wait})
		}},
		{"resume by id", "/sandboxes/sbx/resume", func(ctx context.Context, s *Sandbox, wait time.Duration) error {
			return s.client.Resume(ctx, "sbx", &LifecycleWaitOptions{Timeout: wait})
		}},
	}
}

func capacityBuildResponse(t *testing.T, w http.ResponseWriter, r *http.Request) bool {
	t.Helper()
	switch r.URL.Path {
	case "/images":
		writeJSON(t, w, map[string]string{"id": "img-build"})
	case "/images/img-build":
		writeJSON(t, w, buildImageFixture("ready"))
	default:
		return false
	}
	return true
}

func TestCapacity_whenRefusalPrecedesAcceptance(t *testing.T) {
	for _, call := range capacityCalls() {
		t.Run(call.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given a definitive capacity refusal followed by acceptance.
				var bodies, keys []string
				sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, r *http.Request) {
					if capacityBuildResponse(t, w, r) {
						return
					}
					if r.Method == http.MethodGet {
						writeJSON(t, w, sandboxFixture("sbx"))
						return
					}
					assert.Equal(t, call.path, r.URL.Path)
					var body []byte
					if r.Body != nil {
						var err error
						body, err = io.ReadAll(r.Body)
						assert.NoError(t, err)
					}
					bodies = append(bodies, string(body))
					keys = append(keys, r.Header.Get("Idempotency-Key"))
					if len(bodies) == 1 {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusServiceUnavailable)
						writeJSON(t, w, map[string]string{"code": "FUTURE_CAPACITY_CODE", "source": SourceAPI})
						return
					}
					writeJSON(t, w, map[string]string{"id": "sbx", "status": "running"})
				})
				started := time.Now()
				// When submitting with the default wait budget.
				err := call.call(t.Context(), sandbox, 0)
				// Then retrying preserves the body and create identity.
				require.NoError(t, err)
				require.Equal(t, time.Second, time.Since(started))
				require.Len(t, bodies, 2)
				require.Equal(t, bodies[0], bodies[1])
				require.Equal(t, keys[0], keys[1])
				if call.path == "/sandboxes" || call.path == "/sandboxes/gpu" ||
					call.path == "/sandboxes/macos" || call.path == "/sandboxes/from-snapshot" {
					require.NotEmpty(t, keys[0])
					require.Contains(t, bodies[0], `"wait_seconds":60`)
				}
			})
		})
	}
}
