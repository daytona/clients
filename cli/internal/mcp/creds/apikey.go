// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"context"
	"crypto/sha256"
	"net/http"
	"net/netip"
	"slices"

	"github.com/daytona/clients/cli/internal/api"
)

// APIKey carries the original caller on every API request, including refreshes.
type APIKey struct {
	auth    *Authenticator
	bearer  string
	caller  netip.Addr
	project Project
}

func (a *Authenticator) authenticateKey(ctx context.Context, bearer string, caller netip.Addr) (Credentials, LogIdentity, error) {
	key, err := a.keys.check(ctx, bearer, caller)
	if err != nil {
		return nil, LogIdentity{}, err
	}
	provider := &APIKey{auth: a, bearer: bearer, caller: caller.Unmap(), project: key.project}
	return provider, LogIdentity{Kind: KindAPIKey, ID: key.id, OrgID: key.project.OrgID, ProjectID: key.project.ID}, nil
}

func (*APIKey) Kind() Kind         { return KindAPIKey }
func (k *APIKey) Project() Project { return k.project }

func (k *APIKey) checked(ctx context.Context) (checkedKey, error) {
	key, err := k.auth.keys.check(ctx, k.bearer, k.caller)
	if err != nil {
		return checkedKey{}, err
	}
	if key.project.ID != k.project.ID || key.project.OrgID != k.project.OrgID {
		return checkedKey{}, invalidBearer()
	}
	return key, nil
}

func (k *APIKey) API(ctx context.Context) (*api.Client, error) {
	return k.APIForRegion(ctx, k.auth.options.APIBase)
}

func (k *APIKey) APIForRegion(ctx context.Context, base string) (*api.Client, error) {
	if _, err := k.checked(ctx); err != nil {
		return nil, err
	}
	client := k.auth.apiClient(ctx, k.bearer, base)
	client.HTTP.Transport = apiKeyTransport{provider: k, next: client.HTTP.Transport}
	// Regional copies (workload routing's WithBaseURL) get a transport bound
	// to their own base, so the relay signer never signs for another host.
	client.TransportForBase = func(regionalBase string) http.RoundTripper {
		return apiKeyTransport{provider: k, next: boundedTransport{next: k.auth.options.APITransport(regionalBase)}}
	}
	return client, nil
}

// InvalidateAPI never retries or extends a rejected caller-supplied key.
func (*APIKey) InvalidateAPI(string) {}

func (k *APIKey) CanReadSecrets(ctx context.Context) (bool, error) {
	key, err := k.checked(ctx)
	if err != nil {
		return false, err
	}
	return slices.Contains(key.permissions, "*") || slices.Contains(key.permissions, "read:secrets"), nil
}

func (k *APIKey) Sandbox(ctx context.Context, id string) (SandboxAccess, error) {
	key, err := k.checked(ctx)
	if err != nil {
		return SandboxAccess{}, err
	}
	cacheKey := hostedSandboxKey{apiKey: sha256.Sum256([]byte(k.bearer)), project: key.project.ID, sandbox: id}
	return k.auth.sandboxes.access(ctx, cacheKey, apiKeySandboxSource{provider: k})
}

func (k *APIKey) InvalidateSandbox(id, rejected string) {
	cacheKey := hostedSandboxKey{apiKey: sha256.Sum256([]byte(k.bearer)), project: k.project.ID, sandbox: id}
	k.auth.sandboxes.invalidate(cacheKey, rejected)
}

func (k *APIKey) ForgetSandbox(id string) { k.auth.sandboxes.forget(id) }
