// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/require"
)

func TestStaleSweepResubscribesOnlySilentIDsWhenSocketIsBusy(t *testing.T) {
	// Given
	f := newFixture(t, 0)
	start := f.clock.Now()
	first, release := f.hub.Watch(t.Context(), "silent", "a")
	defer release()
	p := receive(t, f.accepted)
	nextFrame(t, p, "subscribe")
	_, other := f.hub.Watch(t.Context(), "busy", "a")
	defer other()
	f.clock.advance(flushDelay)
	nextFrame(t, p, "subscribe")
	send(t, p, `{"type":"snapshot","id":"silent","status":"pending","version":1}`)
	receive(t, first)

	// When: busy hears an event half a second before the sweep at 2 s, when
	// both watches are about 2 s old (a 1 s stale threshold); the sweep at 1 s
	// found both fresh.
	f.clock.advance(950 * time.Millisecond)
	awaitTimer(t, f.clock, start.Add(2*sweepInterval))
	f.clock.advance(500 * time.Millisecond)
	send(t, p, `{"type":"event","id":"busy","status":"running","version":4}`)
	send(t, p, `{"type":"ping"}`)
	nextFrame(t, p, "pong")
	f.clock.advance(500 * time.Millisecond)

	// Then
	require.Equal(t, []subscription{{ID: "silent", Known: true}}, subscriptions(t, nextFrame(t, p, "subscribe")))
}

func TestSweepLimitsWorkWhenMoreThan1500IDsAreSilent(t *testing.T) {
	// Given
	f := newFixture(t, 0)
	connect := f.hub.config.Connect
	gate := make(chan struct{})
	f.hub.config.Connect = func(ctx context.Context, region string) (Connection, error) {
		select {
		case <-ctx.Done():
			return Connection{}, ctx.Err()
		case <-gate:
			return connect(ctx, region)
		}
	}
	for i := range 1601 {
		f.hub.Watch(t.Context(), fmt.Sprintf("sbx-%04d", i), "a")
	}
	close(gate)
	p := receive(t, f.accepted)
	require.Len(t, nextFrame(t, p, "subscribe").IDs, 1000)
	require.Len(t, nextFrame(t, p, "subscribe").IDs, 601)

	// When
	f.clock.advance(3 * time.Second)

	// Then
	require.Len(t, nextFrame(t, p, "subscribe").IDs, 1000)
	require.Len(t, nextFrame(t, p, "subscribe").IDs, 500)
	f.clock.advance(time.Second)
	require.Len(t, nextFrame(t, p, "subscribe").IDs, 101)
}

func TestLimitRetriesRefusedIDWhenRetryTimerExpires(t *testing.T) {
	for _, id := range []string{`"sbx"`, `null`} {
		t.Run(id, func(t *testing.T) {
			// Given
			f := newFixture(t, 0)
			_, release := f.hub.Watch(t.Context(), "sbx", "a")
			defer release()
			p := receive(t, f.accepted)
			nextFrame(t, p, "subscribe")
			send(t, p, `{"type":"error","id":`+id+`,"code":"LIMIT"}`)
			send(t, p, `{"type":"ping"}`)
			nextFrame(t, p, "pong")

			// When
			f.clock.advance(refusedDelay)

			// Then
			require.Equal(t, []subscription{{ID: "sbx"}}, subscriptions(t, nextFrame(t, p, "subscribe")))
		})
	}
}

func TestReconnectResnapshotsKnownIDsWhenSocketCloses(t *testing.T) {
	// Given
	f := newFixture(t, 0)
	ch, release := f.hub.Watch(t.Context(), "sbx", "a")
	defer release()
	p := receive(t, f.accepted)
	nextFrame(t, p, "subscribe")
	send(t, p, `{"type":"snapshot","id":"sbx","status":"running","version":5}`)
	receive(t, ch)

	// When
	require.NoError(t, p.conn.Close(websocket.StatusGoingAway, "restart"))
	awaitTimer(t, f.clock, f.clock.Now().Add(125*time.Millisecond))
	f.clock.advance(125 * time.Millisecond)
	reconnected := receive(t, f.accepted)

	// Then
	require.Equal(t, []subscription{{ID: "sbx", Known: true}},
		subscriptions(t, nextFrame(t, reconnected, "subscribe")))
	send(t, reconnected, `{"type":"event","id":"sbx","status":"running","version":5}`)
	send(t, reconnected, `{"type":"snapshot","id":"sbx","status":"stopped","version":6}`)
	require.Equal(t, "stopped", receive(t, ch).Status)
}

