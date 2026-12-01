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

// Package cache provides the named caches of CDS.
package cache

import (
	"context"

	"github.com/wso2/identity-customer-data-service/internal/system/log"
)

// CacheInterface is the interface of a cache and of each cache type.
type CacheInterface[T any] interface {
	GetName() string
	Get(ctx context.Context, key CacheKey) (T, bool)
	Set(ctx context.Context, key CacheKey, value T) error
	Delete(ctx context.Context, key CacheKey) error
	Clear(ctx context.Context) error
	IsEnabled() bool
}

// Cache is the named cache that callers use. It does nothing when it is disabled.
type Cache[T any] struct {
	enabled   bool
	cacheName string
	cacheImpl CacheInterface[T]
}

// Disabled returns a cache that keeps nothing.
func Disabled[T any](name string) CacheInterface[T] {
	return &Cache[T]{cacheName: name, cacheImpl: newDisabledInMemoryCache[T](name)}
}

// GetName returns the name of the cache.
func (c *Cache[T]) GetName() string {
	return c.cacheName
}

// IsEnabled reports whether the cache is used.
func (c *Cache[T]) IsEnabled() bool {
	return c.enabled
}

func (c *Cache[T]) active() bool {
	return c.enabled && c.cacheImpl.IsEnabled()
}

// Get returns the value of the key, and false when there is no live entry.
func (c *Cache[T]) Get(ctx context.Context, key CacheKey) (T, bool) {
	if c.active() {
		if value, found := c.cacheImpl.Get(ctx, key); found {
			return value, true
		}
	}
	var zero T
	return zero, false
}

// Set stores the value of the key. It logs a failure and returns nil.
func (c *Cache[T]) Set(ctx context.Context, key CacheKey, value T) error {
	if c.active() {
		if err := c.cacheImpl.Set(ctx, key, value); err != nil {
			log.GetLogger().Warn("Failed to set a cache entry.", log.String("cache", c.cacheName), log.Error(err))
		}
	}
	return nil
}

// Delete removes the entry of the key. It logs a failure and returns nil.
func (c *Cache[T]) Delete(ctx context.Context, key CacheKey) error {
	if c.active() {
		if err := c.cacheImpl.Delete(ctx, key); err != nil {
			log.GetLogger().Warn("Failed to delete a cache entry.", log.String("cache", c.cacheName), log.Error(err))
		}
	}
	return nil
}

// Clear removes every entry. It logs a failure and returns nil.
func (c *Cache[T]) Clear(ctx context.Context) error {
	if c.active() {
		if err := c.cacheImpl.Clear(ctx); err != nil {
			log.GetLogger().Warn("Failed to clear a cache.", log.String("cache", c.cacheName), log.Error(err))
		}
	}
	return nil
}
