// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"container/list"
	"sync"
	"time"
)

type cacheEntry[K comparable, V any] struct {
	key   K
	value V
	until time.Time
}

// Cache is a bounded, concurrency-safe expiring LRU. Expired reads remove entries.
type Cache[K comparable, V any] struct {
	mu       sync.Mutex
	capacity int
	order    *list.List
	items    map[K]*list.Element
	now      func() time.Time
}

func NewCache[K comparable, V any](capacity int) *Cache[K, V] {
	return &Cache[K, V]{capacity: max(capacity, 1), order: list.New(), items: make(map[K]*list.Element), now: time.Now}
}

func (c *Cache[K, V]) Get(key K) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		entry, valid := el.Value.(cacheEntry[K, V])
		if valid && c.now().Before(entry.until) {
			c.order.MoveToFront(el)
			return entry.value, true
		}
		c.order.Remove(el)
		delete(c.items, key)
	}
	var zero V
	return zero, false
}

func (c *Cache[K, V]) Set(key K, value V, until time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := cacheEntry[K, V]{key: key, value: value, until: until}
	if el, ok := c.items[key]; ok {
		el.Value = entry
		c.order.MoveToFront(el)
		return
	}
	c.items[key] = c.order.PushFront(entry)
	if c.order.Len() > c.capacity {
		now := c.now()
		for key, el := range c.items {
			if old, ok := el.Value.(cacheEntry[K, V]); ok && !now.Before(old.until) {
				c.order.Remove(el)
				delete(c.items, key)
			}
		}
	}
	if c.order.Len() > c.capacity {
		el := c.order.Back()
		if old, ok := el.Value.(cacheEntry[K, V]); ok {
			delete(c.items, old.key)
		}
		c.order.Remove(el)
	}
}

func (c *Cache[K, V]) Delete(key K) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		c.order.Remove(el)
		delete(c.items, key)
	}
}

// DeleteIf removes only the value rejected by a caller, not a newer replacement.
func (c *Cache[K, V]) DeleteIf(key K, match func(V) bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		if entry, valid := el.Value.(cacheEntry[K, V]); valid && match(entry.value) {
			c.order.Remove(el)
			delete(c.items, key)
		}
	}
}

// Clear removes every entry.
func (c *Cache[K, V]) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.order.Init()
	clear(c.items)
}
