// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCacheKeepsLiveEntryWhenNewerEntryExpired(t *testing.T) {
	// Given: the expired entry is more recently used than the live entry.
	now := time.Now()
	cache := NewCache[string, string](2)
	cache.now = func() time.Time { return now }
	cache.Set("live", "one", now.Add(time.Hour))
	cache.Set("expired", "two", now.Add(time.Minute))
	now = now.Add(time.Minute)
	// When.
	cache.Set("new", "three", now.Add(time.Hour))
	// Then.
	value, present := cache.Get("live")
	require.True(t, present)
	require.Equal(t, "one", value)
}

func TestCacheEvictsLeastRecentlyUsedEntry(t *testing.T) {
	// Given.
	cache := NewCache[string, string](2)
	until := time.Now().Add(time.Hour)
	cache.Set("a", "one", until)
	cache.Set("b", "two", until)
	_, present := cache.Get("a")
	require.True(t, present)
	// When.
	cache.Set("c", "three", until)
	// Then.
	_, present = cache.Get("b")
	require.False(t, present)
	value, present := cache.Get("a")
	require.True(t, present)
	require.Equal(t, "one", value)
}

func TestCacheExpiresAtDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given.
		cache := NewCache[string, int](2)
		cache.Set("key", 42, time.Now().Add(time.Minute))
		// When: synctest advances virtual time, not a wall-clock wait.
		time.Sleep(time.Minute)
		// Then.
		_, ok := cache.Get("key")
		require.False(t, ok)
	})
}

func TestRejectedTokenDoesNotDropConcurrentReplacement(t *testing.T) {
	// Given.
	cache := NewCache[string, string](2)
	cache.Set("sandbox", "fresh", time.Now().Add(time.Hour))
	// When.
	cache.DeleteIf("sandbox", func(value string) bool { return value == "rejected" })
	// Then.
	value, present := cache.Get("sandbox")
	require.True(t, present)
	require.Equal(t, "fresh", value)
}
