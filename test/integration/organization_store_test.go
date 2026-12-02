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

package integration

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	orgModel "github.com/wso2/identity-customer-data-service/internal/organization/model"
	orgStore "github.com/wso2/identity-customer-data-service/internal/organization/store"
	sharingModel "github.com/wso2/identity-customer-data-service/internal/sharing/model"
	sharingStore "github.com/wso2/identity-customer-data-service/internal/sharing/store"
	"github.com/wso2/identity-customer-data-service/internal/system/config"
)

// withOrganizationManagement turns organization management on until the test ends.
func withOrganizationManagement(t *testing.T) {
	t.Helper()
	previous := config.GetCDSRuntime().Config
	updated := previous
	updated.OrganizationManagement.Enabled = true
	config.OverrideCDSRuntime(updated)
	t.Cleanup(func() { config.OverrideCDSRuntime(previous) })
}

// storeChain stores a primary organization and a chain of descendants below it, each the parent of
// the next, and returns their IDs, the primary organization first.
func storeChain(t *testing.T, name string, descendants int) []string {
	t.Helper()
	ctx := context.Background()
	suffix := time.Now().UnixNano()
	ids := make([]string, 0, descendants+1)
	primaryID := uuid.New().String()
	parentID := ""
	for i := 0; i <= descendants; i++ {
		id := primaryID
		if i > 0 {
			id = uuid.New().String()
		}
		require.NoError(t, orgStore.UpsertOrganization(ctx, orgModel.Organization{
			OrgID: id, OrgHandle: fmt.Sprintf("b2b-%s-%d-%d", name, suffix, i), OrgName: fmt.Sprintf("%s %d", name, i),
			ParentOrgID: parentID, PrimaryOrgID: primaryID, Status: orgModel.StatusActive,
		}))
		ids = append(ids, id)
		parentID = id
	}
	return ids
}

func chainIDs(orgs []orgModel.Organization) []string {
	ids := make([]string, 0, len(orgs))
	for _, org := range orgs {
		ids = append(ids, org.OrgID)
	}
	return ids
}

