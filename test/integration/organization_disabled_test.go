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
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	adminConfigModel "github.com/wso2/identity-customer-data-service/internal/admin_config/model"
	adminConfigStore "github.com/wso2/identity-customer-data-service/internal/admin_config/store"
	profileSchemaModel "github.com/wso2/identity-customer-data-service/internal/profile_schema/model"
	"github.com/wso2/identity-customer-data-service/internal/system/audit"
	"github.com/wso2/identity-customer-data-service/internal/system/config"
	"github.com/wso2/identity-customer-data-service/internal/system/constants"
	"github.com/wso2/identity-customer-data-service/internal/system/managers"
	systemUtils "github.com/wso2/identity-customer-data-service/internal/system/utils"
	"github.com/wso2/identity-customer-data-service/test/setup"
)

// Test_Organization_Disabled builds the router of the server with organization management off, as a
// deployment without organizations runs it, and checks that no organization path or endpoint is served.
func Test_Organization_Disabled(t *testing.T) {
	t.Cleanup(setUpOrgScopeAuth(t))
	withoutOrgs := config.GetCDSRuntime().Config
	withoutOrgs.OrganizationManagement.Enabled = false
	config.OverrideCDSRuntime(withoutOrgs)

	subOrgResolver, isSubOrgHandle, orgIDOf := systemUtils.SubOrgResolver, systemUtils.IsSubOrgHandle,
		audit.OrgIDOf
	t.Cleanup(func() {
		systemUtils.SubOrgResolver, systemUtils.IsSubOrgHandle, audit.OrgIDOf = subOrgResolver, isSubOrgHandle,
			orgIDOf
	})
	systemUtils.SubOrgResolver, systemUtils.IsSubOrgHandle = nil, nil
	router := http.NewServeMux()
	require.NoError(t, managers.NewServiceManager(router).RegisterServices())

	ctx := context.Background()
	handle := fmt.Sprintf("b2b-off-%d", time.Now().UnixNano())
	org := setup.TestOrg(t, handle)
	require.NoError(t, adminConfigStore.UpdateAdminConfig(ctx, adminConfigModel.AdminConfig{
		OrgID: org.ID, CDSEnabled: true, InitialSchemaSyncDone: true}, org.ID))
	token := orgScopeToken(t, handle, "b2b-off-"+uuid.New().String(), orgScopeAllScopes(t))

	call := func(t *testing.T, method, target, body string) (int, []byte) {
		t.Helper()
		request := httptest.NewRequest(method, target, strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("Content-Type", "application/json")
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		return recorder.Code, recorder.Body.Bytes()
	}
	base := fmt.Sprintf("/t/%s%s/v1", handle, constants.APIBasePath)

	code, body := call(t, http.MethodPost, base+"/profile-schema/traits",
		`[{"attribute_name":"traits.city","value_type":"string","merge_strategy":"combine"}]`)
	require.Equal(t, http.StatusCreated, code, string(body))
	var attrs []profileSchemaModel.ProfileSchemaAttribute
	require.NoError(t, json.Unmarshal(body, &attrs))
	require.Len(t, attrs, 1)
	city := attrs[0].AttributeID

	t.Run("Child_organization_path_is_not_served", func(t *testing.T) {
		code, body := call(t, http.MethodGet, fmt.Sprintf("/t/%s/o/%s%s/v1/profile-schema", handle,
			uuid.New().String(), constants.APIBasePath), "")
		assert.Equal(t, http.StatusNotFound, code, string(body))
	})

	t.Run("Organization_and_sharing_endpoints_are_not_registered", func(t *testing.T) {
		for _, c := range []struct{ method, path string }{
			{http.MethodPost, "/organizations/sync"},
			{http.MethodGet, "/organizations/sync-status"},
			{http.MethodPost, "/organizations/event-sync"},
			{http.MethodGet, "/organizations/access-policies"},
			{http.MethodPost, "/organizations/access-policies"},
			{http.MethodGet, "/profile-schema/traits/" + city + "/sharing-policies"},
			{http.MethodPost, "/profile-schema/traits/" + city + "/sharing-policies"},
			{http.MethodGet, "/unification-rules/" + uuid.New().String() + "/sharing-policies"},
			{http.MethodPost, "/unification-rules/" + uuid.New().String() + "/sharing-policies"},
		} {
			code, body := call(t, c.method, base+c.path, `{"child_orgs":{"mode":"all"}}`)
			assert.Contains(t, []int{http.StatusNotFound, http.StatusMethodNotAllowed}, code,
				"%s %s: %d %s", c.method, c.path, code, body)
		}
	})

	t.Run("Schema_works_without_organizations", func(t *testing.T) {
		code, body := call(t, http.MethodGet, base+"/profile-schema/traits/"+city, "")
		require.Equal(t, http.StatusOK, code, string(body))
		var attr profileSchemaModel.ProfileSchemaAttribute
		require.NoError(t, json.Unmarshal(body, &attr))
		assert.Empty(t, attr.Origin, "no origin without organizations")

		code, body = call(t, http.MethodDelete, base+"/profile-schema/traits/"+city, "")
		assert.Equal(t, http.StatusNoContent, code, string(body))
		code, body = call(t, http.MethodGet, base+"/profile-schema/traits/"+city, "")
		assert.Equal(t, http.StatusNotFound, code, string(body))
	})
}