func TestRetryAfterBoundsReconnectWhenMintIsRateLimited(t *testing.T) {
	// Given
	f := newFixture(t, 0)
	connect := f.hub.config.Connect
	calls := make(chan struct{}, 4)
	count := 0
	f.hub.config.Connect = func(ctx context.Context, region string) (Connection, error) {
		count++
		calls <- struct{}{}
		if count == 1 {
			return Connection{RetryAfter: 12 * time.Second}, errors.New("HTTP 429")
		}
		return connect(ctx, region)
	}
	_, release := f.hub.Watch(t.Context(), "sbx", "a")
	defer release()
	receive(t, calls)
	awaitTimer(t, f.clock, f.clock.Now().Add(12*time.Second))

	// When
	f.clock.advance(11 * time.Second)

	// Then
	select {
	case <-calls:
		t.Fatal("retried before Retry-After")
	default:
	}
	f.clock.advance(time.Second)
	receive(t, calls)
	p := receive(t, f.accepted)
	nextFrame(t, p, "subscribe")
}

func TestReconcileIncludesRecentlyHeardIDsWhenIntervalExpires(t *testing.T) {
	// Given
	f := newFixture(t, 0)
	f.hub.config.ReconcileInterval = 2 * time.Second
	reconcileAt := f.clock.Now().Add(2 * time.Second)
	sweepAt := f.clock.Now().Add(sweepInterval)
	ch, release := f.hub.Watch(t.Context(), "sbx", "a")
	defer release()
	p := receive(t, f.accepted)
	nextFrame(t, p, "subscribe")
	f.clock.advance(900 * time.Millisecond)
	// The event arrives just before the first sweep, so that sweep finds the
	// id fresh. Wait for the socket timer's re-arm after the event, then for
	// the sweep's re-arm for the reconcile instant, so the clock never moves
	// while the socket loop is between computing a delay and arming its timer.
	send(t, p, `{"type":"event","id":"sbx","status":"running","version":1}`)
	receive(t, ch)
	awaitTimer(t, f.clock, sweepAt)
	f.clock.advance(100 * time.Millisecond)
	awaitTimer(t, f.clock, reconcileAt)

	// When
	f.clock.advance(time.Second)

	// Then
	require.Equal(t, []subscription{{ID: "sbx", Known: true}}, subscriptions(t, nextFrame(t, p, "subscribe")))
}

func awaitTimer(t *testing.T, c *manualClock, at time.Time) {
	t.Helper()
	for {
		if receive(t, c.armed).Equal(at) {
			return
		}
	}
}

func TestSubscribeBudgetDefersTheFlushUntilAFrameOfTokensHasAccrued(t *testing.T) {
	// Given: an empty bucket and 2,500 ids to subscribe.
	f := newFixture(t, 0)
	now := f.clock.Now()
	s := &session[Update]{hub: f.hub, entries: make(map[string]*entry[Update]), tokens: 0, tokensAt: now, flushAt: now}
	for i := range 2500 {
		s.entries[fmt.Sprintf("sbx-%04d", i)] = &entry[Update]{
			listeners: map[*listener[Update]]struct{}{{}: {}}, fresh: true,
		}
	}

	// When
	batches := s.pending(now)

	// Then: nothing goes out, and the next flush waits for a full frame's
	// worth of tokens (1,000 at 8,000/s), not for the first one.
	require.Empty(t, batches[1].ids)
	require.Equal(t, now.Add(125*time.Millisecond), s.flushAt)
	require.Empty(t, s.pending(now.Add(124*time.Millisecond)))
	require.Len(t, s.pending(now.Add(125 * time.Millisecond))[1].ids, 1000)
	// The last 500 wait for their own 500 tokens.
	at := now.Add(125 * time.Millisecond)
	require.Equal(t, at.Add(125*time.Millisecond), s.flushAt)
	require.Len(t, s.pending(at.Add(125 * time.Millisecond))[1].ids, 1000)
	at = at.Add(125 * time.Millisecond)
	require.Equal(t, at.Add(62500*time.Microsecond), s.flushAt)
	require.Len(t, s.pending(at.Add(62500 * time.Microsecond))[1].ids, 500)
}

func TestADeferredFlushIsNeverDueAtTheInstantItWasSet(t *testing.T) {
	// Given: a bucket a hair short of one token, and one id to subscribe.
	f := newFixture(t, 0)
	now := f.clock.Now()
	s := &session[Update]{
		hub: f.hub, entries: make(map[string]*entry[Update]),
		tokens: 1 - 1e-12, tokensAt: now, flushAt: now,
	}
	s.entries["sbx"] = &entry[Update]{listeners: map[*listener[Update]]struct{}{{}: {}}, fresh: true}

	// When: each flush runs when the one before it set it to.
	flushes := 0
	for at := now; ; at = s.flushDue() {
		flushes++
		batches := s.pending(at)
		if len(batches[1].ids) == 1 {
			break
		}
		// Then: a deferred flush is set later than the flush that deferred
		// it (time accrues tokens), so the id goes out after a few flushes.
		require.True(t, s.flushAt.After(at), "flush %d set the next one at its own instant", flushes)
		require.True(t, s.flushDue().After(at))
		require.Less(t, flushes, 5)
	}
}

