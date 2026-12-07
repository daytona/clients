// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/require"
)

// steppingClock moves one second forward on every reading, so each frame's
// write begins at its own instant.
type steppingClock struct {
	clock
	mu  sync.Mutex
	now time.Time
}

func (c *steppingClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(time.Second)
	return c.now
}

func TestEachSubscribeFrameIsStampedWhenItsWriteBegan(t *testing.T) {
	// Given: a subscribe batch of 1,001 ids, which takes two frames.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() {
			if closeErr := conn.CloseNow(); closeErr != nil && !errors.Is(closeErr, net.ErrClosed) {
				t.Error(closeErr)
			}
		}()
		conn.SetReadLimit(maxClientFrame)
		for {
			if _, _, readErr := conn.Read(r.Context()); readErr != nil {
				return
			}
		}
	}))
	defer server.Close()
	//nolint:bodyclose // websocket.Dial owns and closes its HTTP response body.
	conn, _, err := websocket.Dial(t.Context(), server.URL, nil)
	require.NoError(t, err)
	defer func() {
		if closeErr := conn.CloseNow(); closeErr != nil && !errors.Is(closeErr, net.ErrClosed) {
			t.Error(closeErr)
		}
	}()
	f := newFixture(t, 0)
	base := time.Unix(1_000, 0)
	f.hub.clock = &steppingClock{clock: f.clock, now: base}
	ids := make([]subscription, maxFrameIDs+1)
	for index := range ids {
		ids[index] = subscription{ID: "sb" + string(rune('a'+index%26)) + time.Duration(index).String()}
	}
	loop := &socketLoop[Update]{session: &session[Update]{hub: f.hub}, conn: conn}
	// When
	stamps, err := loop.send(t.Context(), []batch{{kind: "subscribe", ids: ids}})
	// Then: the first frame's ids are stamped when its write began, the last
	// id (the second frame) when that frame's write began, later: a frame
	// written before a step registers never stamps as sent after it.
	require.NoError(t, err)
	require.Len(t, stamps, 1)
	require.Len(t, stamps[0], len(ids))
	require.Equal(t, base.Add(time.Second), stamps[0][0])
	require.Equal(t, base.Add(time.Second), stamps[0][maxFrameIDs-1])
	require.Equal(t, base.Add(2*time.Second), stamps[0][maxFrameIDs])
}
