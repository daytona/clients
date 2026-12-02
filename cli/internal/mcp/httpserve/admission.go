// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"context"
	"sync"
	"time"
)

// Of the process's 64 authentication and decoding slots, one credential may
// hold at most 8, so a credential whose requests send their bodies slowly
// cannot hold them all. Credentials are keyed by the bearer's SHA-256, which
// needs no lookup, and a caller address is not used because hosted clients
// share their platform's egress addresses.
const (
	admissionPerCredential = 8
	admissionWait          = 5 * time.Second
)

type credentialAdmission struct {
	mu    sync.Mutex
	slots map[[32]byte]*credentialSlots
}

// credentialSlots exists while a request of its credential holds or awaits a slot.
type credentialSlots struct {
	held  chan struct{}
	users int
}

// acquire waits up to admissionWait, within the request's context, for one of
// the credential's slots. A burst of one credential's requests queues briefly
// rather than failing, while other credentials are unaffected.
func (a *credentialAdmission) acquire(ctx context.Context, key [32]byte) (release func(), admitted bool) {
	a.mu.Lock()
	if a.slots == nil {
		a.slots = make(map[[32]byte]*credentialSlots)
	}
	slots := a.slots[key]
	if slots == nil {
		slots = &credentialSlots{held: make(chan struct{}, admissionPerCredential)}
		a.slots[key] = slots
	}
	slots.users++
	a.mu.Unlock()
	leave := func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if slots.users--; slots.users == 0 {
			delete(a.slots, key)
		}
	}
	timer := time.NewTimer(admissionWait)
	defer timer.Stop()
	select {
	case slots.held <- struct{}{}:
		return func() { <-slots.held; leave() }, true
	case <-timer.C:
	case <-ctx.Done():
	}
	leave()
	return nil, false
}
