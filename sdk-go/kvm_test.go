// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"encoding/json"
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func kvmDetail(kvm any) map[string]any {
	detail := map[string]any{
		"id": "sbx", "class": "linux", "name": "example", "status": "running", "cpu": 1, "cores_max": 2,
		"memory_mib": 2048, "disk_mib": 2048, "region_id": "region-a", "port_map": []any{},
	}
	if kvm != nil {
		detail["kvm"] = kvm
	}
	return detail
}

func TestCreate_whenKVMIsGiven_sendsItAndTheHandleHoldsIt(t *testing.T) {
	for _, kvm := range []bool{true, false} {
		t.Run(map[bool]string{true: "true", false: "false"}[kvm], func(t *testing.T) {
			// Given
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"POST /sandboxes": jsonHandler(t, map[string]any{"id": "sbx", "status": "creating"}),
			})
			client := newTestClient(t, fake.Server)
			// When
			sandbox, err := client.Create(t.Context(), "img_1", &CreateOptions{KVM: &kvm, Wait: NoWait})
			// Then the request carries it, and the handle holds the requested
			// value, since the create response has no such field.
			require.NoError(t, err)
			requests := fake.requests()
			require.Len(t, requests, 1)
			var body map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(requests[0].Body, &body))
			require.JSONEq(t, map[bool]string{true: "true", false: "false"}[kvm], string(body["kvm"]))
			require.NotNil(t, sandbox.Info().KVM)
			require.Equal(t, kvm, *sandbox.Info().KVM)
			require.Equal(t, &kvm, sandbox.ToJSON().KVM)
		})
	}
}

func TestCreate_whenKVMIsNil_omitsItAndLeavesItUnknown(t *testing.T) {
	// Given
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes": jsonHandler(t, map[string]any{"id": "sbx", "status": "creating"}),
	})
	client := newTestClient(t, fake.Server)
	// When
	sandbox, err := client.Create(t.Context(), "", &CreateOptions{Wait: NoWait})
	// Then
	require.NoError(t, err)
	var body map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(fake.requests()[0].Body, &body))
	require.NotContains(t, body, "kvm")
	require.Nil(t, sandbox.Info().KVM)
	encoded, err := json.Marshal(sandbox.ToJSON())
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "kvm")
}

func TestCreateFromBuild_whenKVMIsGiven_sendsItOnlyWithTheSandboxCreate(t *testing.T) {
	// Given a ready build followed by an accepted sandbox create.
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /images":          jsonHandler(t, map[string]string{"id": "img-build"}),
		"GET /images/img-build": jsonHandler(t, buildImageFixture("ready")),
		"POST /sandboxes":       jsonHandler(t, map[string]string{"id": "sbx-built", "status": "running"}),
	})
	client := newTestClient(t, fake.Server)
	kvm := true
	// When
	sandbox, err := client.CreateFromBuild(t.Context(), NewImageBuilder("python:3.12-slim"), &CreateFromBuildOptions{
		CreateOptions: CreateOptions{KVM: &kvm, Wait: NoWait},
	})
	// Then
	require.NoError(t, err)
	requests := fake.requests()
	var build, create map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(requests[0].Body, &build))
	require.NoError(t, json.Unmarshal(requests[len(requests)-1].Body, &create))
	require.Equal(t, "/sandboxes", requests[len(requests)-1].Path)
	require.NotContains(t, build, "kvm")
	require.JSONEq(t, `true`, string(create["kvm"]))
	require.Equal(t, &kvm, sandbox.Info().KVM)
}

func TestSandboxKVM_whenReadFromADetail(t *testing.T) {
	yes, no := true, false
	for _, tc := range []struct {
		name     string
		wire     any
		expected *bool
	}{
		{"absent", nil, nil},
		{"true", true, &yes},
		{"false", false, &no},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"GET /sandboxes/sbx": jsonHandler(t, kvmDetail(tc.wire)),
			})
			client := newTestClient(t, fake.Server)
			// When
			sandbox, err := client.Get(t.Context(), "sbx", nil)
			// Then
			require.NoError(t, err)
			require.Equal(t, tc.expected, sandbox.Info().KVM)
		})
	}
}

