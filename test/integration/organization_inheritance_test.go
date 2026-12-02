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

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	adminConfigModel "github.com/wso2/identity-customer-data-service/internal/admin_config/model"
	appModel "github.com/wso2/identity-customer-data-service/internal/application/model"
	appProvider "github.com/wso2/identity-customer-data-service/internal/application/provider"
	appStore "github.com/wso2/identity-customer-data-service/internal/application/store"
	consentService "github.com/wso2/identity-customer-data-service/internal/consent/service"
	consentStore "github.com/wso2/identity-customer-data-service/internal/consent/store"
	profileService "github.com/wso2/identity-customer-data-service/internal/profile/service"
)

const codeConsentCategoryMandatory = "CDS-14006"

// Test_Organization_Inheritance checks what a child organization takes from its primary organization:
// the mandatory consent category, the configuration, and the applications of its ancestors.
func Test_Organization_Inheritance(t *testing.T) {
	t.Run("Mandatory_consent_category_of_the_primary_organization", func(t *testing.T) {
		f := setUpB2BFixture(t)
		f.grantAccess(t, `{"mode":"all"}`)
		f.addIdentityAttribute(t, "identity_attributes.email")
		ctx := context.Background()
		require.NoError(t, consentService.GetConsentCategoryService().SeedDefaultConsentCategory(ctx, f.primary.ID))
		mandatory, err := consentStore.GetMandatoryConsentCategoryIDs(ctx, f.primary.ID)
		require.NoError(t, err)
		require.NotEmpty(t, mandatory)

		created, err := profileService.GetProfilesService().CreateProfile(ctx, mustUnmarshalProfile(fmt.Sprintf(
			`{"identity_attributes":{"email":%q}}`, fmt.Sprintf("b2b-consent-%d@example.com",
				time.Now().UnixNano()))), f.a.ID)
		require.NoError(t, err)

		// A child organization has no consent category of its own, and still cannot change the
		// consent of the mandatory category of its primary organization.
		body := fmt.Sprintf(`[{"category_identifier":%q,"is_consented":false}]`, mandatory[0])
		code, response := f.callChild(t, f.a, f.childToken(t, f.a), http.MethodPut,
			"/profiles/"+created.ProfileID+"/consents", body)
		assert.Equal(t, http.StatusForbidden, code, string(response))
		assert.Equal(t, codeConsentCategoryMandatory, errorCode(t, response))
	})

	t.Run("Child_follows_the_config_of_the_primary_organization", func(t *testing.T) {
		f := setUpB2BFixture(t)
		f.grantAccess(t, `{"mode":"all"}`)
		code, body := f.callPrimary(t, f.primaryToken, http.MethodPatch, "/config", `{"auto_merge_enabled":true,`+
			`"auto_merge_threshold":0.91,"manual_review_threshold":0.61,"deterministic_match_decisive":false,`+
			`"temporary_profile_retention_days":11,"temporary_profile_cleanup_interval_days":3,`+
			`"cors_allowed_origins":["https://shop.example.com"]}`)
		require.Equal(t, http.StatusOK, code, string(body))

		code, body = f.callChild(t, f.a1, f.childToken(t, f.a1), http.MethodGet, "/config", "")
		require.Equal(t, http.StatusOK, code, string(body))
		var cfg adminConfigModel.AdminConfigAPI
		require.NoError(t, json.Unmarshal(body, &cfg))
		assert.True(t, cfg.CDSEnabled)
		assert.True(t, cfg.AutoMergeEnabled)
		assert.InDelta(t, 0.91, cfg.AutoMergeThreshold, 1e-9)
		assert.InDelta(t, 0.61, cfg.ManualReviewThreshold, 1e-9)
		assert.False(t, cfg.DeterministicMatchDecisive)
		assert.Equal(t, 11, cfg.TemporaryProfileRetentionDays)
		assert.Equal(t, 3, cfg.TemporaryProfileCleanupIntervalDays)
		assert.Equal(t, []string{"https://shop.example.com"}, cfg.CORSAllowedOrigins)
	})

	t.Run("Client_ID_resolves_through_the_ancestors_nearest_first", func(t *testing.T) {
		f := setUpB2BFixture(t)
		ctx := context.Background()
		apps := appProvider.NewApplicationProvider().GetApplicationService()
		clientID := fmt.Sprintf("b2b-client-%d", time.Now().UnixNano())
		require.NoError(t, appStore.UpsertApplication(ctx, f.primary.ID, appModel.Application{
			AppID: "primary-app", OrgID: f.primary.ID, ClientID: clientID}))

		for _, org := range []b2bOrg{f.primary, f.a, f.a1, f.b} {
			appID, err := apps.ResolveAppIdentifierByClientID(ctx, org.ID, clientID)
			require.NoError(t, err)
			assert.Equal(t, "primary-app", appID, org.Handle)
		}

		// An application of A with the same client ID is nearer to A and A1, and not to B.
		require.NoError(t, appStore.UpsertApplication(ctx, f.a.ID, appModel.Application{
			AppID: "a-app", OrgID: f.a.ID, ClientID: clientID}))
		for org, want := range map[b2bOrg]string{f.primary: "primary-app", f.a: "a-app", f.a1: "a-app",
			f.b: "primary-app"} {
			appID, err := apps.ResolveAppIdentifierByClientID(ctx, org.ID, clientID)
			require.NoError(t, err)
			assert.Equal(t, want, appID, org.Handle)
		}

		appID, err := apps.ResolveAppIdentifierByClientID(ctx, f.a1.ID, "b2b-unknown-client")
		require.NoError(t, err)
		assert.Empty(t, appID)
	})
}
