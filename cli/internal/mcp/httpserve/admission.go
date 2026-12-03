// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"context"
	"errors"
	"io"
	"net/netip"
	"sync"
	"time"
)

// A request is authenticated on its headers first, so a body is received only
// for a valid credential (serveMCP). The body is then received before the
// request takes any shared slot, under one of its caller address's receipts:
// a client that sends slowly holds only receipts of its own address, whatever
// number of credentials it uses. A burst of complete bodies waits briefly for a
// receipt; past the queue, or after the wait, a request is refused. The process
// holds at most receiptsPerProcess requests that hold or await a receipt, so
// clients sending slowly from many addresses keep a bounded number of
// requests, and their headers, in memory, and one organization (the one its
// project resolves to) holds at most half of them, so callers of one
// organization sending slowly from many addresses cannot have every other
// organization's requests refused. Requests whose organization is not
// resolved, such as a sign-in whose project was refused, share one tenant
// with a caller's shares (unresolvedTenant), so a user cannot add a second
// half to their organization's.
//
// The body's bytes are charged as they arrive, against a process budget and
// its caller's share of it, and its JSON values once it is received
// (bodyBytesPerValue); the charge stays until the request ends. A call keeps
// up to five copies of a large argument until it returns (measured: about
// 20 MiB for a 4 MiB sandbox_exec command, two copies for a long string in
// _meta), so a full process budget holds at most about 500 MiB, whatever the
// bodies' shape and the number of callers, which leaves a 1 GiB container
// room for the rest of the process and the collector (setMemoryLimit). A
// caller's share holds one body of the largest size and many small ones, an
// organization's half of the process budget, and filling the process budget
// takes 16 caller addresses of at least two organizations.
const (
	receiptsPerCaller   = 16
	receiptQueue        = 64
	receiptsPerProcess  = 512
	receiptsPerTenant   = receiptsPerProcess / 2
	requestsPerProcess  = 512
	requestsPerTenant   = requestsPerProcess / 2
	receiptWait         = 5 * time.Second
	bodyBytesPerProcess = 96 << 20
	bodyBytesPerTenant  = bodyBytesPerProcess / 2
	bodyBytesPerCaller  = 6 << 20
	bodyBlock           = 32 << 10
)

// unresolvedTenant holds the requests whose organization is not resolved; it
// gets a caller's shares, not an organization's half.
const unresolvedTenant = ""

// tenantShares are the receipts, body bytes and requests in progress tenant
// may hold at once.
func tenantShares(tenant string) (receipts int, bodyBytes int64, requests int) {
	if tenant == unresolvedTenant {
		return receiptsPerCaller, bodyBytesPerCaller, receiptsPerCaller
	}
	return receiptsPerTenant, bodyBytesPerTenant, requestsPerTenant
}

// requestSlots bounds the requests in progress, from a received body until
// the response is written, process-wide and per tenant: a receipt ends with
// its body, before any tool runs, and the call limit is per credential, so
// many credentials could otherwise keep any number of decoded requests and
// running calls.
type requestSlots struct {
	mu      sync.Mutex
	total   int
	tenants map[string]int
}

func (s *requestSlots) take(tenant string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tenants == nil {
		s.tenants = make(map[string]int)
	}
	if _, _, share := tenantShares(tenant); s.total >= requestsPerProcess || s.tenants[tenant] >= share {
		return false
	}
	s.total++
	s.tenants[tenant]++
	return true
}

func (s *requestSlots) release(tenant string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.total--
	if s.tenants[tenant]--; s.tenants[tenant] == 0 {
		delete(s.tenants, tenant)
	}
}

// errBodyBudget refuses a body that would take the process or the caller past
// its share of body memory.
var errBodyBudget = errors.New("request body memory is exhausted")

// callerReceipts holds receipts and body bytes per caller: an IPv4 address or
// an IPv6 /64, as the API-key lookup budget buckets callers. Callers without a
// known address share one bucket.
type callerReceipts struct {
	mu      sync.Mutex
	callers map[netip.Prefix]*receipts
	tenants map[string]*tenantShare
	bytes   int64 // body bytes charged process-wide
	waiting int   // requests holding or awaiting a receipt, process-wide
}

