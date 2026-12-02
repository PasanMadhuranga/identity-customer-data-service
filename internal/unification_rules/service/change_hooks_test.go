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
package service

import (
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	shareModel "github.com/wso2/identity-customer-data-service/internal/sharing/model"
	shareStore "github.com/wso2/identity-customer-data-service/internal/sharing/store"
	"github.com/wso2/identity-customer-data-service/internal/system/constants"
	"github.com/wso2/identity-customer-data-service/internal/unification_rules/model"
)

func recordSharedRuleChanges(t *testing.T) func() []string {
	t.Helper()
	var mu sync.Mutex
	var changed []string
	RegisterSharedRuleChangeFunc(func(c SharedRuleChange) {
		mu.Lock()
		defer mu.Unlock()
		changed = append(changed, fmt.Sprintf("%s %s %s shape=%t deleted=%t", c.OrgID, c.RuleID, c.PropertyName,
			c.KeyShapeChanged, c.Deleted))
	})
	t.Cleanup(func() { RegisterSharedRuleChangeFunc(nil) })
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		got := changed
		changed = nil
		return got
	}
}

func TestOnlyAChangeOfASharedRuleIsReported(t *testing.T) {
	env := newRulesEnv(t)
	svc := &UnificationRuleService{}
	env.mustAdd(t, env.newRule("city", "traits.city", 1))
	env.mustAdd(t, env.newRule("phone", "traits.phone", 2))
	changes := recordSharedRuleChanges(t)

	patch := env.newRule("city", "traits.city", 1)
	patch.IsActive = false
	require.NoError(t, svc.PatchUnificationRule(env.ctx, "rule-city", env.orgID, patch))
	require.NoError(t, svc.DeleteUnificationRule(env.ctx, "rule-phone", env.orgID))
	assert.Empty(t, changes(), "a rule that is not shared runs only in its own organization")

	require.NoError(t, shareStore.CreatePolicy(env.ctx, shareModel.Policy{
		PolicyID: "policy-city", ResourceType: model.SharingResourceType, ResourceID: "rule-city",
		OwningOrgID: env.orgID, InitiatingOrgID: env.orgID,
		Targets: []shareModel.Target{{Scope: shareModel.ScopeAllChildren}},
	}))
	patch.IsActive = true
	require.NoError(t, svc.PatchUnificationRule(env.ctx, "rule-city", env.orgID, patch))
	assert.Equal(t, []string{env.orgID + " rule-city traits.city shape=false deleted=false"}, changes())

	// A change of the method changes the shape of the keys.
	patch.UnificationMethod = constants.UnificationMethodFuzzy
	require.NoError(t, svc.PatchUnificationRule(env.ctx, "rule-city", env.orgID, patch))
	assert.Equal(t, []string{env.orgID + " rule-city traits.city shape=true deleted=false"}, changes())

	require.NoError(t, svc.DeleteUnificationRule(env.ctx, "rule-city", env.orgID))
	assert.Equal(t, []string{env.orgID + " rule-city traits.city shape=false deleted=true"}, changes())
}
