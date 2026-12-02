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
	profileSchema "github.com/wso2/identity-customer-data-service/internal/profile_schema/model"
	schemaService "github.com/wso2/identity-customer-data-service/internal/profile_schema/service"
	"github.com/wso2/identity-customer-data-service/internal/system/constants"
	errors2 "github.com/wso2/identity-customer-data-service/internal/system/errors"
	"github.com/wso2/identity-customer-data-service/test/setup"
)

// Test_ProfileWritesAfterTraitDelete checks that a profile holding a deleted trait's value can still be written.
func Test_ProfileWritesAfterTraitDelete(t *testing.T) {
	org := setup.TestOrg(t, fmt.Sprintf("write-after-trait-delete-%d", time.Now().UnixNano()))
	ctx := context.Background()
	profileSvc := profileService.GetProfilesService()
	profileSchemaSvc := schemaService.GetProfileSchemaService()

	attribute := func(name string) profileSchema.ProfileSchemaAttribute {
		return profileSchema.ProfileSchemaAttribute{
			OrgID:         org.ID,
			AttributeID:   uuid.New().String(),
			AttributeName: name,
			ValueType:     constants.StringDataType,
			MergeStrategy: "overwrite",
			Mutability:    constants.MutabilityReadWrite,
		}
	}
	flag := attribute("traits.flag")
	for scope, attrs := range map[string][]profileSchema.ProfileSchemaAttribute{
		constants.IdentityAttributes: {attribute("identity_attributes.givenname")},
		constants.Traits:             {attribute("traits.tier"), flag},
	} {
		_, err := profileSchemaSvc.AddProfileSchemaAttributesForScope(ctx, attrs, scope, org.ID)
		require.NoError(t, err, "failed to add the %s attributes", scope)
	}

	created, err := profileSvc.CreateProfile(ctx, profileModel.ProfileRequest{
		IdentityAttributes: map[string]any{"givenname": "Repro"},
		Traits:             map[string]any{"tier": "gold", "flag": "x"},
	}, org.ID)
	require.NoError(t, err)

	require.NoError(t, profileSchemaSvc.DeleteProfileSchemaAttributeByID(ctx, org.ID, flag.AttributeID,
		constants.Traits))

	_, err = profileSvc.PatchProfile(ctx, created.ProfileID, org.ID,
		profileModel.ProfilePatchRequest{Traits: map[string]any{"tier": "silver"}})
	require.NoError(t, err, "a patch of another trait must not be refused for the deleted one")

	stored, err := profileSvc.GetProfile(ctx, created.ProfileID, org.ID)
	require.NoError(t, err)
	require.Equal(t, "silver", stored.Traits["tier"])

	_, err = profileSvc.UpdateProfile(ctx, created.ProfileID, org.ID, profileModel.ProfileRequest{
		IdentityAttributes: map[string]any{"givenname": "Changed"},
		Traits:             stored.Traits,
	})
	require.NoError(t, err, "a sync must not be refused for the deleted trait")

	stored, err = profileSvc.GetProfile(ctx, created.ProfileID, org.ID)
	require.NoError(t, err)
	require.Equal(t, "Changed", stored.IdentityAttributes["givenname"])

	_, err = profileSvc.PatchProfile(ctx, created.ProfileID, org.ID,
		profileModel.ProfilePatchRequest{Traits: map[string]any{"flag": "y"}})
	var clientErr *errors2.ClientError
	require.ErrorAs(t, err, &clientErr, "a write to the deleted trait itself is still refused")
	require.Contains(t, clientErr.ErrorMessage.Description, "not defined in schema")
}
