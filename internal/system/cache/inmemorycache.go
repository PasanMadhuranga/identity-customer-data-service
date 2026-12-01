/*
 * Copyright (c) 2026, Choreo Labs LLC. (https://choreolabs.com).
 *
 * Choreo Labs licenses this file to you under the Apache License,
 * Version 2.0 (the "License"); you may not use this file except
 * in compliance with the License.
 * You may obtain a copy of the License at
 *
 * http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing,
 * software distributed under the License is distributed on an
 * "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY
 * KIND, either express or implied.  See the License for the
 * specific language governing permissions and limitations
 * under the License.
 */

package cache

import (
	"container/list"
	"context"
	"sync"
	"time"
)

// inMemoryEntry is a cached value and the time it expires.
type inMemoryEntry[T any] struct {
	key        CacheKey
	value      T
	expiration time.Time
}

// inMemoryCache is the "inmemory" cache type: a map in this process that gives every entry the
// same TTL and holds at most size entries. When it is full, Set removes the least recently used
// entry. Get removes an entry that it finds expired. It is safe for concurrent use.
type inMemoryCache[T any] struct {
	name    string
	enabled bool
	ttl     time.Duration
	size    int

	mutex sync.Mutex
	items map[CacheKey]*list.Element
	// order holds the entries from the most recently used to the least recently used.
	order *list.List
}

func newInMemoryCache[T any](name string, ttl time.Duration, size int) *inMemoryCache[T] {
	return &inMemoryCache[T]{
		name:    name,
		enabled: true,
		ttl:     ttl,
		size:    size,
		items:   make(map[CacheKey]*list.Element),
		order:   list.New(),
	}
}

func newDisabledInMemoryCache[T any](name string) *inMemoryCache[T] {
	return &inMemoryCache[T]{name: name}
}

// GetName returns the name of the cache.
func (c *inMemoryCache[T]) GetName() string {
	return c.name
}

// IsEnabled reports whether the cache keeps entries.
func (c *inMemoryCache[T]) IsEnabled() bool {
	return c.enabled
}

// Get returns the value of the key and marks the entry as the most recently used. It removes
// the entry when it is expired.
func (c *inMemoryCache[T]) Get(_ context.Context, key CacheKey) (T, bool) {
	var zero T
	if !c.enabled {
		return zero, false
	}
	c.mutex.Lock()
	defer c.mutex.Unlock()

	element, found := c.items[key]
	if !found {
		return zero, false
	}
	entry := element.Value.(*inMemoryEntry[T])
	if time.Now().After(entry.expiration) {
		c.removeLocked(element)
		return zero, false
	}
	c.order.MoveToFront(element)
	return entry.value, true
}

// Set stores the value of the key for the TTL. When the key is new and the cache is full, it
// removes the least recently used entry first.
func (c *inMemoryCache[T]) Set(_ context.Context, key CacheKey, value T) error {
	if !c.enabled {
		return nil
	}
	c.mutex.Lock()
	defer c.mutex.Unlock()

	expiration := time.Now().Add(c.ttl)
	if element, found := c.items[key]; found {
		entry := element.Value.(*inMemoryEntry[T])
		entry.value = value
		entry.expiration = expiration
		c.order.MoveToFront(element)
		return nil
	}
	if c.size > 0 && len(c.items) >= c.size {
		c.removeLocked(c.order.Back())
	}
	c.items[key] = c.order.PushFront(&inMemoryEntry[T]{key: key, value: value, expiration: expiration})
	return nil
}

// Delete removes the entry of the key.
func (c *inMemoryCache[T]) Delete(_ context.Context, key CacheKey) error {
	if !c.enabled {
		return nil
	}
	c.mutex.Lock()
	defer c.mutex.Unlock()

	if element, found := c.items[key]; found {
		c.removeLocked(element)
	}
	return nil
}

// Clear removes every entry.
func (c *inMemoryCache[T]) Clear(_ context.Context) error {
	if !c.enabled {
		return nil
	}
	c.mutex.Lock()
	defer c.mutex.Unlock()

	c.items = make(map[CacheKey]*list.Element)
	c.order.Init()
	return nil
}

// len returns how many entries the cache holds, expired ones included.
func (c *inMemoryCache[T]) len() int {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	return len(c.items)
}

// removeLocked removes the entry of the element. The caller must hold the mutex.
func (c *inMemoryCache[T]) removeLocked(element *list.Element) {
	entry := c.order.Remove(element).(*inMemoryEntry[T])
	delete(c.items, entry.key)
}