func TestStaleSweepResubscribesLongWatchedIDsLessOften(t *testing.T) {
	// Given: one id watched for a minute already, one just now; both silent.
	f := newFixture(t, 0)
	now := f.clock.Now()
	s := &session[Update]{hub: f.hub, entries: make(map[string]*entry[Update])}
	for id, since := range map[string]time.Time{"old": now.Add(-time.Minute), "new": now} {
		s.entries[id] = &entry[Update]{
			listeners: map[*listener[Update]]struct{}{{}: {}}, heardAt: now.Add(-4 * time.Second), watchedSince: since,
		}
	}

	// When
	s.sweep(now)

	// Then: only the recent one is re-subscribed after 3 s of silence.
	require.False(t, s.entries["old"].fresh)
	require.True(t, s.entries["new"].fresh)
	s.entries["old"].heardAt = now.Add(-staleSlow)
	s.sweep(now)
	require.True(t, s.entries["old"].fresh)
}

func TestRefusedMintsBackOffWithTheJitteredRetryHintAsTheFloor(t *testing.T) {
	// Given: back-off without jitter (the window itself), and mints that keep
	// answering 429 with a 1 s hint.
	f := newFixture(t, 0)
	f.hub.random = func() float64 { return 1 }
	calls := make(chan struct{}, 8)
	f.hub.config.Connect = func(context.Context, string) (Connection, error) {
		calls <- struct{}{}
		return Connection{RetryAfter: time.Second, MintRefused: true}, errors.New("HTTP 429")
	}
	_, release := f.hub.Watch(t.Context(), "sbx", "a")
	defer release()
	receive(t, calls)

	// Then: max(hint lengthened by up to 20%, back-off), not their sum: with
	// the largest draw, 1.2 s, 1.2 s, 1.2 s, 2 s.
	hinted := 1200 * time.Millisecond
	for _, gap := range []time.Duration{hinted, hinted, hinted, 2 * time.Second} {
		awaitTimer(t, f.clock, f.clock.Now().Add(gap))
		f.clock.advance(gap)
		receive(t, calls)
	}
}

func TestEachNewSocketStartsWithTheFullSubscribeBurst(t *testing.T) {
	// Given: a socket whose subscribe budget an earlier burst spent.
	f := newFixture(t, 0)
	_, release := f.hub.Watch(t.Context(), "sbx", "a")
	defer release()
	p := receive(t, f.accepted)
	nextFrame(t, p, "subscribe")
	f.hub.mu.Lock()
	s := f.hub.regions[endpointKey{value: "a"}]
	s.tokens = -5000
	f.hub.mu.Unlock()

	// When the socket is replaced
	require.NoError(t, p.conn.Close(websocket.StatusGoingAway, "restart"))
	awaitTimer(t, f.clock, f.clock.Now().Add(125*time.Millisecond))
	f.clock.advance(125 * time.Millisecond)
	reconnected := receive(t, f.accepted)

	// Then it resubscribes at once, from a full burst.
	nextFrame(t, reconnected, "subscribe")
	f.hub.mu.Lock()
	defer f.hub.mu.Unlock()
	// The full burst less the one id the resubscribe spent.
	require.InDelta(t, float64(subscribeBurst-1), s.tokens, 0)
}

func TestReconnectWaitsOutTheWholeRetryHint(t *testing.T) {
	// Given: a failed connect whose hint is longer than the backoff cap.
	f := newFixture(t, 0)
	connect := f.hub.config.Connect
	calls := make(chan struct{}, 4)
	count := 0
	f.hub.config.Connect = func(ctx context.Context, region string) (Connection, error) {
		count++
		calls <- struct{}{}
		if count == 1 {
			return Connection{RetryAfter: 2 * backoffCap}, errors.New("HTTP 503")
		}
		return connect(ctx, region)
	}
	_, release := f.hub.Watch(t.Context(), "sbx", "a")
	defer release()
	receive(t, calls)

	// Then: nothing before the whole hint.
	awaitTimer(t, f.clock, f.clock.Now().Add(2*backoffCap))
	f.clock.advance(backoffCap)
	select {
	case <-calls:
		t.Fatal("reconnected before the retry hint")
	default:
	}
	f.clock.advance(backoffCap)
	receive(t, calls)
}

