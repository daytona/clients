// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Batched reads (contract client_rules.fallback): the waits no events socket
// can decide are read together with GET /sandboxes/batch-wait, at most
// batchMaxIDs ids per request. Waits for one status share a request held for
// it; waits for several statuses share one the server answers at once. A batch
// is read again no sooner than batchMinInterval after its previous request
// began, growing to batchMaxInterval while none of its sandboxes changed. A 429
// or 503 with a retry hint holds every batch back until it has passed.
const (
	batchMaxIDs      = 200
	batchHold        = 30 * time.Second
	batchMinInterval = time.Second
	batchMaxInterval = 2 * time.Second
	// The API refuses a query string longer than batchMaxQueryBytes: the ids
	// of one request stay under batchMaxIDBytes encoded bytes, leaving room
	// for the other parameters.
	batchMaxQueryBytes = 12288
	batchMaxIDBytes    = 11000
	// A batch-wait response with this header left out the sandboxes of some
	// endpoints it could not read: an id it omits is unknown, not missing.
	batchCellsFailedHeader = "X-Daytona-Cells-Failed"
	batchJitter            = 0.1
	// A new batch's first read waits until no wait has joined it for
	// batchGatherQuiet, and at most batchGatherMax, so waits that register
	// together share it.
	batchGatherQuiet = 5 * time.Millisecond
	batchGatherMax   = 50 * time.Millisecond
)

// batchQuery is what a batched read holds for: the query key (wait or
// wait_exact) and wire status (empty for an unheld read), and the socket
// endpoint of its sandboxes: one request never holds sandboxes of two.
type batchQuery struct{ endpoint, key, status string }

// batchResult is one round's answer for one member: the sandbox, or found
// false when the batch omitted it, or the request's error.
type batchResult struct {
	detail  sandboxObservation
	found   bool
	err     error
	elapsed time.Duration
}

type batchMember struct {
	id       string
	query    func() batchQuery
	deadline time.Time
	results  chan batchResult
	slot     *batchSlot
	lastRead time.Time
}

type batchSlot struct {
	query    batchQuery
	members  []*batchMember
	idBytes  int
	running  bool
	inFlight bool
	// cancel ends the read in flight; called once no member waits for it.
	cancel   context.CancelFunc
	interval time.Duration
	statuses map[string]string
	// joinedAt is when the latest member joined; createdAt when the slot was.
	joinedAt, createdAt time.Time
}

type batchReader struct {
	client *Client
	mu     sync.Mutex
	slots  map[batchQuery][]*batchSlot
	paused time.Time
	random func() float64
	// gatherQuiet and gatherMax bound a new batch's first read (tests set
	// them to zero).
	gatherQuiet, gatherMax time.Duration
}

func (c *Client) batches() *batchReader {
	c.batchOnce.Do(func() {
		c.batchReader = &batchReader{
			client: c, slots: make(map[batchQuery][]*batchSlot), random: rand.Float64,
			gatherQuiet: batchGatherQuiet, gatherMax: batchGatherMax,
		}
	})
	return c.batchReader
}

// join reads id in every round of its batch until leave; each round's answer
// replaces any the member has not taken yet.
// ctx lends its values (not its cancellation) to the batch it starts.
func (b *batchReader) join(ctx context.Context, id string, query func() batchQuery, deadline time.Time) *batchMember {
	member := &batchMember{id: id, query: query, deadline: deadline, results: make(chan batchResult, 1)}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.place(ctx, member, query())
	return member
}

func (b *batchReader) leave(member *batchMember) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.remove(member)
}

func idCost(id string) int { return len(url.QueryEscape(id)) + 3 }

func (b *batchReader) place(ctx context.Context, member *batchMember, query batchQuery) {
	cost := idCost(member.id)
	var slot *batchSlot
	for _, candidate := range b.slots[query] {
		if !candidate.inFlight && len(candidate.members) < batchMaxIDs && candidate.idBytes+cost <= batchMaxIDBytes {
			slot = candidate
			break
		}
	}
	if slot == nil {
		slot = &batchSlot{
			query: query, interval: batchMinInterval, statuses: make(map[string]string), createdAt: time.Now(),
		}
		b.slots[query] = append(b.slots[query], slot)
	}
	slot.members = append(slot.members, member)
	slot.idBytes += cost
	slot.joinedAt = time.Now()
	member.slot = slot
	if !slot.running {
		b.start(ctx, slot)
	}
}

// start runs slot's rounds on a client worker; Close joins it.
func (b *batchReader) start(ctx context.Context, slot *batchSlot) {
	owner := b.client
	owner.workerMu.Lock()
	defer owner.workerMu.Unlock()
	if owner.ensureOpen() != nil {
		return
	}
	slot.running = true
	owner.workers.Add(1)
	go b.run(context.WithoutCancel(ctx), slot)
}