func TestSandboxKVM_whenTheDetailBreaksTheContract_refusesIt(t *testing.T) {
	// Given
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"GET /sandboxes/sbx": jsonHandler(t, kvmDetail("yes")),
	})
	client := newTestClient(t, fake.Server)
	// When
	_, err := client.Get(t.Context(), "sbx", nil)
	// Then
	require.ErrorIs(t, err, ErrBadRequest)
}

func TestSandboxKVM_whenARefreshOmitsIt_keepsTheKnownValue(t *testing.T) {
	// Given a kvm create, then a detail without the field, then one naming false.
	var reads atomic.Int32
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes": jsonHandler(t, map[string]any{"id": "sbx", "status": "creating"}),
		"GET /sandboxes/sbx": func(w http.ResponseWriter, r *http.Request) {
			if reads.Add(1) == 1 {
				jsonHandler(t, kvmDetail(nil))(w, r)
				return
			}
			jsonHandler(t, kvmDetail(false))(w, r)
		},
	})
	client := newTestClient(t, fake.Server)
	kvm := true
	sandbox, err := client.Create(t.Context(), "img_1", &CreateOptions{KVM: &kvm, Wait: NoWait})
	require.NoError(t, err)
	// When / Then: an omitted value keeps the handle's, a named one replaces it.
	require.NoError(t, sandbox.Refresh(t.Context()))
	require.Equal(t, &kvm, sandbox.Info().KVM)
	require.NoError(t, sandbox.Refresh(t.Context()))
	require.NotNil(t, sandbox.Info().KVM)
	require.False(t, *sandbox.Info().KVM)
}

func TestSandboxKVM_whenReadFromAListOrSearchItem(t *testing.T) {
	for _, kvm := range []bool{true, false} {
		t.Run(strconv.FormatBool(kvm), func(t *testing.T) {
			// Given search items that report kvm.
			item := sandboxFixture("sbx")
			item["kvm"] = kvm
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"GET /sandboxes/search": jsonHandler(t, map[string]any{
					"sandboxes": []any{item}, "total": 1, "total_relation": "eq",
				}),
			})
			client := newTestClient(t, fake.Server)
			// When the sandboxes are listed and searched.
			listed, err := client.List(t.Context(), nil)
			require.NoError(t, err)
			searched, err := client.Search(t.Context(), nil)
			require.NoError(t, err)
			// Then each item's handle holds the reported value.
			require.Equal(t, &kvm, listed.Items[0].Info().KVM)
			require.Equal(t, &kvm, searched.Items[0].Info().KVM)
		})
	}
}

func TestSandboxKVM_whenABatchedWaitReadOmitsIt_keepsTheHandles(t *testing.T) {
	for _, carried := range []bool{false, true} {
		t.Run(strconv.FormatBool(carried), func(t *testing.T) {
			// Given a handle that knows its kvm, and a batched wait read whose
			// item omits it (or carries another value).
			starting := sandboxFixture("sbx")
			starting["status"] = "starting"
			starting["kvm"] = true
			item := sandboxFixture("sbx")
			delete(item, "toolbox_proxy_url")
			if carried {
				item["kvm"] = false
			}
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"GET /sandboxes/sbx":        jsonHandler(t, starting),
				"GET /sandboxes/batch-wait": jsonHandler(t, map[string]any{"sandboxes": []any{item}}),
			})
			client := newTestClient(t, fake.Server)
			sandbox, err := client.Get(t.Context(), "sbx", nil)
			require.NoError(t, err)
			// When the wait is decided by the batched read.
			require.NoError(t, sandbox.Wait(t.Context(), &WaitOptions{Timeout: 5 * time.Second}))
			// Then an omitted kvm keeps the handle's; a carried one replaces it.
			require.Contains(t, requestPaths(fake), "/sandboxes/batch-wait")
			require.NotNil(t, sandbox.Info().KVM)
			require.Equal(t, !carried, *sandbox.Info().KVM)
		})
	}
}
