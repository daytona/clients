// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"sync"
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
}

// Connection includes the retry policy of a failed ticket mint or upgrade.
// Socket is non-nil on success. Permanent disables this regional endpoint:
// its watches close without a terminal update, and new ones get no channel.
// MintRefused is a
// ticket mint the server refused for its rate or socket cap: no failed
// connect, the mint is tried again after RetryAfter (with jitter), and the
// watches are read in batches meanwhile.
type Connection struct {
	Socket      *websocket.Conn
	Permanent   bool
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
}

type listener[T any] struct {
	out     chan T
	stop    func() bool
	session *session[T]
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
	// sentAt holds when each unanswered subscribe of the id went out, oldest
	// first; the server answers each with one snapshot (or error), in order.
	// The server may fold queued snapshots of one id into one frame, so this
	// queue can run one entry behind: a confirmation then waits for the next
	// snapshot, and an older snapshot is never taken for a newer one.
	sentAt []time.Time
}

type session[T any] struct {
	hub        *Hub[T]
	region     string
	wake       chan struct{}
	entries    map[string]*entry[T]
	permanent  bool
	retired    bool
	running    bool
	retryAt    time.Time
	flushAt    time.Time
	idleAt     time.Time
	dialCancel context.CancelFunc
	failures   int
	refusals   int
	attempt    int
	mints      int
	frame      FrameStamp
	// reading is set while no socket can decide the session's watches (after
	// three failed connects, a refused mint, or permanently); changed is
	// closed and replaced whenever it flips.
	reading bool
	changes chan struct{}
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
	}
	w := &listener[T]{out: make(chan T, 1), session: s}
	activity := WatchLiveness{
		RegisteredAt: h.clock.Now(), Jitter: h.jitter,
		Frame: func() FrameStamp {
			h.mu.Lock()
			defer h.mu.Unlock()
			return w.session.frame
		},
		Resubscribe: func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			if current := w.session.entries[id]; current != nil && len(current.listeners) > 0 {
				current.fresh = true
				w.session.changed()
			}
		},
		Reading: func() (bool, <-chan struct{}) {
			h.mu.Lock()
			defer h.mu.Unlock()
			return w.session.reading, w.session.changes
		},
	}
	e.listeners[w] = struct{}{}
	s.idleAt = time.Time{}
	if e.cached != nil && !e.pending {
		held := *e.cached
		held.Held = true
		w.out <- h.config.Observe(held)
	}
	release := func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		w.session.release(id, w)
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
	close(s.changes)
	s.changes = make(chan struct{})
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

func (s *session[T]) release(id string, w *listener[T]) {
	e := s.entries[id]
	if e == nil {
		return
	}
	if _, exists := e.listeners[w]; !exists {
		return
	}
	delete(e.listeners, w)
	w.stop()
	close(w.out)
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

func (s *session[T]) active() bool {
	for _, e := range s.entries {
		if len(e.listeners) > 0 {
			return true
		}
	}
	return false
}

func (s *session[T]) releaseAll() {
	for id, e := range s.entries {
		for w := range e.listeners {
			s.release(id, w)
		}
	}
}
