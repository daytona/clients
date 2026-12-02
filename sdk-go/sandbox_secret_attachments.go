// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"encoding/json"
	"net/http"
)

// SandboxSecretAttachment attaches a project secret with an optional environment alias.
// It contains no secret value.
type SandboxSecretAttachment struct {
	// Name identifies the project secret.
	Name string `json:"name"`
	// Env selects the environment variable. Empty omits the alias: create uses
	// Name, while replacement preserves an existing alias or uses Name for a new attachment.
	Env string `json:"env,omitempty"`
}

// ReplaceSecretAttachments replaces all attached project secrets and their aliases.
// Nil or empty attachments remove them all. IfMatch is required; a stale ETag
// returns ErrStaleSecretsRevision without retrying. Empty Env preserves an existing
// alias, or uses Name for a new attachment. The change applies asynchronously;
// only subsequently started processes receive the updated environment.
func (s *Sandbox) ReplaceSecretAttachments(
	ctx context.Context, attachments []SandboxSecretAttachment, opts *IfMatchOptions,
) (*SandboxSecretsInfo, error) {
	if err := sandboxIfMatch(opts); err != nil {
		return nil, err
	}
	secrets, err := sandboxSecretsJSON(attachments)
	if err != nil {
		return nil, err
	}
	return s.secretsRequest(ctx, apiRequest{
		Method: http.MethodPut, Headers: http.Header{"If-Match": {opts.IfMatch}},
		Body: struct {
			Secrets JSONValue `json:"secrets"`
		}{secrets},
	})
}

func sandboxSecretsJSON[T string | SandboxSecretAttachment](secrets []T) (JSONValue, error) {
	if err := checkRequestUTF8(struct {
		Secrets []T `json:"secrets"`
	}{secrets}); err != nil {
		return nil, err
	}
	if secrets == nil {
		secrets = []T{}
	}
	return json.Marshal(secrets)
}
