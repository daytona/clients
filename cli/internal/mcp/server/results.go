// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package server

import (
	"slices"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
)

// ResultReleases owns results until their response is sent or abandoned.
// Its zero value is ready to use. Use one per stdio connection, or one per
// HTTP request and defer Close until ServeHTTP returns. Close also releases
// results registered by a cancelled handler that finishes after ServeHTTP.
type ResultReleases struct {
	mu      sync.Mutex
	pending map[jsonrpc.ID][]*pendingResult
	closed  bool
}

type pendingResult struct {
	release func()
}

// Hold transfers ownership of a result's release callback to the response.
// The returned function abandons this specific result, not a later reuse of
// its request ID. A transport may call it when it discards a cancelled reply.
func (r *ResultReleases) Hold(id jsonrpc.ID, release func()) func() {
	pending := &pendingResult{release: sync.OnceFunc(release)}
	r.mu.Lock()
	if r.closed || !id.IsValid() {
		r.mu.Unlock()
		pending.release()
		return pending.release
	}
	if r.pending == nil {
		r.pending = make(map[jsonrpc.ID][]*pendingResult)
	}
	r.pending[id] = append(r.pending[id], pending)
	r.mu.Unlock()
	return func() {
		r.mu.Lock()
		remaining := slices.DeleteFunc(r.pending[id], func(result *pendingResult) bool { return result == pending })
		if len(remaining) == 0 {
			delete(r.pending, id)
		} else {
			r.pending[id] = remaining
		}
		r.mu.Unlock()
		pending.release()
	}
}

// take transfers ownership to the writer before it starts writing. Closing
// the connection then cannot release an image still being written.
func (r *ResultReleases) take(id jsonrpc.ID) *pendingResult {
	r.mu.Lock()
	defer r.mu.Unlock()
	pending := r.pending[id]
	delete(r.pending, id)
	if len(pending) == 0 {
		return nil
	}
	// Response IDs cannot distinguish overlapping reused IDs. Keep each
	// surviving result held through the write, without chaining abandoners.
	return &pendingResult{release: func() {
		for _, result := range pending {
			result.release()
		}
	}}
}

// Close abandons outstanding responses. It is safe to call concurrently with
// Hold and with another Close, including before a tool handler has returned.
func (r *ResultReleases) Close() {
	r.mu.Lock()
	r.closed = true
	pending := r.pending
	r.pending = nil
	r.mu.Unlock()
	for _, results := range pending {
		for _, result := range results {
			result.release()
		}
	}
}
