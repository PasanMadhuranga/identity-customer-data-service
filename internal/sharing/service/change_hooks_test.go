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
	"reflect"
	"sync"
	"testing"

	"github.com/wso2/identity-customer-data-service/internal/sharing/model"
)

// recordChanges records the changes that the hooks of the service report.
func recordChanges(t *testing.T) func() []string {
	t.Helper()
	var mu sync.Mutex
	var changed []string
	record := func(change string) {
		mu.Lock()
		defer mu.Unlock()
		changed = append(changed, change)
	}
	RegisterOrgAccessChangeFunc(func(primaryOrgID string) { record("access " + primaryOrgID) })
	RegisterPolicyChangeFunc(func(ownerOrgID, resourceType, resourceID string) {
		record("policy " + ownerOrgID + " " + resourceType + " " + resourceID)
	})
	t.Cleanup(func() {
		RegisterOrgAccessChangeFunc(nil)
		RegisterPolicyChangeFunc(nil)
	})
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		got := changed
		changed = nil
		return got
	}
}

func TestPolicyAndOrganizationAccessChangesAreReported(t *testing.T) {
	tree := testTree()
	ctx := setUpStoredTree(t, tree)
	primary := orgOf(t, tree, "R")
	markSynced(t, ctx, primary)
	changes := recordChanges(t)
	want := []string{"access R"}

	access, err := CreateOrgAccess(ctx, primary, allChildOrgs)
	if err != nil {
		t.Fatalf("create organization access: %v", err)
	}
	if got := changes(); !reflect.DeepEqual(got, want) {
		t.Errorf("create organization access: got %v, want %v", got, want)
	}
	if err := DeleteOrgAccess(ctx, primary, access.ID); err != nil {
		t.Fatalf("delete organization access: %v", err)
	}
	if got := changes(); !reflect.DeepEqual(got, want) {
		t.Errorf("delete organization access: got %v, want %v", got, want)
	}

	policy, err := CreatePolicy(ctx, "UNIFICATION_RULE", "rule-1", primary, allChildOrgs)
	if err != nil {
		t.Fatalf("create policy: %v", err)
	}
	if _, err := UpdatePolicy(ctx, "UNIFICATION_RULE", "rule-1", policy.ID, primary,
		selectedOrgs(model.ReachOrg, "A")); err != nil {
		t.Fatalf("update policy: %v", err)
	}
	if err := DeletePolicy(ctx, "UNIFICATION_RULE", "rule-1", policy.ID, primary); err != nil {
		t.Fatalf("delete policy: %v", err)
	}
	policyChange := "policy R UNIFICATION_RULE rule-1"
	if got := changes(); !reflect.DeepEqual(got, []string{policyChange, policyChange, policyChange}) {
		t.Errorf("policy changes: got %v, want three changes of the rule-1 policy", got)
	}

	// A request that fails changes nothing.
	if _, err := CreatePolicy(ctx, "UNIFICATION_RULE", "rule-2", primary,
		selectedOrgs(model.ReachOrg, "unknown")); err == nil {
		t.Fatal("expected an error for an unknown organization")
	}
	if got := changes(); len(got) != 0 {
		t.Errorf("failed request: got %v, want no change", got)
	}
}
