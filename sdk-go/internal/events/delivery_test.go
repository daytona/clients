// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAWatchThatHasNotTakenItsUpdatesReceivesEveryOneInOrder(t *testing.T) {
	// Given: a watch whose consumer takes nothing while the stream sends a
	// restart's snapshot and events back to back.
	f := newFixture(t, 0)
	ch, release := f.hub.Watch(t.Context(), "sbx", "a")
	defer release()
	p := receive(t, f.accepted)
	nextFrame(t, p, "subscribe")
	send(t, p, `{"type":"snapshot","id":"sbx","status":"stopped","version":1}`)
	send(t, p, `{"type":"event","id":"sbx","status":"booting","version":2}`)
	send(t, p, `{"type":"event","id":"sbx","status":"running","version":3}`)
	// Every frame has been dispatched once the pong to a later ping arrives.
	send(t, p, `{"type":"ping"}`)
	nextFrame(t, p, "pong")

	// When: the consumer takes them now.
	statuses := make([]string, 0, 3)
	for range 3 {
		statuses = append(statuses, receive(t, ch).Status)
	}

	// Then: none was replaced by a newer one.
	require.Equal(t, []string{"stopped", "booting", "running"}, statuses)
}

func TestAReleasedWatchDropsWhatItsConsumerHasNotTaken(t *testing.T) {
	// Given: a watch with updates its consumer has not taken (one in the
	// channel, two held behind it).
	f := newFixture(t, 0)
	ch, release := f.hub.Watch(t.Context(), "sbx", "a")
	p := receive(t, f.accepted)
	nextFrame(t, p, "subscribe")
	for _, frame := range []string{
		`{"type":"snapshot","id":"sbx","status":"stopped","version":1}`,
		`{"type":"event","id":"sbx","status":"booting","version":2}`,
		`{"type":"event","id":"sbx","status":"running","version":3}`,
	} {
		send(t, p, frame)
	}
	send(t, p, `{"type":"ping"}`)
	nextFrame(t, p, "pong")

	// When: the consumer releases it without reading.
	release()

	// Then: the channel closes after at most what was already in it; the
	// held updates are not delivered (and nothing leaks: TestMain checks).
	var statuses []string
	for update := range ch {
		statuses = append(statuses, update.Status)
	}
	require.LessOrEqual(t, len(statuses), 2)
}
