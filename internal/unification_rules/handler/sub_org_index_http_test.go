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

package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wso2/identity-customer-data-service/internal/organization/treechange"
	profileModel "github.com/wso2/identity-customer-data-service/internal/profile/model"
	profileStore "github.com/wso2/identity-customer-data-service/internal/profile/store"
	"github.com/wso2/identity-customer-data-service/internal/system/constants"
	"github.com/wso2/identity-customer-data-service/internal/system/jobs"
	"github.com/wso2/identity-customer-data-service/internal/unification_rules/reindex"
)

// childKeys returns the blocking keys of the indexed attribute in the child organization, as
// "profile_id=key_value", sorted.
func (e *handlerEnv) childKeys(t *testing.T) []string {
	t.Helper()
	rows, err := e.db.Query(`SELECT profile_id, key_value FROM blocking_keys WHERE org_id = ? AND attribute_name = ?`,
		ruleChildOrgID, indexedAttribute)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	keys := []string{}
	for rows.Next() {
		var profileID, keyValue string
		require.NoError(t, rows.Scan(&profileID, &keyValue))
		keys = append(keys, profileID+"="+keyValue)
	}
	require.NoError(t, rows.Err())
	sort.Strings(keys)
	return keys
}

func (e *handlerEnv) waitForChildKeys(t *testing.T, want []string) {
	t.Helper()
	var got []string
	if !assert.Eventually(t, func() bool {
		got = e.childKeys(t)
		return assert.ObjectsAreEqual(want, got)
	}, indexWait, 20*time.Millisecond) {
		t.Fatalf("index of %s in the child: want %v, got %v", indexedAttribute, want, got)
	}
}

func (e *handlerEnv) insertChildProfile(t *testing.T) string {
	t.Helper()
	now := time.Now().UTC()
	profile := profileModel.Profile{
		ProfileID:          uuid.New().String(),
		OrgID:              ruleChildOrgID,
		Traits:             map[string]interface{}{strings.TrimPrefix(indexedAttribute, "traits."): indexedValue},
		IdentityAttributes: map[string]interface{}{},
		CreatedAt:          now,
		UpdatedAt:          now,
		ProfileStatus:      &profileModel.ProfileStatus{IsReferenceProfile: true},
	}
	require.NoError(t, profileStore.InsertProfile(context.Background(), ruleChildOrgID, profile))
	return profile.ProfileID
}

// TestTheIndexOfASubOrganizationFollowsItsSharedRules covers issue 351: a shared rule runs in the
// sub organizations that it reaches, so their existing profiles must be indexed when it starts to
// run there and their keys removed when it stops.
func TestTheIndexOfASubOrganizationFollowsItsSharedRules(t *testing.T) {
	env := newHandlerEnv(t)
	env.withChild(t)
	reindex.Start()
	jobs.Start()
	t.Cleanup(func() {
		treechange.SetListener(nil)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = jobs.Stop(ctx)
	})
	profile := env.insertChildProfile(t)

	added := env.callAndEnd(t, env.h.AddUnificationRule, http.MethodPost, activeExactRuleBody, nil)
	require.Equal(t, http.StatusCreated, added.Code, added.Body.String())
	rule := decodeRule(t, added)

	// The rule is shared, but the child does not see the attribute yet, so the rule does not run
	// there. Sharing the attribute makes it run, and the existing profile of the child is indexed.
	created := env.callAndEnd(t, env.h.CreateSharingPolicy, http.MethodPost, `{"child_orgs":{"mode":"all"}}`,
		map[string]string{"ruleId": rule.RuleID})
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	var policy struct {
		ID string `json:"id"`
	}
	require.NoError(t, json.Unmarshal(created.Body.Bytes(), &policy))
	env.shareAttribute(t, "attr-"+indexedAttribute)
	env.waitForChildKeys(t, expectedKeys(constants.AttributeTypePrimitiveExact, profile))

	// A change of the attribute type rebuilds the keys in the child.
	patched := env.callAndEnd(t, env.h.PatchUnificationRule, http.MethodPatch,
		`{"attribute_type":"`+constants.AttributeTypePhone+`"}`, map[string]string{"ruleId": rule.RuleID})
	require.Equal(t, http.StatusOK, patched.Code, patched.Body.String())
	env.waitForChildKeys(t, expectedKeys(constants.AttributeTypePhone, profile))

	// When the policy goes, the rule stops to run in the child, and its keys go.
	removed := env.callAndEnd(t, env.h.DeleteSharingPolicy, http.MethodDelete, "",
		map[string]string{"ruleId": rule.RuleID, "policyId": policy.ID})
	require.Equal(t, http.StatusNoContent, removed.Code, removed.Body.String())
	env.waitForChildKeys(t, []string{})
}
