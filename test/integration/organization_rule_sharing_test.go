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
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	profileService "github.com/wso2/identity-customer-data-service/internal/profile/service"
	sharingModel "github.com/wso2/identity-customer-data-service/internal/sharing/model"
	sharingStore "github.com/wso2/identity-customer-data-service/internal/sharing/store"
	"github.com/wso2/identity-customer-data-service/internal/system/constants"
	unificationModel "github.com/wso2/identity-customer-data-service/internal/unification_rules/model"
)

// ruleSharingFixture is a schemaSharingFixture with two rules in the primary organization: one on
// identity_attributes.email, which every child organization inherits, and one on traits.tier.
type ruleSharingFixture struct {
	*schemaSharingFixture
	emailRule, tierRule string
}

func setUpRuleSharingFixture(t *testing.T) *ruleSharingFixture {
	t.Helper()
	f := &ruleSharingFixture{schemaSharingFixture: setUpSchemaSharingFixture(t)}
	f.emailRule = f.addRule(t, "Email", "identity_attributes.email", 1)
	f.tierRule = f.addRule(t, "Tier", "traits.tier", 2)
	return f
}

// addRule creates an active deterministic rule in the primary organization and returns its ID.
func (f *ruleSharingFixture) addRule(t *testing.T, name, property string, priority int) string {
	t.Helper()
	code, body := f.callPrimary(t, f.primaryToken, http.MethodPost, "/unification-rules", fmt.Sprintf(
		`{"rule_name":%q,"property_name":%q,"priority":%d,"is_active":true,"attribute_type":%q,`+
			`"unification_method":"deterministic"}`, name, property, priority, constants.AttributeTypePrimitiveExact))
	require.Equal(t, http.StatusCreated, code, string(body))
	var rule unificationModel.UnificationRuleAPIResponse
	require.NoError(t, json.Unmarshal(body, &rule))
	require.NotEmpty(t, rule.RuleID)
	return rule.RuleID
}

// childRules returns the rules that the child organization lists, by rule name.
func (f *ruleSharingFixture) childRules(t *testing.T,
	org b2bOrg) map[string]unificationModel.UnificationRuleAPIResponse {
	t.Helper()
	code, body := f.callChild(t, org, f.childToken(t, org), http.MethodGet, "/unification-rules", "")
	require.Equal(t, http.StatusOK, code, string(body))
	var rules []unificationModel.UnificationRuleAPIResponse
	require.NoError(t, json.Unmarshal(body, &rules))
	byName := map[string]unificationModel.UnificationRuleAPIResponse{}
	for _, rule := range rules {
		byName[rule.RuleName] = rule
	}
	return byName
}

func rulePath(ruleID string) string { return "/unification-rules/" + ruleID }

// policyStored reports whether CDS stores the sharing policy.
func policyStored(t *testing.T, policyID string) bool {
	t.Helper()
	policy, err := sharingStore.GetPolicyByID(context.Background(), policyID)
	require.NoError(t, err)
	return policy != nil
}

