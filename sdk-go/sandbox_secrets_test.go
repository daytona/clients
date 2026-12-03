// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"net/http"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

func sandboxSecretsFixture() map[string]any {
	return map[string]any{
		"secrets": []string{"SERVICE_KEY"}, "desired_revision": 7, "applied_revision": 0,
		"status": "future-status", "error": "apply detail", "capture_status": "future-capture", "capture_unresolved_count": 0,
	}
}

func TestSandboxSecretsGet(t *testing.T) {
	// Given
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"GET /sandboxes/sbx/secrets": policyResponse(t, sandboxSecretsFixture()),
	})
	sandbox := newMutatorSandbox(t, fake)
	// When
	info, err := sandbox.GetSecrets(t.Context())
	// Then
	require.NoError(t, err)
	require.Equal(t, []string{"SERVICE_KEY"}, info.Secrets)
	require.Equal(t, `"revision-7"`, info.ETag)
	require.Equal(t, int64(7), info.DesiredRevision)
	require.Equal(t, int64(0), *info.AppliedRevision)
	require.Equal(t, int32(0), *info.CaptureUnresolvedCount)
	require.Equal(t, "future-status", info.Status)
	require.Equal(t, "future-capture", info.CaptureStatus)
	require.Equal(t, "apply detail", info.Error)
}

func TestSandboxSecretsGetBindings(t *testing.T) {
	// Given
	body := sandboxSecretsFixture()
	body["secrets"] = []string{"SERVICE_KEY", "tenant-key"}
	body["bindings"] = []map[string]any{
		{"name": "SERVICE_KEY", "env": "SERVICE_KEY"},
		{"name": "tenant-key", "env": "OPENAI_API_KEY", "later": 1},
	}
	fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /sandboxes/sbx/secrets": policyResponse(t, body)})
	sandbox := newMutatorSandbox(t, fake)
	// When
	info, err := sandbox.GetSecrets(t.Context())
	// Then
	require.NoError(t, err)
	require.Equal(t, []SandboxSecretBinding{
		{Name: "SERVICE_KEY", Env: "SERVICE_KEY"},
		{Name: "tenant-key", Env: "OPENAI_API_KEY"},
	}, info.Bindings)
}

func TestSandboxSecretsWithoutBindings(t *testing.T) {
	for name, value := range map[string]any{"absent": nil, "null": nil, "empty": []any{}} {
		t.Run(name, func(t *testing.T) {
			// Given
			body := sandboxSecretsFixture()
			if name != "absent" {
				body["bindings"] = value
			}
			fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /sandboxes/sbx/secrets": policyResponse(t, body)})
			sandbox := newMutatorSandbox(t, fake)
			// When
			info, err := sandbox.GetSecrets(t.Context())
			// Then
			require.NoError(t, err)
			require.Empty(t, info.Bindings)
			require.Equal(t, []string{"SERVICE_KEY"}, info.Secrets)
		})
	}
}

func TestSandboxSecretsRejectsMalformedBindings(t *testing.T) {
	for name, tc := range map[string]struct {
		value   any
		message string
	}{
		"not a list":   {map[string]any{"name": "A", "env": "A"}, "response field bindings has an invalid type"},
		"string item":  {[]any{"A"}, "response field bindings[0] has an invalid type"},
		"null item":    {[]any{nil}, "response field bindings[0] is required"},
		"missing name": {[]any{map[string]any{"name": "A", "env": "A"}, map[string]any{"env": "A"}}, "response field bindings[1].name is required"},
		"missing env":  {[]any{map[string]any{"name": "A"}}, "response field bindings[0].env is required"},
		"null env":     {[]any{map[string]any{"name": "A", "env": nil}}, "response field bindings[0].env is required"},
		"number name":  {[]any{map[string]any{"name": 1, "env": "A"}}, "response field bindings[0].name has an invalid type"},
	} {
		t.Run(name, func(t *testing.T) {
			// Given
			body := sandboxSecretsFixture()
			body["bindings"] = tc.value
			fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /sandboxes/sbx/secrets": policyResponse(t, body)})
			sandbox := newMutatorSandbox(t, fake)
			// When
			_, err := sandbox.GetSecrets(t.Context())
			// Then
			require.ErrorIs(t, err, ErrBadRequest)
			require.ErrorContains(t, err, tc.message)
		})
	}
}

func TestSandboxSecretsReplace(t *testing.T) {
	for name, secrets := range map[string][]string{"names": {"SERVICE_KEY"}, "clear": nil} {
		t.Run(name, func(t *testing.T) {
			// Given
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"PUT /sandboxes/sbx/secrets": func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.Header().Set("ETag", `"secrets-8"`)
					w.WriteHeader(http.StatusAccepted)
					writeJSON(t, w, sandboxSecretsFixture())
				},
			})
			sandbox := newMutatorSandbox(t, fake)
			// When
			info, err := sandbox.ReplaceSecrets(t.Context(), secrets, &IfMatchOptions{IfMatch: `"secrets-7"`})
			// Then
			require.NoError(t, err)
			require.Equal(t, `"secrets-8"`, info.ETag)
			require.Equal(t, `"secrets-7"`, fake.requests()[0].Header.Get("If-Match"))
			body := `{"secrets":["SERVICE_KEY"]}`
			if name == "clear" {
				body = `{"secrets":[]}`
			}
			require.JSONEq(t, body, string(fake.requests()[0].Body))
		})
	}
}

