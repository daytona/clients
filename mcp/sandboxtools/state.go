// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// StateConfig controls bounded caches. Zero values use production defaults.
// Now permits deterministic cache tests; timers use the standard time package,
// which testing/synctest can control.
type StateConfig struct {
	CacheEntries int
	Now          func() time.Time
	Logger       *slog.Logger
}

// State holds process-wide, concurrency-safe caches and image-result slots.
// Construct it with NewState. It contains no current-sandbox selection.
type State struct {
	mu       sync.Mutex
	info     map[infoKey]*infoEntry
	sequence uint64
	capacity int
	now      func() time.Time
	logger   *slog.Logger
	images   chan struct{}
	cleanup  *cleanupScheduler
}

// NewState creates an independent state with a bounded metadata cache.
func NewState(cfg StateConfig) *State {
	capacity := cfg.CacheEntries
	if capacity <= 0 {
		capacity = 1024
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &State{
		info: make(map[infoKey]*infoEntry), capacity: capacity, now: now,
		logger: cfg.Logger, images: make(chan struct{}, 8), cleanup: newCleanupScheduler(capacity),
	}
}

// ForgetSandbox drops the cached metadata and the scheduled process cleanup
// of the sandbox with this resolved ID, under every route. A read or cleanup
// already running finishes without restoring its entry.
func (s *State) ForgetSandbox(id string) {
	s.mu.Lock()
	for key := range s.info {
		if key.sandbox.id == id {
			delete(s.info, key)
		}
	}
	s.mu.Unlock()
	s.cleanup.forget(id)
}

// Close cancels pending cleanup and waits for running cleanup to finish.
// Call it after serving requests has stopped.
func (s *State) Close() { s.cleanup.close() }

func (s *State) imageSlot(ctx context.Context) (func(), error) {
	busy := &localError{"SERVICE_UNAVAILABLE", "image results are busy; retry"}
	if ctx.Err() != nil {
		return nil, busy
	}
	select {
	case s.images <- struct{}{}:
		if ctx.Err() != nil {
			<-s.images
			return nil, busy
		}
		return func() { <-s.images }, nil
	case <-ctx.Done():
		return nil, busy
	}
}

type sandboxKey struct{ id, route string }

func (env Env) sandboxKey() sandboxKey { return sandboxKey{env.SandboxID, env.Route} }

type infoKey struct {
	sandbox sandboxKey
	os      OS
	quiet   bool
}

type sandboxInfo struct {
	directory string
	buildTime time.Time
	usable    bool
	err       error
}

type infoEntry struct {
	key     infoKey
	value   sandboxInfo
	expires time.Time
	ready   chan struct{}
	used    uint64
	waiters int
	cancel  context.CancelFunc
}

func (s *State) reserveInfo(key infoKey) (*infoEntry, bool, <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sequence++
	if entry, ok := s.info[key]; ok {
		entry.used = s.sequence
		if entry.ready != nil || s.now().Before(entry.expires) {
			if entry.ready != nil {
				entry.waiters++
			}
			return entry, false, entry.ready
		}
		delete(s.info, key)
	}
	entry := &infoEntry{key: key, ready: make(chan struct{}), used: s.sequence, waiters: 1}
	s.info[key] = entry
	s.trimInfo()
	return entry, true, entry.ready
}

func (s *State) finishInfo(entry *infoEntry, value sandboxInfo, ttl time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry.value, entry.expires = value, s.now().Add(ttl)
	close(entry.ready)
	entry.ready = nil
	entry.cancel = nil
	if ttl == 0 && s.info[entry.key] == entry {
		delete(s.info, entry.key)
	}
	s.trimInfo()
}

// In-flight reads must remain shareable. They are bounded by the server's call
// admission limit; completed entries are evicted as soon as they exceed ours.
func (s *State) trimInfo() {
	for len(s.info) > s.capacity {
		var oldest infoKey
		sequence := ^uint64(0)
		for candidate, entry := range s.info {
			if entry.ready == nil && entry.used < sequence {
				oldest, sequence = candidate, entry.used
			}
		}
		if sequence == ^uint64(0) {
			return
		}
		delete(s.info, oldest)
	}
}

func (s *State) releaseInfo(entry *infoEntry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry.waiters--
	if entry.waiters == 0 && entry.cancel != nil {
		entry.cancel()
		// A later caller starts its own read instead of joining this one.
		if s.info[entry.key] == entry {
			delete(s.info, entry.key)
		}
	}
}
