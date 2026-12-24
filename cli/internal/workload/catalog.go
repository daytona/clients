// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package workload

import (
	"context"
	"sync"

	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/regions"
)

// CatalogCache keeps the first region catalog a caller fetches. Only a
// success is kept: callers that share a cache can hold different credentials,
// so each failed fetch belongs to the caller that made it, and a caller that
// finds no catalog fetches it with its own client. Fetches are serialized, so
// callers arriving together make one request when it succeeds.
type CatalogCache struct {
	init sync.Once
	lock chan struct{}
	cat  *regions.Catalog
}

func NewCatalogCache() *CatalogCache {
	return &CatalogCache{}
}

func (c *CatalogCache) Fetch(ctx context.Context, home *api.Client) (*regions.Catalog, error) {
	c.init.Do(func() { c.lock = make(chan struct{}, 1) })
	select {
	case c.lock <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-c.lock }()
	if c.cat != nil {
		return c.cat, nil
	}
	cat, err := regions.Fetch(ctx, home)
	if err != nil {
		return nil, err
	}
	c.cat = cat
	return cat, nil
}

// ForRetry is the cache a retried attempt uses. A failed lookup is never
// kept, so c already looks again.
func (c *CatalogCache) ForRetry() *CatalogCache {
	return c
}
