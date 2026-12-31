// SPDX-License-Identifier: AGPL-3.0-or-later

// Package lru provides a map of bounded size.
package lru

import "container/list"

// Cache keeps at most a number of entries: to add one more, it drops the least recently used.
// It must not be used by several goroutines at once. It allocates nothing until the first Put.
type Cache[K comparable, V any] struct {
	max     int
	order   list.List // of *entry[K, V], most recently used first
	entries map[K]*list.Element
}

type entry[K comparable, V any] struct {
	key   K
	value V
}

// New returns an empty cache of at most size entries, one at least.
func New[K comparable, V any](size int) *Cache[K, V] {
	return &Cache[K, V]{max: max(size, 1)}
}

// Get returns the value of key and marks it as used.
func (c *Cache[K, V]) Get(key K) (value V, ok bool) {
	if e, found := c.entries[key]; found {
		c.order.MoveToFront(e)
	}
	return c.Peek(key)
}

// Peek returns the value of key. It changes nothing, so several goroutines can call it at once.
func (c *Cache[K, V]) Peek(key K) (value V, ok bool) {
	e, ok := c.entries[key]
	if !ok {
		return value, false
	}
	return e.Value.(*entry[K, V]).value, true
}

// Put sets the value of key and marks it as used.
func (c *Cache[K, V]) Put(key K, value V) {
	if e, ok := c.entries[key]; ok {
		e.Value.(*entry[K, V]).value = value
		c.order.MoveToFront(e)
		return
	}
	if c.entries == nil {
		c.entries = make(map[K]*list.Element)
	}
	if len(c.entries) >= c.max {
		c.Remove(c.order.Back().Value.(*entry[K, V]).key)
	}
	c.entries[key] = c.order.PushFront(&entry[K, V]{key, value})
}

// Remove forgets key, if the cache has it.
func (c *Cache[K, V]) Remove(key K) {
	if e, ok := c.entries[key]; ok {
		c.order.Remove(e)
		delete(c.entries, key)
	}
}

// Len returns the number of entries.
func (c *Cache[K, V]) Len() int { return len(c.entries) }
