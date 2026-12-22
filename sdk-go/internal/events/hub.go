// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// Update is a state or terminal disappearance observed on the socket.
type Update struct {
	Status string
	Reason string
	At     time.Time
	// NotFound means a previously known sandbox is gone without a final state.
	// Status and Reason are empty; consumers must settle without an API read.
	NotFound bool
	// Held marks the state the hub already held when a listener registered,
	// replayed to it, rather than a frame received since.
	Held bool
	// Answered is when the subscribe a snapshot answers was sent; zero for an
	// event or a held state. A snapshot answering a subscribe sent after some
	// instant shows the state as of no earlier than that instant.
	Answered time.Time
	// Version is the frame's version.
	Version float64
	// Wake is what the frame says about a pending start, resume or restart.
	Wake Wake
}

// Connection includes the retry policy of a failed ticket mint or upgrade.
// Socket is non-nil on success. Permanent disables this regional endpoint
// (a mint 404: the API predates /events or the region tag is malformed;
// a 501 WORKLOAD_PLANE_ELSEWHERE): its watches close without a terminal
// update, new ones get no channel, and it is never connected again. Other
// endpoints keep their own state.
// MintRefused is a
// ticket mint the server refused for its rate or socket cap: no failed
// connect, the mint is tried again after RetryAfter (with jitter), and the
// watches are read in batches meanwhile.
type Connection struct {
	Socket    *websocket.Conn
	Permanent bool
	// MintRefused: the mint or the upgrade answered 429 (contract
	// mint_refused): not a failed connect.
	MintRefused bool
	RetryAfter  time.Duration
}

// Config binds a hub to its owner's transport and observation type.
// Connect must honor ctx. Observe must be pure and nonblocking.
// Zero ReconcileInterval uses one minute; zero IdleClose keeps sockets open.
type Config[T any] struct {
	Connect           func(context.Context, string) (Connection, error)
	Observe           func(Update) T
	ReconcileInterval time.Duration
	IdleClose         time.Duration
}

// Hub multiplexes concurrent watches onto regional sockets. Construct with New.
// A nil channel, or a closure without a terminal update, means no socket can
// decide the watch; while a watch's session reads (WatchLiveness.Reading),
// its owner reads the sandbox in batches.
type Hub[T any] struct {
	mu           sync.Mutex
	ctx          context.Context
	cancel       context.CancelFunc
	workers      sync.WaitGroup
	config       Config[T]
	clock        clock
	random       func() float64
	closed       bool
	regions      map[endpointKey]*session[T]
	destinations map[string]string
	known        map[string]*knownID
	oldest       *knownID
	newest       *knownID
	// runs numbers each run of an entry's listeners, hub-wide (entry.run).
	runs uint64
	// forwarding holds the listeners whose backlog a goroutine is moving
	// into their channel: Close abandons them, including a watch the hub
	// already ended (a NOT_FOUND) whose consumer neither reads nor releases.
	forwarding map[*listener[T]]struct{}
}

type listener[T any] struct {
	out  chan T
	stop func() bool
	// backlog holds the updates the consumer has not taken yet, beyond the
	// one in out, in order; forwarding is set while a goroutine moves them
	// into out (forward). closed is set when the watch ends: out closes once
	// the backlog is delivered. abandoned (done closed) drops the backlog:
	// the consumer released the watch, or the hub is closing.
	backlog    []T
	forwarding bool
	// delivered counts the updates handed to the consumer (into out or the
	// backlog): every one reaches out, in order, unless the watch is
	// abandoned (WatchLiveness.Delivered). Written under the hub lock, read
	// without it: a wait at its deadline needs no lock the socket loop holds.
	delivered atomic.Uint64
	closed    bool
	abandoned bool
	done      chan struct{}
	session   *session[T]
	// moves counts the times routing moved the listener to another session
	// (WatchLiveness.Moves).
	moves uint64
}

