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

// ownedSchemaCache holds the schema attributes that each organization owns, keyed by org ID.
//
// Every profile write reads the whole schema of its organization at least twice (validation and
// the unification rules), and every unification job reads it again, while the schema changes only
// on admin writes and identity attribute syncs. Every write in this package invalidates the entry
// of its organization on this instance; the TTL bounds how long another instance may serve the
// old attributes. It keeps nothing until InitializeCache runs.
var ownedSchemaCache = newSchemaCache(cache.Disabled[[]model.ProfileSchemaAttribute](profileSchemaCacheName))

// profileSchemaCacheName is the name of the cache in the cache section of the configuration.
const profileSchemaCacheName = "profile_schema"

// InitializeCache gets the schema cache from the cache manager. The server calls it at start.
func InitializeCache(cm cache.CacheManagerInterface) {
	ownedSchemaCache = newSchemaCache(cache.GetCache[[]model.ProfileSchemaAttribute](
		cm, profileSchemaCacheName, constants.ProfileSchemaCacheTTL))
}

type schemaCache struct {
	entries cache.CacheInterface[[]model.ProfileSchemaAttribute]

	// mu orders the fill of an entry against its invalidation. generation increases on every
	// invalidation, so a read that started before a write cannot put the attributes it read
	// before the write into the cache after the write invalidated it.
	mu         sync.Mutex
	generation uint64
}

func newSchemaCache(entries cache.CacheInterface[[]model.ProfileSchemaAttribute]) *schemaCache {
	return &schemaCache{entries: entries}
}

// get returns a copy of the cached attributes of the organization. The caller may change the
// returned slice and its elements; the SubAttributes and CanonicalValues slices are shared and
// must not be changed.
func (c *schemaCache) get(ctx context.Context, orgID string) ([]model.ProfileSchemaAttribute, bool) {
	attrs, found := c.entries.Get(ctx, cache.CacheKey{Key: orgID})
	if !found {
		return nil, false
	}
	return copyAttributes(attrs), true
}

// currentGeneration returns the generation that a read records before it queries the database.
func (c *schemaCache) currentGeneration() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.generation
}

// set caches a copy of the attributes, unless an invalidation happened after the read recorded
// readGeneration.
func (c *schemaCache) set(ctx context.Context, orgID string, attrs []model.ProfileSchemaAttribute,
	readGeneration uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.generation != readGeneration {
		return
	}
	_ = c.entries.Set(ctx, cache.CacheKey{Key: orgID}, copyAttributes(attrs))
}

// invalidate drops the cached attributes of the organization.
func (c *schemaCache) invalidate(ctx context.Context, orgID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.generation++
	_ = c.entries.Delete(ctx, cache.CacheKey{Key: orgID})
}

// clear drops the cached attributes of every organization.
func (c *schemaCache) clear(ctx context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.generation++
	_ = c.entries.Clear(ctx)
}

func copyAttributes(attrs []model.ProfileSchemaAttribute) []model.ProfileSchemaAttribute {
	return append(make([]model.ProfileSchemaAttribute, 0, len(attrs)), attrs...)
}

// invalidateOwnedSchema drops the cached attributes of the organization on this instance. Each
// write calls it with defer, so that the entry is dropped after the write, also when it fails. It
// does not use the cancellation of the request: a request that ends must still drop the entry.
func invalidateOwnedSchema(ctx context.Context, orgID string) {
	ownedSchemaCache.invalidate(context.WithoutCancel(ctx), orgID)
}

// InvalidateProfileSchemaCache drops the cached schema attributes of every organization on this
// instance. It is for tests and tools that write the profile_schema table directly.
func InvalidateProfileSchemaCache() {
	ownedSchemaCache.clear(context.Background())
}

// GetProfileSchemaAttributesForOrg returns all profile schema attributes that the organization
// owns. The result is cached on this instance for constants.ProfileSchemaCacheTTL.
func GetProfileSchemaAttributesForOrg(ctx context.Context, orgID string) ([]model.ProfileSchemaAttribute, error) {
	// An organization that CDS does not know gets an empty key, which matches no row. It is not
	// cached.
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