func (b *batchReader) remove(member *batchMember) {
	slot := member.slot
	member.slot = nil
	if slot == nil {
		return
	}
	for index, candidate := range slot.members {
		if candidate == member {
			slot.members = append(slot.members[:index], slot.members[index+1:]...)
			slot.idBytes -= idCost(member.id)
			break
		}
	}
	if len(slot.members) > 0 {
		return
	}
	if slot.cancel != nil {
		slot.cancel()
	}
	slots := b.slots[slot.query]
	for index, candidate := range slots {
		if candidate == slot {
			b.slots[slot.query] = append(slots[:index], slots[index+1:]...)
			break
		}
	}
	if len(b.slots[slot.query]) == 0 {
		delete(b.slots, slot.query)
	}
}

// absorb folds the members of idle batches of the same query into slot, up to
// its size, so batches that formed while others were on the wire merge again.
// A member read less than the minimum interval ago stays where it is.
func (b *batchReader) absorb(slot *batchSlot, now time.Time) {
	for _, sibling := range append([]*batchSlot(nil), b.slots[slot.query]...) {
		if sibling == slot || sibling.inFlight {
			continue
		}
		for _, member := range append([]*batchMember(nil), sibling.members...) {
			cost := idCost(member.id)
			if len(slot.members) >= batchMaxIDs || slot.idBytes+cost > batchMaxIDBytes {
				return
			}
			if !member.lastRead.IsZero() && now.Sub(member.lastRead) < batchMinInterval {
				continue
			}
			b.remove(member)
			slot.members = append(slot.members, member)
			slot.idBytes += cost
			member.slot = slot
		}
	}
}

// batchRounds is the schedule of one batch's rounds.
type batchRounds struct {
	started        time.Time
	backoff, pause time.Duration
	spread         float64
}

// run is one batch's rounds, until it has no member or the client closes.
func (b *batchReader) run(base context.Context, slot *batchSlot) {
	defer b.client.workers.Done()
	// The batch is the client's, not one caller's: Close ends it.
	ctx, cancel := context.WithCancel(base)
	defer cancel()
	//nolint:contextcheck // The batch outlives the callers that started it.
	stop := context.AfterFunc(b.client.ctx, cancel)
	defer stop()
	rounds := &batchRounds{spread: 1}
	for {
		b.mu.Lock()
		if len(slot.members) == 0 || ctx.Err() != nil {
			slot.running = false
			b.mu.Unlock()
			return
		}
		gather := slot.joinedAt.Add(b.gatherQuiet)
		if limit := slot.createdAt.Add(b.gatherMax); limit.Before(gather) {
			gather = limit
		}
		if wait := time.Until(rounds.due(b.paused, slot.interval, gather)); wait > 0 {
			b.mu.Unlock()
			sleepContext(ctx, wait)
			continue
		}
		members, ok := b.prepare(ctx, slot)
		if !ok {
			slot.running = false
			b.mu.Unlock()
			return
		}
		if len(members) == 0 {
			// Every member's budget is spent: its wait times out on its own.
			b.mu.Unlock()
			sleepContext(ctx, batchMinInterval)
			continue
		}
		if !b.round(ctx, slot, rounds, members) {
			return
		}
	}
}

// due is when the next round may start: its interval (with this round's
// jitter) and any retry pause after the previous round began, and never
// before the shared pause ends. The first round waits for the waits that
// register together (gather).
func (r *batchRounds) due(paused time.Time, interval time.Duration, gather time.Time) time.Time {
	if r.started.IsZero() {
		return latest(paused, gather)
	}
	return latest(paused, r.started.Add(time.Duration(float64(interval)*r.spread)), r.started.Add(r.pause))
}

// prepare readies a round under b.mu: members whose read query changed move to
// their batch, idle siblings are absorbed, and members with budget left are
// returned. False when no member is left.
func (b *batchReader) prepare(ctx context.Context, slot *batchSlot) ([]*batchMember, bool) {
	// A held read follows what each member last saw (wait_exact once a stop
	// was seen stopping).
	for _, member := range append([]*batchMember(nil), slot.members...) {
		if next := member.query(); next != slot.query {
			b.remove(member)
			b.place(ctx, member, next)
		}
	}
	if len(slot.members) == 0 {
		return nil, false
	}
	now := time.Now()
	b.absorb(slot, now)
	members := make([]*batchMember, 0, len(slot.members))
	for _, member := range slot.members {
		if member.deadline.IsZero() || now.Before(member.deadline) {
			members = append(members, member)
			member.lastRead = now
		}
	}
	return members, true
}

