// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"context"
	"net/netip"
	"sync"
	"time"
)

// A request body is received before the request takes any shared slot
// (serveMCP), under one of its caller address's receipts, so a client that
// sends slowly holds only receipts of its own address, whatever number of
// credentials it uses. A burst of complete bodies waits briefly for a receipt;
// past the queue, or after the wait, a request is refused.
const (
	receiptsPerCaller = 16
	receiptQueue      = 64
	receiptWait       = 5 * time.Second
)

// callerReceipts holds receipts per caller: an IPv4 address or an IPv6 /64,
// as the API-key lookup budget buckets callers. Callers without a known
// address share one bucket.
type callerReceipts struct {
	mu      sync.Mutex
	callers map[netip.Prefix]*receipts
}

// receipts exists while a request of its caller holds or awaits one.
type receipts struct {
	held  chan struct{}
	users int
}

func (c *callerReceipts) acquire(ctx context.Context, caller netip.Addr) (release func(), admitted bool) {
	var key netip.Prefix
	if caller.IsValid() {
		address := caller.Unmap()
		bits := 64
		if address.Is4() {
			bits = 32
		}
		key = netip.PrefixFrom(address, bits).Masked()
	}
	c.mu.Lock()
	if c.callers == nil {
		c.callers = make(map[netip.Prefix]*receipts)
	}
	r := c.callers[key]
	if r == nil {
		r = &receipts{held: make(chan struct{}, receiptsPerCaller)}
		c.callers[key] = r
	}
	if r.users >= receiptsPerCaller+receiptQueue {
		c.mu.Unlock()
		return nil, false
	}
	r.users++
	c.mu.Unlock()
	leave := func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if r.users--; r.users == 0 {
			delete(c.callers, key)
		}
	}
	timer := time.NewTimer(receiptWait)
	defer timer.Stop()
	select {
	case r.held <- struct{}{}:
		// select may take the receipt when the request was already cancelled.
		if ctx.Err() == nil {
			return sync.OnceFunc(func() { <-r.held; leave() }), true
		}
		<-r.held
	case <-timer.C:
	case <-ctx.Done():
	}
	leave()
	return nil, false
}
