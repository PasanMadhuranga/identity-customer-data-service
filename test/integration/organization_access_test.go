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

	orgModel "github.com/wso2/identity-customer-data-service/internal/organization/model"
	orgStore "github.com/wso2/identity-customer-data-service/internal/organization/store"
	sharingModel "github.com/wso2/identity-customer-data-service/internal/sharing/model"
)

// Error codes of the tree sync and the access policy.
const (
	codeSharePolicyExists      = "CDS-17008"
	codeOrganizationsNotSynced = "CDS-17011"
	codeTreeSyncRunning        = "CDS-17012"
	codeShareBadRequest        = "CDS-17014"
	codeSharePolicyNotFound    = "CDS-17016"
	accessPoliciesPath         = "/organizations/access-policies"
	profileSchemaPath          = "/profile-schema"
)

// storedOrg returns the organization as CDS stores it, or nil.
func storedOrg(t *testing.T, orgID string) *orgModel.Organization {
	t.Helper()
	org, err := orgStore.GetOrganizationByID(context.Background(), orgID)
	require.NoError(t, err)
	return org
}

// Test_Organization_TreeSync syncs the organization tree from the identity provider into CDS.
func Test_Organization_TreeSync(t *testing.T) {
	t.Run("Before_the_first_sync", func(t *testing.T) {
		f := setUpUnsyncedB2BFixture(t)

		status := f.treeSyncStatus(t)
		assert.Equal(t, orgModel.TreeSyncNotSynced, status.State)
		assert.Nil(t, status.LastSyncedAt)
		assert.Nil(t, storedOrg(t, f.a.ID), "a child organization is stored before the sync")

		code, body := f.callPrimary(t, f.primaryToken, http.MethodPost, accessPoliciesPath,
			`{"child_orgs":{"mode":"all"}}`)
		assert.Equal(t, http.StatusBadRequest, code, string(body))
		assert.Equal(t, codeOrganizationsNotSynced, errorCode(t, body))

		code, body = f.callChild(t, f.a, f.childToken(t, f.a), http.MethodGet, profileSchemaPath, "")
		assert.Equal(t, http.StatusNotFound, code, string(body))
		assert.Equal(t, codeOrganizationNotFound, errorCode(t, body))
	})

	t.Run("Sync_stores_the_tree", func(t *testing.T) {
		f := setUpUnsyncedB2BFixture(t)
		f.syncTree(t)

		status := f.treeSyncStatus(t)
		assert.NotNil(t, status.StartedAt)
		assert.NotNil(t, status.LastSyncedAt)
		assert.Empty(t, status.Error)

		primary := storedOrg(t, f.primary.ID)
		require.NotNil(t, primary)
		assert.True(t, primary.IsPrimary())

		for _, want := range []struct {
			org    b2bOrg
			parent string
			state  string
		}{
			{f.a, f.primary.ID, orgModel.StatusActive},
			{f.a1, f.a.ID, orgModel.StatusActive},
			{f.b, f.primary.ID, orgModel.StatusActive},
			{f.c, f.primary.ID, orgModel.StatusDisabled},
		} {
			org := storedOrg(t, want.org.ID)
			require.NotNil(t, org, want.org.Handle)
			assert.Equal(t, want.org.Handle, org.OrgHandle)
			assert.Equal(t, want.parent, org.ParentOrgID, want.org.Handle)
			assert.Equal(t, f.primary.ID, org.PrimaryOrgID, want.org.Handle)
			assert.Equal(t, want.state, org.Status, want.org.Handle)
		}
	})

	t.Run("Sync_marks_an_organization_that_left_the_tree_deleted", func(t *testing.T) {
		f := setUpB2BFixture(t)
		f.grantAccess(t, `{"mode":"all"}`)

		f.idp.Remove(f.b.ID)
		f.syncTree(t)

		org := storedOrg(t, f.b.ID)
		require.NotNil(t, org)
		assert.Equal(t, orgModel.StatusDeleted, org.Status)
		code, body := f.callChild(t, f.b, f.childToken(t, f.b), http.MethodGet, profileSchemaPath, "")
		assert.Equal(t, http.StatusNotFound, code, string(body))
	})

	t.Run("Second_sync_while_one_runs_is_refused", func(t *testing.T) {
		f := setUpUnsyncedB2BFixture(t)
		release := f.idp.Block()
		t.Cleanup(release)

		code, body := f.callPrimary(t, f.primaryToken, http.MethodPost, "/organizations/sync", "")
		require.Equal(t, http.StatusAccepted, code, string(body))
		assert.Equal(t, orgModel.TreeSyncSyncing, f.treeSyncStatus(t).State)

		code, body = f.callPrimary(t, f.primaryToken, http.MethodPost, "/organizations/sync", "")
		assert.Equal(t, http.StatusConflict, code, string(body))
		assert.Equal(t, codeTreeSyncRunning, errorCode(t, body))

		release()
		f.waitForTreeSync(t, orgModel.TreeSyncSynced)
		assert.NotNil(t, storedOrg(t, f.a1.ID))
	})
}

