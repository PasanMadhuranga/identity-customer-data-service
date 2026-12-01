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

package store

import (
	"context"
	"sync"

	"github.com/wso2/identity-customer-data-service/internal/profile_schema/model"
	"github.com/wso2/identity-customer-data-service/internal/system/cache"
	"github.com/wso2/identity-customer-data-service/internal/system/constants"
)

// ownedSchemaCache caches the schema attributes that each organization owns, by org ID.
var ownedSchemaCache = newSchemaCache(cache.Disabled[[]model.ProfileSchemaAttribute](profileSchemaCacheName))

const profileSchemaCacheName = "profile_schema"

// InitializeCache gets the schema cache from the cache manager.
func InitializeCache(cm cache.CacheManagerInterface) {
	ownedSchemaCache = newSchemaCache(cache.GetCache[[]model.ProfileSchemaAttribute](
		cm, profileSchemaCacheName, constants.ProfileSchemaCacheTTL))
}

type schemaCache struct {
	entries cache.CacheInterface[[]model.ProfileSchemaAttribute]

	// generation increases on each invalidation, so that a read from before a write does not
	// cache old attributes.
	mu         sync.Mutex
	generation uint64
}

func newSchemaCache(entries cache.CacheInterface[[]model.ProfileSchemaAttribute]) *schemaCache {
	return &schemaCache{entries: entries}
}

// get returns a copy of the cached attributes of the organization.
func (c *schemaCache) get(ctx context.Context, orgID string) ([]model.ProfileSchemaAttribute, bool) {
	attrs, found := c.entries.Get(ctx, cache.CacheKey{Key: orgID})
	if !found {
		return nil, false
	}
	return copyAttributes(attrs), true
}

func (c *schemaCache) currentGeneration() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.generation
}

// set caches a copy of the attributes, unless an invalidation happened after readGeneration.
func (c *schemaCache) set(ctx context.Context, orgID string, attrs []model.ProfileSchemaAttribute,
	readGeneration uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.generation != readGeneration {
		return
	}
	_ = c.entries.Set(ctx, cache.CacheKey{Key: orgID}, copyAttributes(attrs))
}

func (c *schemaCache) invalidate(ctx context.Context, orgID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.generation++
	_ = c.entries.Delete(ctx, cache.CacheKey{Key: orgID})
}

func (c *schemaCache) clear(ctx context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.generation++
	_ = c.entries.Clear(ctx)
}

func copyAttributes(attrs []model.ProfileSchemaAttribute) []model.ProfileSchemaAttribute {
	return append(make([]model.ProfileSchemaAttribute, 0, len(attrs)), attrs...)
}

// invalidateOwnedSchema drops the cached attributes of the organization, also when the request
// is cancelled.
func invalidateOwnedSchema(ctx context.Context, orgID string) {
	ownedSchemaCache.invalidate(context.WithoutCancel(ctx), orgID)
}

// InvalidateProfileSchemaCacheOf drops the cached schema attributes of one organization on this node. The cache
// of each node keeps a schema for up to ProfileSchemaCacheTTL, so a reader that must see a change made on
// another node, or made in a transaction that commits after the store invalidated the cache, drops it first.
func InvalidateProfileSchemaCacheOf(ctx context.Context, orgID string) {
	invalidateOwnedSchema(ctx, orgID)
}

// InvalidateProfileSchemaCache drops the cached schema attributes of every organization.
func InvalidateProfileSchemaCache() {
	ownedSchemaCache.clear(context.Background())
}

// GetProfileSchemaAttributesForOrg returns all profile schema attributes that the organization
// owns, and caches them.
func GetProfileSchemaAttributesForOrg(ctx context.Context, orgID string) ([]model.ProfileSchemaAttribute, error) {
	// An organization that CDS does not know gets an empty key, which matches no row.
	if orgID == "" {
		return loadProfileSchemaAttributesForOrg(ctx, orgID)
	}
	if attrs, found := ownedSchemaCache.get(ctx, orgID); found {
		return attrs, nil
	}
	readGeneration := ownedSchemaCache.currentGeneration()
	attrs, err := loadProfileSchemaAttributesForOrg(ctx, orgID)
	if err != nil {
		return nil, err
	}
	ownedSchemaCache.set(ctx, orgID, attrs, readGeneration)
	return attrs, nil
}
