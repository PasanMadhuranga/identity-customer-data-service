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
	"context"
	"sync"
	"time"
)

// inMemoryEntry is a cached value and the time it expires.
type inMemoryEntry[T any] struct {
	value      T
	expiration time.Time
}

// inMemoryCache is the "inmemory" implementation of CacheInterface: a map in this process that
// gives every entry the same TTL. It is safe for concurrent use.
type inMemoryCache[T any] struct {
	items map[string]inMemoryEntry[T]
	mutex sync.RWMutex
	ttl   time.Duration
	// sweepAt is the entry count that triggers a sweep of expired items on the next Set.
	// It rises with the cache so a genuinely large working set is not swept on every write.
	sweepAt int
}

// initialSweepThreshold is the entry count at which a cache first sweeps expired items.
const initialSweepThreshold = 1024

func newInMemoryCache[T any](ttl time.Duration) *inMemoryCache[T] {
	return &inMemoryCache[T]{
		items:   make(map[string]inMemoryEntry[T]),
		ttl:     ttl,
		sweepAt: initialSweepThreshold,
	}
}

// Set adds an item to the cache.
func (c *inMemoryCache[T]) Set(_ context.Context, key string, value T) error {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	c.items[key] = inMemoryEntry[T]{value: value, expiration: time.Now().Add(c.ttl)}

	// An expired entry is invisible to Get but still occupies the map, so a cache keyed by
	// something high-cardinality — an email address, say — would otherwise grow for the
	// life of the process and never shrink. Sweeping on a size trigger keeps that bounded
	// without a background goroutine that would outlive the cache.
	if len(c.items) >= c.sweepAt {
		c.sweepExpiredLocked()
	}
	return nil
}

// sweepExpiredLocked drops every expired entry. The caller must hold the write lock.
func (c *inMemoryCache[T]) sweepExpiredLocked() {
	now := time.Now()
	for key, item := range c.items {
		if now.After(item.expiration) {
			delete(c.items, key)
		}
	}

	// If sweeping freed little, the live set really is this large; raise the bar so the
	// next sweep is not attempted on every subsequent write.
	if next := len(c.items) * 2; next > c.sweepAt {
		c.sweepAt = next
	} else if initialSweepThreshold > c.sweepAt {
		c.sweepAt = initialSweepThreshold
	}
}

// Get retrieves an item from the cache.
func (c *inMemoryCache[T]) Get(_ context.Context, key string) (T, bool) {
	var zero T
	c.mutex.RLock()
	defer c.mutex.RUnlock()

	item, found := c.items[key]
	if !found {
		return zero, false
	}
	if time.Now().After(item.expiration) {
		c.mutex.RUnlock()
		c.mutex.Lock()
		// Re-check: another writer may have refreshed the entry while the lock was handed over.
		if current, stillThere := c.items[key]; stillThere && time.Now().After(current.expiration) {
			delete(c.items, key)
		}
		c.mutex.Unlock()
		c.mutex.RLock()
		return zero, false
	}
	return item.value, true
}

// Delete removes an item from the cache.
func (c *inMemoryCache[T]) Delete(_ context.Context, key string) error {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	delete(c.items, key)
	return nil
}

// Clear removes every entry.
func (c *inMemoryCache[T]) Clear(_ context.Context) error {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	c.items = make(map[string]inMemoryEntry[T])
	c.sweepAt = initialSweepThreshold
	return nil
}

// Len reports how many entries the cache currently holds, expired ones included.
func (c *inMemoryCache[T]) Len() int {
	c.mutex.RLock()
	defer c.mutex.RUnlock()
	return len(c.items)
}
