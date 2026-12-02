// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"net/http"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCreateSecretAttachments(t *testing.T) {
	for _, creator := range []struct {
		name string
		path string
		call func(*Client, []SandboxSecretAttachment) (*Sandbox, error)
	}{
		{"linux", "/sandboxes", func(c *Client, attachments []SandboxSecretAttachment) (*Sandbox, error) {
			return c.Create(t.Context(), "base", &CreateOptions{Wait: NoWait, SecretAttachments: attachments})
		}},
		{"macos", "/sandboxes/macos", func(c *Client, attachments []SandboxSecretAttachment) (*Sandbox, error) {
			return c.CreateMacOS(t.Context(), "base", &CreateMacOSOptions{Wait: NoWait, SecretAttachments: attachments})
		}},
	} {
		for _, test := range []struct {
			name        string
			attachments []SandboxSecretAttachment
			want        string
		}{
			{"omitted", nil, `{"image":"base","wait_seconds":0}`},
			{"empty", []SandboxSecretAttachment{}, `{"image":"base","wait_seconds":0,"secrets":[]}`},
			{"aliases and order", []SandboxSecretAttachment{
				{Name: "SERVICE_KEY", Env: "APP_TOKEN"}, {Name: "PLAIN"},
				{Name: "SERVICE_KEY", Env: "SECOND_TOKEN"}, {Name: " ", Env: " "},
			}, `{"image":"base","wait_seconds":0,"secrets":[
				{"name":"SERVICE_KEY","env":"APP_TOKEN"},{"name":"PLAIN"},
				{"name":"SERVICE_KEY","env":"SECOND_TOKEN"},{"name":" ","env":" "}]}`},
		} {
			t.Run(creator.name+"/"+test.name, func(t *testing.T) {
				fake := newFakeServer(t, map[string]http.HandlerFunc{
					"POST " + creator.path: jsonHandler(t, map[string]string{"id": "sbx", "status": "running"}),
				})
				client := newTestClient(t, fake.Server)
				original := slices.Clone(test.attachments)

				_, err := creator.call(client, test.attachments)

				require.NoError(t, err)
				requests := fake.requests()
				require.Len(t, requests, 1)
				require.JSONEq(t, test.want, string(requests[0].Body))
				require.Equal(t, original, test.attachments)
			})
		}
	}
}

func TestSecretAttachmentsRejectInvalidCreateInputsBeforeRequest(t *testing.T) {
	for _, test := range []struct {
		name string
		opts CreateOptions
	}{
		{"both empty collections", CreateOptions{Secrets: []string{}, SecretAttachments: []SandboxSecretAttachment{}}},
		{"both populated collections", CreateOptions{
			Secrets: []string{"LEGACY"}, SecretAttachments: []SandboxSecretAttachment{{Name: "NEW"}},
		}},
		{"empty name", CreateOptions{SecretAttachments: []SandboxSecretAttachment{{Name: ""}}}},
		{"invalid name UTF8", CreateOptions{SecretAttachments: []SandboxSecretAttachment{{Name: "never-echo\xff"}}}},
		{"invalid env UTF8", CreateOptions{SecretAttachments: []SandboxSecretAttachment{{Name: "KEY", Env: "never-echo\xff"}}}},
	} {
		for name, call := range map[string]func(*Client) (*Sandbox, error){
			"linux": func(c *Client) (*Sandbox, error) {
				return c.Create(t.Context(), "base", &test.opts)
			},
			"macos": func(c *Client) (*Sandbox, error) {
				return c.CreateMacOS(t.Context(), "base", &CreateMacOSOptions{
					Secrets: test.opts.Secrets, SecretAttachments: test.opts.SecretAttachments,
				})
			},
			"from build": func(c *Client) (*Sandbox, error) {
				return c.CreateFromBuild(t.Context(), NewImageBuilder("alpine"), &CreateFromBuildOptions{CreateOptions: test.opts})
			},
		} {
			t.Run(name+"/"+test.name, func(t *testing.T) {
				fake := newFakeServer(t, nil)
				client := newTestClient(t, fake.Server)

				sandbox, err := call(client)

				require.Nil(t, sandbox)
				require.ErrorIs(t, err, ErrBadRequest)
				var detail *Error
				require.ErrorAs(t, err, &detail)
				require.Equal(t, SourceSDK, detail.Source)
				require.NotContains(t, detail.Message, "never-echo")
				require.Empty(t, fake.requests())
			})
		}
	}
}
