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
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	orgModel "github.com/wso2/identity-customer-data-service/internal/organization/model"
	"github.com/wso2/identity-customer-data-service/internal/system/constants"
	"github.com/wso2/identity-customer-data-service/test/setup"
)

// Error codes of the organization paths.
const (
	codeForbidden              = "CDS-10003"
	codeUnauthorized           = "CDS-10002"
	codeCDSNotEnabled          = "CDS-16001"
	codeOrganizationNotFound   = "CDS-17006"
	codeSubOrgConfigNotAllowed = "CDS-17007"
	codeOrgPathNotSupported    = "CDS-17009"
)

// Test_Organization_Path calls CDS on the path of a child organization,
// /t/{primary_handle}/o/{org_id}/cds/api/v1/..., through the dispatcher, the authentication and the
// authorization of the server, with the scopes of the shipped configuration. The access policy
// selects A with its subtree.
func Test_Organization_Path(t *testing.T) {
	f := setUpB2BFixture(t)
	f.grantAccess(t, selected(f.a, "subtree"))

	t.Run("Child_in_the_access_policy_reads_its_schema", func(t *testing.T) {
		status, body := f.callChild(t, f.a, f.childToken(t, f.a), http.MethodGet, "/profile-schema", "")
		assert.Equal(t, http.StatusOK, status, string(body))
	})

	t.Run("Subtree_reach_includes_the_grandchild", func(t *testing.T) {
		status, body := f.callChild(t, f.a1, f.childToken(t, f.a1), http.MethodGet, "/profile-schema", "")
		assert.Equal(t, http.StatusOK, status, string(body))
	})

	t.Run("Token_of_another_organization_is_refused", func(t *testing.T) {
		for name, token := range map[string]string{
			"grandchild": f.childToken(t, f.a1),
			"sibling":    f.childToken(t, f.b),
			"primary":    f.primaryToken,
		} {
			status, body := f.callChild(t, f.a, token, http.MethodGet, "/profile-schema", "")
			assert.Equal(t, http.StatusUnauthorized, status, "%s token: %s", name, body)
			assert.Equal(t, codeUnauthorized, errorCode(t, body), name)
		}
	})

	t.Run("Child_token_is_refused_on_the_primary_path", func(t *testing.T) {
		status, body := f.callPrimary(t, f.childToken(t, f.a), http.MethodGet, "/profile-schema", "")
		assert.Equal(t, http.StatusUnauthorized, status, string(body))
	})

	t.Run("Child_outside_the_access_policy_cannot_use_CDS", func(t *testing.T) {
		status, body := f.callChild(t, f.b, f.childToken(t, f.b), http.MethodGet, "/profile-schema", "")
		assert.Equal(t, http.StatusBadRequest, status, string(body))
		assert.Equal(t, codeCDSNotEnabled, errorCode(t, body))
	})

	t.Run("Disabled_child_cannot_use_CDS", func(t *testing.T) {
		status, body := f.callChild(t, f.c, f.childToken(t, f.c), http.MethodGet, "/profile-schema", "")
		assert.Equal(t, http.StatusBadRequest, status, string(body))
		assert.Equal(t, codeCDSNotEnabled, errorCode(t, body))
	})

	t.Run("Unknown_organization_is_not_found", func(t *testing.T) {
		unknown := uuid.New().String()
		status, body := f.callChildID(t, unknown, f.token(t, map[string]interface{}{constants.OrgIDClaim: unknown}),
			http.MethodGet, "/profile-schema", "")
		assert.Equal(t, http.StatusNotFound, status, string(body))
		assert.Equal(t, codeOrganizationNotFound, errorCode(t, body))
	})

	t.Run("Primary_organization_on_a_child_path_is_not_found", func(t *testing.T) {
		status, body := f.callChildID(t, f.primary.ID, f.token(t, map[string]interface{}{
			constants.OrgIDClaim: f.primary.ID}), http.MethodGet, "/profile-schema", "")
		assert.Equal(t, http.StatusNotFound, status, string(body))
		assert.Equal(t, codeOrganizationNotFound, errorCode(t, body))
	})

	t.Run("Child_under_another_primary_organization_is_not_found", func(t *testing.T) {
		otherHandle := fmt.Sprintf("b2b-other-root-%d", time.Now().UnixNano())
		setup.TestOrg(t, otherHandle)
		target := fmt.Sprintf("/t/%s/o/%s%s/v1/profile-schema", otherHandle, f.a.ID, constants.APIBasePath)
		status, body := f.send(t, target, "Bearer "+f.childToken(t, f.a), http.MethodGet, "")
		assert.Equal(t, http.StatusNotFound, status, string(body))
		assert.Equal(t, codeOrganizationNotFound, errorCode(t, body))
	})

	t.Run("Child_handle_on_the_primary_path_is_refused", func(t *testing.T) {
		target := fmt.Sprintf("/t/%s%s/v1/profile-schema", f.a.Handle, constants.APIBasePath)
		status, body := f.send(t, target, "Bearer "+f.token(t, map[string]interface{}{
			constants.OrgHandleClaim: f.a.Handle}), http.MethodGet, "")
		assert.Equal(t, http.StatusBadRequest, status, string(body))
		assert.Equal(t, codeOrgPathNotSupported, errorCode(t, body))
	})

	t.Run("Token_without_the_org_scope_is_forbidden", func(t *testing.T) {
		// internal_cds_profile_schema_view authorizes the primary organization only. A child
		// organization needs internal_org_cds_profile_schema_view.
		token := f.token(t, map[string]interface{}{
			constants.OrgIDClaim: f.a.ID,
			"scope":              "internal_cds_profile_schema_view",
		})
		status, body := f.callChild(t, f.a, token, http.MethodGet, "/profile-schema", "")
		assert.Equal(t, http.StatusForbidden, status, string(body))
		assert.Equal(t, codeForbidden, errorCode(t, body))
	})

	t.Run("Config_update_is_forbidden_in_a_child", func(t *testing.T) {
		// The shipped configuration has no org:admin_config:update scope, so the authorization
		// refuses the update before the handler sees it.
		status, body := f.callChild(t, f.a, f.childToken(t, f.a), http.MethodPatch, "/config",
			`{"cds_enabled":false}`)
		assert.Equal(t, http.StatusForbidden, status, string(body))
		assert.Equal(t, codeForbidden, errorCode(t, body))
	})

	t.Run("Organization_endpoints_are_refused_in_a_child", func(t *testing.T) {
		token := f.childToken(t, f.a)
		for _, call := range []struct{ method, path, body string }{
			{http.MethodPost, "/organizations/sync", ""},
			{http.MethodGet, "/organizations/sync-status", ""},
			{http.MethodGet, "/organizations/access-policies", ""},
			{http.MethodPost, "/organizations/access-policies", `{"child_orgs":{"mode":"all"}}`},
		} {
			status, body := f.callChild(t, f.a, token, call.method, call.path, call.body)
			assert.Equal(t, http.StatusBadRequest, status, "%s %s: %s", call.method, call.path, body)
			assert.Equal(t, codeSubOrgConfigNotAllowed, errorCode(t, body), "%s %s", call.method, call.path)
		}
	})

	t.Run("Child_reads_the_config_of_the_primary_organization", func(t *testing.T) {
		status, body := f.callChild(t, f.a, f.childToken(t, f.a), http.MethodGet, "/config", "")
		require.Equal(t, http.StatusOK, status, string(body))
		var cfg struct {
			CDSEnabled bool `json:"cds_enabled"`
		}
		require.NoError(t, json.Unmarshal(body, &cfg))
		assert.True(t, cfg.CDSEnabled)
	})
}