type entry[T any] struct {
	region    string
	listeners map[*listener[T]]struct{}
	version   float64
	pending   bool
	sent      bool
	fresh     bool
	cached    *Update
	heardAt   time.Time
	refusedAt time.Time
	// watchedSince is when the id's current run of listeners began: the
	// stale sweep re-subscribes an id watched longer than staleSlowAfter less
	// often.
	watchedSince time.Time
	// run numbers the id's current run of listeners: a subscribe frame built
	// for an earlier run, written after its last listener left and a new one
	// came, records no send time for the new run (markSentEach).
	run uint64
	// sentAt holds when each unanswered subscribe of the id went out on this
	// session's socket, oldest first (cleared when the socket closes or the id
	// moves). Per the contract's subscribe semantics, one socket sends an id's
	// snapshots in the order of its subscribes and may drop a queued snapshot
	// that a newer subscribe of the same id superseded. So each snapshot
	// answers a subscribe at least as recent as the oldest one outstanding, and
	// pairing it with the oldest (answered) is conservative: a snapshot is
	// never taken as fresher than it is; at worst a confirmation waits for the
	// next one. ("Arrival order is unspecified" in the contract is about
	// snapshots versus live events, which versions order.) Of the errors, only
	// a per-id NOT_FOUND, ordered with the snapshots, pops the oldest; a
	// per-id LIMIT, which travels apart from them with no order, drops the
	// newest instead (refused), so entries stay at or before the sends their
	// answers answer; a folded snapshot's extra old entry only delays a
	// confirmation (or costs a later final check one read).
	sentAt []time.Time
	// lastSent is when the id's latest subscribe went out on this socket.
	lastSent time.Time
	// sentSignal, while a watch waits for the id's next subscribe to go out,
	// is closed when it does (signalSent).
	sentSignal chan struct{}
	// limitedAt is when the id was last refused with LIMIT (per id, or the
	// whole socket); limitSignal, while a watch waits for that, is closed
	// when it happens (limit). Unlike refusedAt, a reconnect keeps it: it is
	// the watches' notification, not the socket's cooldown.
	limitedAt   time.Time
	limitSignal chan struct{}
}

// limit records a LIMIT refusal of the id and wakes the watches waiting for
// one (a final check waiting for its re-subscribe's answer).
func (e *entry[T]) limit(at time.Time) {
	e.limitedAt = at
	if e.limitSignal != nil {
		close(e.limitSignal)
		e.limitSignal = nil
	}
}

// signalSent wakes the watches waiting for the id's next subscribe.
func (e *entry[T]) signalSent() {
	if e.sentSignal != nil {
		close(e.sentSignal)
		e.sentSignal = nil
	}
}

type session[T any] struct {
	hub    *Hub[T]
	region string
	// learned: the session serves an endpoint learned from an API response
	// (its key is learned), not a region's own stream. A NOT_FOUND from it
	// is no answer: its region's ids ask the region's stream (retryRegion).
	learned   bool
	wake      chan struct{}
	entries   map[string]*entry[T]
	permanent bool
	retired   bool
	running   bool
	retryAt   time.Time
	flushAt   time.Time
	// lastFlushAt is when pending last ran a flush on the current connection
	// (zero on a new one): no flush runs sooner than flushDelay after it,
	// whatever asked for it (flushDue).
	lastFlushAt time.Time
	// refusedDue is no later than the earliest refusedAt of the session's
	// entries (zero when none is set): the refused ids' retries are looked
	// for only once it is due, so a pass of the socket loop does not visit
	// every entry (refuse; a cleared refusal may leave it early, which costs
	// one scan, never a missed retry).
	refusedDue time.Time
	// visits counts the entries the socket loop's scans have visited. It is
	// read only by TestABurstOfAnswersCostsNoScanOfEverySubscriptionPerFrame
	// (scan_cost_test.go), which proves a pass costs no scan of every
	// subscription by counting, not by timing; an increment under the lock
	// the scans already hold costs nothing measurable.
	visits     int
	idleAt     time.Time
	dialCancel context.CancelFunc
	failures   int
	refusals   int
	attempt    int
	mints      int
	// lastFrameAt is when the socket last heard a frame, or opened (it paces
	// the liveness ping).
	lastFrameAt time.Time
	// reading is set while no socket can decide the session's watches (after
	// three failed connects, a refused mint, or permanently); changed is
	// closed and replaced whenever it flips.
	reading bool
	changes chan struct{}
	// open is set while the session has an open connection (from the
	// upgrade until the socket loop ends); changes is closed and replaced
	// when it flips too.
	open bool
	// tokens is the subscribe budget left, as of tokensAt.
	tokens   float64
	tokensAt time.Time
}

