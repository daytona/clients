// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	gen "github.com/daytona/clients/cli/gen/api"
)

// ErrSecretPermissionsUnknown never proves that a restore has no bindings.
var ErrSecretPermissionsUnknown = errors.New("API key secret permissions are unknown")

// CanReadSecrets caches only successful, complete permission-array reads.
func (p *Profile) CanReadSecrets(ctx context.Context) (bool, error) {
	if p.Kind() != KindAPIKey {
		return false, ErrSecretPermissionsUnknown
	}
	client, err := p.API(ctx)
	if err != nil {
		return false, fmt.Errorf("read API key permissions: %w", err)
	}
	key := sha256.Sum256([]byte(client.Credential))
	if allowed, ok := p.permissions.Get(key); ok {
		return allowed, nil
	}
	var current gen.ProjectApiKeyWithContext
	if err := client.Do(ctx, http.MethodGet, "/api-keys/current", nil, nil, &current); err != nil {
		return false, fmt.Errorf("read API key permissions: %w", err)
	}
	// Generated slice decoding distinguishes [] from a missing/null field.
	// A null array member decodes to ""; it is not a complete permission.
	if current.ProjectPermissions == nil || slices.Contains(current.ProjectPermissions, "") {
		return false, ErrSecretPermissionsUnknown
	}
	allowed := slices.Contains(current.ProjectPermissions, "read:secrets") || slices.Contains(current.ProjectPermissions, "*")
	p.permissions.Set(key, allowed, time.Now().Add(5*time.Minute))
	return allowed, nil
}
