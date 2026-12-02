// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"net/http"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestReplaceSecretAttachments(t *testing.T) {
	for _, test := range []struct {
		name        string
		attachments []SandboxSecretAttachment
		want        string
	}{
		{"nil detaches", nil, `{"secrets":[]}`},
		{"empty detaches", []SandboxSecretAttachment{}, `{"secrets":[]}`},
		{"aliases and inheritance", []SandboxSecretAttachment{
			{Name: "SERVICE_KEY", Env: "APP_TOKEN"}, {Name: "PLAIN"},
			{Name: "SERVICE_KEY", Env: "SECOND_TOKEN"}, {Name: ""},
		}, `{"secrets":[{"name":"SERVICE_KEY","env":"APP_TOKEN"},{"name":"PLAIN"},
			{"name":"SERVICE_KEY","env":"SECOND_TOKEN"},{"name":""}]}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"PUT /sandboxes/sbx/secrets": func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.Header().Set("ETag", `"secrets-8"`)
					w.WriteHeader(http.StatusAccepted)
					writeJSON(t, w, sandboxSecretsFixture())
				},
			})
			sandbox := newMutatorSandbox(t, fake)
			original := slices.Clone(test.attachments)

			info, err := sandbox.ReplaceSecretAttachments(t.Context(), test.attachments, &IfMatchOptions{IfMatch: `W/"secrets-7"`})

			require.NoError(t, err)
			require.Equal(t, `"secrets-8"`, info.ETag)
			require.Equal(t, int64(7), info.DesiredRevision)
			require.Equal(t, int64(0), *info.AppliedRevision)
			require.Equal(t, "future-status", info.Status)
			require.Equal(t, []string{"SERVICE_KEY"}, info.Secrets)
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
		{"missing options", nil, nil},
		{"empty IfMatch", nil, &IfMatchOptions{}},
		{"invalid IfMatch", nil, &IfMatchOptions{IfMatch: "revision\n"}},
		{"invalid name UTF8", []SandboxSecretAttachment{{Name: "never-echo\xff"}}, &IfMatchOptions{IfMatch: `"rev"`}},
		{"invalid env UTF8", []SandboxSecretAttachment{{Name: "KEY", Env: "never-echo\xff"}}, &IfMatchOptions{IfMatch: `"rev"`}},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake := newFakeServer(t, nil)
			sandbox := newMutatorSandbox(t, fake)

			info, err := sandbox.ReplaceSecretAttachments(t.Context(), test.attachments, test.opts)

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
