// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
	// together share it; never longer than half the budget its earliest
	// member had left (gatherUntil).
	batchGatherQuiet = 5 * time.Millisecond
	batchGatherMax   = 50 * time.Millisecond
)

// batchQuery is what a batched read holds for: the query key (wait or
// wait_exact) and wire status (empty for an unheld read), and the socket
// endpoint of its sandboxes: one request never holds sandboxes of two.
type batchQuery struct{ endpoint, key, status string }

// batchResult is one round's answer for one member: the sandbox, or found
// false when the batch omitted it, or the request's error (or its own item's,
// when that item broke the contract). unknown: the answer omitted it while
// some endpoints went unread, so it is read again next round.
type batchResult struct {
	detail  sandboxObservation
	found   bool
	unknown bool
	err     error
	// plain: detail is a whole sandbox read (plainRead), not a batch item.
	plain bool
}

type batchMember struct {
	id       string
	query    func() batchQuery
	deadline time.Time
	// results holds the oldest result the wait has not taken; backlog, the
	// later ones, in order (next moves one up). No result is dropped unread:
	// a round answering the target must reach the wait even when the next
	// round answers before the wait looks.
	// The channel carries pointers: a result holds a whole sandbox
	// observation, and a value received in the wait's select would sit in
	// every wait goroutine's stack frame.
	results  chan *batchResult
	backlogM sync.Mutex
	backlog  []*batchResult
	slot     *batchSlot
	lastRead time.Time
	// decides reports whether a read showing a state ends the member's wait
	// (one of its targets or terminal states); nil: none is known.
	decides func(sandboxObservation) bool
	// noRide: the member never takes the answer of a request that was on the
	// wire before it joined (rides).
	noRide bool
	// once: the final check's one read. Any answer or failure of a round
	// takes the member out of its batch (under b.mu), so the batch's next
	// round never reads it again before its wait looks.
	once bool
	// keepOmitted: an answer that omits the sandbox decides nothing for the
	// member (a fenced wake, which reads the sandbox itself then), so it
	// stays in its batch: the batch's rounds, and the wait's retry pacing
	// while it is placed, go on as they were.
	keepOmitted bool
}

// slotID is one sandbox a batch reads: the spelling its requests carry and
// how many of its members wait on it.
type slotID struct {
	spelling string
	waits    int
}

type batchSlot struct {
	query   batchQuery
	members []*batchMember
	// ids holds the sandboxes it reads, by identity: a sandbox costs its id
	// bytes once, however many waits it has.
	ids      map[string]*slotID
	idBytes  int
	running  bool
	inFlight bool
	// cancel ends the read in flight; called once no member waits for it.
	cancel   context.CancelFunc
	interval time.Duration
	statuses map[string]string
	// joinedAt is when the latest member joined; createdAt when the slot was.
	joinedAt, createdAt time.Time
	// joined is signalled when a member joins while a read is on the wire: the
	// read is re-issued with it, no sooner than batchMinInterval after it
	// began. joinedDuringRound makes the next round due at batchMinInterval.
	joined            chan struct{}
	joinedDuringRound bool
	// wake ends the pause before the next round early: a member joined the
	// idle batch, and the round is due at batchMinInterval.
	wake chan struct{}
	// asked holds the sandboxes the request on the wire carries (by
	// identity), hold its hold, and wired when it went out (nil before): a
	// newcomer on one of them whose budget outlasts the hold rides that
	// request, with no re-issue (rides).
	asked map[string]bool
	hold  time.Duration
	wired atomic.Pointer[time.Time]
	// riders are the newcomers that rode the request on the wire (rides was
	// true when they joined): only they, besides the members it read, take
	// its answer. A newcomer that signalled a re-issue does not, even when
	// the answer arrives before the re-issue cancels the request.
	riders map[*batchMember]bool
}

// rides reports whether member can take the answer of the request slot has
// on the wire (under the reader's lock): it carries member's sandbox, has
// gone out, and its hold ends no later than member's budget. That answer may
// predate the member's own operation, so a member it could mislead never
// rides (noRide): one confirming held states (Restart, whose steps end where
// the sandbox began), and one with a terminal state a lagging read can show
// (an operation's own failure state, such as started for a pause, which is
// also the state before it).
func (slot *batchSlot) rides(member *batchMember) bool {
	if member.noRide {
		return false
	}
	wired := slot.wired.Load()
	if wired == nil || !slot.asked[sandboxIdentity(member.id)] {
		return false
	}
	return member.deadline.IsZero() || !member.deadline.Before(wired.Add(slot.hold))
}