func TestWatchesReadInBatchesUntilANewSocketSendsItsFirstFrame(t *testing.T) {
	// Given: a refused mint put the session into reading.
	f := newFixture(t, 0)
	f.hub.random = func() float64 { return 0 }
	connect := f.hub.config.Connect
	count := 0
	f.hub.config.Connect = func(ctx context.Context, region string) (Connection, error) {
		count++
		if count == 1 {
			// The next mint is more than a second away: the watch reads.
			return Connection{RetryAfter: 2 * time.Second, MintRefused: true}, errors.New("HTTP 429")
		}
		return connect(ctx, region)
	}
	_, release, activity := f.hub.WatchWithLiveness(t.Context(), "sbx", "a")
	defer release()
	awaitTimer(t, f.clock, f.clock.Now().Add(2*time.Second))
	reading, _ := activity.Reading()
	require.True(t, reading)

	// When the next socket opens and subscribes, but sends nothing yet
	f.clock.advance(2 * time.Second)
	p := receive(t, f.accepted)
	nextFrame(t, p, "subscribe")

	// Then the watch still reads; its first frame ends that.
	reading, changed := activity.Reading()
	require.True(t, reading)
	send(t, p, `{"type":"snapshot","id":"sbx","status":"running","version":1}`)
	expectClosed(t, changed)
	reading, _ = activity.Reading()
	require.False(t, reading)
}

func TestNewWatchesReadInBatchesAfterRepeatedCredentialRefusals(t *testing.T) {
	// Given: three 4401s in a row send the session into its fallback window.
	f := newFixture(t, 0)
	ch, release := f.hub.Watch(t.Context(), "sbx", "a")
	defer release()
	for i := range 3 {
		p := receive(t, f.accepted)
		nextFrame(t, p, "subscribe")
		require.NoError(t, p.conn.Close(4401, "credential refused"))
		if i < 2 {
			delay := 125 * time.Millisecond * time.Duration(1<<i)
			awaitTimer(t, f.clock, f.clock.Now().Add(delay))
			f.clock.advance(delay)
		}
	}
	expectClosed(t, ch)

	// When a wait registers during that window
	_, other, activity := f.hub.WatchWithLiveness(t.Context(), "other", "a")
	defer other()

	// Then it reads in batches: no socket decides it before the window ends.
	reading, _ := activity.Reading()
	require.True(t, reading)
}

func TestAHeldReplayCarriesNoAnsweredTime(t *testing.T) {
	// Given: the hub holds a snapshot that answered a subscribe.
	f := newFixture(t, 0)
	first, release := f.hub.Watch(t.Context(), "sbx", "a")
	defer release()
	p := receive(t, f.accepted)
	nextFrame(t, p, "subscribe")
	send(t, p, `{"type":"snapshot","id":"sbx","status":"running","version":1}`)
	require.False(t, receive(t, first).Answered.IsZero())

	// When a second watch registers
	second, other := f.hub.Watch(t.Context(), "sbx", "a")
	defer other()

	// Then its held replay answers none of its subscribes.
	held := receive(t, second)
	require.True(t, held.Held)
	require.True(t, held.Answered.IsZero())
}

func TestAWatchKnowsASnapshotWasOnItsWay(t *testing.T) {
	f := newFixture(t, 0)
	first, release, activity := f.hub.WatchWithLiveness(t.Context(), "sbx", "a")
	defer release()
	pending := func() bool {
		_, other, live := f.hub.WatchWithLiveness(t.Context(), "sbx", "a")
		defer other()
		return live.Pending
	}
	// Given the first subscribe is out, unanswered: a new watch knows its
	// snapshot is on its way.
	p := receive(t, f.accepted)
	nextFrame(t, p, "subscribe")
	require.True(t, pending())

	// When it is answered, nothing is on its way any more.
	send(t, p, `{"type":"snapshot","id":"sbx","status":"running","version":1}`)
	receive(t, first)
	require.False(t, pending())

	// Then a re-subscribe of the id puts one on its way again.
	activity.Resubscribe(0)
	f.clock.advance(flushDelay)
	nextFrame(t, p, "subscribe")
	require.True(t, pending())
}

func TestStaleThresholdScalesWithTheWatchsAge(t *testing.T) {
	now := time.Unix(1_000, 0)
	for _, test := range []struct {
		age, want time.Duration
	}{
		{0, staleAfterMin},
		{time.Second, staleAfterMin},
		{4 * time.Second, 2 * time.Second},
		{10 * time.Second, staleAfter},
		{staleSlowAfter - time.Second, staleAfter},
		{staleSlowAfter, staleSlow},
		{10 * time.Minute, staleSlow},
	} {
		require.Equal(t, test.want, staleThreshold(now, now.Add(-test.age)), test.age)
	}
	require.Equal(t, staleAfter, staleThreshold(now, time.Time{}))
}

