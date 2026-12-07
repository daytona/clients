// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestWatchLiveness_whenJitterSampleChanges_scalesDelayWithinTenPercent(t *testing.T) {
	for _, sample := range []float64{0, 0.5, 1} {
		// Given: the same injectable source used by reconciliation and probes.
		hub := New(t.Context(), Config[Update]{})
		defer hub.Close()
		hub.random = func() float64 { return sample }

		// When
		delay := hub.jitter(10 * time.Second)

		// Then
		require.Equal(t, time.Duration(9+2*sample)*time.Second, delay)
	}
}