// Test_Organization_Path_AccessLoss checks that a child organization loses CDS when the primary
// organization deletes the access policy, and when it disables CDS.
func Test_Organization_Path_AccessLoss(t *testing.T) {
	t.Run("Deleting_the_access_policy", func(t *testing.T) {
		f := setUpB2BFixture(t)
		policyID := f.grantAccess(t, `{"mode":"all"}`)
		token := f.childToken(t, f.b)

		status, body := f.callChild(t, f.b, token, http.MethodGet, "/profile-schema", "")
		require.Equal(t, http.StatusOK, status, string(body))

		status, body = f.callPrimary(t, f.primaryToken, http.MethodDelete,
			"/organizations/access-policies/"+policyID, "")
		require.Equal(t, http.StatusNoContent, status, string(body))

		status, body = f.callChild(t, f.b, token, http.MethodGet, "/profile-schema", "")
		assert.Equal(t, http.StatusBadRequest, status, string(body))
		assert.Equal(t, codeCDSNotEnabled, errorCode(t, body))
	})

	t.Run("Disabling_CDS_in_the_primary_organization", func(t *testing.T) {
		f := setUpB2BFixture(t)
		f.grantAccess(t, `{"mode":"all"}`)
		token := f.childToken(t, f.b)

		status, body := f.callChild(t, f.b, token, http.MethodGet, "/profile-schema", "")
		require.Equal(t, http.StatusOK, status, string(body))

		status, body = f.callPrimary(t, f.primaryToken, http.MethodPatch, "/config", `{"cds_enabled":false}`)
		require.Equal(t, http.StatusOK, status, string(body))

		status, body = f.callChild(t, f.b, token, http.MethodGet, "/profile-schema", "")
		assert.Equal(t, http.StatusBadRequest, status, string(body))
		assert.Equal(t, codeCDSNotEnabled, errorCode(t, body))

		// Disabling CDS resets the tree sync, so the tree must be synced again after CDS is enabled.
		status, body = f.callPrimary(t, f.primaryToken, http.MethodPatch, "/config", `{"cds_enabled":true}`)
		require.Equal(t, http.StatusOK, status, string(body))
		f.waitForTreeSync(t, orgModel.TreeSyncNotSynced)
	})
}