// New creates a lazy hub; it opens no socket until the first Watch.
func New[T any](ctx context.Context, config Config[T]) *Hub[T] {
	//nolint:gosec // G118: this owned lifetime is canceled by Hub.Close, not by the constructor.
	owned, cancel := context.WithCancel(ctx)
	if config.ReconcileInterval == 0 {
		config.ReconcileInterval = time.Minute
	}
	config.ReconcileInterval = min(config.ReconcileInterval, maxTimer*10/11)
	config.IdleClose = min(config.IdleClose, maxTimer)
	return &Hub[T]{
		ctx: owned, cancel: cancel, config: config, clock: wallClock{}, random: rand.Float64,
		regions: make(map[endpointKey]*session[T]), known: make(map[string]*knownID),
		destinations: make(map[string]string),
	}
}

// WatchWithLiveness is Watch with per-watch frame activity for polling gates.
func (h *Hub[T]) WatchWithLiveness(ctx context.Context, id, region string) (<-chan T, func(), WatchLiveness) {
	encoded, err := json.Marshal(subscription{ID: id})
	if err != nil || len(encoded)+32 > maxClientFrame {
		return nil, func() {}, WatchLiveness{}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed || h.ctx.Err() != nil || ctx.Err() != nil {
		return nil, func() {}, WatchLiveness{}
	}
	key := endpointKey{value: region}
	if destination := h.destinations[region]; destination != "" {
		key = endpointKey{value: destination, learned: true}
	}
	s := h.session(key, region)
	if s.permanent {
		// No socket for this endpoint: the owner reads in batches.
		return nil, func() {}, WatchLiveness{}
	}
	e := s.entries[id]
	if e == nil {
		e = &entry[T]{region: region, listeners: make(map[*listener[T]]struct{}), version: -1}
		s.entries[id] = e
	}
	if len(e.listeners) == 0 {
		e.fresh, e.cached, e.version = true, nil, -1
		e.watchedSince = h.clock.Now()
		h.runs++
		e.run = h.runs
		if !e.refusedAt.IsZero() {
			// A refusal kept from before its last listener left: its retry
			// is looked for again (schedule skips an entry with no
			// listener and stops tracking it).
			s.refuse(e, e.refusedAt)
		}
	}
	w := &listener[T]{out: make(chan T, 1), done: make(chan struct{}), session: s}
	activity := h.liveness(w, id)
	activity.Pending = e.pending
	e.listeners[w] = struct{}{}
	s.idleAt = time.Time{}
	if e.cached != nil && !e.pending {
		held := *e.cached
		// A held replay answers no subscribe of this listener.
		held.Held, held.Answered = true, time.Time{}
		w.out <- h.config.Observe(held)
		w.delivered.Add(1)
	}
	release := func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		w.session.release(id, w, false)
		// A watch the hub already ended may still be delivering its backlog:
		// its consumer has left.
		if w.closed {
			w.abandon()
		}
	}
	// Account for cancellation callbacks as well as socket workers: Close must
	// join a callback that already started, not only unregister pending ones.
	h.workers.Add(1)
	stop := context.AfterFunc(ctx, func() {
		defer h.workers.Done()
		release()
	})
	w.stop = func() bool {
		if stop() {
			h.workers.Done()
			return true
		}
		return false
	}
	s.start()
	s.changed()
	return w.out, release, activity
}

// Close cancels connection work, closes watches and joins every socket worker.
// It is safe to call concurrently with Watch or another Close.
func (h *Hub[T]) Close() {
	h.mu.Lock()
	h.closed = true
	h.cancel()
	for _, s := range h.regions {
		s.releaseAll()
	}
	for w := range h.forwarding {
		w.abandon()
	}
	h.mu.Unlock()
	h.workers.Wait()
}

// setReading flips the session's reading mode and wakes every watch that
// follows it.
func (s *session[T]) setReading(reading bool) {
	if s.reading == reading {
		return
	}
	s.reading = reading
	s.signalChanges()
}

// signalChanges wakes every watch waiting on the session's Reading channel to
// look again (its mode changed, or a watch moved away from it).
func (s *session[T]) signalChanges() {
	close(s.changes)
	s.changes = make(chan struct{})
}