func TestSandboxSecretsRejectsMalformedFields(t *testing.T) {
	for field, invalid := range map[string][]any{
		"secrets":                  {nil, "name", []any{nil}, []any{true}},
		"desired_revision":         {nil, true, 1.5},
		"applied_revision":         {"1", 1.5},
		"capture_unresolved_count": {false, 1.5},
	} {
		for index, value := range invalid {
			t.Run(field+"/"+string(rune('a'+index)), func(t *testing.T) {
				// Given
				body := sandboxSecretsFixture()
				body[field] = value
				fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /sandboxes/sbx/secrets": policyResponse(t, body)})
				sandbox := newMutatorSandbox(t, fake)
				// When
				_, err := sandbox.GetSecrets(t.Context())
				// Then
				require.ErrorIs(t, err, ErrBadRequest)
			})
		}
	}
}

func TestSandboxSecretsRequiresETag(t *testing.T) {
	// Given
	fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /sandboxes/sbx/secrets": jsonHandler(t, sandboxSecretsFixture())})
	sandbox := newMutatorSandbox(t, fake)
	// When
	_, err := sandbox.GetSecrets(t.Context())
	// Then
	require.ErrorIs(t, err, ErrBadRequest)
}

func TestSandboxSecretsRequiresIfMatch(t *testing.T) {
	// Given
	fake := newFakeServer(t, nil)
	sandbox := newMutatorSandbox(t, fake)
	// When
	_, err := sandbox.ReplaceSecrets(t.Context(), nil, nil)
	// Then
	require.ErrorIs(t, err, ErrBadRequest)
	require.Empty(t, fake.requests())
}

func TestReplaceSecretAttachments(t *testing.T) {
	for _, test := range []struct {
		name        string
		attachments []SandboxSecretAttachment
		want        string
	}{
		{"empty detaches", []SandboxSecretAttachment{}, `{"secrets":[]}`},
		{"aliases and inheritance", []SandboxSecretAttachment{
			{Name: "SERVICE_KEY", Env: "APP_TOKEN"},
			{Name: "PLAIN"},
			{Name: "EMPTY_ENV", Env: ""},
			{Name: "SERVICE_KEY", Env: "SECOND_TOKEN"},
			{Name: ""},
		}, `{"secrets":[{"name":"SERVICE_KEY","env":"APP_TOKEN"},{"name":"PLAIN"},
			{"name":"EMPTY_ENV"},{"name":"SERVICE_KEY","env":"SECOND_TOKEN"},{"name":""}]}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"PUT /sandboxes/sbx/secrets": policyResponse(t, sandboxSecretsFixture()),
			})
			sandbox := newMutatorSandbox(t, fake)
			original := slices.Clone(test.attachments)

			info, err := sandbox.ReplaceSecretAttachments(t.Context(), test.attachments, &IfMatchOptions{IfMatch: `W/"secrets-7"`})

			require.NoError(t, err)
			require.Equal(t, `"revision-7"`, info.ETag)
			requests := fake.requests()
			require.Len(t, requests, 1)
			require.Equal(t, `W/"secrets-7"`, requests[0].Header.Get("If-Match"))
			require.JSONEq(t, test.want, string(requests[0].Body))
			require.Equal(t, original, test.attachments)
		})
	}
}

func TestReplaceSecretAttachmentsRejectsInvalidInputsBeforeRequest(t *testing.T) {
	for _, test := range []struct {
		name        string
		attachments []SandboxSecretAttachment
		opts        *IfMatchOptions
	}{
		{"missing IfMatch", nil, nil},
		{"invalid name UTF8", []SandboxSecretAttachment{{Name: "never-echo\xff"}}, &IfMatchOptions{IfMatch: `"rev"`}},
		{"invalid env UTF8", []SandboxSecretAttachment{{Name: "KEY", Env: "never-echo\xff"}}, &IfMatchOptions{IfMatch: `"rev"`}},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake := newFakeServer(t, nil)
			info, err := newMutatorSandbox(t, fake).ReplaceSecretAttachments(t.Context(), test.attachments, test.opts)
			require.Nil(t, info)
			require.ErrorIs(t, err, ErrBadRequest)
			var detail *Error
			require.ErrorAs(t, err, &detail)
			require.Equal(t, SourceSDK, detail.Source)
			require.NotContains(t, detail.Message, "never-echo")
			require.Empty(t, fake.requests())
		})
	}
}

func TestReplaceSecretAttachmentsReturnsBindings(t *testing.T) {
	// Given
	body := sandboxSecretsFixture()
	body["secrets"] = []string{"tenant-key"}
	body["bindings"] = []map[string]any{{"name": "tenant-key", "env": "OPENAI_API_KEY"}}
	fake := newFakeServer(t, map[string]http.HandlerFunc{"PUT /sandboxes/sbx/secrets": policyResponse(t, body)})
	sandbox := newMutatorSandbox(t, fake)
	// When
	info, err := sandbox.ReplaceSecretAttachments(t.Context(),
		[]SandboxSecretAttachment{{Name: "tenant-key", Env: "OPENAI_API_KEY"}}, &IfMatchOptions{IfMatch: `"secrets-7"`})
	// Then
	require.NoError(t, err)
	require.Equal(t, []SandboxSecretBinding{{Name: "tenant-key", Env: "OPENAI_API_KEY"}}, info.Bindings)
}
