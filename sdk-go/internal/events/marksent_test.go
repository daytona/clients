// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package events

import "time"

// markSent is markSentEach with one send time for every id of batches.
func (s *session[T]) markSent(batches []batch, at time.Time) {
	stamps := make([][]time.Time, len(batches))
	for index, b := range batches {
		stamps[index] = make([]time.Time, len(b.ids))
		for id := range b.ids {
			stamps[index][id] = at
		}
	}
	s.markSentEach(batches, stamps)
}