// answeredMembers is who a round's outcome reaches (under the reader's lock):
// the members it read, and the newcomers that rode it.
func (slot *batchSlot) answeredMembers(members []*batchMember) []*batchMember {
	answered := members
	for _, member := range slot.members {
		if slot.riders[member] {
			answered = append(answered, member)
		}
	}
	return answered
}

type batchReader struct {
	client *Client
	mu     sync.Mutex
	slots  map[batchQuery][]*batchSlot
	paused time.Time
	// pauseHint is the retry hint behind paused: each other batch resumes up
	// to 10% of it later (the batch that got it, up to 20%, by its own
	// back-off lengthening), so a client's batches do not resume in step.
	pauseHint time.Duration
	random    func() float64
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
// is queued for the member, in order, until it takes it (deliver).
// ctx lends its values (not its cancellation) to the batch it starts.
func (b *batchReader) join(
	ctx context.Context, id string, query func() batchQuery, deadline time.Time,
	decides func(sandboxObservation) bool, noRide, once, keepOmitted bool,
) *batchMember {
	member := &batchMember{
		id: id, query: query, deadline: deadline, results: make(chan *batchResult, 1), decides: decides,
		noRide: noRide, once: once, keepOmitted: keepOmitted,
	}
	if err := idTooLong(id); err != nil {
		// No batch can carry it, and the API refuses the query string: the
		// wait fails, with no request sent.
		member.results <- &batchResult{err: err}
		return member
	}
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

// placed reports whether member is still read by a batch (an answer that
// decided it, or omitted its sandbox, takes it out: settle).
func (b *batchReader) placed(member *batchMember) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return member.slot != nil
}

func idCost(id string) int { return len(url.QueryEscape(id)) + 3 }

// otherKindPrefixes are the id prefixes of other resource kinds the API knows
// (followed by base58 of a UUID's 16 bytes): it refuses a read of one as a
// sandbox with 400.
var otherKindPrefixes = []struct{ prefix, kind string }{
	{"vol_", "volume"}, {"img_", "image"}, {"snap_", "snapshot"}, {"fn_", "function"},
}

// otherKind is the resource kind a well-formed id of another kind names
// ("volume" for vol_ plus base58 of a UUID, with or without a region tag), or
// "" for any other id.
func otherKind(id string) string {
	for _, known := range otherKindPrefixes {
		if body, ok := strings.CutPrefix(id, known.prefix); ok {
			head, region, separated := strings.Cut(body, "-")
			// A separator needs a region tag after it.
			if separated && region == "" {
				return ""
			}
			if base58UUID(head) != "" {
				return known.kind
			}
		}
	}
	return ""
}

// notASandboxID is the error of a well-formed id of another kind, as a read
// of it gives; nil for any other id.
func notASandboxID(id string) error {
	if kind := otherKind(id); kind != "" {
		message := fmt.Sprintf("%q is a %s id, not a sandbox id", id, kind)
		return newSDKError(CodeBadRequest, http.StatusBadRequest, message)
	}
	return nil
}

// idTooLong is the error of an id no request can carry (a subscribe frame or a
// batched read), as a read of it gives; nil for any other id.
func idTooLong(id string) error {
	if cost := idCost(id); cost > batchMaxIDBytes {
		return newSDKError(CodeBadRequest, http.StatusBadRequest, fmt.Sprintf(
			"sandbox id is too long to read: %d encoded bytes, at most %d", cost-3, batchMaxIDBytes-3))
	}
	return nil
}

// fits reports whether member fits slot: a sandbox the slot already reads
// costs nothing, another must fit its id and byte limits.
func (slot *batchSlot) fits(member *batchMember) bool {
	if slot.ids[sandboxIdentity(member.id)] != nil {
		return true
	}
	return len(slot.ids) < batchMaxIDs && slot.idBytes+idCost(member.id) <= batchMaxIDBytes
}

// add makes member one of slot's.
func (slot *batchSlot) add(member *batchMember) {
	slot.members = append(slot.members, member)
	identity := sandboxIdentity(member.id)
	entry := slot.ids[identity]
	if entry == nil {
		entry = &slotID{spelling: member.id}
		slot.ids[identity] = entry
		slot.idBytes += idCost(member.id)
	}
	entry.waits++
	member.slot = slot
}

func (b *batchReader) place(ctx context.Context, member *batchMember, query batchQuery) {
	var slot *batchSlot
	// A batch on the wire takes newcomers too: they join its next round,
	// which re-issues the read with them (round), so waits that register at
	// different times still share one request per query. A wait on a
	// sandbox a batch already reads joins that batch at no cost.
	identity := sandboxIdentity(member.id)
	for _, candidate := range b.slots[query] {
		if candidate.ids[identity] != nil {
			slot = candidate
			break
		}
	}
	for _, candidate := range b.slots[query] {
		if slot == nil && candidate.fits(member) {
			slot = candidate
		}
	}
	if slot == nil {
		slot = &batchSlot{
			query: query, interval: batchMinInterval, statuses: make(map[string]string), createdAt: time.Now(),
			joined: make(chan struct{}, 1), wake: make(chan struct{}, 1), ids: make(map[string]*slotID),
		}
		b.slots[query] = append(b.slots[query], slot)
	}
	slot.add(member)
	slot.joinedAt = time.Now()
	if slot.inFlight && slot.rides(member) {
		// The request on the wire already carries its sandbox and is answered
		// before its budget ends: its answer reaches this wait too, so it is
		// not re-issued.
		slot.riders[member] = true
	} else if slot.inFlight {
		slot.joinedDuringRound = true
		select {
		case slot.joined <- struct{}{}:
		default:
		}
	} else if slot.running {
		// An idle batch whose interval grew: the newcomer pulls the next round
		// in to the minimum interval after the last one began.
		slot.joinedDuringRound = true
		select {
		case slot.wake <- struct{}{}:
		default:
		}
	}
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
			identity := sandboxIdentity(member.id)
			if entry := slot.ids[identity]; entry != nil {
				if entry.waits--; entry.waits <= 0 {
					// The sandbox's last wait left: its bytes are free again.
					delete(slot.ids, identity)
					slot.idBytes -= idCost(entry.spelling)
				}
			}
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
			if !slot.fits(member) {
				continue
			}
			if !member.lastRead.IsZero() && now.Sub(member.lastRead) < batchMinInterval {
				continue
			}
			b.remove(member)
			slot.add(member)
		}
	}
}

