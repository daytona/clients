// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestPreparationProgressStopsWhenItsPhaseEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: virtual time and a request-scoped notification sink.
		var mu sync.Mutex
		count := 0
		report := func(context.Context, float64, string) { mu.Lock(); count++; mu.Unlock() }
		// When: preparation spans two heartbeat intervals, then ends.
		got, err := withProgress(t.Context(), report, func(context.Context) (string, error) {
			timer := time.NewTimer(25 * time.Second)
			defer timer.Stop()
			<-timer.C
			return "ready", nil
		})
		after := time.NewTimer(20 * time.Second)
		defer after.Stop()
		<-after.C
		synctest.Wait()
		// Then: no ticker or notification survives the completed phase.
		require.NoError(t, err)
		require.Equal(t, "ready", got)
		mu.Lock()
		defer mu.Unlock()
		require.Equal(t, 2, count)
	})
}