func TestRefusedSubscribesLeaveNoStaleSendTimes(t *testing.T) {
	// Given: a watch whose first subscribe was answered, then a re-subscribe
	// refused with a per-id LIMIT, and the hub's own retries of the refused
	// id refused twice more. Each step sends exactly one subscribe: the
	// first re-subscribe goes out before the stale sweep is due, and each
	// retry goes out on its own when the refusal's delay has passed (the
	// sweep skips a refused id, and the test asks for nothing else).
	f := newFixture(t, 0)
	ch, release, live := f.hub.WatchWithLiveness(t.Context(), "sbx", "a")
	defer release()
	p := receive(t, f.accepted)
	nextFrame(t, p, "subscribe")
	send(t, p, `{"type":"snapshot","id":"sbx","status":"running","version":1}`)
	receive(t, ch)
	refuse := func() {
		t.Helper()
		send(t, p, `{"type":"error","id":"sbx","code":"LIMIT"}`)
		// The refusal is taken once its retry is scheduled, as of now (the
		// clock moves only after that).
		due := f.clock.Now().Add(refusedDelay)
		require.Eventually(t, func() bool {
			f.hub.mu.Lock()
			defer f.hub.mu.Unlock()
			e := f.hub.regions[endpointKey{value: "a"}].entries["sbx"]
			return e != nil && e.refusedAt.Equal(due)
		}, 5*time.Second, time.Millisecond)
	}
	live.Resubscribe(0)
	f.clock.advance(flushDelay)
	nextFrame(t, p, "subscribe")
	refuse()
	for range 2 {
		f.clock.advance(refusedDelay)
		nextFrame(t, p, "subscribe")
		refuse()
	}

	// When: the next retry is answered.
	f.clock.advance(refusedDelay)
	nextFrame(t, p, "subscribe")
	last := f.clock.Now()
	send(t, p, `{"type":"snapshot","id":"sbx","status":"running","version":1}`)

	// Then: the answer pairs with that retry, not a refused subscribe, and
	// no other subscribe went out.
	require.Equal(t, last, receive(t, ch).Answered)
	select {
	case extra := <-p.frames:
		require.NotEqual(t, "subscribe", extra.Type, "an extra subscribe went out")
	default:
	}
}

func TestAPerIDLimitDropsTheNewestSubscribeSendTime(t *testing.T) {
	// Given: subscribe #1 went out unanswered, then a re-subscribe (#2).
	f := newFixture(t, 0)
	first := f.clock.Now()
	ch, release, live := f.hub.WatchWithLiveness(t.Context(), "sbx", "a")
	defer release()
	p := receive(t, f.accepted)
	nextFrame(t, p, "subscribe")
	send(t, p, `{"type":"event","id":"sbx","status":"running","version":1}`)
	receive(t, ch)
	f.clock.advance(time.Second)
	live.Resubscribe(0)
	f.clock.advance(flushDelay)
	nextFrame(t, p, "subscribe")

	// When: the server refuses #2 with a LIMIT before #1's queued snapshot.
	send(t, p, `{"type":"error","id":"sbx","code":"LIMIT"}`)
	send(t, p, `{"type":"snapshot","id":"sbx","status":"running","version":1}`)

	// Then: the snapshot answers #1, as of before the re-subscribe.
	require.Equal(t, first, receive(t, ch).Answered)
}

func TestSentAtSignalsTheNextSubscribeOfTheWatchedID(t *testing.T) {
	// Given: a watch whose first subscribe went out.
	f := newFixture(t, 0)
	_, release, live := f.hub.WatchWithLiveness(t.Context(), "sbx", "a")
	defer release()
	p := receive(t, f.accepted)
	nextFrame(t, p, "subscribe")
	// The peer reading the frame does not order it with the client's
	// bookkeeping: wait until the client recorded the send.
	require.Eventually(t, func() bool {
		f.hub.mu.Lock()
		defer f.hub.mu.Unlock()
		for _, s := range f.hub.regions {
			if e := s.entries["sbx"]; e != nil && !e.lastSent.IsZero() {
				return true
			}
		}
		return false
	}, 5*time.Second, time.Millisecond)
	first, next := live.SentAt()
	require.False(t, first.IsZero())
	select {
	case <-next:
		t.Fatal("signalled before the next subscribe went out")
	default:
	}

	// When: a re-subscribe goes out.
	f.clock.advance(time.Second)
	live.Resubscribe(0)
	f.clock.advance(flushDelay)
	nextFrame(t, p, "subscribe")

	// Then: the channel is closed and SentAt reports the new send.
	expectClosed(t, next)
	sent, _ := live.SentAt()
	require.True(t, sent.After(first))
}

