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
	adminConfigService "github.com/wso2/identity-customer-data-service/internal/admin_config/service"
	irStore "github.com/wso2/identity-customer-data-service/internal/identity_resolution/store"
	orgService "github.com/wso2/identity-customer-data-service/internal/organization/service"
	schemaStore "github.com/wso2/identity-customer-data-service/internal/profile_schema/store"
	"github.com/wso2/identity-customer-data-service/internal/system/cache"
	rulesStore "github.com/wso2/identity-customer-data-service/internal/unification_rules/store"
)

// InitializeCaches gives the cache manager to every package that has a cache. A package keeps
// nothing in its cache until it gets the manager. The server calls it at start, and the
// integration tests call it as the server does.
func InitializeCaches(cm cache.CacheManagerInterface) {
	adminConfigService.InitializeCache(cm)
	irStore.InitializeCache(cm)
	orgService.InitializeCache(cm)
	schemaStore.InitializeCache(cm)
	rulesStore.InitializeCache(cm)
}
