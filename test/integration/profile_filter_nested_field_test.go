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

	profileModel "github.com/wso2/identity-customer-data-service/internal/profile/model"
	profileService "github.com/wso2/identity-customer-data-service/internal/profile/service"
	profileStore "github.com/wso2/identity-customer-data-service/internal/profile/store"
	profileSchema "github.com/wso2/identity-customer-data-service/internal/profile_schema/model"
	schemaStore "github.com/wso2/identity-customer-data-service/internal/profile_schema/store"
	"github.com/wso2/identity-customer-data-service/internal/system/constants"
	"github.com/wso2/identity-customer-data-service/test/setup"
)

// Test_FilterOnAFieldOfAComplexAttribute checks that a filter on a field inside a complex attribute,
// such as application_data.<app>.prefs.color, reads the field nested in the attribute's object, and
// that application_data.*.prefs.color reads it in the data of every application.
func Test_FilterOnAFieldOfAComplexAttribute(t *testing.T) {
	org := setup.TestOrg(t, fmt.Sprintf("filter-nested-field-%d", time.Now().UnixNano()))
	ctx := context.Background()
	profileSvc := profileService.GetProfilesService()
	const appID = "nested-filter-app"

	// The attributes go in through the schema store: the schema service checks the application in
	// the identity server, which the test does not run.
	addComplex := func(scope, parent, field, appIdentifier string) {
		sub := profileSchema.ProfileSchemaAttribute{
			OrgID: org.ID, AttributeID: uuid.New().String(), AttributeName: parent + "." + field,
			ApplicationIdentifier: appIdentifier, ValueType: constants.StringDataType, MergeStrategy: "overwrite",
			Mutability: constants.MutabilityReadWrite,
		}
		complexAttr := profileSchema.ProfileSchemaAttribute{
			OrgID: org.ID, AttributeID: uuid.New().String(), AttributeName: parent,
			ApplicationIdentifier: appIdentifier, ValueType: constants.ComplexDataType, MergeStrategy: "overwrite",
			Mutability: constants.MutabilityReadWrite,
			SubAttributes: []profileSchema.SubAttribute{
				{AttributeID: sub.AttributeID, AttributeName: sub.AttributeName},
			},
		}
		require.NoError(t, schemaStore.AddProfileSchemaAttributesForScope(ctx,
			[]profileSchema.ProfileSchemaAttribute{sub, complexAttr}, scope, org.ID))
	}
	addComplex(constants.ApplicationData, "application_data.prefs", "color", appID)
	addComplex(constants.Traits, "traits.address", "city", "")

	create := func(color, city string) string {
		created, err := profileSvc.CreateProfile(ctx, profileModel.ProfileRequest{
			Traits: map[string]any{"address": map[string]any{"city": city}},
			ApplicationData: map[string]any{
				appID: map[string]any{"prefs": map[string]any{"color": color}},
			},
		}, org.ID)
		require.NoError(t, err)
		return created.ProfileID
	}
	red := create("red", "Colombo")
	blue := create("blue", "Kandy")

	for filter, want := range map[string]string{
		"application_data." + appID + ".prefs.color eq red": red,
		"application_data." + appID + ".prefs.color sw bl":  blue,
		"application_data." + appID + ".prefs.color co ue":  blue,
		"traits.address.city eq Colombo":                    red,
		"traits.address.city sw Kan":                        blue,
	} {
		profiles, _, err := profileSvc.GetAllProfilesWithFilterCursor(ctx, org.ID, []string{filter}, nil, 10, nil)
		require.NoError(t, err, filter)
		require.Len(t, profiles, 1, filter)
		require.Equal(t, want, profiles[0].ProfileID, filter)

		ids, err := profileStore.GetProfileIDsWithFilters(ctx, org.ID, []string{filter}, nil)
		require.NoError(t, err, filter)
		require.Equal(t, []string{want}, ids, filter)
	}

	profiles, _, err := profileSvc.GetAllProfilesWithFilterCursor(ctx, org.ID,
		[]string{"application_data." + appID + ".prefs.color eq green"}, nil, 10, nil)
	require.NoError(t, err)
	require.Empty(t, profiles, "a value no profile holds matches nothing")

	// application_data.*.<group>.<field> reads the field in the data of every application.
	const otherAppID = "nested-filter-other-app"
	addComplex(constants.ApplicationData, "application_data.prefs", "color", otherAppID)
	created, err := profileSvc.CreateProfile(ctx, profileModel.ProfileRequest{
		ApplicationData: map[string]any{otherAppID: map[string]any{"prefs": map[string]any{"color": "red"}}},
	}, org.ID)
	require.NoError(t, err)
	otherRed := created.ProfileID

	for filter, want := range map[string][]string{
		"application_data.*.prefs.color eq red":             {red, otherRed},
		"application_data.*.prefs.color sw bl":              {blue},
		"application_data." + appID + ".prefs.color eq red": {red},
	} {
		profiles, _, err := profileSvc.GetAllProfilesWithFilterCursor(ctx, org.ID, []string{filter}, nil, 10, nil)
		require.NoError(t, err, filter)
		got := make([]string, 0, len(profiles))
		for _, profile := range profiles {
			got = append(got, profile.ProfileID)
		}
		require.ElementsMatch(t, want, got, filter)

		ids, err := profileStore.GetProfileIDsWithFilters(ctx, org.ID, []string{filter}, nil)
		require.NoError(t, err, filter)
		require.ElementsMatch(t, want, ids, filter)
	}
}