func TestASubscribeSendTimeIsRecordedOnlyOnceItsFrameIsWritten(t *testing.T) {
	// Given: an id due for a subscribe.
	f := newFixture(t, 0)
	now := f.clock.Now()
	w := &listener[Update]{out: make(chan Update, 1), done: make(chan struct{}), stop: func() bool { return true }}
	s := &session[Update]{hub: f.hub, entries: map[string]*entry[Update]{
		"sbx": {listeners: map[*listener[Update]]struct{}{w: {}}, fresh: true, version: -1},
	}, tokens: subscribeBurst, tokensAt: now, flushAt: now}
	w.session = s
	f.hub.mu.Lock()
	defer f.hub.mu.Unlock()
	signal := make(chan struct{})
	s.entries["sbx"].sentSignal = signal
	// When the frame is built, but not yet written
	batches := s.pending(now)
	// Then nothing is published yet: a blocked write cannot start a final
	// check's silence window.
	require.True(t, s.entries["sbx"].lastSent.IsZero())
	require.Empty(t, s.entries["sbx"].sentAt)
	select {
	case <-signal:
		t.Fatal("signalled before the write")
	default:
	}
	// When the write succeeded
	written := now.Add(time.Second)
	s.markSent(batches, written)
	// Then the send time is the write's.
	require.Equal(t, written, s.entries["sbx"].lastSent)
	require.Equal(t, []time.Time{written}, s.entries["sbx"].sentAt)
	expectClosed(t, signal)
}

func TestTheRefusedMintBackOffResetsOnlyWhenASocketOpens(t *testing.T) {
	// Given: two refused mints (or upgrades) grew the back-off.
	f := newFixture(t, 0)
	f.hub.mu.Lock()
	s := f.hub.session(endpointKey{value: "a"}, "a")
	w := &listener[Update]{out: make(chan Update, 1), done: make(chan struct{}), stop: func() bool { return true }, session: s}
	s.entries["sbx"] = &entry[Update]{listeners: map[*listener[Update]]struct{}{w: {}}, version: -1}
	refused := Connection{MintRefused: true, RetryAfter: time.Second}
	s.failed(refused, errors.New("HTTP 429"))
	s.failed(refused, errors.New("HTTP 429"))
	// When: a connect then fails otherwise (the mint succeeded).
	s.failed(Connection{}, errors.New("upgrade refused"))
	// Then: the refused-mint back-off is kept.
	require.Equal(t, 2, s.mints)
	f.hub.mu.Unlock()
}

func TestAFleetRefusedTogetherRetriesSpreadOverAFifthOfTheRetryHint(t *testing.T) {
	f := newFixture(t, 0)
	f.hub.random = rand.Float64
	for _, refusals := range []int{0, 3, 6} {
		var lowest, highest time.Duration
		windows := map[int64]int{}
		for index := range 400 {
			delay := f.hub.mintRefusedDelay(10*time.Second, refusals)
			if index == 0 || delay < lowest {
				lowest = delay
			}
			highest = max(highest, delay)
			windows[int64(delay/(100*time.Millisecond))]++
		}
		require.GreaterOrEqual(t, lowest, 10*time.Second)
		require.GreaterOrEqual(t, highest-lowest, 1600*time.Millisecond)
		for _, count := range windows {
			require.Less(t, count, 100)
		}
	}
}

func TestTheSocketRetryAfterFailedConnectsIsLengthenedByUpToAFifth(t *testing.T) {
	f := newFixture(t, 0)
	f.hub.random = rand.Float64
	var lowest, highest time.Duration
	for index := range 400 {
		delay := f.hub.fallbackRetryDelay()
		if index == 0 || delay < lowest {
			lowest = delay
		}
		highest = max(highest, delay)
	}
	require.GreaterOrEqual(t, lowest, time.Minute)
	require.LessOrEqual(t, highest, 72*time.Second)
	require.GreaterOrEqual(t, highest-lowest, 9600*time.Millisecond)
}

func TestARefusedMintWhoseNextMintIsOneSecondAwayReadsNothing(t *testing.T) {
	// The contract reads the watches in batches only when the next connect is
	// more than min_interval_ms (1 s) away.
	f := newFixture(t, 0)
	f.hub.mu.Lock()
	defer f.hub.mu.Unlock()
	s := f.hub.session(endpointKey{value: "a"}, "a")
	w := &listener[Update]{out: make(chan Update, 1), done: make(chan struct{}), stop: func() bool { return true }, session: s}
	s.entries["sbx"] = &entry[Update]{listeners: map[*listener[Update]]struct{}{w: {}}, version: -1}
	f.hub.random = func() float64 { return 0 }
	s.failed(Connection{MintRefused: true, RetryAfter: time.Second}, errors.New("HTTP 429"))
	require.False(t, s.reading)
	s.failed(Connection{MintRefused: true, RetryAfter: 1500 * time.Millisecond}, errors.New("HTTP 429"))
	require.True(t, s.reading)
}

