// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestProjectLifecycleRead_whenRequiredFieldsMissing_rejects(t *testing.T) {
	paths := make([]string, 0, 45)
	paths = append(paths,
		"policy", "policy.ephemeral", "policy.persistent", "effective", "effective.linux", "effective.macos",
	)
	for _, mode := range []string{"ephemeral", "persistent"} {
		prefix := "policy." + mode + "."
		paths = append(paths, prefix+"timeout_seconds", prefix+"idle_timeout_seconds")
	}
	for _, name := range []string{"on_timeout", "on_idle_timeout", "wake_on_request"} {
		paths = append(paths, "policy.persistent."+name)
	}
	for _, class := range []string{"linux", "macos"} {
		for _, mode := range []string{"ephemeral", "persistent"} {
			prefix := "effective." + class + "." + mode
			paths = append(paths, prefix)
			for _, field := range []string{
				"timeout_seconds", "on_timeout", "idle_timeout_seconds", "on_idle_timeout",
				"timeout_source", "timeout_capped", "wake_on_request",
			} {
				paths = append(paths, prefix+"."+field)
			}
		}
	}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			// Given
			body := replaceProjectLifecycleField(t, path, nil)
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"GET /projects/p/lifecycle-policy": jsonHandler(t, body),
			})
			client := newTestClient(t, fake.Server)
			// When
			_, err := client.GetProjectLifecyclePolicy(t.Context(), "p")
			// Then
			require.ErrorIs(t, err, ErrBadRequest)
			require.ErrorContains(t, err, "project lifecycle policy."+path)
		})
	}
}

func TestProjectLifecyclePatch_whenFieldsMalformed_rejects(t *testing.T) {
	for path, values := range map[string][]string{
		"policy":                                     {"null", "[]"},
		"policy.ephemeral.timeout_seconds":           {`"1"`, "1.5", "true", "9223372037", "-9223372037"},
		"policy.persistent.idle_timeout_seconds":     {`{}`, "1e100"},
		"policy.persistent.on_timeout":               {"false"},
		"policy.persistent.wake_on_request":          {"null", `"true"`, "1"},
		"effective.macos.persistent.wake_on_request": {"null", `"false"`},
		"effective.linux.ephemeral.timeout_source":   {"null", "1"},
		"effective.linux.persistent.timeout_capped":  {"null", `"true"`},
	} {
		for _, value := range values {
			t.Run(path+"/"+value, func(t *testing.T) {
				// Given
				body := replaceProjectLifecycleField(t, path, json.RawMessage(value))
				fake := newFakeServer(t, map[string]http.HandlerFunc{
					"PATCH /projects/p/lifecycle-policy": jsonHandler(t, body),
				})
				client := newTestClient(t, fake.Server)
				// When
				_, err := client.UpdateProjectLifecyclePolicy(t.Context(), "p", nil)
				// Then
				require.ErrorIs(t, err, ErrBadRequest)
				require.ErrorContains(t, err, "project lifecycle policy."+path)
			})
		}
	}
}

func TestProjectLifecycleRead_whenFutureActionsAndFields_preservesOpenValues(t *testing.T) {
	// Given
	body := replaceProjectLifecycleField(t, "effective.linux.persistent.on_timeout", json.RawMessage(`"future-action"`))
	var object map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(body, &object))
	object["future_field"] = json.RawMessage(`{"future":true}`)
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"GET /projects/p/lifecycle-policy": jsonHandler(t, object),
	})
	client := newTestClient(t, fake.Server)
	// When
	result, err := client.GetProjectLifecyclePolicy(t.Context(), "p")
	// Then
	require.NoError(t, err)
	require.Equal(t, LifecycleAction("future-action"), result.Effective.Linux.Persistent.OnTimeout)
}

func replaceProjectLifecycleField(t *testing.T, path string, value json.RawMessage) json.RawMessage {
	t.Helper()
	var replace func(json.RawMessage, []string) json.RawMessage
	replace = func(raw json.RawMessage, parts []string) json.RawMessage {
		var object map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(raw, &object))
		switch len(parts) {
		case 1:
			if value == nil {
				delete(object, parts[0])
			} else {
				object[parts[0]] = value
			}
		default:
			object[parts[0]] = replace(object[parts[0]], parts[1:])
		}
		encoded, err := json.Marshal(object)
		require.NoError(t, err)
		return encoded
	}
	return replace(projectLifecycleFixture(), strings.Split(path, "."))
}
