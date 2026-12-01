// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Shared with the Python SDK's tests/test_registries_and_bucket_volumes.py
// and the TypeScript SDK's tests/registries-and-bucket-volumes.test.ts.

func registryFixture() map[string]any {
	return map[string]any{
		"host": "ghcr.io", "kind": "ghcr", "username": "octo", "description": "kept",
		"created_at": "2026-01-01T00:00:00Z", "updated_at": "2026-01-02T00:00:00Z", "password": "never-mapped",
	}
}

func TestRegistries_listGetAndDelete(t *testing.T) {
	// Given
	unknown := registryFixture()
	unknown["host"], unknown["kind"] = "registry.example.com", "harbor"
	noDescription := registryFixture()
	noDescription["description"] = nil
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"GET /registries": jsonHandler(t, map[string]any{
			"registries": []any{registryFixture(), unknown}, "next_cursor": "c2",
		}),
		"GET /registries/{host}":    jsonHandler(t, noDescription),
		"DELETE /registries/{host}": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) },
	})
	client := newTestClient(t, fake.Server)
	// When
	page, err := client.Registries().List(t.Context(), &ListRegistriesOptions{Cursor: "c1", Limit: 10})
	require.NoError(t, err)
	got, err := client.Registries().Get(t.Context(), "localhost:5000/x")
	require.NoError(t, err)
	require.NoError(t, client.Registries().Delete(t.Context(), "ghcr.io"))
	// Then
	description := "kept"
	require.Equal(t, "c2", page.NextCursor)
	require.Equal(t, Registry{
		Host: "ghcr.io", Kind: RegistryKindGHCR, RawKind: "ghcr", Username: "octo", Description: &description,
		CreatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), UpdatedAt: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC),
	}, page.Items[0])
	require.Equal(t, RegistryKindUnknown, page.Items[1].Kind)
	require.Equal(t, "harbor", page.Items[1].RawKind)
	require.Nil(t, got.Description)
	requests := fake.requests()
	require.Len(t, requests, 3)
	require.Equal(t, "c1", requests[0].Query.Get("cursor"))
	require.Equal(t, "10", requests[0].Query.Get("limit"))
	require.Equal(t, "/registries/localhost%3A5000%2Fx", requests[1].Path)
	require.Equal(t, []string{"DELETE", "/registries/ghcr.io"}, []string{requests[2].Method, requests[2].Path})
}

func TestRegistries_listAllWalksEveryPage(t *testing.T) {
	// Given
	second := registryFixture()
	second["host"] = "b"
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"GET /registries": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("cursor") == "c2" {
				writeJSON(t, w, map[string]any{"registries": []any{second}})
				return
			}
			writeJSON(t, w, map[string]any{"registries": []any{registryFixture()}, "next_cursor": "c2"})
		},
	})
	client := newTestClient(t, fake.Server)
	// When
	var hosts []string
	for registry, err := range client.Registries().ListAll(t.Context(), nil) {
		require.NoError(t, err)
		hosts = append(hosts, registry.Host)
	}
	// Then
	require.Equal(t, []string{"ghcr.io", "b"}, hosts)
}