func TestAFrameBuiltForAnEarlierRunOfListenersIsNotTheNewRunsSubscribe(t *testing.T) {
	// Given: a subscribe frame built for the id's listener, still being
	// written when that listener leaves and a new one registers.
	f := newFixture(t, 0)
	now := f.clock.Now()
	old := &listener[Update]{out: make(chan Update, 1), done: make(chan struct{}), stop: func() bool { return true }}
	s := &session[Update]{hub: f.hub, entries: map[string]*entry[Update]{
		"sbx": {listeners: map[*listener[Update]]struct{}{old: {}}, fresh: true, version: -1, run: 1},
	}, tokens: subscribeBurst, tokensAt: now, flushAt: now}
	old.session = s
	f.hub.mu.Lock()
	defer f.hub.mu.Unlock()
	batches := s.pending(now)
	e := s.entries["sbx"]
	delete(e.listeners, old)
	fresh := &listener[Update]{out: make(chan Update, 1), done: make(chan struct{}), stop: func() bool { return true }, session: s}
	e.listeners[fresh], e.run = struct{}{}, 2
	signal := make(chan struct{})
	e.sentSignal = signal
	// When the old frame's write completes
	s.markSent(batches, now.Add(time.Second))
	// Then the frame keeps its place in the snapshot pairing, stamped before
	// the new run began, and is not the new run's subscribe.
	require.True(t, e.lastSent.IsZero())
	require.Equal(t, []time.Time{now}, e.sentAt)
	select {
	case <-signal:
		t.Fatal("the new run was signalled by a frame built before it")
	default:
	}
}

func TestALimitRefusalOfTheWatchedIDSignalsItsWatch(t *testing.T) {
	// Given: a watch whose subscribe went out.
	f := newFixture(t, 0)
	_, release, live := f.hub.WatchWithLiveness(t.Context(), "sbx", "a")
	defer release()
	p := receive(t, f.accepted)
	nextFrame(t, p, "subscribe")
	at, next := live.Limited()
	require.True(t, at.IsZero())

	// When: the server refuses the id with LIMIT.
	send(t, p, `{"type":"error","id":"sbx","code":"LIMIT","message":"snapshot queue full; retry"}`)

	// Then: the watch is told, with the refusal's time.
	expectClosed(t, next)
	at, _ = live.Limited()
	require.Equal(t, f.clock.Now(), at)
}

func TestASocketWideLimitSignalsEveryWatch(t *testing.T) {
	f := newFixture(t, 0)
	_, release, live := f.hub.WatchWithLiveness(t.Context(), "sbx", "a")
	defer release()
	p := receive(t, f.accepted)
	nextFrame(t, p, "subscribe")
	_, next := live.Limited()
	send(t, p, `{"type":"error","id":null,"code":"LIMIT","message":"retry"}`)
	expectClosed(t, next)
}

func TestAReconnectDuringALimitCooldownResubscribesAtOnce(t *testing.T) {
	// Given: the server refused the watched id with LIMIT (a cooldown).
	f := newFixture(t, 0)
	_, release := f.hub.Watch(t.Context(), "sbx", "a")
	defer release()
	p := receive(t, f.accepted)
	nextFrame(t, p, "subscribe")
	send(t, p, `{"type":"error","id":"sbx","code":"LIMIT","message":"retry"}`)
	require.Eventually(t, func() bool {
		f.hub.mu.Lock()
		defer f.hub.mu.Unlock()
		return !f.hub.regions[endpointKey{value: "a"}].entries["sbx"].refusedAt.IsZero()
	}, 5*time.Second, time.Millisecond)

	// When: the socket is replaced before the cooldown ends.
	require.NoError(t, p.conn.Close(websocket.StatusGoingAway, "restart"))
	awaitTimer(t, f.clock, f.clock.Now().Add(125*time.Millisecond))
	f.clock.advance(125 * time.Millisecond)
	reconnected := receive(t, f.accepted)

	// Then: the new socket subscribes the id at once; the old socket's
	// refusal says nothing about it.
	frame := nextFrame(t, reconnected, "subscribe")
	require.Len(t, frame.IDs, 1)
}

func TestAHugeRetryHintNeverWrapsToAnEarlyMint(t *testing.T) {
	f := newFixture(t, 0)
	f.hub.random = func() float64 { return 1 }
	for _, hint := range []time.Duration{math.MaxInt64, math.MaxInt64 - time.Second, math.MaxInt64 / 2} {
		delay := f.hub.mintRefusedDelay(hint, 0)
		require.GreaterOrEqual(t, delay, hint)
	}
	require.Equal(t, time.Duration(math.MaxInt64), f.hub.mintRefusedDelay(math.MaxInt64, 0))
}