// tenantShare exists while a request of its organization holds or awaits a
// receipt, or holds body bytes.
type tenantShare struct {
	waiting int   // requests holding or awaiting a receipt
	bytes   int64 // body bytes its requests hold
}

// receipts exists while a request of its caller holds or awaits a receipt, or
// holds body bytes.
type receipts struct {
	held    chan struct{}
	waiting int   // requests holding or awaiting a receipt
	bytes   int64 // body bytes its requests hold
}

// bodyCharge is one request's receipt and the body bytes it holds.
type bodyCharge struct {
	owner     *callerReceipts
	key       netip.Prefix
	caller    *receipts
	tenantKey string
	tenant    *tenantShare
	bytes     int64
	receipt   sync.Once
	done      sync.Once
}

// acquire takes a receipt for a request of tenant (the organization of its
// verified credential) from caller.
func (c *callerReceipts) acquire(ctx context.Context, tenant string, caller netip.Addr) (*bodyCharge, bool) {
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
	if c.tenants == nil {
		c.tenants = make(map[string]*tenantShare)
	}
	s := c.tenants[tenant]
	if s == nil {
		s = &tenantShare{}
		c.tenants[tenant] = s
	}
	receiptShare, _, _ := tenantShares(tenant)
	if r.waiting >= receiptsPerCaller+receiptQueue || c.waiting >= receiptsPerProcess || s.waiting >= receiptShare {
		if r.waiting == 0 && r.bytes == 0 {
			delete(c.callers, key)
		}
		if s.waiting == 0 && s.bytes == 0 {
			delete(c.tenants, tenant)
		}
		c.mu.Unlock()
		return nil, false
	}
	r.waiting++
	c.waiting++
	s.waiting++
	c.mu.Unlock()
	charge := &bodyCharge{owner: c, key: key, caller: r, tenantKey: tenant, tenant: s}
	timer := time.NewTimer(receiptWait)
	defer timer.Stop()
	select {
	case r.held <- struct{}{}:
		// select may take the receipt when the request was already cancelled.
		if ctx.Err() == nil {
			return charge, true
		}
		<-r.held
	case <-timer.C:
	case <-ctx.Done():
	}
	charge.leave(func(r *receipts) { r.waiting--; c.waiting--; s.waiting-- })
	return nil, false
}

// take charges n more body bytes, or refuses them with errBodyBudget. A
// refused body is dropped, and its bytes return in the same step: bodies that
// share a caller's budget never all wait on each other's bytes, so one of them
// always completes.
func (b *bodyCharge) take(n int64) error {
	b.owner.mu.Lock()
	defer b.owner.mu.Unlock()
	_, bodyShare, _ := tenantShares(b.tenantKey)
	if b.owner.bytes+n > bodyBytesPerProcess || b.caller.bytes+n > bodyBytesPerCaller || b.tenant.bytes+n > bodyShare {
		b.owner.bytes -= b.bytes
		b.caller.bytes -= b.bytes
		b.tenant.bytes -= b.bytes
		b.bytes = 0
		return errBodyBudget
	}
	b.owner.bytes += n
	b.caller.bytes += n
	b.tenant.bytes += n
	b.bytes += n
	return nil
}

// refund returns n body bytes taken but not kept.
func (b *bodyCharge) refund(n int64) {
	b.owner.mu.Lock()
	defer b.owner.mu.Unlock()
	b.owner.bytes -= n
	b.caller.bytes -= n
	b.tenant.bytes -= n
	b.bytes -= n
}

// endReceipt gives the receipt back once the body has been received.
func (b *bodyCharge) endReceipt() {
	b.receipt.Do(func() {
		<-b.caller.held
		b.leave(func(r *receipts) { r.waiting--; b.owner.waiting--; b.tenant.waiting-- })
	})
}

// release ends the request: it gives the receipt back, if still held, and
// refunds the body bytes.
func (b *bodyCharge) release() {
	b.endReceipt()
	b.done.Do(func() {
		b.leave(func(r *receipts) {
			b.owner.bytes -= b.bytes
			r.bytes -= b.bytes
			b.tenant.bytes -= b.bytes
			b.bytes = 0
		})
	})
}