func TestRegistriesSet_keepsWhatTheCallerDidNotRestate(t *testing.T) {
	empty, role := "", "role"
	ecrRole := registryFixture()
	ecrRole["kind"], ecrRole["description"] = "ecr_role", nil
	for _, tt := range []struct {
		name    string
		stored  map[string]any
		opts    SetRegistryOptions
		methods []string
		body    string
	}{
		{"new", nil, SetRegistryOptions{Password: "pw"}, []string{"GET", "PUT"}, `{"username":"octo","password":"pw"}`},
		{
			"keep kind and description", registryFixture(),
			SetRegistryOptions{Password: "pw"},
			[]string{"GET", "PUT"},
			`{"username":"octo","kind":"ghcr","password":"pw","description":"kept"}`,
		},
		{"ecr role rotation", ecrRole, SetRegistryOptions{}, []string{"GET", "PUT"}, `{"username":"octo","kind":"ecr_role"}`},
		{
			"all given", registryFixture(),
			SetRegistryOptions{Password: "pw", Kind: RegistryKindBasic, Description: &empty},
			[]string{"PUT"},
			`{"username":"octo","kind":"basic","password":"pw","description":""}`,
		},
		{
			"ecr role given", registryFixture(),
			SetRegistryOptions{Kind: RegistryKindECRRole, Description: &role},
			[]string{"PUT"},
			`{"username":"octo","kind":"ecr_role","description":"role"}`,
		},
		{
			"keep description", registryFixture(),
			SetRegistryOptions{Password: "pw", Kind: RegistryKindGCR},
			[]string{"GET", "PUT"},
			`{"username":"octo","kind":"gcr","password":"pw","description":"kept"}`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Given
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"GET /registries/{host}": func(w http.ResponseWriter, _ *http.Request) {
					if tt.stored == nil {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusNotFound)
						writeJSON(t, w, map[string]string{"code": "NOT_FOUND", "message": "absent"})
						return
					}
					writeJSON(t, w, tt.stored)
				},
				"PUT /registries/{host}": jsonHandler(t, registryFixture()),
			})
			client := newTestClient(t, fake.Server)
			opts := tt.opts
			opts.Username = "octo"
			// When
			got, err := client.Registries().Set(t.Context(), "ghcr.io", &opts)
			// Then
			require.NoError(t, err)
			require.Equal(t, "ghcr.io", got.Host)
			requests := fake.requests()
			methods := make([]string, 0, len(requests))
			for _, request := range requests {
				methods = append(methods, request.Method)
				require.Equal(t, "/registries/ghcr.io", request.Path)
			}
			require.Equal(t, tt.methods, methods)
			require.JSONEq(t, tt.body, string(requests[len(requests)-1].Body))
		})
	}
}

func TestRegistriesSet_refusesBadInputBeforeWriting(t *testing.T) {
	const required = "Password is required unless Kind is ecr_role"
	for _, tt := range []struct {
		name    string
		stored  bool
		opts    *SetRegistryOptions
		message string
		reads   int
	}{
		{"nil options", false, nil, "SetRegistryOptions are required", 0},
		{"blank username", false, &SetRegistryOptions{Username: " "}, "Username must be a non-empty UTF-8 string", 0},
		{"unknown kind", false, &SetRegistryOptions{Username: "u", Password: "pw", Kind: "harbor"}, "Kind must be one of basic, ghcr, gcr, ecr, ecr_role", 0},
		{"kind without password", false, &SetRegistryOptions{Username: "u", Kind: RegistryKindGHCR}, required, 0},
		{"new without password", false, &SetRegistryOptions{Username: "u"}, required, 1},
		{"stored ghcr without password", true, &SetRegistryOptions{Username: "u"}, required, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Given
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"GET /registries/{host}": func(w http.ResponseWriter, _ *http.Request) {
					if !tt.stored {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusNotFound)
						writeJSON(t, w, map[string]string{"code": "NOT_FOUND", "message": "absent"})
						return
					}
					writeJSON(t, w, registryFixture())
				},
				"PUT /registries/{host}": jsonHandler(t, registryFixture()),
			})
			client := newTestClient(t, fake.Server)
			// When
			_, err := client.Registries().Set(t.Context(), "ghcr.io", tt.opts)
			// Then
			require.ErrorIs(t, err, ErrBadRequest)
			var sdkErr *Error
			require.ErrorAs(t, err, &sdkErr)
			require.Equal(t, tt.message, sdkErr.Message)
			require.Len(t, fake.requests(), tt.reads)
		})
	}
}

func TestRegistriesSet_failsOnAReadErrorOtherThanNotFound(t *testing.T) {
	// Given
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"GET /registries/{host}": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			writeJSON(t, w, map[string]string{"code": "FORBIDDEN", "message": "no"})
		},
	})
	client := newTestClient(t, fake.Server)
	// When
	_, err := client.Registries().Set(t.Context(), "ghcr.io", &SetRegistryOptions{Username: "u", Password: "pw"})
	// Then
	require.ErrorIs(t, err, ErrForbidden)
	require.Len(t, fake.requests(), 1)
}

func TestSetRegistryOptions_redactsThePassword(t *testing.T) {
	description := "d"
	opts := SetRegistryOptions{Username: "u", Password: "hunter2", Kind: RegistryKindBasic, Description: &description}
	for _, text := range []string{opts.String(), fmt.Sprintf("%v", opts), fmt.Sprintf("%+v", opts), fmt.Sprintf("%#v", opts), fmt.Sprint(&opts)} {
		require.NotContains(t, text, "hunter2")
		require.Contains(t, text, "***")
	}
	require.Equal(t, "daytona.Registries", fmt.Sprintf("%v", (&Client{}).Registries()))
}
