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
	"github.com/stretchr/testify/require"

	consentModel "github.com/wso2/identity-customer-data-service/internal/consent/model"
	consentStore "github.com/wso2/identity-customer-data-service/internal/consent/store"
	profileModel "github.com/wso2/identity-customer-data-service/internal/profile/model"
	profileService "github.com/wso2/identity-customer-data-service/internal/profile/service"
	profileSchema "github.com/wso2/identity-customer-data-service/internal/profile_schema/model"
	schemaStore "github.com/wso2/identity-customer-data-service/internal/profile_schema/store"
	"github.com/wso2/identity-customer-data-service/internal/system/constants"
	"github.com/wso2/identity-customer-data-service/test/setup"
)

// Test_FilterRequiringConsent checks that a filtered listing can require each profile to have
// consented to one of a group of categories, and that a group with no categories selects nothing.
func Test_FilterRequiringConsent(t *testing.T) {
	org := setup.TestOrg(t, fmt.Sprintf("filter-consent-%d", time.Now().UnixNano()))
	ctx := context.Background()
	profileSvc := profileService.GetProfilesService()

	tierID := uuid.New().String()
	require.NoError(t, schemaStore.AddProfileSchemaAttributesForScope(ctx, []profileSchema.ProfileSchemaAttribute{{
		OrgID: org.ID, AttributeID: tierID, AttributeName: "traits.tier",
		ValueType: constants.StringDataType, MergeStrategy: "overwrite", Mutability: constants.MutabilityReadWrite,
	}}, constants.Traits, org.ID))
	category := uuid.New().String()
	require.NoError(t, consentStore.AddConsentCategory(ctx, org.ID, consentModel.ConsentCategory{
		CategoryName: "Loyalty", CategoryIdentifier: category, OrgID: org.ID, Purpose: "profiling",
		Attributes: []consentModel.ConsentAttribute{
			{Scope: constants.Traits, AttributeName: "traits.tier", AttributeID: tierID},
		},
	}))

	create := func(consented bool) string {
		created, err := profileSvc.CreateProfile(ctx,
			profileModel.ProfileRequest{Traits: map[string]any{"tier": "gold"}}, org.ID)
		require.NoError(t, err)
		require.NoError(t, profileSvc.UpdateProfileConsents(ctx, created.ProfileID, org.ID,
			[]profileModel.ConsentRecord{{CategoryIdentifier: category, IsConsented: consented}}))
		return created.ProfileID
	}
	consented := create(true)
	create(false)

	list := func(consentedTo [][]string) []string {
		profiles, _, err := profileSvc.GetAllProfilesWithFilterCursor(ctx, org.ID, []string{"traits.tier eq gold"},
			consentedTo, 10, nil)
		require.NoError(t, err)
		ids := make([]string, 0, len(profiles))
		for _, profile := range profiles {
			ids = append(ids, profile.ProfileID)
		}
		return ids
	}

	require.Len(t, list(nil), 2, "no requirement selects every profile that holds the value")
	require.Equal(t, []string{consented}, list([][]string{{category, uuid.New().String()}}),
		"only the profile that consented, not the one that declined")
	require.Empty(t, list([][]string{{category}, {}}), "a group with no categories selects nothing")
}
