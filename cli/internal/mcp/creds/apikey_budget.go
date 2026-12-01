// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"math"
	"net/netip"
	"strconv"
	"sync"
	"time"
)

type lookupBucket struct {
	tokens float64
	at     time.Time
}

type lookupBudget struct {
	mu      sync.Mutex
	buckets *Cache[netip.Prefix, lookupBucket]
	active  int
	now     func() time.Time
}

func (b *lookupBudget) acquire(caller netip.Addr) (func(), error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.active >= 64 {
		return nil, authLimited("1")
	}
	address := caller.Unmap()
	bits := 64
	if address.Is4() {
		bits = 32
	}
	key := netip.PrefixFrom(address, bits).Masked()
	now := b.now()
	bucket, ok := b.buckets.Get(key)
	if !ok {
		bucket = lookupBucket{tokens: 120, at: now}
	}
	bucket.tokens = min(120, bucket.tokens+max(0, now.Sub(bucket.at).Seconds()))
	bucket.at = now
	if bucket.tokens < 1 {
		b.buckets.Set(key, bucket, now.Add(time.Duration(math.Ceil(120-bucket.tokens))*time.Second))
		return nil, authLimited(strconv.Itoa(max(1, int(math.Ceil(1-bucket.tokens)))))
	}
	bucket.tokens--
	b.buckets.Set(key, bucket, now.Add(time.Duration(math.Ceil(120-bucket.tokens))*time.Second))
	b.active++
	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.active--
	}, nil
}
