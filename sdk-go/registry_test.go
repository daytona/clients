// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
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

// The API replaces the whole credential, and a deployment may not serve
// GET /registries/{host} yet: Set never reads first, so nothing it did not
// state is silently reset or kept.
func TestRegistriesSet_sendsOnePutWithWhatTheCallerStates(t *testing.T) {
	empty, team := "", "team"
	for _, tt := range []struct {
		name string
		opts SetRegistryOptions
		body string
	}{
		{"basic", SetRegistryOptions{Kind: RegistryKindBasic, Password: "pw"}, `{"username":"octo","kind":"basic","password":"pw"}`},
		{
			"with description",
			SetRegistryOptions{Kind: RegistryKindGHCR, Password: "pw", Description: &team},
			`{"username":"octo","kind":"ghcr","password":"pw","description":"team"}`,
		},
		{"ecr role, no password", SetRegistryOptions{Kind: RegistryKindECRRole}, `{"username":"octo","kind":"ecr_role"}`},
		{
			"empty description",
			SetRegistryOptions{Kind: RegistryKindGCR, Password: "pw", Description: &empty},
			`{"username":"octo","kind":"gcr","password":"pw","description":""}`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Given
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"GET /registries/{host}": jsonHandler(t, registryFixture()),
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
			require.Len(t, requests, 1)
			require.Equal(t, []string{"PUT", "/registries/ghcr.io"}, []string{requests[0].Method, requests[0].Path})
			require.JSONEq(t, tt.body, string(requests[0].Body))
		})
	}
}

func TestRegistriesSet_refusesBadInputBeforeAnyRequest(t *testing.T) {
	const kinds = "Kind must be one of basic, ghcr, gcr, ecr, ecr_role"
	for _, tt := range []struct {
		name    string
		opts    *SetRegistryOptions
		message string
	}{
		{"nil options", nil, "SetRegistryOptions are required"},
		{"blank username", &SetRegistryOptions{Username: " ", Kind: RegistryKindBasic, Password: "pw"}, "Username must be a non-empty UTF-8 string"},
		{"no kind", &SetRegistryOptions{Username: "u", Password: "pw"}, kinds},
		{"unknown kind", &SetRegistryOptions{Username: "u", Password: "pw", Kind: "harbor"}, kinds},
		{"kind without password", &SetRegistryOptions{Username: "u", Kind: RegistryKindGHCR}, "Password is required unless Kind is ecr_role"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Given
			fake := newFakeServer(t, map[string]http.HandlerFunc{"PUT /registries/{host}": jsonHandler(t, registryFixture())})
			client := newTestClient(t, fake.Server)
			// When
			_, err := client.Registries().Set(t.Context(), "ghcr.io", tt.opts)
			// Then
			require.ErrorIs(t, err, ErrBadRequest)
			var sdkErr *Error
			require.ErrorAs(t, err, &sdkErr)
			require.Equal(t, tt.message, sdkErr.Message)
			require.Empty(t, fake.requests())
		})
	}
}

func TestSetRegistryOptions_redactsThePassword(t *testing.T) {
	description := "d"
	opts := SetRegistryOptions{Username: "u", Password: "hunter2", Kind: RegistryKindBasic, Description: &description}
	encoded, err := json.Marshal(opts)
	require.NoError(t, err)
	var logged bytes.Buffer
	const key = "opts"
	slog.New(slog.NewJSONHandler(&logged, nil)).Info("set", slog.Any(key, opts))
	slog.New(slog.NewTextHandler(&logged, nil)).Info("set", slog.Any(key, &opts))
	for _, text := range []string{
		opts.String(), fmt.Sprintf("%v", opts), fmt.Sprintf("%+v", opts), fmt.Sprintf("%#v", opts), fmt.Sprint(&opts),
		string(encoded), logged.String(),
	} {
		require.NotContains(t, text, "hunter2")
		require.Contains(t, text, "***")
	}
	require.Equal(t, "daytona.Registries", fmt.Sprintf("%v", (&Client{}).Registries()))
}