// leave applies change to the caller's entry and drops the caller's and the
// organization's entries once no request holds or awaits anything of them. An
// entry already dropped may have been replaced by a newer one, which stays.
func (b *bodyCharge) leave(change func(*receipts)) {
	b.owner.mu.Lock()
	defer b.owner.mu.Unlock()
	change(b.caller)
	if b.caller.waiting == 0 && b.caller.bytes == 0 && b.owner.callers[b.key] == b.caller {
		delete(b.owner.callers, b.key)
	}
	if b.tenant.waiting == 0 && b.tenant.bytes == 0 && b.owner.tenants[b.tenantKey] == b.tenant {
		delete(b.owner.tenants, b.tenantKey)
	}
}

// readBody reads body in blocks, charging each block before allocating it, so
// memory follows the bytes that arrived and the charge is what is kept. A
// declared length is read exactly, with no block spent to find its end.
func readBody(body io.Reader, declared int64, charge *bodyCharge) (*blockBody, error) {
	result := &blockBody{}
	for declared < 0 || result.size < declared {
		size := int64(bodyBlock)
		if declared >= 0 {
			size = min(size, declared-result.size)
		}
		if err := charge.take(size); err != nil {
			return nil, err
		}
		block := make([]byte, size)
		n, err := fill(body, block)
		if n > 0 {
			result.blocks = append(result.blocks, block[:n])
			result.size += int64(n)
		} else {
			charge.refund(size)
		}
		switch {
		case errors.Is(err, io.EOF) && (declared < 0 || result.size == declared):
			return result, nil
		case errors.Is(err, io.EOF):
			return nil, io.ErrUnexpectedEOF
		case err != nil:
			return nil, err
		}
	}
	return result, nil
}

// requestValueLimit bounds the JSON values a request body may hold. The MCP
// SDK decodes a tool call's arguments into maps and slices, and copies them to
// validate them: 4 MiB of tiny values held about 90 MiB before this limit
// refused such a body, where a 4 MiB string keeps about 8 MiB in _meta and
// about 20 MiB as a sandbox_exec command (measured). A tool call holds a few
// hundred values at most.
const requestValueLimit = 1 << 14

// bodyBytesPerValue is charged for each JSON value a body holds, beside its
// bytes: the SDK keeps a request's decoded _meta until the call ends, up to
// about 350 bytes per counted value for nested one-key objects (measured), so
// a small body of many values would otherwise hold far more than its charge.
// At 128 bytes, such a body holds at most about two and a half times its
// charge, less than the five copies a call keeps of a large argument, and a
// caller's share still holds one body of 4 MiB and 16,384 values.
const bodyBytesPerValue = 128

// values counts the JSON values the body holds, from above for valid JSON: one
// for the text, one per opening bracket and one per comma outside strings. It
// stops once the count passes limit. Invalid JSON is left to the decoder,
// which refuses it before it allocates.
func (b *blockBody) values(limit int) int {
	count, quoted, escaped := 1, false, false
	for _, block := range b.blocks {
		for _, c := range block {
			if quoted {
				switch {
				case escaped:
					escaped = false
				case c == '\\':
					escaped = true
				case c == '"':
					quoted = false
				}
				continue
			}
			switch c {
			case '"':
				quoted = true
			case '{', '[', ',':
				if count++; count > limit {
					return count
				}
			}
		}
	}
	return count
}

// fill reads until block is full or body fails; io.EOF is the body's end.
func fill(body io.Reader, block []byte) (int, error) {
	n := 0
	for n < len(block) {
		m, err := body.Read(block[n:])
		n += m
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

// blockBody hands a received body on; it drops each block once read, so a
// decoder's own copy does not keep the received one alive.
type blockBody struct {
	blocks [][]byte
	size   int64
}

func (b *blockBody) Read(p []byte) (int, error) {
	for len(b.blocks) > 0 && len(b.blocks[0]) == 0 {
		b.blocks[0] = nil
		b.blocks = b.blocks[1:]
	}
	if len(b.blocks) == 0 {
		return 0, io.EOF
	}
	n := copy(p, b.blocks[0])
	b.blocks[0] = b.blocks[0][n:]
	return n, nil
}

func (*blockBody) Close() error { return nil }
