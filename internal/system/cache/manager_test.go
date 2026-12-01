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
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wso2/identity-customer-data-service/internal/system/config"
)

var (
	ctx      = context.Background()
	disabled = false
)

func newManager(t *testing.T, cfg config.CacheConfig) CacheManagerInterface {
	t.Helper()
	cm, err := Initialize(cfg)
	require.NoError(t, err)
	return cm
}

func settingOf(t *testing.T, cm CacheManagerInterface, name string) Setting {
	t.Helper()
	for _, s := range cm.Settings() {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("no setting for cache %s", name)
	return Setting{}
}

func TestAnEmptyConfigurationGivesTheDefaults(t *testing.T) {
	cm := newManager(t, config.CacheConfig{})
	c := GetCache[string](cm, "alpha", time.Minute)

	assert.True(t, cm.IsEnabled())
	assert.Equal(t, Setting{Name: "alpha", Enabled: true, TTL: time.Minute, Size: DefaultSize},
		settingOf(t, cm, "alpha"))
	assert.Equal(t, "alpha", c.GetName())
	assert.True(t, c.IsEnabled())

	require.NoError(t, c.Set(ctx, CacheKey{Key: "k"}, "v"))
	value, found := c.Get(ctx, CacheKey{Key: "k"})
	assert.True(t, found)
	assert.Equal(t, "v", value)
}

func TestTheSectionSwitchTurnsEveryCacheOff(t *testing.T) {
	cm := newManager(t, config.CacheConfig{Enabled: &disabled})
	c := GetCache[string](cm, "alpha", time.Minute)

	assert.False(t, cm.IsEnabled())
	assert.False(t, c.IsEnabled())
	require.NoError(t, c.Set(ctx, CacheKey{Key: "k"}, "v"))
	_, found := c.Get(ctx, CacheKey{Key: "k"})
	assert.False(t, found, "a disabled cache must not keep an entry")
	require.NoError(t, c.Delete(ctx, CacheKey{Key: "k"}))
	require.NoError(t, c.Clear(ctx))
}

func TestACacheCanBeTurnedOffAlone(t *testing.T) {
	cm := newManager(t, config.CacheConfig{Caches: map[string]config.CacheEntryConfig{
		"beta": {Enabled: &disabled},
	}})
	alpha := GetCache[string](cm, "alpha", time.Minute)
	beta := GetCache[int](cm, "beta", time.Minute)

	assert.True(t, alpha.IsEnabled())
	assert.False(t, beta.IsEnabled())
	require.NoError(t, beta.Set(ctx, CacheKey{Key: "k"}, 1))
	_, found := beta.Get(ctx, CacheKey{Key: "k"})
	assert.False(t, found)
}

func TestTheConfigurationSetsTheTTLAndTheSize(t *testing.T) {
	cm := newManager(t, config.CacheConfig{Size: 50, Caches: map[string]config.CacheEntryConfig{
		"alpha": {TTLSeconds: 5, Size: 7},
		"beta":  {TTLSeconds: 0},
	}})
	GetCache[string](cm, "alpha", time.Minute)
	GetCache[string](cm, "beta", 2*time.Minute)

	assert.Equal(t, Setting{Name: "alpha", Enabled: true, TTL: 5 * time.Second, Size: 7},
		settingOf(t, cm, "alpha"))
	assert.Equal(t, Setting{Name: "beta", Enabled: true, TTL: 2 * time.Minute, Size: 50},
		settingOf(t, cm, "beta"), "a zero TTL is the default, and the size comes from the section")
}

func TestTheDefaultSizeOfACacheAppliesWhenTheConfigurationSetsNone(t *testing.T) {
	cm := newManager(t, config.CacheConfig{})
	GetCacheWithSize[string](cm, "alpha", time.Minute, 5000)
	GetCacheWithSize[string](cm, "beta", time.Minute, 0)

	assert.Equal(t, 5000, settingOf(t, cm, "alpha").Size)
	assert.Equal(t, DefaultSize, settingOf(t, cm, "beta").Size, "a size that is not positive is the default")
}

func TestTheConfigurationSizeTakesPriorityOverTheDefaultSizeOfACache(t *testing.T) {
	cm := newManager(t, config.CacheConfig{Size: 50, Caches: map[string]config.CacheEntryConfig{
		"alpha": {Size: 7},
	}})
	GetCacheWithSize[string](cm, "alpha", time.Minute, 5000)
	GetCacheWithSize[string](cm, "beta", time.Minute, 5000)

	assert.Equal(t, 7, settingOf(t, cm, "alpha").Size, "the size of the cache entry applies first")
	assert.Equal(t, 50, settingOf(t, cm, "beta").Size, "the size of the section applies next")
}

func TestTheSizeLimitsACache(t *testing.T) {
	cm := newManager(t, config.CacheConfig{Caches: map[string]config.CacheEntryConfig{"alpha": {Size: 2}}})
	c := GetCache[int](cm, "alpha", time.Minute)

	for i, k := range []string{"a", "b", "c"} {
		require.NoError(t, c.Set(ctx, CacheKey{Key: k}, i))
	}

	_, found := c.Get(ctx, CacheKey{Key: "a"})
	assert.False(t, found, "the least recently used entry is evicted")
	_, found = c.Get(ctx, CacheKey{Key: "c"})
	assert.True(t, found)
}

func TestGetCacheReturnsTheSameCacheForANameAndAType(t *testing.T) {
	cm := newManager(t, config.CacheConfig{})
	first := GetCache[string](cm, "alpha", time.Minute)
	second := GetCache[string](cm, "alpha", time.Hour)
	other := GetCache[int](cm, "alpha", time.Minute)

	assert.Same(t, first, second)
	require.NoError(t, first.Set(ctx, CacheKey{Key: "k"}, "v"))
	value, found := second.Get(ctx, CacheKey{Key: "k"})
	assert.True(t, found)
	assert.Equal(t, "v", value)
	_, found = other.Get(ctx, CacheKey{Key: "k"})
	assert.False(t, found, "another value type is another cache")
}

func TestEachManagerHasItsOwnCaches(t *testing.T) {
	first := GetCache[string](newManager(t, config.CacheConfig{}), "alpha", time.Minute)
	second := GetCache[string](newManager(t, config.CacheConfig{}), "alpha", time.Minute)

	require.NoError(t, first.Set(ctx, CacheKey{Key: "k"}, "v"))
	_, found := second.Get(ctx, CacheKey{Key: "k"})
	assert.False(t, found)
}

func TestSettingsAreSortedByName(t *testing.T) {
	cm := newManager(t, config.CacheConfig{})
	GetCache[string](cm, "gamma", time.Minute)
	GetCache[string](cm, "alpha", time.Minute)
	GetCache[string](cm, "beta", time.Minute)

	names := make([]string, 0, 3)
	for _, s := range cm.Settings() {
		names = append(names, s.Name)
	}
	assert.Equal(t, []string{"alpha", "beta", "gamma"}, names)
}

func TestAnUnknownCacheNameIsIgnored(t *testing.T) {
	cm := newManager(t, config.CacheConfig{Caches: map[string]config.CacheEntryConfig{
		"nope": {TTLSeconds: 5},
	}})
	GetCache[string](cm, "alpha", time.Minute)

	assert.Equal(t, time.Minute, settingOf(t, cm, "alpha").TTL)
	assert.Len(t, cm.Settings(), 1)
}

func TestTheTypeIsInMemoryOnly(t *testing.T) {
	for _, accepted := range []string{"", "inmemory", "InMemory", " inmemory "} {
		newManager(t, config.CacheConfig{Type: accepted})
	}

	_, err := Initialize(config.CacheConfig{Type: "redis"})
	assert.ErrorContains(t, err, `cache.type "redis" is not supported`)
}

func TestANegativeValueIsRefused(t *testing.T) {
	tests := map[string]struct {
		cfg     config.CacheConfig
		message string
	}{
		"section size": {
			cfg:     config.CacheConfig{Size: -1},
			message: "cache.size must not be negative",
		},
		"TTL": {
			cfg:     config.CacheConfig{Caches: map[string]config.CacheEntryConfig{"alpha": {TTLSeconds: -1}}},
			message: "cache.caches.alpha.ttl_seconds must not be negative",
		},
		"cache size": {
			cfg:     config.CacheConfig{Caches: map[string]config.CacheEntryConfig{"alpha": {Size: -1}}},
			message: "cache.caches.alpha.size must not be negative",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			cm, err := Initialize(tc.cfg)

			assert.ErrorContains(t, err, tc.message)
			assert.Nil(t, cm)
		})
	}
}

func TestADisabledCacheKeepsNothing(t *testing.T) {
	c := Disabled[string]("alpha")
	require.NoError(t, c.Set(ctx, CacheKey{Key: "k"}, "v"))

	_, found := c.Get(ctx, CacheKey{Key: "k"})
	assert.False(t, found)
	assert.False(t, c.IsEnabled())
	assert.Equal(t, "alpha", c.GetName())
}
