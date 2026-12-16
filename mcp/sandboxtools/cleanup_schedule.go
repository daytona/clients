// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"
)

type cleanupFunc func(context.Context, DoOptions) error

var errCleanupPanic = errors.New("process cleanup panicked")

const (
	cleanupReasonKey  = "reason"
	cleanupSandboxKey = "sandbox_id"
)

type cleanupEntry struct {
	sandbox sandboxKey
	used    uint64
	last    *time.Time
	timer   *time.Timer
	cancel  context.CancelFunc
	opts    DoOptions
	cleanup cleanupFunc
}

type cleanupScheduler struct {
	mu       sync.Mutex
	entries  map[sandboxKey]*cleanupEntry
	capacity int
	sequence uint64
	closed   bool
	running  sync.WaitGroup
}

func newCleanupScheduler(capacity int) *cleanupScheduler {
	return &cleanupScheduler{entries: make(map[sandboxKey]*cleanupEntry), capacity: capacity}
}

// afterProcessCall is called only after the response is sent. A process handler
// attaches it to Result.release, preserving any existing image release.
func (s *State) afterProcessCall(ctx context.Context, env Env, cleanup cleanupFunc) {
	scheduler := s.cleanup
	scheduler.mu.Lock()
	defer scheduler.mu.Unlock()
	if scheduler.closed {
		return
	}
	scheduler.sequence++
	key := env.sandboxKey()
	entry, ok := scheduler.entries[key]
	if !ok {
		scheduler.evict()
		entry = &cleanupEntry{sandbox: key, opts: DoOptions{Quiet: env.Daemon.QuietReads()}}
		scheduler.entries[key] = entry
	}
	entry.used = scheduler.sequence
	entry.opts = DoOptions{Quiet: env.Daemon.QuietReads()}
	entry.cleanup = cleanup
	if entry.timer != nil {
		return
	}
	remaining := time.Duration(0)
	if entry.last != nil {
		remaining = time.Minute - s.now().Sub(*entry.last)
	}
	if entry.cancel != nil {
		if !env.Daemon.QuietReads() {
			return
		}
		remaining = max(remaining, time.Millisecond)
	}
	if remaining <= 0 {
		s.launchCleanup(ctx, entry)
		return
	}
	if env.Daemon.QuietReads() {
		entry.timer = time.AfterFunc(remaining, func() {
			scheduler.mu.Lock()
			defer scheduler.mu.Unlock()
			entry.timer = nil
			if !scheduler.closed && entry.opts.Quiet && scheduler.entries[key] == entry {
				s.launchCleanup(ctx, entry)
			}
		})
	}
}

// launchCleanup is called with the scheduler lock held; the task owns its
// five-second deadline and is joined by Close.
func (s *State) launchCleanup(ctx context.Context, entry *cleanupEntry) {
	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	now := s.now()
	entry.cancel, entry.last = cancel, &now
	opts, cleanup := entry.opts, entry.cleanup
	s.cleanup.running.Go(func() {
		defer cancel()
		if err := runCleanup(readCtx, opts, cleanup); err != nil && s.logger != nil {
			reason := "daemon_request"
			switch {
			case errors.Is(err, context.Canceled):
				reason = "cancelled"
			case errors.Is(err, context.DeadlineExceeded):
				reason = "deadline"
			case errors.Is(err, errCleanupPanic):
				reason = "panic"
			}
			// Guest error text can echo commands or file contents.
			s.logger.WarnContext(readCtx, "Process cleanup failed",
				slog.String(cleanupReasonKey, reason), slog.String(cleanupSandboxKey, entry.sandbox.id))
		}
		s.cleanup.mu.Lock()
		defer s.cleanup.mu.Unlock()
		entry.cancel = nil
	})
}

func runCleanup(ctx context.Context, opts DoOptions, cleanup cleanupFunc) (err error) {
	defer func() {
		if recover() != nil {
			err = errCleanupPanic
		}
	}()
	return cleanup(ctx, opts)
}

func (s *cleanupScheduler) evict() {
	if len(s.entries) < s.capacity {
		return
	}
	var key sandboxKey
	oldest := ^uint64(0)
	for candidate, entry := range s.entries {
		if entry.used < oldest {
			key, oldest = candidate, entry.used
		}
	}
	s.drop(key)
}

func (s *cleanupScheduler) forget(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key := range s.entries {
		if key.id == id {
			s.drop(key)
		}
	}
}

func (s *cleanupScheduler) drop(key sandboxKey) {
	entry := s.entries[key]
	if entry.timer != nil {
		entry.timer.Stop()
	}
	if entry.cancel != nil {
		entry.cancel()
	}
	delete(s.entries, key)
}

func (s *cleanupScheduler) close() {
	s.mu.Lock()
	s.closed = true
	for _, entry := range s.entries {
		if entry.timer != nil {
			entry.timer.Stop()
		}
		if entry.cancel != nil {
			entry.cancel()
		}
	}
	clear(s.entries)
	s.mu.Unlock()
	s.running.Wait()
}