// batchRounds is the schedule of one batch's rounds.
type batchRounds struct {
	started        time.Time
	backoff, pause time.Duration
	// notBefore is the retry hint counted from when its answer arrived: a
	// slow failure must not spend the hint before it arrives.
	notBefore time.Time
	// quietUntil: after an answer that arrived once the next round was
	// already due (a read held past its interval), that round's lengthening
	// is waited from the answer; it would otherwise be re-sent at once, and
	// clients refused together would renew their held reads in step.
	quietUntil time.Time
	spread     float64
	// reissue: a member joined the read on the wire, which was cancelled to be
	// re-issued at once with it.
	reissue bool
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
		gather := slot.gatherUntil(b.gatherQuiet, b.gatherMax)
		paused := b.paused
		if time.Now().Before(paused) {
			// Each batch resumes after the shared pause with its own spread.
			paused = paused.Add(time.Duration(batchJitter * b.random() * float64(b.pauseHint)))
		}
		interval := slot.interval
		if slot.joinedDuringRound {
			// A member that joined the last round is read at the minimum
			// interval.
			interval = batchMinInterval
		}
		if wait := time.Until(rounds.due(paused, interval, gather, slot.joinedDuringRound)); wait > 0 {
			b.mu.Unlock()
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
			case <-timer.C:
			case <-slot.wake:
			}
			timer.Stop()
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
func (r *batchRounds) due(paused time.Time, interval time.Duration, gather time.Time, joined bool) time.Time {
	if r.started.IsZero() {
		return latest(paused, gather)
	}
	if r.reissue {
		return paused
	}
	spread := func(d time.Duration) time.Time { return r.started.Add(time.Duration(float64(d) * r.spread)) }
	due := latest(paused, spread(interval), spread(r.pause), r.notBefore)
	if !joined {
		due = latest(due, r.quietUntil)
	}
	return due
}

// answered resets the retry state after an answer and, when it arrived once
// the next round was already due (a read held past its interval), waits that
// round's lengthening from now (quietUntil), so reads held together (a fleet
// refused together) are not renewed in step.
func (r *batchRounds) answered(interval time.Duration) {
	r.backoff, r.pause, r.notBefore, r.quietUntil = 0, 0, time.Time{}, time.Time{}
	now := time.Now()
	if !now.Before(r.started.Add(time.Duration(float64(interval) * r.spread))) {
		r.quietUntil = now.Add(time.Duration((r.spread - 1) * float64(interval)))
	}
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
	slot.joinedDuringRound = false
	select {
	case <-slot.joined:
	default:
	}
	query := slot.query
	readCtx, cancel := context.WithCancel(ctx)
	slot.cancel = cancel
	// The round starts when its request goes out (sent, set by the
	// transport's OnSend), not when it was scheduled, so the next round is
	// never sent less than the interval after it; scheduled now until then.
	var sent atomic.Pointer[time.Time]
	scheduled := time.Now()
	sent.Store(&scheduled)
	rounds.started, rounds.reissue = scheduled, false
	// This round's interval and retry pause are lengthened by up to 20% and
	// never shortened: the minimum interval stays a floor.
	rounds.spread = 1 + 2*batchJitter*b.random()
	ids := slot.spellings(members)
	slot.asked = make(map[string]bool, len(members))
	slot.riders = map[*batchMember]bool{}
	slot.hold = 0
	if query.key != "" {
		slot.hold = batchHold
	}
	for _, member := range members {
		slot.asked[sandboxIdentity(member.id)] = true
		if query.key != "" && !member.deadline.IsZero() {
			slot.hold = min(slot.hold, max(time.Millisecond, time.Until(member.deadline)))
		}
	}
	slot.wired.Store(nil)
	b.mu.Unlock()

	result, reissued, err := b.readJoinable(readCtx, cancel, slot, &sent, rounds.spread, query, members, ids)
	cancel()

	b.mu.Lock()
	rounds.started = *sent.Load()
	for _, member := range members {
		member.lastRead = rounds.started
	}
	slot.inFlight, slot.cancel = false, nil
	slot.wired.Store(nil)
	members = slot.answeredMembers(members)
	if len(slot.members) == 0 {
		// Every member left while the read was on the wire.
		slot.running = false
		b.mu.Unlock()
		return false
	}
	if err != nil && reissued && ctx.Err() == nil {
		rounds.reissue = true
		b.mu.Unlock()
		return true
	}
	if err != nil {
		b.failed(rounds, err)
		for _, member := range members {
			if member.once {
				b.remove(member)
			}
		}
		b.mu.Unlock()
		for _, member := range members {
			deliver(member, &batchResult{err: err})
		}
		return true
	}
	slot.answered(result, members)
	rounds.answered(slot.interval)
	b.settle(result, members)
	b.mu.Unlock()
	deliverAnswer(result, members)
	return true
}

// readJoinable is one batch-wait request for members; sent holds when it
// went out. A member that joins while it is on the wire cancels it once
// batchMinInterval, lengthened by the round's spread, has passed since it
// went out, so the caller re-issues it with the newcomer (reissued).
func (b *batchReader) readJoinable(
	ctx context.Context, cancel context.CancelFunc, slot *batchSlot, sent *atomic.Pointer[time.Time],
	spread float64, query batchQuery, members []*batchMember, ids []string,
) (result batchAnswer, reissued bool, err error) {
	var joined atomic.Bool
	done := make(chan struct{})
	// wire is closed when the request goes out (its credential resolved):
	// the minimum interval for a newcomer's re-issue runs from then, not from
	// when the round was scheduled.
	wire := make(chan struct{})
	var watcher sync.WaitGroup
	watcher.Go(func() {
		select {
		case <-done:
			return
		case <-slot.joined:
		}
		select {
		case <-done:
			return
		case <-wire:
		}
		mark := time.NewTimer(time.Until(sent.Load().Add(time.Duration(float64(batchMinInterval) * spread))))
		defer mark.Stop()
		select {
		case <-done:
		case <-mark.C:
			joined.Store(true)
			cancel()
		}
	})
	var once sync.Once
	result, err = b.read(ctx, query, members, ids, func() {
		now := time.Now()
		sent.Store(&now)
		slot.wired.Store(&now)
		once.Do(func() { close(wire) })
	})
	close(done)
	watcher.Wait()
	return result, joined.Load(), err
}

// deliverAnswer hands each member its part of a batch-wait answer.
func deliverAnswer(result batchAnswer, members []*batchMember) {
	for _, member := range members {
		identity := sandboxIdentity(member.id)
		if refusal, ok := result.refused[identity]; ok {
			// Its own item broke the contract: only this wait fails.
			deliver(member, &batchResult{err: refusal})
			continue
		}
		observation, ok := result.found[identity]
		if !ok && result.partial {
			// Some endpoints went unread: the id is unknown, read again next
			// round.
			deliver(member, &batchResult{unknown: true})
			continue
		}
		deliver(member, &batchResult{detail: observation, found: ok})
	}
}

// settle takes the members an answer decides out of their batch at once
// (under b.mu), before their waits look: a sandbox missing from a complete
// answer (unless that decides nothing for the member: keepOmitted), or one
// whose state is a target or terminal state of the member's
// wait. The batch's next round, due at once after a read held longer than
// the minimum interval, then carries only the members still waiting.
func (b *batchReader) settle(result batchAnswer, members []*batchMember) {
	for _, member := range members {
		if member.once {
			// The final check's one read is had, whatever it showed.
			b.remove(member)
			continue
		}
		identity := sandboxIdentity(member.id)
		if _, refused := result.refused[identity]; refused {
			continue
		}
		observation, ok := result.found[identity]
		switch {
		case !ok && (result.partial || member.keepOmitted):
			continue
		case !ok:
		case member.decides == nil || !member.decides(observation):
			continue
		}
		b.remove(member)
	}
}

// failed schedules the retry of a failed round (under b.mu): a transient
// failure backs off, at least by the server's hint, and a 429 or 503 with a
// hint holds every batch back until it has passed.
func (b *batchReader) failed(rounds *batchRounds, err error) {
	var detail *Error
	if !batchReadRetryable(err) || !errors.As(err, &detail) {
		return
	}
	limited := detail.StatusCode == http.StatusTooManyRequests || detail.StatusCode == http.StatusServiceUnavailable
	if limited && detail.RetryAfter > 0 {
		// One pause for every batch; each resumes with its own spread on top.
		b.paused = latest(b.paused, time.Now().Add(detail.RetryAfter))
		b.pauseHint = detail.RetryAfter
	}
	rounds.backoff, rounds.pause = readRetryDelay(rounds.backoff, err)
	if detail.RetryAfter > 0 {
		rounds.notBefore = time.Now().Add(detail.RetryAfter)
	}
}

// answered records what a round saw (under the reader's lock): the next round
// follows in batchMinInterval when a sandbox changed (or is gone), and the
// interval doubles up to batchMaxInterval while none did.
func (slot *batchSlot) answered(result batchAnswer, members []*batchMember) {
	changed := false
	for _, member := range members {
		identity := sandboxIdentity(member.id)
		if _, refused := result.refused[identity]; refused {
			continue
		}
		observation, ok := result.found[identity]
		if !ok && result.partial {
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
	// Keep only the statuses of the slot's members, as Python and TypeScript
	// do: a batch whose waits come and go must not grow without bound.
	live := make(map[string]bool, len(slot.members))
	for _, member := range slot.members {
		live[member.id] = true
	}
	for id := range slot.statuses {
		if !live[id] {
			delete(slot.statuses, id)
		}
	}
}

func deliver(member *batchMember, result *batchResult) {
	member.backlogM.Lock()
	defer member.backlogM.Unlock()
	if len(member.backlog) == 0 {
		select {
		case member.results <- result:
			return
		default:
		}
	}
	member.backlog = append(member.backlog, result)
}

// next moves the oldest backlogged result into results, once the wait has
// taken the one before it.
func (member *batchMember) next() {
	member.backlogM.Lock()
	defer member.backlogM.Unlock()
	if len(member.backlog) == 0 {
		return
	}
	select {
	case member.results <- member.backlog[0]:
		member.backlog[0] = nil
		member.backlog = member.backlog[1:]
	default:
	}
}

// batchAnswer is one batch-wait answer: the sandboxes it carries, by identity
// (sandboxIdentity: the API answers with the canonical spelling of an id);
// partial when an id it omits may still exist (the response left some
// endpoints unread, X-Daytona-Cells-Failed, or it carries an item no request
// named); and the items that broke the contract, by identity.
type batchAnswer struct {
	found   map[string]sandboxObservation
	partial bool
	refused map[string]error
}

// spellings is the ids a request for members carries (under b.mu): one
// spelling per sandbox, the slot's, whatever the number of its waits.
func (slot *batchSlot) spellings(members []*batchMember) []string {
	ids := make([]string, 0, len(slot.ids))
	seen := make(map[string]bool, len(slot.ids))
	for _, member := range members {
		identity := sandboxIdentity(member.id)
		if seen[identity] {
			continue
		}
		seen[identity] = true
		if entry := slot.ids[identity]; entry != nil {
			ids = append(ids, entry.spelling)
		} else {
			ids = append(ids, member.id)
		}
	}
	return ids
}

// read is one batch-wait request of ids (nil: each member's own id, once).
func (b *batchReader) read(
	ctx context.Context, query batchQuery, members []*batchMember, ids []string, onSend func(),
) (batchAnswer, error) {
	if ids == nil {
		seen := make(map[string]bool, len(members))
		for _, member := range members {
			if !seen[member.id] {
				seen[member.id] = true
				ids = append(ids, member.id)
			}
		}
	}
	hold := batchHold
	for _, member := range members {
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
	request := apiRequest{
		Path: "/sandboxes/batch-wait", Query: values, Result: &raw, Timeout: timeout, ResponseHeaders: &headers,
		OnSend: onSend,
	}
	err := b.client.api().do(ctx, request)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			// The request itself answered 404: the API (or a proxy in front of
			// it) serves no batched reads. That is a failed read of every
			// sandbox in the batch, never a missing sandbox.
			return batchAnswer{}, batchRouteMissing(err)
		}
		return batchAnswer{}, err
	}
	object, err := parseObject(raw, "sandbox batch")
	if err != nil {
		return batchAnswer{}, err
	}
	items, err := field[[]json.RawMessage](object, "sandboxes", true)
	if err != nil {
		return batchAnswer{}, err
	}
	answer := parseBatchItems(items, ids)
	answer.partial = answer.partial || headers.Get(batchCellsFailedHeader) != ""
	return answer, nil
}

// parseBatchItems maps a batch-wait answer's items to the requested ids.
func parseBatchItems(items []json.RawMessage, ids []string) batchAnswer {
	requested := make(map[string]bool, len(ids))
	// A requested id the SDK cannot decode may be a spelling of a sandbox the
	// API can: then any item no request named may be its answer.
	undecoded := false
	for _, id := range ids {
		requested[sandboxIdentity(id)] = true
		if _, ok := decodedIdentity(id); !ok {
			undecoded = true
		}
	}
	answer := batchAnswer{found: make(map[string]sandboxObservation, len(items)), refused: map[string]error{}}
	for _, item := range items {
		var named struct {
			ID *string `json:"id"`
		}
		if json.Unmarshal(item, &named) != nil || named.ID == nil || *named.ID == "" {
			// No wait can tell it answers it: it is skipped, and an id the
			// answer omits may be the one it was, so none is concluded missing
			// this round.
			answer.partial = true
			continue
		}
		identity := sandboxIdentity(*named.ID)
		if _, decodes := decodedIdentity(*named.ID); !requested[identity] && (undecoded || !decodes) {
			// An item no request named, in a spelling that names no sandbox
			// identity, or beside a requested id the SDK cannot decode: an id
			// the answer omits may be its other spelling, so none is
			// concluded missing this round, whether or not the item itself is
			// well formed. (When every requested id and the item decode, the
			// item is another sandbox and answers none of these waits.)
			answer.partial = true
		}
		observation, parseErr := parseSandbox(item)
		if parseErr != nil {
			answer.refused[identity] = parseErr
			continue
		}
		answer.found[identity] = observation
	}
	return answer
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

const base58Alphabet = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"

// base58UUID is the hex of the 16 bytes a base58 sandbox id body encodes, or
// "" when it encodes none.
func base58UUID(text string) string {
	if text == "" || len(text) > 22 {
		return ""
	}
	value := new(big.Int)
	base := big.NewInt(58)
	for _, char := range text {
		digit := strings.IndexRune(base58Alphabet, char)
		if digit < 0 {
			return ""
		}
		value.Mul(value, base).Add(value, big.NewInt(int64(digit)))
	}
	raw := append(make([]byte, len(text)-len(strings.TrimLeft(text, "1"))), value.Bytes()...)
	if len(raw) != 16 {
		return ""
	}
	return hex.EncodeToString(raw)
}

// sandboxIdentity is the sandbox a sandbox id names, whatever its spelling:
// the API accepts a UUID (32 hex digits, hyphenated, braced or after a
// lower-case "urn:uuid:"), and base58 of its 16 bytes with or without the
// sbx_ prefix and the region tag, and answers with its canonical spelling.
// Two ids of one sandbox have one identity; an id that decodes to none is its
// own.
func sandboxIdentity(id string) string {
	if decoded, ok := decodedIdentity(id); ok {
		return decoded
	}
	return id
}

// decodedIdentity is the identity id decodes to; false when it decodes to
// none (see sandboxIdentity).
func decodedIdentity(id string) (string, bool) {
	if parsed, ok := uuidHex(id); ok {
		return parsed, true
	}
	body := strings.TrimPrefix(id, "sbx_")
	if head, region, found := strings.Cut(body, "-"); found && region != "" {
		if decoded := base58UUID(head); decoded != "" {
			return decoded, true
		}
	}
	if decoded := base58UUID(body); decoded != "" {
		return decoded, true
	}
	return "", false
}

// uuidHex is the lower-case hex of a UUID in the spellings the API accepts:
// 32 hex digits, the hyphenated 36-character form, that form in braces, or
// that form after a lower-case "urn:uuid:"; hex digits in either case.
func uuidHex(id string) (string, bool) {
	text := id
	switch {
	case len(text) == 38 && text[0] == '{' && text[37] == '}':
		text = text[1:37]
	case len(text) == 45 && strings.HasPrefix(text, "urn:uuid:"):
		text = text[9:]
	}
	if len(text) == 36 {
		if text[8] != '-' || text[13] != '-' || text[18] != '-' || text[23] != '-' {
			return "", false
		}
		text = strings.ReplaceAll(text, "-", "")
	}
	if len(text) != 32 {
		return "", false
	}
	if _, err := hex.DecodeString(text); err != nil {
		return "", false
	}
	return strings.ToLower(text), true
}

// gatherUntil is when a new batch's first read goes out (entered with the
// reader's lock held): once no member has joined it for quiet, at most max
// after it was created, and never later than half the budget its earliest
// member had left then.
func (slot *batchSlot) gatherUntil(quiet, most time.Duration) time.Time {
	gather := slot.joinedAt.Add(quiet)
	if limit := slot.createdAt.Add(most); limit.Before(gather) {
		gather = limit
	}
	for _, member := range slot.members {
		if member.deadline.IsZero() {
			continue
		}
		if limit := slot.createdAt.Add(max(0, member.deadline.Sub(slot.createdAt)) / 2); limit.Before(gather) {
			gather = limit
		}
	}
	return gather
}

// batchRouteMissing is the error of a batch-wait request that answered 404:
// a 501 NOT_IMPLEMENTED of the SDK, whose cause is the 404 as text only, so
// it is no missing sandbox (it does not match ErrNotFound).
func batchRouteMissing(cause error) error {
	err := newSDKError(CodeNotImplemented, 501,
		"the API does not serve batched sandbox reads (GET /sandboxes/batch-wait answered 404)")
	err.Err = opaqueCause{text: cause.Error()}
	return err
}

// opaqueCause keeps a cause's text without unwrapping to it.
type opaqueCause struct{ text string }

func (c opaqueCause) Error() string { return c.text }
