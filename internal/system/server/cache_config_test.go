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

// The server package links every package that creates a cache, so every cache is registered
// here, as it is in the server.
func TestTheShippedCacheConfigurationMatchesTheDefaults(t *testing.T) {
	t.Cleanup(func() {
		_, err := cache.Configure(config.CacheConfig{})
		require.NoError(t, err)
	})
	defaults, err := cache.Configure(config.CacheConfig{})
	require.NoError(t, err)

	shipped, err := config.LoadConfig("../../..", "config/repository/conf/deployment.yaml")
	require.NoError(t, err)
	settings, err := cache.Configure(shipped.Cache)
	require.NoError(t, err)

	assert.Equal(t, defaults, settings,
		"the shipped deployment.yaml must document the default of every cache")
	assert.Len(t, shipped.Cache.Caches, len(defaults), "the shipped deployment.yaml must list every cache")
}
