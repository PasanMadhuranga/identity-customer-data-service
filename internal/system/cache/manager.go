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
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wso2/identity-customer-data-service/internal/system/config"
)

// TypeInMemory is the only cache type: each instance keeps its own entries in memory.
const TypeInMemory = "inmemory"

// DefaultSize is the maximum number of entries of a cache when the configuration sets no size.
const DefaultSize = 10000

// CacheManagerInterface holds the cache configuration and the caches that GetCache made from it.
type CacheManagerInterface interface {
	// IsEnabled reports whether the cache section turns the caches on.
	IsEnabled() bool
	// Settings returns the setting of each cache that GetCache made, sorted by name.
	Settings() []Setting
	getMutex() *sync.RWMutex
	getCache(cacheKey string) (interface{}, bool)
	addCache(cacheKey string, cacheInstance interface{}, setting Setting)
	getCacheConfig() config.CacheConfig
}

// Setting is the resolved configuration of one named cache.
type Setting struct {
	Name    string
	Enabled bool
	TTL     time.Duration
	Size    int
}

// CacheManager implements CacheManagerInterface.
type CacheManager struct {
	mu          sync.RWMutex
	enabled     bool
	cacheConfig config.CacheConfig
	caches      map[string]interface{}
	settings    map[string]Setting
}

// Initialize checks the cache section of the deployment configuration and returns the manager that
// GetCache makes the caches from. It refuses a type other than "inmemory" and a negative TTL or
// size. A name under caches that no cache uses is ignored.
func Initialize(cfg config.CacheConfig) (CacheManagerInterface, error) {
	cacheType := strings.ToLower(strings.TrimSpace(cfg.Type))
	if cacheType != "" && cacheType != TypeInMemory {
		return nil, fmt.Errorf("cache.type %q is not supported; the only type is %q", cfg.Type, TypeInMemory)
	}
	if cfg.Size < 0 {
		return nil, fmt.Errorf("cache.size must not be negative, got %d", cfg.Size)
	}
	for name, entry := range cfg.Caches {
		if entry.TTLSeconds < 0 {
			return nil, fmt.Errorf("cache.caches.%s.ttl_seconds must not be negative, got %d",
				name, entry.TTLSeconds)
		}
		if entry.Size < 0 {
			return nil, fmt.Errorf("cache.caches.%s.size must not be negative, got %d", name, entry.Size)
		}
	}
	return &CacheManager{
		enabled:     enabledOrDefault(cfg.Enabled),
		cacheConfig: cfg,
		caches:      make(map[string]interface{}),
		settings:    make(map[string]Setting),
	}, nil
}

// IsEnabled reports whether the cache section turns the caches on.
func (cm *CacheManager) IsEnabled() bool {
	return cm.enabled
}

// Settings returns the setting of each cache that GetCache made, sorted by name.
func (cm *CacheManager) Settings() []Setting {
	cm.mu.RLock()
	defer cm.mu.RUnlock()
	settings := make([]Setting, 0, len(cm.settings))
	for _, setting := range cm.settings {
		settings = append(settings, setting)
	}
	sort.Slice(settings, func(i, j int) bool { return settings[i].Name < settings[j].Name })
	return settings
}

func (cm *CacheManager) getMutex() *sync.RWMutex {
	return &cm.mu
}

func (cm *CacheManager) getCache(cacheKey string) (interface{}, bool) {
	cache, found := cm.caches[cacheKey]
	return cache, found
}

func (cm *CacheManager) addCache(cacheKey string, cacheInstance interface{}, setting Setting) {
	cm.caches[cacheKey] = cacheInstance
	cm.settings[setting.Name] = setting
}

func (cm *CacheManager) getCacheConfig() config.CacheConfig {
	return cm.cacheConfig
}

// GetCache returns the cache of the name for values of type T. The first call for a name and a
// type makes the cache from the configuration of the name, and every later call returns the same
// cache. defaultTTL is the TTL when the configuration sets none.
func GetCache[T any](cm CacheManagerInterface, cacheName string, defaultTTL time.Duration) CacheInterface[T] {
	var zero T
	cacheKey := cacheName + ":" + reflect.TypeOf(&zero).Elem().String()

	mutex := cm.getMutex()
	mutex.RLock()
	existing, found := cm.getCache(cacheKey)
	mutex.RUnlock()
	if found {
		return existing.(CacheInterface[T])
	}

	mutex.Lock()
	defer mutex.Unlock()
	if existing, found := cm.getCache(cacheKey); found {
		return existing.(CacheInterface[T])
	}

	cfg := cm.getCacheConfig()
	entry := cfg.Caches[cacheName]
	setting := Setting{
		Name:    cacheName,
		Enabled: cm.IsEnabled() && enabledOrDefault(entry.Enabled),
		TTL:     defaultTTL,
		Size:    DefaultSize,
	}
	if entry.TTLSeconds > 0 {
		setting.TTL = time.Duration(entry.TTLSeconds) * time.Second
	}
	if entry.Size > 0 {
		setting.Size = entry.Size
	} else if cfg.Size > 0 {
		setting.Size = cfg.Size
	}

	cache := &Cache[T]{
		enabled:   setting.Enabled,
		cacheName: cacheName,
		cacheImpl: newCacheImpl[T](cacheName, setting),
	}
	cm.addCache(cacheKey, cache, setting)
	return cache
}

// newCacheImpl returns the implementation of the configured type. Initialize accepts only the
// types that it knows.
func newCacheImpl[T any](cacheName string, setting Setting) CacheInterface[T] {
	if !setting.Enabled {
		return newDisabledInMemoryCache[T](cacheName)
	}
	return newInMemoryCache[T](cacheName, setting.TTL, setting.Size)
}

func enabledOrDefault(enabled *bool) bool {
	return enabled == nil || *enabled
}
