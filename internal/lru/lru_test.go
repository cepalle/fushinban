// SPDX-License-Identifier: AGPL-3.0-or-later

package lru

import "testing"

func TestCache(t *testing.T) {
	c := New[string, int](2)
	if c.entries != nil {
		t.Error("an unused cache should allocate nothing")
	}
	c.Remove("a") // on an empty cache
	want := func(key string, value int, ok bool) {
		t.Helper()
		if v, found := c.Peek(key); v != value || found != ok {
			t.Errorf("%s: got %d, %v; want %d, %v", key, v, found, value, ok)
		}
	}

	c.Put("a", 1)
	c.Put("b", 2)
	if v, ok := c.Get("a"); v != 1 || !ok {
		t.Errorf("Get(a) = %d, %v", v, ok)
	}
	c.Put("c", 3) // a was used after b
	want("a", 1, true)
	want("b", 0, false)

	c.Put("a", 10) // replaced, and used after c
	c.Put("d", 4)
	want("a", 10, true)
	want("c", 0, false)

	c.Peek("a") // does not count as a use
	c.Put("e", 5)
	want("a", 0, false)
	want("d", 4, true)

	c.Remove("d")
	want("d", 0, false)
	if c.Len() != 1 || c.order.Len() != 1 {
		t.Errorf("%d entries, %d in order", c.Len(), c.order.Len())
	}
}

func TestCacheKeepsOneEntryAtLeast(t *testing.T) {
	c := New[int, int](0)
	c.Put(1, 1)
	c.Put(2, 2)
	if _, ok := c.Get(2); !ok || c.Len() != 1 {
		t.Errorf("got %v, %d entries", ok, c.Len())
	}
}
