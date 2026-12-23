// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package workload

import (
	"context"
	"sync"

	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/regions"
)

type CatalogCache struct {
	mu      sync.Mutex
	fetched bool
	cat     *regions.Catalog
	err     error
}

func NewCatalogCache() *CatalogCache {
	return &CatalogCache{}
}

// Fetch looks the region catalog up once; later calls get its first result,
// error included.
func (c *CatalogCache) Fetch(ctx context.Context, home *api.Client) (*regions.Catalog, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.fetched {
		c.cat, c.err = regions.Fetch(ctx, home)
		c.fetched = true
	}
	return c.cat, c.err
}

// ForRetry is the cache a retried attempt uses: c, keeping a catalog it
// fetched, or a fresh one when its lookup failed, so the retry looks again.
func (c *CatalogCache) ForRetry() *CatalogCache {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.fetched && c.err != nil {
		return NewCatalogCache()
	}
	return c
}