// Test_Organization_RuleSharing shares the unification rules of the primary organization with its
// child organizations, and unifies profiles in a child organization with a shared rule.
func Test_Organization_RuleSharing(t *testing.T) {
	t.Run("Policy_lifecycle", func(t *testing.T) {
		f := setUpRuleSharingFixture(t)
		policies := rulePath(f.emailRule) + "/sharing-policies"

		code, body := f.callPrimary(t, f.primaryToken, http.MethodPost, policies,
			`{"child_orgs":`+selected(f.a, "org")+`}`)
		require.Equal(t, http.StatusCreated, code, string(body))
		var created sharingModel.PolicyResponse
		require.NoError(t, json.Unmarshal(body, &created))
		assert.Equal(t, "UNIFICATION_RULE", created.ResourceType)
		assert.Equal(t, f.emailRule, created.ResourceID)
		policyPath := policies + "/" + created.ID

		code, body = f.callPrimary(t, f.primaryToken, http.MethodPost, policies, `{"child_orgs":{"mode":"all"}}`)
		assert.Equal(t, http.StatusConflict, code, string(body))
		assert.Equal(t, codeSharePolicyExists, errorCode(t, body))

		code, body = f.callPrimary(t, f.primaryToken, http.MethodGet, policies, "")
		require.Equal(t, http.StatusOK, code, string(body))
		var list sharingModel.PolicyList
		require.NoError(t, json.Unmarshal(body, &list))
		assert.Equal(t, 1, list.TotalResults)

		code, body = f.callPrimary(t, f.primaryToken, http.MethodPut, policyPath,
			`{"child_orgs":`+selected(f.a, "subtree")+`}`)
		require.Equal(t, http.StatusOK, code, string(body))

		code, body = f.callPrimary(t, f.primaryToken, http.MethodPost, rulePath(uuid.New().String())+
			"/sharing-policies", `{"child_orgs":{"mode":"all"}}`)
		assert.Equal(t, http.StatusNotFound, code, "unknown rule: %s", body)

		code, body = f.callPrimary(t, f.primaryToken, http.MethodDelete, policyPath, "")
		require.Equal(t, http.StatusNoContent, code, string(body))
		code, body = f.callPrimary(t, f.primaryToken, http.MethodGet, policyPath, "")
		assert.Equal(t, http.StatusNotFound, code, string(body))
	})

	t.Run("Child_lists_a_shared_rule_only_when_it_sees_the_attribute", func(t *testing.T) {
		f := setUpRuleSharingFixture(t)
		assert.Empty(t, f.childRules(t, f.a), "nothing is shared yet")

		f.share(t, rulePath(f.emailRule), `{"mode":"all"}`)
		f.share(t, rulePath(f.tierRule), `{"mode":"all"}`)

		// The child inherits the email attribute, so the email rule runs there. It does not see
		// traits.tier, so the tier rule does not run and is not listed.
		rules := f.childRules(t, f.a)
		require.Contains(t, rules, "Email")
		assert.Equal(t, originShared, rules["Email"].Origin)
		assert.Equal(t, f.emailRule, rules["Email"].RuleID)
		assert.NotContains(t, rules, "Tier")

		f.share(t, traitPath(f.tier), `{"mode":"all"}`)
		rules = f.childRules(t, f.a)
		assert.Contains(t, rules, "Tier")
		assert.Contains(t, rules, "Email")

		code, body := f.callChild(t, f.a, f.childToken(t, f.a), http.MethodGet, rulePath(f.emailRule), "")
		assert.Equal(t, http.StatusOK, code, string(body))

		// The primary organization lists its own rules as owned.
		code, body = f.callPrimary(t, f.primaryToken, http.MethodGet, "/unification-rules", "")
		require.Equal(t, http.StatusOK, code, string(body))
		var own []unificationModel.UnificationRuleAPIResponse
		require.NoError(t, json.Unmarshal(body, &own))
		assert.Len(t, own, 2)
		for _, rule := range own {
			assert.Contains(t, []string{originOwned, ""}, rule.Origin, rule.RuleName)
		}
	})

	t.Run("Reach_decides_which_children_list_the_rule", func(t *testing.T) {
		f := setUpRuleSharingFixture(t)
		f.share(t, rulePath(f.emailRule), selected(f.a, "org"))

		assert.Contains(t, f.childRules(t, f.a), "Email")
		assert.Empty(t, f.childRules(t, f.a1))
		assert.Empty(t, f.childRules(t, f.b))
	})

	t.Run("Child_cannot_change_rules", func(t *testing.T) {
		f := setUpRuleSharingFixture(t)
		f.share(t, rulePath(f.emailRule), `{"mode":"all"}`)
		calls := []struct{ method, path, body, guardCode string }{
			{http.MethodPost, "/unification-rules", fmt.Sprintf(`{"rule_name":"Mine","property_name":`+
				`"identity_attributes.email","priority":3,"is_active":true,"attribute_type":%q,`+
				`"unification_method":"deterministic"}`, constants.AttributeTypePrimitiveExact),
				codeSubOrgWriteNotAllowed},
			// A change of a shared rule gets the code of a shared resource, where a change of a shared
			// attribute gets the code of a sub organization write.
			{http.MethodPatch, rulePath(f.emailRule), `{"priority":9}`, codeSharedResourceReadOnly},
			{http.MethodDelete, rulePath(f.emailRule), "", codeSharedResourceReadOnly},
			{http.MethodPost, rulePath(f.emailRule) + "/sharing-policies", `{"child_orgs":{"mode":"all"}}`,
				codeSharedResourceReadOnly},
		}

		for _, call := range calls {
			code, body := f.callChild(t, f.a, f.childToken(t, f.a), call.method, call.path, call.body)
			assert.Equal(t, http.StatusForbidden, code, "%s %s: %s", call.method, call.path, body)
			assert.Equal(t, codeForbidden, errorCode(t, body), "%s %s", call.method, call.path)
		}

		f.grantOrgWriteScopes(t, "unification_rules:create", "unification_rules:update",
			"unification_rules:delete", "unification_rules:share_update")
		for _, call := range calls {
			code, body := f.callChild(t, f.a, f.childToken(t, f.a), call.method, call.path, call.body)
			assert.Equal(t, http.StatusForbidden, code, "%s %s: %s", call.method, call.path, body)
			assert.Equal(t, call.guardCode, errorCode(t, body), "%s %s", call.method, call.path)
		}

		rules := f.childRules(t, f.a)
		require.Contains(t, rules, "Email")
		assert.Equal(t, 1, rules["Email"].Priority)
	})

	t.Run("Child_unifies_its_own_profiles_with_a_shared_rule", func(t *testing.T) {
		f := setUpRuleSharingFixture(t)
		f.share(t, rulePath(f.emailRule), `{"mode":"all"}`)
		code, body := f.callPrimary(t, f.primaryToken, http.MethodPatch, "/config", `{"auto_merge_enabled":true}`)
		require.Equal(t, http.StatusOK, code, string(body))

		ctx := context.Background()
		profiles := profileService.GetProfilesService()
		email := fmt.Sprintf("b2b-%d@example.com", time.Now().UnixNano())
		newProfile := func(orgID string) string {
			created, err := profiles.CreateProfile(ctx, mustUnmarshalProfile(fmt.Sprintf(
				`{"identity_attributes":{"email":%q}}`, email)), orgID)
			require.NoError(t, err, "create a profile in %s: %+v", orgID, err)
			return created.ProfileID
		}
		primaryProfile := newProfile(f.primary.ID)
		siblingProfile := newProfile(f.b.ID)
		first := newProfile(f.a.ID)
		second := newProfile(f.a.ID)

		// The two profiles of A merge into one reference profile of A.
		var reference string
		require.Eventually(t, func() bool {
			one, err := profiles.GetProfile(ctx, first, f.a.ID)
			if err != nil || one == nil || one.MergedTo == nil {
				return false
			}
			two, err := profiles.GetProfile(ctx, second, f.a.ID)
			if err != nil || two == nil || two.MergedTo == nil {
				return false
			}
			reference = one.MergedTo.ProfileID
			return reference != "" && reference == two.MergedTo.ProfileID
		}, 15*time.Second, 100*time.Millisecond, "the profiles of A did not merge")

		code, body = f.callChild(t, f.a, f.childToken(t, f.a), http.MethodGet, "/profiles/"+reference, "")
		require.Equal(t, http.StatusOK, code, string(body))

		// The profiles with the same email in the primary organization and in B stay apart.
		for orgID, profileID := range map[string]string{f.primary.ID: primaryProfile, f.b.ID: siblingProfile} {
			profile, err := profiles.GetProfile(ctx, profileID, orgID)
			require.NoError(t, err)
			require.NotNil(t, profile)
			if profile.MergedTo != nil {
				assert.NotEqual(t, reference, profile.MergedTo.ProfileID, "a profile of %s joined A", orgID)
			}
		}

		// A profile of A is not found on the path of another organization.
		code, body = f.callPrimary(t, f.primaryToken, http.MethodGet, "/profiles/"+reference, "")
		assert.Equal(t, http.StatusNotFound, code, string(body))
		code, body = f.callChild(t, f.b, f.childToken(t, f.b), http.MethodGet, "/profiles/"+reference, "")
		assert.Equal(t, http.StatusNotFound, code, string(body))
		code, body = f.callChild(t, f.a1, f.childToken(t, f.a1), http.MethodGet, "/profiles/"+first, "")
		assert.Equal(t, http.StatusNotFound, code, string(body))
	})

	t.Run("Child_without_a_shared_rule_does_not_unify", func(t *testing.T) {
		// The rules of the primary organization do not run in a child organization until they are
		// shared, so the same profiles stay apart.
		f := setUpRuleSharingFixture(t)
		code, body := f.callPrimary(t, f.primaryToken, http.MethodPatch, "/config", `{"auto_merge_enabled":true}`)
		require.Equal(t, http.StatusOK, code, string(body))

		ctx := context.Background()
		profiles := profileService.GetProfilesService()
		email := fmt.Sprintf("b2b-unshared-%d@example.com", time.Now().UnixNano())
		ids := make([]string, 0, 2)
		for range 2 {
			created, err := profiles.CreateProfile(ctx, mustUnmarshalProfile(fmt.Sprintf(
				`{"identity_attributes":{"email":%q}}`, email)), f.a.ID)
			require.NoError(t, err)
			ids = append(ids, created.ProfileID)
		}

		assert.Never(t, func() bool {
			for _, id := range ids {
				profile, err := profiles.GetProfile(ctx, id, f.a.ID)
				if err == nil && profile != nil && profile.MergedTo != nil {
					return true
				}
			}
			return false
		}, 2*time.Second, 100*time.Millisecond, "the profiles of A merged without a shared rule")
	})

	t.Run("Owner_deletes_a_shared_rule", func(t *testing.T) {
		f := setUpRuleSharingFixture(t)
		policyID := f.share(t, rulePath(f.emailRule), `{"mode":"all"}`)
		require.Contains(t, f.childRules(t, f.a), "Email")

		code, body := f.callPrimary(t, f.primaryToken, http.MethodDelete, rulePath(f.emailRule), "")
		require.Equal(t, http.StatusNoContent, code, string(body))

		assert.False(t, policyStored(t, policyID), "the sharing policy of the deleted rule is stored")
		assert.NotContains(t, f.childRules(t, f.a), "Email")
	})
}