// round reads members (entered with b.mu held, which it releases) and delivers
// the answer. False when the batch ends.
func (b *batchReader) round(ctx context.Context, slot *batchSlot, rounds *batchRounds, members []*batchMember) bool {
	slot.inFlight = true
	query := slot.query
	readCtx, cancel := context.WithCancel(ctx)
	slot.cancel = cancel
	b.mu.Unlock()

	rounds.started = time.Now()
	rounds.spread = 1 + batchJitter*b.random()
	found, partial, elapsed, err := b.read(readCtx, query, members)
	cancel()

	b.mu.Lock()
	slot.inFlight, slot.cancel = false, nil
	if len(slot.members) == 0 {
		// Every member left while the read was on the wire.
		slot.running = false
		b.mu.Unlock()
		return false
	}
	if err != nil {
		b.failed(rounds, err)
		b.mu.Unlock()
		for _, member := range members {
			deliver(member, batchResult{err: err, elapsed: elapsed})
		}
		return true
	}
	rounds.backoff, rounds.pause = 0, 0
	slot.answered(found, partial, members)
	b.mu.Unlock()
	for _, member := range members {
		observation, ok := found[member.id]
		if !ok && partial {
			// Some endpoints went unread: the id is unknown, read again next
			// round.
			continue
		}
		deliver(member, batchResult{detail: observation, found: ok, elapsed: elapsed})
	}
	return true
}

// failed schedules the retry of a failed round (under b.mu): a transient
// failure backs off, at least by the server's hint, and a 429 or 503 with a
// hint holds every batch back until it has passed.
func (b *batchReader) failed(rounds *batchRounds, err error) {
	var detail *Error
	if !readRetryable(err) || !errors.As(err, &detail) {
		return
	}
	limited := detail.StatusCode == http.StatusTooManyRequests || detail.StatusCode == http.StatusServiceUnavailable
	if limited && detail.RetryAfter > 0 {
		// One pause for every batch, with jitter on top.
		hold := time.Duration(float64(detail.RetryAfter) * (1 + batchJitter*b.random()))
		b.paused = latest(b.paused, time.Now().Add(hold))
	}
	rounds.backoff, rounds.pause = readRetryDelay(rounds.backoff, err)
}

// answered records what a round saw (under the reader's lock): the next round
// follows in batchMinInterval when a sandbox changed (or is gone), and the
// interval doubles up to batchMaxInterval while none did.
func (slot *batchSlot) answered(found map[string]sandboxObservation, partial bool, members []*batchMember) {
	changed := false
	for _, member := range members {
		observation, ok := found[member.id]
		if !ok && partial {
			continue
		}
		if !ok {
			changed = true
		} else if slot.statuses[member.id] != observation.info.RawState {
			changed = true
			slot.statuses[member.id] = observation.info.RawState
		}
	}
	if changed {
		slot.interval = batchMinInterval
	} else {
		slot.interval = min(slot.interval*2, batchMaxInterval)
	}
}

func deliver(member *batchMember, result batchResult) {
	select {
	case <-member.results:
	default:
	}
	member.results <- result
}

// read is one batch-wait request: the sandboxes it answers, by id, and whether
// the response left some endpoints unread (X-Daytona-Cells-Failed), when an
// id it omits is unknown rather than missing.
func (b *batchReader) read(
	ctx context.Context, query batchQuery, members []*batchMember,
) (map[string]sandboxObservation, bool, time.Duration, error) {
	ids := make([]string, 0, len(members))
	seen := make(map[string]bool, len(members))
	hold := batchHold
	for _, member := range members {
		if !seen[member.id] {
			seen[member.id] = true
			ids = append(ids, member.id)
		}
		if !member.deadline.IsZero() {
			hold = min(hold, max(time.Millisecond, time.Until(member.deadline)))
		}
	}
	values := url.Values{"ids": {strings.Join(ids, ",")}}
	timeout := b.client.config.timeout
	if query.key != "" {
		values.Set(query.key, query.status)
		values.Set("timeout_ms", strconv.FormatInt(wireMilliseconds(hold), 10))
		timeout = hold + waitReadSlack
	}
	var raw JSONValue
	var headers http.Header
	started := time.Now()
	request := apiRequest{
		Path: "/sandboxes/batch-wait", Query: values, Result: &raw, Timeout: timeout, ResponseHeaders: &headers,
	}
	err := b.client.api().do(ctx, request)
	elapsed := time.Since(started)
	if err != nil {
		return nil, false, elapsed, err
	}
	object, err := parseObject(raw, "sandbox batch")
	if err != nil {
		return nil, false, elapsed, err
	}
	items, err := field[[]json.RawMessage](object, "sandboxes", true)
	if err != nil {
		return nil, false, elapsed, err
	}
	found := make(map[string]sandboxObservation, len(items))
	for _, item := range items {
		observation, parseErr := parseSandbox(item)
		if parseErr != nil {
			return nil, false, elapsed, parseErr
		}
		found[observation.info.ID] = observation
	}
	return found, headers.Get(batchCellsFailedHeader) != "", elapsed, nil
}

func latest(times ...time.Time) time.Time {
	var result time.Time
	for _, at := range times {
		if at.After(result) {
			result = at
		}
	}
	return result
}

// sleepContext sleeps for duration, or until ctx ends.
func sleepContext(ctx context.Context, duration time.Duration) {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}
