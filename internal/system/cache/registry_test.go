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

// The registry is shared by the whole test binary, so these caches have names that only this
// file uses, and every test resets them with an empty configuration when it ends.
var (
	alphaCache      = New[string]("test_alpha", time.Minute)
	alphaCacheTwin  = New[string]("test_alpha", time.Minute)
	betaCache       = New[int]("test_beta", 2*time.Minute)
	disabledSetting = false
	ctx             = context.Background()
)

func configureForTest(t *testing.T, cfg config.CacheConfig) []Setting {
	t.Helper()
	t.Cleanup(func() {
		_, err := Configure(config.CacheConfig{})
		require.NoError(t, err)
	})
	settings, err := Configure(cfg)
	require.NoError(t, err)
	return settings
}

func settingOf(t *testing.T, settings []Setting, name string) Setting {
	t.Helper()
	for _, s := range settings {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("no setting for cache %s", name)
	return Setting{}
}

func TestAnEmptyConfigurationKeepsTheDefaults(t *testing.T) {
	settings := configureForTest(t, config.CacheConfig{})

	assert.Equal(t, Setting{Name: "test_alpha", Enabled: true, TTL: time.Minute},
		settingOf(t, settings, "test_alpha"))
	assert.Equal(t, Setting{Name: "test_beta", Enabled: true, TTL: 2 * time.Minute},
		settingOf(t, settings, "test_beta"))

	alphaCache.Set(ctx, "k", "v")
	_, found := alphaCache.Get(ctx, "k")
	assert.True(t, found)
}

func TestTheSectionSwitchTurnsEveryCacheOff(t *testing.T) {
	settings := configureForTest(t, config.CacheConfig{Enabled: &disabledSetting})

	for _, s := range settings {
		assert.False(t, s.Enabled, s.Name)
	}
	alphaCache.Set(ctx, "k", "v")
	_, found := alphaCache.Get(ctx, "k")
	assert.False(t, found, "a disabled cache must not keep an entry")
	assert.Zero(t, alphaCache.Len())
}

func TestACacheCanBeTurnedOffAlone(t *testing.T) {
	settings := configureForTest(t, config.CacheConfig{Caches: map[string]config.CacheEntryConfig{
		"test_beta": {Enabled: &disabledSetting},
	}})

	assert.True(t, settingOf(t, settings, "test_alpha").Enabled)
	assert.False(t, settingOf(t, settings, "test_beta").Enabled)

	betaCache.Set(ctx, "k", 1)
	_, found := betaCache.Get(ctx, "k")
	assert.False(t, found)
	alphaCache.Set(ctx, "k", "v")
	_, found = alphaCache.Get(ctx, "k")
	assert.True(t, found)
}

func TestTheTTLOfANameAppliesToEveryCacheWithThatName(t *testing.T) {
	settings := configureForTest(t, config.CacheConfig{Caches: map[string]config.CacheEntryConfig{
		"test_alpha": {TTLSeconds: 1},
	}})

	assert.Equal(t, time.Second, settingOf(t, settings, "test_alpha").TTL)
	for _, c := range []*Cache[string]{alphaCache, alphaCacheTwin} {
		_, ttl := c.settings()
		assert.Equal(t, time.Second, ttl)
	}
	_, ttl := betaCache.settings()
	assert.Equal(t, 2*time.Minute, ttl, "another name keeps its default")
}

func TestAZeroTTLMeansTheDefault(t *testing.T) {
	settings := configureForTest(t, config.CacheConfig{Caches: map[string]config.CacheEntryConfig{
		"test_beta": {TTLSeconds: 0},
	}})

	assert.Equal(t, 2*time.Minute, settingOf(t, settings, "test_beta").TTL)
}

func TestConfigureDropsTheCachedEntries(t *testing.T) {
	configureForTest(t, config.CacheConfig{})
	alphaCache.Set(ctx, "k", "v")

	configureForTest(t, config.CacheConfig{})

	_, found := alphaCache.Get(ctx, "k")
	assert.False(t, found)
}

func TestTheTypeIsInMemoryOnly(t *testing.T) {
	for _, accepted := range []string{"", "inmemory", "InMemory", " inmemory "} {
		configureForTest(t, config.CacheConfig{Type: accepted})
	}

	_, err := Configure(config.CacheConfig{Type: "redis"})
	assert.ErrorContains(t, err, `cache.type "redis" is not supported`)
}

func TestAnInvalidConfigurationIsRefusedAndChangesNothing(t *testing.T) {
	configureForTest(t, config.CacheConfig{})
	alphaCache.Set(ctx, "k", "v")

	tests := map[string]struct {
		cfg     config.CacheConfig
		message string
	}{
		"unknown name": {
			cfg: config.CacheConfig{Enabled: &disabledSetting, Caches: map[string]config.CacheEntryConfig{
				"test_gamma": {TTLSeconds: 5},
			}},
			message: "cache.caches.test_gamma is not a known cache",
		},
		"negative TTL": {
			cfg: config.CacheConfig{Enabled: &disabledSetting, Caches: map[string]config.CacheEntryConfig{
				"test_alpha": {TTLSeconds: -1},
			}},
			message: "cache.caches.test_alpha.ttl_seconds must not be negative",
		},
		"unknown type": {
			cfg:     config.CacheConfig{Enabled: &disabledSetting, Type: "redis"},
			message: "is not supported",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			settings, err := Configure(tc.cfg)

			assert.ErrorContains(t, err, tc.message)
			assert.Nil(t, settings)
			_, found := alphaCache.Get(ctx, "k")
			assert.True(t, found, "a refused configuration must not change any cache")
		})
	}
}

func TestTheErrorForAnUnknownNameListsTheKnownNames(t *testing.T) {
	_, err := Configure(config.CacheConfig{Caches: map[string]config.CacheEntryConfig{"nope": {}}})

	assert.ErrorContains(t, err, "test_alpha, test_beta")
}

func TestAStandaloneCacheIsNotConfigured(t *testing.T) {
	standalone := NewStandalone[string](time.Hour)
	configureForTest(t, config.CacheConfig{Enabled: &disabledSetting})

	standalone.Set(ctx, "k", "v")
	value, found := standalone.Get(ctx, "k")
	assert.True(t, found)
	assert.Equal(t, "v", value)
	enabled, ttl := standalone.settings()
	assert.True(t, enabled)
	assert.Equal(t, time.Hour, ttl)
}

func TestDeleteAndClearWorkOnTheConfiguredType(t *testing.T) {
	configureForTest(t, config.CacheConfig{Type: TypeInMemory})
	alphaCache.Set(ctx, "a", "1")
	alphaCache.Set(ctx, "b", "2")

	alphaCache.Delete(ctx, "a")
	_, found := alphaCache.Get(ctx, "a")
	assert.False(t, found)
	assert.Equal(t, 1, alphaCache.Len())

	alphaCache.Clear(ctx)
	assert.Zero(t, alphaCache.Len())
}
