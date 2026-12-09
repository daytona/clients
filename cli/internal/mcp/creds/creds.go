// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

// Package creds resolves connection-scoped credentials without sharing mutable API clients.
package creds

import (
	"context"
	"time"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
)

// Kind identifies the authentication path, never a token's contents.
type Kind string

const (
	KindProfile Kind = "profile"
	KindAPIKey  Kind = "api_key"
	KindOAuth   Kind = "oauth"
)

// Project is the connection's immutable authorization context.
type Project struct {
	ID    string
	Name  string
	OrgID string
}

// SandboxAccess contains a scoped toolbox URL and a credential for that sandbox only.
type SandboxAccess struct {
	URL       string
	Token     string
	ExpiresAt time.Time
	APIBase   string
	Detail    gen.Sandbox
}

// Credentials is implemented by the CLI profile and the HTTP authentication paths.
// Each API method must return a fresh client with OnUnauthorized unset.
type Credentials interface {
	API(ctx context.Context) (*api.Client, error)
	APIForRegion(ctx context.Context, base string) (*api.Client, error)
	Sandbox(ctx context.Context, sandboxID string) (SandboxAccess, error)
	// Invalidation compares the rejected token, preserving a concurrent replacement.
	InvalidateAPI(rejected string)
	InvalidateSandbox(sandboxID, rejected string)
	// ForgetSandbox drops routing and tokens after a start, resume or migration.
	ForgetSandbox(sandboxID string)
	Project() Project
	Kind() Kind
}

// SecretPermissions optionally reports a checked API key's effective secret
// permission. An error means unknown; callers must still inspect bindings.
// A false result with no error requires a complete, successfully read array.
type SecretPermissions interface {
	CanReadSecrets(context.Context) (bool, error)
}