// Test_Organization_Store runs the organization and sharing statements with data, on the datasource of
// the suite. It is the only test that runs the recursive tree queries of each datasource with rows.
func Test_Organization_Store(t *testing.T) {
	withOrganizationManagement(t)
	ctx := context.Background()

	t.Run("Chain_and_ancestors", func(t *testing.T) {
		ids := storeChain(t, "chain", 4)
		other := storeChain(t, "other", 2)
		leaf := ids[len(ids)-1]

		chain, err := orgStore.GetOrganizationChain(ctx, leaf)
		require.NoError(t, err)
		assert.Equal(t, ids, chainIDs(chain), "the primary organization first")

		ancestors, err := orgStore.GetAncestors(ctx, leaf)
		require.NoError(t, err)
		require.Len(t, ancestors, 4)
		for i, ancestor := range ancestors {
			assert.Equal(t, ids[len(ids)-2-i], ancestor.OrgID, "the parent first")
			assert.Equal(t, i+1, ancestor.Depth)
		}

		chain, err = orgStore.GetOrganizationChain(ctx, ids[0])
		require.NoError(t, err)
		assert.Equal(t, ids[:1], chainIDs(chain), "a primary organization is its own chain")
		ancestors, err = orgStore.GetAncestors(ctx, ids[0])
		require.NoError(t, err)
		assert.Empty(t, ancestors)

		chain, err = orgStore.GetOrganizationChain(ctx, other[2])
		require.NoError(t, err)
		assert.Equal(t, other, chainIDs(chain), "a chain stays in its own tree")

		chain, err = orgStore.GetOrganizationChain(ctx, uuid.New().String())
		require.NoError(t, err)
		assert.Empty(t, chain)

		tree, err := orgStore.GetOrganizationsByPrimaryOrg(ctx, ids[0])
		require.NoError(t, err)
		assert.ElementsMatch(t, ids, chainIDs(tree))
	})

	t.Run("Chain_stops_at_64_hops", func(t *testing.T) {
		ids := storeChain(t, "deep", 70)

		chain, err := orgStore.GetOrganizationChain(ctx, ids[len(ids)-1])
		require.NoError(t, err)
		require.Len(t, chain, 65, "the organization and 64 ancestors")
		assert.Equal(t, ids[len(ids)-65:], chainIDs(chain))
	})

	t.Run("Chain_stops_on_a_cycle", func(t *testing.T) {
		ids := storeChain(t, "cycle", 1)
		// Make the primary organization a child of its own child.
		require.NoError(t, orgStore.UpsertOrganization(ctx, orgModel.Organization{
			OrgID: ids[0], OrgHandle: fmt.Sprintf("b2b-cycle-root-%d", time.Now().UnixNano()), ParentOrgID: ids[1],
			PrimaryOrgID: ids[0], Status: orgModel.StatusActive,
		}))

		chain, err := orgStore.GetOrganizationChain(ctx, ids[1])
		require.NoError(t, err)
		assert.Len(t, chain, 65)
		ancestors, err := orgStore.GetAncestors(ctx, ids[1])
		require.NoError(t, err)
		assert.Len(t, ancestors, 64)
	})

	t.Run("Status_update", func(t *testing.T) {
		ids := storeChain(t, "status", 1)
		require.NoError(t, orgStore.UpdateOrganizationStatus(ctx, ids[1], orgModel.StatusDeleted))

		org, err := orgStore.GetOrganizationByID(ctx, ids[1])
		require.NoError(t, err)
		require.NotNil(t, org)
		assert.Equal(t, orgModel.StatusDeleted, org.Status)
	})

	t.Run("Sharing_policies", func(t *testing.T) {
		ids := storeChain(t, "share", 2)
		primary, child, grandchild := ids[0], ids[1], ids[2]
		other := storeChain(t, "share-other", 1)
		resourceID := uuid.New().String()

		policy := sharingModel.Policy{
			PolicyID: uuid.New().String(), ResourceType: "SCHEMA_ATTRIBUTE", ResourceID: resourceID,
			OwningOrgID: primary, InitiatingOrgID: primary,
			Targets: []sharingModel.Target{{Scope: sharingModel.ScopeOrg, OrgID: child},
				{Scope: sharingModel.ScopeOrgSubtree, OrgID: grandchild}},
		}
		require.NoError(t, sharingStore.CreatePolicy(ctx, policy))

		stored, err := sharingStore.GetPolicyByID(ctx, policy.PolicyID)
		require.NoError(t, err)
		require.NotNil(t, stored)
		assert.Equal(t, resourceID, stored.ResourceID)
		assert.ElementsMatch(t, policy.Targets, stored.Targets)

		byResource, err := sharingStore.GetPolicy(ctx, "SCHEMA_ATTRIBUTE", resourceID, primary)
		require.NoError(t, err)
		require.NotNil(t, byResource)
		assert.Equal(t, policy.PolicyID, byResource.PolicyID)

		replaced := []sharingModel.Target{{Scope: sharingModel.ScopeAllChildren, OrgID: primary}}
		require.NoError(t, sharingStore.ReplaceTargets(ctx, policy.PolicyID, replaced))
		stored, err = sharingStore.GetPolicyByID(ctx, policy.PolicyID)
		require.NoError(t, err)
		assert.Equal(t, replaced, stored.Targets)

		// A second policy of another owner, and one of another resource type.
		otherPolicy := sharingModel.Policy{
			PolicyID: uuid.New().String(), ResourceType: "SCHEMA_ATTRIBUTE", ResourceID: uuid.New().String(),
			OwningOrgID: other[0], InitiatingOrgID: other[0],
			Targets: []sharingModel.Target{{Scope: sharingModel.ScopeAllChildren, OrgID: other[0]}},
		}
		require.NoError(t, sharingStore.CreatePolicy(ctx, otherPolicy))
		rulePolicy := sharingModel.Policy{
			PolicyID: uuid.New().String(), ResourceType: "UNIFICATION_RULE", ResourceID: uuid.New().String(),
			OwningOrgID: primary, InitiatingOrgID: primary,
			Targets: []sharingModel.Target{{Scope: sharingModel.ScopeAllChildren, OrgID: primary}},
		}
		require.NoError(t, sharingStore.CreatePolicy(ctx, rulePolicy))

		byOwners, err := sharingStore.GetPoliciesByOwners(ctx, "SCHEMA_ATTRIBUTE", []string{primary, other[0]})
		require.NoError(t, err)
		owned := map[string]bool{}
		for _, p := range byOwners {
			owned[p.PolicyID] = true
		}
		assert.Equal(t, map[string]bool{policy.PolicyID: true, otherPolicy.PolicyID: true}, owned)

		require.NoError(t, sharingStore.DeletePoliciesOfResource(ctx, "SCHEMA_ATTRIBUTE", resourceID))
		stored, err = sharingStore.GetPolicyByID(ctx, policy.PolicyID)
		require.NoError(t, err)
		assert.Nil(t, stored)
		stored, err = sharingStore.GetPolicyByID(ctx, otherPolicy.PolicyID)
		require.NoError(t, err)
		assert.NotNil(t, stored, "a policy of another resource stays")

		require.NoError(t, sharingStore.DeletePolicy(ctx, rulePolicy.PolicyID))
		stored, err = sharingStore.GetPolicyByID(ctx, rulePolicy.PolicyID)
		require.NoError(t, err)
		assert.Nil(t, stored)
	})
}
