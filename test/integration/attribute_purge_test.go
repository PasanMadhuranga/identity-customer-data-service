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

	"github.com/stretchr/testify/require"

	profileModel "github.com/wso2/identity-customer-data-service/internal/profile/model"
	profileService "github.com/wso2/identity-customer-data-service/internal/profile/service"
	schemaModel "github.com/wso2/identity-customer-data-service/internal/profile_schema/model"
	"github.com/wso2/identity-customer-data-service/internal/profile_schema/purge"
	schemaService "github.com/wso2/identity-customer-data-service/internal/profile_schema/service"
	"github.com/wso2/identity-customer-data-service/internal/system/constants"
	"github.com/wso2/identity-customer-data-service/internal/system/jobs"
	"github.com/wso2/identity-customer-data-service/internal/system/workers"
	"github.com/wso2/identity-customer-data-service/test/setup"
)

// Test_DeletedAttributeValuesArePurged deletes a trait through the schema service and runs the purge: the
// values go from the profiles, the other traits stay, and the name can be used again once every node has seen the
// purge end.
func Test_DeletedAttributeValuesArePurged(t *testing.T) {
	ctx := context.Background()
	org := setup.TestOrg(t, fmt.Sprintf("purge-%d", time.Now().UnixNano()))
	schemaSvc := schemaService.GetProfileSchemaService()
	profileSvc := profileService.GetProfilesService()
	trait := func(name string) schemaModel.ProfileSchemaAttribute {
		return schemaModel.ProfileSchemaAttribute{AttributeName: "traits." + name, AttributeID: "purge-" + name +
			"-" + org.ID, ValueType: constants.StringDataType, MergeStrategy: "overwrite",
			Mutability: constants.MutabilityReadWrite}
	}
	added, err := schemaSvc.AddProfileSchemaAttributesForScope(ctx,
		[]schemaModel.ProfileSchemaAttribute{trait("tier"), trait("city")}, constants.Traits, org.ID)
	require.NoError(t, err)

	ids := make([]string, 0, 3)
	for _, tier := range []string{"gold", "silver", "bronze"} {
		created, err := profileSvc.CreateProfile(ctx, profileModel.ProfileRequest{
			Traits: map[string]interface{}{"tier": tier, "city": "Kandy"}}, org.ID)
		require.NoError(t, err)
		ids = append(ids, created.ProfileID)
	}

	require.NoError(t, schemaSvc.DeleteProfileSchemaAttributeByID(ctx, org.ID, added[0].AttributeID, constants.Traits))
	_, err = schemaSvc.AddProfileSchemaAttributesForScope(ctx,
		[]schemaModel.ProfileSchemaAttribute{trait("tier")}, constants.Traits, org.ID)
	require.Error(t, err, "the name is held until the purge is done")

	workers.RunBackgroundJobsOnce(ctx)

	for _, id := range ids {
		profile, err := profileSvc.GetProfile(ctx, id, org.ID)
		require.NoError(t, err)
		require.Equal(t, map[string]interface{}{"city": "Kandy"}, profile.Traits)
	}
	done, err := jobs.OfTree(ctx, org.ID, purge.JobType)
	require.NoError(t, err)
	require.Len(t, done, 1)
	require.Equal(t, jobs.StatusDone, done[0].Status)
	_, err = schemaSvc.AddProfileSchemaAttributesForScope(ctx,
		[]schemaModel.ProfileSchemaAttribute{trait("tier")}, constants.Traits, org.ID)
	require.Error(t, err, "the name is held until every node has seen the purge end")

	retention := jobs.DoneRetention
	jobs.DoneRetention = 0
	t.Cleanup(func() { jobs.DoneRetention = retention })
	_, err = schemaSvc.AddProfileSchemaAttributesForScope(ctx,
		[]schemaModel.ProfileSchemaAttribute{trait("tier")}, constants.Traits, org.ID)
	require.NoError(t, err)
}
