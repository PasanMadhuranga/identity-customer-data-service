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

// Package cache provides the named caches of CDS. Each cache holds values of one type, keyed by
// string, with a TTL. The cache section of the deployment configuration turns the caches on or
// off, selects the type that stores the entries, and sets the TTL of each cache.
package cache

import (
	"context"
	"sync"
	"time"

	"github.com/wso2/identity-customer-data-service/internal/system/log"
)

// CacheInterface is what a cache type implements. inmemorycache.go holds the "inmemory" type.
// A new type, for example one that stores the entries outside the process, implements this
// interface and is selected in newCacheImpl.
type CacheInterface[T any] interface {
	Get(ctx context.Context, key string) (T, bool)
	Set(ctx context.Context, key string, value T) error
	Delete(ctx context.Context, key string) error
	Clear(ctx context.Context) error
	Len() int
}

// Cache is a named cache that the callers use. It applies the configuration of its name and
// passes each call to the implementation of the configured type. A disabled cache misses on
// every Get and keeps nothing.
type Cache[T any] struct {
	name    string
	mutex   sync.RWMutex
	enabled bool
	ttl     time.Duration
	impl    CacheInterface[T]
}

func newCache[T any](name string, ttl time.Duration) *Cache[T] {
	return &Cache[T]{name: name, enabled: true, ttl: ttl, impl: newCacheImpl[T](TypeInMemory, ttl)}
}

// newCacheImpl returns the implementation of the type. Configure accepts only the types that
// it knows.
func newCacheImpl[T any](cacheType string, ttl time.Duration) CacheInterface[T] {
	switch cacheType {
	case TypeInMemory:
		return newInMemoryCache[T](ttl)
	default:
		return newInMemoryCache[T](ttl)
	}
}

// NewStandalone returns an in-memory cache that is not registered, so the cache section of the
// configuration does not change it. It is for tests that need their own TTL.
func NewStandalone[T any](ttl time.Duration) *Cache[T] {
	return newCache[T]("", ttl)
}

func (c *Cache[T]) current() (CacheInterface[T], bool) {
	c.mutex.RLock()
	defer c.mutex.RUnlock()
	return c.impl, c.enabled
}

// Get returns the value of the key, and false when the cache has no live entry for it.
func (c *Cache[T]) Get(ctx context.Context, key string) (T, bool) {
	impl, enabled := c.current()
	if !enabled {
		var zero T
		return zero, false
	}
	return impl.Get(ctx, key)
}

// Set stores the value of the key for the TTL of the cache. A failure is logged, because a
// value that is not cached is read again.
func (c *Cache[T]) Set(ctx context.Context, key string, value T) {
	impl, enabled := c.current()
	if !enabled {
		return
	}
	if err := impl.Set(ctx, key, value); err != nil {
		log.GetLogger().Warn("Failed to set a cache entry.", log.String("cache", c.name), log.Error(err))
	}
}

// Delete removes the entry of the key.
func (c *Cache[T]) Delete(ctx context.Context, key string) {
	impl, _ := c.current()
	if err := impl.Delete(ctx, key); err != nil {
		log.GetLogger().Warn("Failed to delete a cache entry.", log.String("cache", c.name), log.Error(err))
	}
}

// Clear removes every entry.
func (c *Cache[T]) Clear(ctx context.Context) {
	impl, _ := c.current()
	if err := impl.Clear(ctx); err != nil {
		log.GetLogger().Warn("Failed to clear a cache.", log.String("cache", c.name), log.Error(err))
	}
}

// Len reports how many entries the cache holds, expired ones included.
func (c *Cache[T]) Len() int {
	impl, _ := c.current()
	return impl.Len()
}

// configure sets whether the cache is used, the type that stores the entries, and the TTL. The
// cache starts empty.
func (c *Cache[T]) configure(cacheType string, enabled bool, ttl time.Duration) {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	c.enabled = enabled
	c.ttl = ttl
	c.impl = newCacheImpl[T](cacheType, ttl)
}

// settings returns whether the cache is used and its TTL.
func (c *Cache[T]) settings() (bool, time.Duration) {
	c.mutex.RLock()
	defer c.mutex.RUnlock()
	return c.enabled, c.ttl
}