func TestALimitAWatchHasNotHandledSurvivesAReconnect(t *testing.T) {
	// Given: the watched id was refused with LIMIT, and the watch was told.
	f := newFixture(t, 0)
	_, release, live := f.hub.WatchWithLiveness(t.Context(), "sbx", "a")
	defer release()
	p := receive(t, f.accepted)
	nextFrame(t, p, "subscribe")
	_, next := live.Limited()
	send(t, p, `{"type":"error","id":"sbx","code":"LIMIT","message":"retry"}`)
	expectClosed(t, next)
	refused, _ := live.Limited()
	require.False(t, refused.IsZero())

	// When: the socket is replaced before the watch looks.
	require.NoError(t, p.conn.Close(websocket.StatusGoingAway, "restart"))
	awaitTimer(t, f.clock, f.clock.Now().Add(125*time.Millisecond))
	f.clock.advance(125 * time.Millisecond)
	reconnected := receive(t, f.accepted)
	nextFrame(t, reconnected, "subscribe")

	// Then: the refusal is still there for the watch (the new socket's
	// cooldown is clear: it subscribed at once).
	at, _ := live.Limited()
	require.Equal(t, refused, at)
}

func TestTheSweepHoldsOffAnIDWhoseSnapshotIsStillDue(t *testing.T) {
	for _, test := range []struct {
		name  string
		quiet time.Duration
		fresh bool
	}{
		// Its subscribe went out 1.2 s ago and the answer is still due: asking
		// again would only add load where the server is slowest.
		{"answer due for 1.2 s", 1200 * time.Millisecond, false},
		// Still due after the 3 s ceiling: asked again.
		{"answer due for 3 s", staleAfter, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t, 0)
			now := f.clock.Now()
			s := &session[Update]{hub: f.hub, entries: make(map[string]*entry[Update])}
			s.entries["slow"] = &entry[Update]{
				listeners: map[*listener[Update]]struct{}{{}: {}}, heardAt: now.Add(-test.quiet),
				watchedSince: now.Add(-2 * test.quiet), pending: true, sent: true,
			}
			s.sweep(now)
			require.Equal(t, test.fresh, s.entries["slow"].fresh)
		})
	}
}

func TestAResubscribeThatMustGoOutSoonerThanTheFlushDelayKeepsTheFlushPace(t *testing.T) {
	// Given: a watch whose first subscribe went out one flush delay ago.
	f := newFixture(t, 0)
	_, release, live := f.hub.WatchWithLiveness(t.Context(), "sbx", "a")
	defer release()
	p := receive(t, f.accepted)
	nextFrame(t, p, "subscribe")
	f.clock.advance(flushDelay)
	now := f.clock.Now()

	// When: an ordinary re-subscribe, then one that must go out within less
	// than the flush delay, with no clock movement.
	live.Resubscribe(0)
	awaitTimer(t, f.clock, now.Add(flushDelay))
	live.Resubscribe(flushDelay - time.Millisecond)

	// Then: the frame goes out now, carrying the id once.
	require.Equal(t, []subscription{{ID: "sbx", Known: false}}, subscriptions(t, nextFrame(t, p, "subscribe")))
	require.Equal(t, now, f.clock.Now())

	// When: another short window right after that flush.
	live.Resubscribe(flushDelay - time.Millisecond)

	// Then: it waits one flush delay after the last flush (the loop arms
	// its timer for then, sending nothing now): no more than one flush per
	// flush delay.
	awaitTimer(t, f.clock, now.Add(flushDelay))
	f.clock.advance(flushDelay)
	require.Equal(t, []subscription{{ID: "sbx", Known: false}}, subscriptions(t, nextFrame(t, p, "subscribe")))
}

func TestOpenFollowsTheConnectionAndItsChangesWakeTheWatch(t *testing.T) {
	// Given: a watch on an open connection.
	f := newFixture(t, 0)
	_, release, live := f.hub.WatchWithLiveness(t.Context(), "sbx", "a")
	defer release()
	p := receive(t, f.accepted)
	nextFrame(t, p, "subscribe")
	require.True(t, live.Open())
	_, changes := live.Reading()

	// When: the connection closes.
	require.NoError(t, p.conn.Close(websocket.StatusGoingAway, "bye"))

	// Then: the Reading channel closes, and Open reports no connection
	// until the next one opens.
	receive(t, closedSignal(changes))
	reading, _ := live.Reading()
	require.False(t, reading)
	require.False(t, live.Open())
}

func closedSignal(ch <-chan struct{}) <-chan struct{} {
	out := make(chan struct{}, 1)
	go func() {
		<-ch
		out <- struct{}{}
	}()
	return out
}
