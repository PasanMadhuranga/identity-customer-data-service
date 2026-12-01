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

package server

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wso2/identity-customer-data-service/internal/system/cache"
	"github.com/wso2/identity-customer-data-service/internal/system/config"
)

// internalCaches are the caches that the shipped deployment.yaml does not list.
var internalCaches = map[string]bool{
	"unknown_org_handles":  true,
	"unknown_cors_handles": true,
	"value_rarity":         true,
	"scim_claim_mappings":  true,
}

// settingsOf returns the setting of each cache for the configuration.
func settingsOf(t *testing.T, cfg config.CacheConfig) []cache.Setting {
	t.Helper()
	cm, err := cache.Initialize(cfg)
	require.NoError(t, err)
	InitializeCaches(cm)
	return cm.Settings()
}

func TestTheServerMakesEveryCache(t *testing.T) {
	names := make([]string, 0, 8)
	for _, s := range settingsOf(t, config.CacheConfig{}) {
		names = append(names, s.Name)
	}

	assert.Equal(t, []string{"cors_origins", "organization_refs", "profile_schema", "scim_claim_mappings",
		"unification_rules", "unknown_cors_handles", "unknown_org_handles", "value_rarity"}, names)
}

func TestTheDefaultSizeOfEachCache(t *testing.T) {
	for _, s := range settingsOf(t, config.CacheConfig{}) {
		expected := cache.DefaultSize
		if s.Name == "value_rarity" {
			expected = 10000
		}
		assert.Equal(t, expected, s.Size, s.Name)
	}
}

func TestTheShippedCacheConfigurationMatchesTheDefaults(t *testing.T) {
	defaults := settingsOf(t, config.CacheConfig{})

	shipped, err := config.LoadConfig("../../..", "config/repository/conf/deployment.yaml")
	require.NoError(t, err)
	settings := settingsOf(t, shipped.Cache)

	assert.Equal(t, defaults, settings,
		"the shipped deployment.yaml must document the default of every cache")

	expected := make([]string, 0, len(defaults))
	listed := make([]string, 0, len(shipped.Cache.Caches))
	for _, s := range defaults {
		if !internalCaches[s.Name] {
			expected = append(expected, s.Name)
		}
	}
	for name := range shipped.Cache.Caches {
		listed = append(listed, name)
	}
	assert.ElementsMatch(t, expected, listed,
		"the shipped deployment.yaml must list every cache that is not internal")
}
