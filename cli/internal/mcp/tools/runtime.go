// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

// Package tools implements Daytona's project tools and sandbox-tool adapter.
package tools

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/mcp/creds"
	"github.com/daytona/clients/cli/internal/mcp/toolbox"
	"github.com/daytona/clients/cli/internal/regions"
	"github.com/daytona/clients/cli/internal/workload"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Runtime owns one connection's tool dependencies. Pools, State and Limits may
// be shared between connections; catalog entries are always scoped by organization.
type Runtime struct {
	Credentials creds.Credentials
	Pool        *toolbox.Pool
	State       *sandboxtools.State
	APIWrites   bool
	// NoAPI: the connection lists no API tools, so results never point at them.
	NoAPI    bool
	Sandbox  string
	HTTP     bool
	Limits   *creds.Cache[string, int64]
	Catalogs *creds.Cache[string, *workload.CatalogCache]
	Workdirs *creds.Cache[string, WorkingDirectory]
	// HoldResult transfers ownership to the transport, never handler teardown.
	HoldResult func(context.Context, *mcp.CallToolRequest, sandboxtools.Result)
}

func (r *Runtime) catalog() *workload.CatalogCache {
	org := r.Credentials.Project().OrgID
	if cache, ok := r.Catalogs.Get(org); ok {
		return cache
	}
	cache := workload.NewCatalogCache()
	r.Catalogs.Set(org, cache, time.Now().Add(10*time.Minute))
	return cache
}

func (r *Runtime) Resolve(ctx context.Context, id string) (workload.ResolvedSandbox, error) {
	if strings.TrimSpace(id) == "" || id == "." || id == ".." {
		return workload.ResolvedSandbox{}, invalid("sandbox must be a sandbox ID")
	}
	var resolved workload.ResolvedSandbox
	err := creds.Do(ctx, r.Credentials, func(c *api.Client) error {
		cache := r.catalog()
		var err error
		resolved, err = workload.ResolveSandboxID(ctx, c, cache, id)
		if err != nil {
			r.forgetCatalog(cache)
		}
		return err
	})
	return resolved, err
}

func (r *Runtime) regionClient(ctx context.Context, region string) (*api.Client, error) {
	c, err := r.Credentials.API(ctx)
	if err != nil || strings.TrimSpace(region) == "" {
		return c, err
	}
	cat, err := r.fetchCatalog(ctx, c)
	if err != nil {
		return nil, err
	}
	if target := cat.Find(strings.TrimSpace(region)); target != nil {
		return c.WithBaseURL(regions.BaseFor(*target, c.BaseURL)), nil
	}
	return c, nil
}

func (r *Runtime) fetchCatalog(ctx context.Context, home *api.Client) (*regions.Catalog, error) {
	cache := r.catalog()
	catalog, err := cache.Fetch(ctx, home)
	if err != nil {
		r.forgetCatalog(cache)
	}
	return catalog, err
}

func (r *Runtime) forgetCatalog(rejected *workload.CatalogCache) {
	r.Catalogs.DeleteIf(r.Credentials.Project().OrgID, func(current *workload.CatalogCache) bool {
		return current == rejected
	})
}

func (r *Runtime) LifetimeMaximum(ctx context.Context) (int64, error) {
	c, err := r.Credentials.API(ctx)
	if err != nil {
		return 0, err
	}
	org := r.Credentials.Project().OrgID
	if value, ok := r.Limits.Get(org); ok {
		return value, nil
	}
	if org == "" {
		return 0, nil
	}
	// Preserve presence for the required fields this call consumes: the
	// generated scalar would conflate missing/null max_seconds with zero.
	var limits struct {
		SandboxTimeout *struct {
			MaxSeconds *int64 `json:"max_seconds"`
		} `json:"sandbox_timeout"`
	}
	err = c.Do(ctx, http.MethodGet, "/orgs/"+url.PathEscape(org)+"/limits", nil, nil, &limits)
	if err != nil {
		return 0, err
	}
	if limits.SandboxTimeout == nil || limits.SandboxTimeout.MaxSeconds == nil {
		return 0, invalid("organization limits response omitted sandbox_timeout.max_seconds")
	}
	value := *limits.SandboxTimeout.MaxSeconds
	r.Limits.Set(org, value, time.Now().Add(10*time.Minute))
	return value, nil
}

func apiStatus(err error, status int) bool {
	var ae *api.APIError
	return errors.As(err, &ae) && ae.Status == status
}

func (r *Runtime) sandboxID(id string) string {
	if r.Sandbox != "" {
		return r.Sandbox
	}
	return id
}

// forgetSandbox drops what is cached for a sandbox: credentials under the
// caller's id, guest metadata and process cleanup under the resolved one.
func (r *Runtime) forgetSandbox(id, resolved string) {
	r.Credentials.ForgetSandbox(id)
	r.forgetSandboxMetadata(resolved)
}

// forgetSandboxMetadata drops the guest metadata and process cleanup of a
// resolved sandbox ID.
func (r *Runtime) forgetSandboxMetadata(resolved string) {
	r.State.ForgetSandbox(resolved)
	directoryCacheMu.Lock()
	defer directoryCacheMu.Unlock()
	r.Workdirs.Delete(resolved)
}

func sandboxPath(id string) string { return "/sandboxes/" + url.PathEscape(id) }

func sandboxOS(class gen.SandboxClass) sandboxtools.OS {
	switch class {
	case "linux", "gpu":
		return sandboxtools.OS("linux")
	case "windows":
		return sandboxtools.OS("windows")
	case "macos":
		return sandboxtools.OS("macos")
	default:
		return sandboxtools.OS("")
	}
}