// Test_Organization_AccessPolicy manages the organization access policy of the primary organization,
// which selects the child organizations that can use CDS.
func Test_Organization_AccessPolicy(t *testing.T) {
	t.Run("Lifecycle", func(t *testing.T) {
		f := setUpB2BFixture(t)

		code, body := f.callPrimary(t, f.primaryToken, http.MethodPost, accessPoliciesPath,
			`{"child_orgs":`+selected(f.a, "org")+`}`)
		require.Equal(t, http.StatusCreated, code, string(body))
		var created sharingModel.OrgAccessResponse
		require.NoError(t, json.Unmarshal(body, &created))
		require.NotEmpty(t, created.ID)
		assert.Equal(t, f.primary.ID, created.OwningOrgID)
		assert.Equal(t, f.primary.ID, created.InitiatingOrgID)
		assert.Equal(t, sharingModel.ChildOrgs{Mode: "selected",
			Orgs: []sharingModel.ChildOrg{{OrgID: f.a.ID, Reach: "org"}}}, created.ChildOrgs)
		policyPath := accessPoliciesPath + "/" + created.ID

		code, body = f.callPrimary(t, f.primaryToken, http.MethodPost, accessPoliciesPath,
			`{"child_orgs":{"mode":"all"}}`)
		assert.Equal(t, http.StatusConflict, code, string(body))
		assert.Equal(t, codeSharePolicyExists, errorCode(t, body))

		code, body = f.callPrimary(t, f.primaryToken, http.MethodGet, accessPoliciesPath, "")
		require.Equal(t, http.StatusOK, code, string(body))
		var list sharingModel.OrgAccessList
		require.NoError(t, json.Unmarshal(body, &list))
		assert.Equal(t, 1, list.TotalResults)
		require.Len(t, list.Policies, 1)
		assert.Equal(t, created.ID, list.Policies[0].ID)

		code, body = f.callPrimary(t, f.primaryToken, http.MethodGet, policyPath, "")
		require.Equal(t, http.StatusOK, code, string(body))

		updatedOrgs := sharingModel.ChildOrgs{Mode: "selected", Orgs: []sharingModel.ChildOrg{
			{OrgID: f.a.ID, Reach: "subtree"}, {OrgID: f.b.ID, Reach: "org"}}}
		update, err := json.Marshal(sharingModel.PolicyRequest{ChildOrgs: &updatedOrgs})
		require.NoError(t, err)
		code, body = f.callPrimary(t, f.primaryToken, http.MethodPut, policyPath, string(update))
		require.Equal(t, http.StatusOK, code, string(body))
		var updated sharingModel.OrgAccessResponse
		require.NoError(t, json.Unmarshal(body, &updated))
		assert.Equal(t, created.ID, updated.ID)
		assert.ElementsMatch(t, updatedOrgs.Orgs, updated.ChildOrgs.Orgs)

		// An update keeps the mode. Changing it needs a delete and a new policy.
		code, body = f.callPrimary(t, f.primaryToken, http.MethodPut, policyPath, `{"child_orgs":{"mode":"all"}}`)
		assert.Equal(t, http.StatusBadRequest, code, string(body))
		assert.Equal(t, codeShareBadRequest, errorCode(t, body))

		code, body = f.callPrimary(t, f.primaryToken, http.MethodGet, accessPoliciesPath+"/"+uuid.New().String(), "")
		assert.Equal(t, http.StatusNotFound, code, string(body))
		assert.Equal(t, codeSharePolicyNotFound, errorCode(t, body))

		code, body = f.callPrimary(t, f.primaryToken, http.MethodDelete, policyPath, "")
		require.Equal(t, http.StatusNoContent, code, string(body))

		code, body = f.callPrimary(t, f.primaryToken, http.MethodGet, policyPath, "")
		assert.Equal(t, http.StatusNotFound, code, string(body))
		code, body = f.callPrimary(t, f.primaryToken, http.MethodGet, accessPoliciesPath, "")
		require.Equal(t, http.StatusOK, code, string(body))
		require.NoError(t, json.Unmarshal(body, &list))
		assert.Zero(t, list.TotalResults)
	})

	t.Run("Invalid_policies_are_refused", func(t *testing.T) {
		f := setUpB2BFixture(t)
		unknown := uuid.New().String()
		for name, childOrgs := range map[string]string{
			"no_mode":            `{}`,
			"unknown_mode":       `{"mode":"some"}`,
			"all_with_orgs":      fmt.Sprintf(`{"mode":"all","orgs":[{"org_id":%q,"reach":"org"}]}`, f.a.ID),
			"selected_with_none": `{"mode":"selected","orgs":[]}`,
			"no_org_id":          `{"mode":"selected","orgs":[{"reach":"org"}]}`,
			"no_reach":           fmt.Sprintf(`{"mode":"selected","orgs":[{"org_id":%q}]}`, f.a.ID),
			"unknown_reach":      fmt.Sprintf(`{"mode":"selected","orgs":[{"org_id":%q,"reach":"tree"}]}`, f.a.ID),
			"same_org_twice": fmt.Sprintf(`{"mode":"selected","orgs":[{"org_id":%q,"reach":"org"},`+
				`{"org_id":%q,"reach":"subtree"}]}`, f.a.ID, f.a.ID),
			"not_a_direct_child": selected(f.a1, "org"),
			"disabled_child":     selected(f.c, "org"),
			"unknown_org":        fmt.Sprintf(`{"mode":"selected","orgs":[{"org_id":%q,"reach":"org"}]}`, unknown),
			"primary_itself":     selected(f.primary, "org"),
		} {
			code, body := f.callPrimary(t, f.primaryToken, http.MethodPost, accessPoliciesPath,
				`{"child_orgs":`+childOrgs+`}`)
			assert.Equal(t, http.StatusBadRequest, code, "%s: %s", name, body)
			assert.Equal(t, codeShareBadRequest, errorCode(t, body), name)
		}

		for name, body := range map[string]string{
			"no_child_orgs": `{}`,
			"not_json":      `{"child_orgs":`,
		} {
			code, response := f.callPrimary(t, f.primaryToken, http.MethodPost, accessPoliciesPath, body)
			assert.Equal(t, http.StatusBadRequest, code, "%s: %s", name, response)
			assert.Equal(t, codeShareBadRequest, errorCode(t, response), name)
		}

		// Nothing was stored, so a valid policy can still be created.
		f.grantAccess(t, `{"mode":"all"}`)
	})

	t.Run("Reach_org_leaves_out_the_grandchild_until_it_is_changed_to_subtree", func(t *testing.T) {
		f := setUpB2BFixture(t)
		policyID := f.grantAccess(t, selected(f.a, "org"))

		code, body := f.callChild(t, f.a, f.childToken(t, f.a), http.MethodGet, profileSchemaPath, "")
		assert.Equal(t, http.StatusOK, code, string(body))
		code, body = f.callChild(t, f.a1, f.childToken(t, f.a1), http.MethodGet, profileSchemaPath, "")
		assert.Equal(t, http.StatusBadRequest, code, string(body))
		assert.Equal(t, codeCDSNotEnabled, errorCode(t, body))

		code, body = f.callPrimary(t, f.primaryToken, http.MethodPut, accessPoliciesPath+"/"+policyID,
			`{"child_orgs":`+selected(f.a, "subtree")+`}`)
		require.Equal(t, http.StatusOK, code, string(body))

		code, body = f.callChild(t, f.a1, f.childToken(t, f.a1), http.MethodGet, profileSchemaPath, "")
		assert.Equal(t, http.StatusOK, code, string(body))
	})

	t.Run("Mode_all_reaches_an_organization_created_later", func(t *testing.T) {
		f := setUpB2BFixture(t)
		f.grantAccess(t, `{"mode":"all"}`)

		late := b2bOrg{ID: uuid.New().String(), Handle: fmt.Sprintf("b2b-late-%d", time.Now().UnixNano())}
		f.idp.Put(idpOrg(late, "Late", f.a1.ID, orgModel.StatusActive))
		code, body := f.sendEvent(t, orgModel.EventOrgCreated, late.ID)
		require.Equal(t, http.StatusNoContent, code, string(body))

		code, body = f.callChild(t, late, f.childToken(t, late), http.MethodGet, profileSchemaPath, "")
		assert.Equal(t, http.StatusOK, code, string(body))
	})
}
