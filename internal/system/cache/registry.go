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
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wso2/identity-customer-data-service/internal/system/config"
)

// TypeInMemory is the only cache type: each instance keeps its own entries in memory.
const TypeInMemory = "inmemory"

// registered holds the caches that New created, by name. A name can hold more than one cache,
// for example the two lookups of one table, and the configuration of the name applies to all of
// them.
var (
	registryMutex sync.Mutex
	registered    = map[string][]registeredCache{}
)

type registeredCache struct {
	cache      configurable
	defaultTTL time.Duration
}

// configurable is the part of Cache[T] that Configure uses, for caches of any value type.
type configurable interface {
	configure(cacheType string, enabled bool, ttl time.Duration)
	settings() (bool, time.Duration)
}

// New creates a cache with a name for values of type T, and registers it so that Configure can
// set it from the cache section of the deployment configuration. Until Configure runs, the cache
// is an enabled in-memory cache with defaultTTL.
func New[T any](name string, defaultTTL time.Duration) *Cache[T] {
	c := newCache[T](name, defaultTTL)
	registryMutex.Lock()
	defer registryMutex.Unlock()
	registered[name] = append(registered[name], registeredCache{cache: c, defaultTTL: defaultTTL})
	return c
}

// Setting is the resolved configuration of one named cache.
type Setting struct {
	Name    string
	Enabled bool
	TTL     time.Duration
}

// Configure applies the cache section of the deployment configuration to every cache that New
// registered, and returns the resulting setting of each name. It checks the whole section first
// and changes nothing when the section is not valid:
//
//   - type must be empty or "inmemory".
//   - every name under caches must be a registered cache.
//   - ttl_seconds must not be negative. Zero, which an omitted key also gives, is the default TTL
//     of the cache.
//
// A cache is used when the section and its own entry are both enabled. An omitted enabled key
// means enabled. Configure drops every cached entry.
func Configure(cfg config.CacheConfig) ([]Setting, error) {
	cacheType := strings.ToLower(strings.TrimSpace(cfg.Type))
	if cacheType == "" {
		cacheType = TypeInMemory
	}
	if cacheType != TypeInMemory {
		return nil, fmt.Errorf("cache.type %q is not supported; the only type is %q", cfg.Type, TypeInMemory)
	}

	registryMutex.Lock()
	defer registryMutex.Unlock()

	for name, entry := range cfg.Caches {
		if _, known := registered[name]; !known {
			return nil, fmt.Errorf("cache.caches.%s is not a known cache; the known caches are: %s",
				name, strings.Join(registeredNames(), ", "))
		}
		if entry.TTLSeconds < 0 {
			return nil, fmt.Errorf("cache.caches.%s.ttl_seconds must not be negative, got %d",
				name, entry.TTLSeconds)
		}
	}

	allEnabled := enabledOrDefault(cfg.Enabled)
	settings := make([]Setting, 0, len(registered))
	for _, name := range registeredNames() {
		entry := cfg.Caches[name]
		enabled := allEnabled && enabledOrDefault(entry.Enabled)
		for _, rc := range registered[name] {
			ttl := rc.defaultTTL
			if entry.TTLSeconds > 0 {
				ttl = time.Duration(entry.TTLSeconds) * time.Second
			}
			rc.cache.configure(cacheType, enabled, ttl)
		}
		enabled, ttl := registered[name][0].cache.settings()
		settings = append(settings, Setting{Name: name, Enabled: enabled, TTL: ttl})
	}
	return settings, nil
}

// registeredNames returns the names of the registered caches in order. The caller must hold
// registryMutex.
func registeredNames() []string {
	names := make([]string, 0, len(registered))
	for name := range registered {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func enabledOrDefault(enabled *bool) bool {
	return enabled == nil || *enabled
}
