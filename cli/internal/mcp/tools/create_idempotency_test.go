// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"io"
	"net/http"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// createKeys runs sandbox_create once per argument set against a fake API
// and returns the Idempotency-Key of every create request, in order.
func createKeys(t *testing.T, refuseFirst bool, calls ...map[string]any) []string {
	t.Helper()
	var mu sync.Mutex
	var keys []string
	runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/orgs/org/limits":
			w.WriteHeader(403)
			_, _ = io.WriteString(w, `{"code":"FORBIDDEN","message":"read:limits"}`)
		case "/sandboxes", "/sandboxes/from-snapshot":
			mu.Lock()
			keys = append(keys, req.Header.Get("Idempotency-Key"))
			first := len(keys) == 1
			mu.Unlock()
			if refuseFirst && first {
				w.WriteHeader(400)
				_, _ = io.WriteString(w, `{"code":"BAD_REQUEST","message":"timeout_seconds exceeds maximum"}`)
				return
			}
			_, _ = io.WriteString(w, `{"id":"s1","status":"running"}`)
		case "/sandboxes/s1":
			_, _ = io.WriteString(w, `{"id":"s1","class":"linux","status":"running"}`)
		case "/sandboxes/s1/secrets":
			_, _ = io.WriteString(w, `{"bindings":[]}`)
		default:
			t.Errorf("unexpected %s %s", req.Method, req.URL.Path)
			w.WriteHeader(500)
		}
	})
	client, definitions := projectClient(t, runtime)
	for _, args := range calls {
		result := callProject(t, client, definitions["sandbox_create"], args)
		require.False(t, result.IsError, "%v", result.Content)
	}
	return keys
}

func TestCreateSendsFreshIdempotencyKeyPerCall(t *testing.T) {
	// Given: two independent creates, one named, one restoring a snapshot.
	calls := []map[string]any{
		{"name": "web", "region": "us"},
		{"snapshot": "after-setup", "name": "web"},
	}
	// When.
	keys := createKeys(t, false, calls...)
	// Then: every create carries its own random key, never one derived
	// from the name, so a later call never replays an earlier sandbox.
	require.Len(t, keys, 2)
	for _, key := range keys {
		_, err := uuid.Parse(key)
		require.NoError(t, err, "key %q", key)
	}
	require.NotEqual(t, keys[0], keys[1])
}

func TestCreateLifetimeFallbackSendsNewIdempotencyKey(t *testing.T) {
	// When: the API refuses the default lifetime and the tool sends the
	// create again without it.
	keys := createKeys(t, true, map[string]any{})
	// Then: the changed request gets its own key; the platform binds a key
	// to one request, so reusing it would be refused as a different create.
	require.Len(t, keys, 2)
	for _, key := range keys {
		_, err := uuid.Parse(key)
		require.NoError(t, err, "key %q", key)
	}
	require.NotEqual(t, keys[0], keys[1])
}
