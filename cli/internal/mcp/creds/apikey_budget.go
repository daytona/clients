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
	// perCaller counts lookups in flight per caller; an entry exists only
	// while that caller has one, so it holds at most 64 entries.
	perCaller map[netip.Prefix]int
	now       func() time.Time
}

// At most 64 lookups of unseen keys are in flight per process, and at most 8
// of them for one caller, so a single address cannot hold every slot.
const (
	lookupsInFlight          = 64
	lookupsInFlightPerCaller = 8
)

func (b *lookupBudget) acquire(caller netip.Addr) (func(), error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	address := caller.Unmap()
	bits := 64
	if address.Is4() {
		bits = 32
	}
	key := netip.PrefixFrom(address, bits).Masked()
	if b.active >= lookupsInFlight || b.perCaller[key] >= lookupsInFlightPerCaller {
		return nil, authLimited("1")
	}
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
	if b.perCaller == nil {
		b.perCaller = make(map[netip.Prefix]int)
	}
	b.perCaller[key]++
	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.active--
		if b.perCaller[key]--; b.perCaller[key] == 0 {
			delete(b.perCaller, key)
		}
	}, nil
}
