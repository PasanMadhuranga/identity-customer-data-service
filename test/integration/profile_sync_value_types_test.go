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
	"encoding/base64"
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
	profileService "github.com/wso2/identity-customer-data-service/internal/profile/service"
	profileSchemaModel "github.com/wso2/identity-customer-data-service/internal/profile_schema/model"
	schemaService "github.com/wso2/identity-customer-data-service/internal/profile_schema/service"
	"github.com/wso2/identity-customer-data-service/internal/system/config"
	"github.com/wso2/identity-customer-data-service/internal/system/constants"
	"github.com/wso2/identity-customer-data-service/internal/system/services"
	systemUtils "github.com/wso2/identity-customer-data-service/internal/system/utils"
	"github.com/wso2/identity-customer-data-service/test/setup"
)

const (
	typedSyncAdminUser     = "typed-sync-admin"
	typedSyncAdminPassword = "typed-sync-admin-password"
)

func Test_SyncStoresIdentityClaimsInTheTypesOfTheirAttributes(t *testing.T) {
	ctx := context.Background()
	handle := fmt.Sprintf("typed-sync-%d", time.Now().UnixNano())
	org := setup.TestOrg(t, handle)
	require.NoError(t, adminConfigStore.UpdateAdminConfig(ctx, adminConfigModel.AdminConfig{
		OrgID: org.ID, CDSEnabled: true}, org.ID))
	attributes := map[string]string{
		"email":    constants.StringDataType,
		"age":      constants.IntegerDataType,
		"score":    constants.DecimalDataType,
		"verified": constants.BooleanDataType,
	}
	for name, valueType := range attributes {
		_, err := schemaService.GetProfileSchemaService().AddProfileSchemaAttributesForScope(ctx,
			[]profileSchemaModel.ProfileSchemaAttribute{{
				OrgID: org.ID, AttributeID: uuid.New().String(), AttributeName: "identity_attributes." + name,
				ValueType: valueType, MergeStrategy: "overwrite", Mutability: constants.MutabilityReadWrite,
			}}, constants.IdentityAttributes, org.ID)
		require.NoError(t, err)
	}
	sync := typedSyncRouter(t, handle)
	userID := "typed-sync-user-" + uuid.New().String()

	sync(t, map[string]interface{}{"event": constants.AddUserEvent, "userId": userID, "orgHandle": handle,
		"claims": map[string]interface{}{
			"http://wso2.org/claims/email":    "typed@acme-corp.io",
			"http://wso2.org/claims/age":      "9007199254740991",
			"http://wso2.org/claims/score":    "1.0E-4",
			"http://wso2.org/claims/verified": "false",
		}})

	stored := typedSyncProfile(t, org.ID, userID)
	assert.Equal(t, "typed@acme-corp.io", stored["email"])
	assert.Equal(t, float64(constants.MaxSafeInteger), stored["age"], "the largest safe integer is stored exactly")
	assert.Equal(t, 0.0001, stored["score"])
	assert.Equal(t, false, stored["verified"])

	sync(t, map[string]interface{}{"event": constants.UpdateUserClaimsEvent, "userId": userID, "orgHandle": handle,
		"claims": map[string]interface{}{
			"http://wso2.org/claims/age":      "",
			"http://wso2.org/claims/score":    "1000.0",
			"http://wso2.org/claims/verified": "true",
		}})

	stored = typedSyncProfile(t, org.ID, userID)
	assert.NotContains(t, stored, "age", "a cleared claim removes the attribute")
	assert.Equal(t, float64(1000), stored["score"])
	assert.Equal(t, true, stored["verified"])
	assert.Equal(t, "typed@acme-corp.io", stored["email"])
}

func typedSyncRouter(t *testing.T, handle string) func(*testing.T, map[string]interface{}) {
	t.Helper()
	previous := config.GetCDSRuntime().Config
	updated := previous
	updated.AuthServer.AdminUsername = typedSyncAdminUser
	updated.AuthServer.AdminPassword = typedSyncAdminPassword
	config.OverrideCDSRuntime(updated)
	t.Cleanup(func() { config.OverrideCDSRuntime(previous) })

	router := http.NewServeMux()
	profiles := services.NewProfileService(http.NewServeMux())
	systemUtils.MountTenantDispatcher(router, profiles.Route)
	authorization := "Basic " + base64.StdEncoding.EncodeToString(
		[]byte(typedSyncAdminUser+":"+typedSyncAdminPassword))

	return func(t *testing.T, event map[string]interface{}) {
		t.Helper()
		payload, err := json.Marshal(event)
		require.NoError(t, err)
		request := httptest.NewRequest(http.MethodPost,
			fmt.Sprintf("/t/%s%s/v1/profiles/sync", handle, constants.APIBasePath), strings.NewReader(string(payload)))
		request.Header.Set("Authorization", authorization)
		request.Header.Set("Content-Type", "application/json")
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	}
}

func typedSyncProfile(t *testing.T, orgID, userID string) map[string]interface{} {
	t.Helper()
	profile, err := profileService.GetProfilesService().FindProfileByUserID(context.Background(), userID, orgID)
	require.NoError(t, err)
	require.NotNil(t, profile)
	return profile.IdentityAttributes
}