// refuse sets an entry's refusal retry time and keeps refusedDue no later
// than it.
func (s *session[T]) refuse(e *entry[T], at time.Time) {
	e.refusedAt = at
	if s.refusedDue.IsZero() || at.Before(s.refusedDue) {
		s.refusedDue = at
	}
}

// flushNow brings the next subscribe flush forward to now, for a subscribe
// that must go out sooner than the flush delay; flushDue still keeps it
// flushDelay after the last flush (and the subscribe budget still applies).
func (s *session[T]) flushNow() {
	if now := s.hub.clock.Now(); s.flushAt.IsZero() || s.flushAt.After(now) {
		s.flushAt = now
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// setOpen records whether the session has an open connection, and wakes the
// watches waiting on its changes channel to look again.
func (s *session[T]) setOpen(open bool) {
	if s.open == open {
		return
	}
	s.open = open
	s.signalChanges()
}

func (s *session[T]) changed() {
	if s.flushAt.IsZero() {
		s.flushAt = s.hub.clock.Now().Add(flushDelay)
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// release ends a watch. With drain, the updates its consumer has not taken
// yet are still delivered before out closes (the hub ended it: a NOT_FOUND,
// say); without, they are dropped (the consumer released it).
func (s *session[T]) release(id string, w *listener[T], drain bool) {
	e := s.entries[id]
	if e == nil {
		return
	}
	if _, exists := e.listeners[w]; !exists {
		return
	}
	delete(e.listeners, w)
	w.stop()
	w.finish(drain)
	if len(e.listeners) == 0 {
		e.cached = nil
		s.changed()
	}
	if !s.active() {
		if s.idleAt.IsZero() {
			s.idleAt = s.hub.clock.Now()
		}
		s.dialCancel()
	}
}

// active reports whether any entry has a watch. It stops at the first one, so
// it is cheap in steady state; while many departed entries wait for their
// paced unsubscribe it scans them, which is O(entries) until the flush.
func (s *session[T]) active() bool {
	for _, e := range s.entries {
		s.visits++
		if len(e.listeners) > 0 {
			return true
		}
	}
	return false
}

// releaseAll ends every watch of the session; their consumers still get what
// they have not taken yet, unless the hub is closing.
func (s *session[T]) releaseAll() {
	drain := s.hub.ctx.Err() == nil
	for id, e := range s.entries {
		for w := range e.listeners {
			s.release(id, w, drain)
		}
	}
}

// liveness is the activity a watch of id reports; it follows the listener's
// session when routing moves it.
func (h *Hub[T]) liveness(w *listener[T], id string) WatchLiveness {
	return WatchLiveness{
		Jitter: h.jitter,
		Resubscribe: func(within time.Duration) {
			h.mu.Lock()
			defer h.mu.Unlock()
			if current := w.session.entries[id]; current != nil && len(current.listeners) > 0 {
				current.fresh = true
				if within > 0 && within < flushDelay {
					w.session.flushNow()
				} else {
					w.session.changed()
				}
			}
		},
		Reading: func() (bool, <-chan struct{}) {
			h.mu.Lock()
			defer h.mu.Unlock()
			return w.session.reading, w.session.changes
		},
		Delivered: func() uint64 {
			return w.delivered.Load()
		},
		Open: func() bool {
			h.mu.Lock()
			defer h.mu.Unlock()
			return w.session.open
		},
		Moves: func() uint64 {
			h.mu.Lock()
			defer h.mu.Unlock()
			return w.moves
		},
		Limited: func() (time.Time, <-chan struct{}) {
			h.mu.Lock()
			defer h.mu.Unlock()
			current := w.session.entries[id]
			if current == nil {
				return time.Time{}, nil
			}
			if current.limitSignal == nil {
				current.limitSignal = make(chan struct{})
			}
			return current.limitedAt, current.limitSignal
		},
		SentAt: func() (time.Time, <-chan struct{}) {
			h.mu.Lock()
			defer h.mu.Unlock()
			current := w.session.entries[id]
			if current == nil {
				closed := make(chan struct{})
				close(closed)
				return time.Time{}, closed
			}
			if current.sentSignal == nil {
				current.sentSignal = make(chan struct{})
			}
			return current.lastSent, current.sentSignal
		},
	}
}
