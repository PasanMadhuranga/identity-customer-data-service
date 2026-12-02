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
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wso2/identity-customer-data-service/internal/sharing/model"
	"github.com/wso2/identity-customer-data-service/internal/system/database"
	"github.com/wso2/identity-customer-data-service/internal/system/database/provider"
	"github.com/wso2/identity-customer-data-service/internal/system/log"
	"github.com/wso2/identity-customer-data-service/test/setup"
)

func TestDeletePoliciesOfResourcesDeletesOnlyThePoliciesOfTheResources(t *testing.T) {
	require.NoError(t, log.Init("ERROR"))
	testDB, err := setup.SetupTestSQLite()
	require.NoError(t, err)
	provider.SetTestDB(testDB.DB, database.TypeSQLite)
	t.Cleanup(func() {
		provider.SetTestDB(nil, "")
		testDB.Terminate()
	})
	ctx := context.Background()
	create := func(resourceType, resourceID string) {
		require.NoError(t, CreatePolicy(ctx, model.Policy{
			PolicyID:        resourceType + "-" + resourceID,
			ResourceType:    resourceType,
			ResourceID:      resourceID,
			OwningOrgID:     "owner",
			InitiatingOrgID: "owner",
			Targets: []model.Target{{Scope: model.ScopeAllChildren, OrgID: "owner"},
				{Scope: model.ScopeOrg, OrgID: "child"}},
		}))
	}
	// More resource IDs than one statement lists, with a policy in the first and in the last batch.
	resourceIDs := make([]string, 0, 2*resourceIDsPerQuery+1)
	for i := 0; i < cap(resourceIDs); i++ {
		resourceIDs = append(resourceIDs, fmt.Sprintf("attr-%d", i))
	}
	first, last := resourceIDs[0], resourceIDs[len(resourceIDs)-1]
	create("SCHEMA_ATTRIBUTE", first)
	create("SCHEMA_ATTRIBUTE", last)
	create("SCHEMA_ATTRIBUTE", "kept")
	create("UNIFICATION_RULE", first)

	require.NoError(t, DeletePoliciesOfResources(ctx, "SCHEMA_ATTRIBUTE", resourceIDs))

	for _, id := range []string{first, last} {
		p, err := GetPolicy(ctx, "SCHEMA_ATTRIBUTE", id, "owner")
		require.NoError(t, err)
		assert.Nil(t, p, "the policy of %s", id)
	}
	kept, err := GetPolicy(ctx, "SCHEMA_ATTRIBUTE", "kept", "owner")
	require.NoError(t, err)
	assert.NotNil(t, kept, "the policy of a resource that is not listed")
	otherType, err := GetPolicy(ctx, "UNIFICATION_RULE", first, "owner")
	require.NoError(t, err)
	assert.NotNil(t, otherType, "the policy of a resource of another type with the same ID")
	var targets int
	require.NoError(t, testDB.DB.QueryRow(`SELECT COUNT(*) FROM resource_sharing_policy_target`).Scan(&targets))
	assert.Equal(t, 4, targets, "only the targets of the two policies that stay")

	assert.NoError(t, DeletePoliciesOfResources(ctx, "SCHEMA_ATTRIBUTE", nil))
}
