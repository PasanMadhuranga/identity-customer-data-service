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
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wso2/identity-customer-data-service/internal/profile_schema/model"
	"github.com/wso2/identity-customer-data-service/internal/profile_schema/purge"
	psstr "github.com/wso2/identity-customer-data-service/internal/profile_schema/store"
	"github.com/wso2/identity-customer-data-service/internal/system/constants"
	"github.com/wso2/identity-customer-data-service/internal/system/jobs"
)

func (e *schemaEnv) pendingPurges(t *testing.T) []purge.Task {
	t.Helper()
	primaryOrgID, err := purge.PrimaryOrgID(e.ctx, e.orgID)
	require.NoError(t, err)
	tasks, err := purge.TasksOfPrimaryOrg(e.ctx, primaryOrgID)
	require.NoError(t, err)
	return tasks
}

func TestDeletingAnAttributeRecordsThePurgeOfItsValuesAndHoldsItsName(t *testing.T) {
	env := newSchemaEnv(t)
	stored := env.add(t, constants.Traits, trait("traits.tier"), trait("traits.city"))

	require.NoError(t, env.svc.DeleteProfileSchemaAttributeByID(env.ctx, env.orgID, stored[0].AttributeID,
		constants.Traits))

	tasks := env.pendingPurges(t)
	require.Len(t, tasks, 1)
	assert.Equal(t, constants.Traits, tasks[0].Scope)
	assert.Equal(t, []string{"traits.tier"}, tasks[0].AttributeNames)
	assert.Equal(t, env.orgID, tasks[0].OrgID)

	_, err := env.svc.AddProfileSchemaAttributesForScope(env.ctx, []model.ProfileSchemaAttribute{trait("traits.tier")},
		constants.Traits, env.orgID)
	_ = requireClientErr(t, err, http.StatusConflict)

	err = env.svc.UpdateProfileSchemaAttributeByID(env.ctx, env.orgID, stored[1].AttributeID,
		updateBody("traits.tier"), constants.Traits)
	_ = requireClientErr(t, err, http.StatusConflict)

	env.finishPurges(t)
	env.add(t, constants.Traits, trait("traits.tier"))
}

func TestDeletingAScopeRecordsOnePurgePerApplication(t *testing.T) {
	env := newSchemaEnv(t)
	env.add(t, constants.Traits, trait("traits.tier"), trait("traits.city"))

	require.NoError(t, env.svc.DeleteProfileSchemaAttributesByScope(env.ctx, env.orgID, constants.Traits))

	tasks := env.pendingPurges(t)
	require.Len(t, tasks, 1, "one walk covers every attribute of the scope")
	assert.ElementsMatch(t, []string{"traits.tier", "traits.city"}, tasks[0].AttributeNames)
}

// TestTheIdentityAttributesTheIdentityServerStopsReportingArePurged covers the schema sync: an identity
// attribute the identity server no longer reports is deleted and its values purged, and one it reports again
// before the purge is done keeps its values, which the identity server owns.
func TestTheIdentityAttributesTheIdentityServerStopsReportingArePurged(t *testing.T) {
	env := newSchemaEnv(t)
	claim := func(name string) model.ProfileSchemaAttribute {
		return model.ProfileSchemaAttribute{AttributeID: "claim-" + name, AttributeName: "identity_attributes." + name,
			ValueType: constants.StringDataType, MergeStrategy: "overwrite", Mutability: constants.MutabilityReadWrite}
	}
	require.NoError(t, psstr.UpsertIdentityAttributes(env.ctx, env.orgID,
		[]model.ProfileSchemaAttribute{claim("email"), claim("phone")}))
	assert.Empty(t, env.pendingPurges(t))

	require.NoError(t, psstr.UpsertIdentityAttributes(env.ctx, env.orgID,
		[]model.ProfileSchemaAttribute{claim("email")}))

	tasks := env.pendingPurges(t)
	require.Len(t, tasks, 1)
	assert.Equal(t, constants.IdentityAttributes, tasks[0].Scope)
	assert.Equal(t, []string{"identity_attributes.phone"}, tasks[0].AttributeNames)

	require.NoError(t, psstr.UpsertIdentityAttributes(env.ctx, env.orgID,
		[]model.ProfileSchemaAttribute{claim("email"), claim("phone")}))
	assert.Empty(t, env.pendingPurges(t), "the attribute is reported again, so its purge is cancelled")
}

// TestWithoutTheTaskTableSchemaChangesWorkAsBefore covers a database upgraded without the task table: deleting,
// creating again and the schema sync work as before the purge, and the values stay.
func TestWithoutTheTaskTableSchemaChangesWorkAsBefore(t *testing.T) {
	env := newSchemaEnv(t)
	_, err := env.db.Exec(`DROP TABLE background_jobs`)
	require.NoError(t, err)
	jobs.ResetAvailabilityForTest()
	t.Cleanup(jobs.ResetAvailabilityForTest)

	stored := env.add(t, constants.Traits, trait("traits.tier"))
	require.NoError(t, env.svc.DeleteProfileSchemaAttributeByID(env.ctx, env.orgID, stored[0].AttributeID,
		constants.Traits))
	env.add(t, constants.Traits, trait("traits.tier"))

	claim := model.ProfileSchemaAttribute{AttributeID: "claim-email", AttributeName: "identity_attributes.email",
		ValueType: constants.StringDataType, MergeStrategy: "overwrite", Mutability: constants.MutabilityReadWrite}
	phone := claim
	phone.AttributeID, phone.AttributeName = "claim-phone", "identity_attributes.phone"
	require.NoError(t, psstr.UpsertIdentityAttributes(env.ctx, env.orgID, []model.ProfileSchemaAttribute{claim, phone}))
	require.NoError(t, psstr.UpsertIdentityAttributes(env.ctx, env.orgID, []model.ProfileSchemaAttribute{claim}))
}

// TestTheNameIsHeldUntilEveryNodeHasSeenThePurgeEnd covers a purge that just finished: other nodes may still hide
// the values until their next check, so the name stays held until the done job is older than DoneRetention.
func TestTheNameIsHeldUntilEveryNodeHasSeenThePurgeEnd(t *testing.T) {
	env := newSchemaEnv(t)
	stored := env.add(t, constants.Traits, trait("traits.tier"))
	require.NoError(t, env.svc.DeleteProfileSchemaAttributeByID(env.ctx, env.orgID, stored[0].AttributeID,
		constants.Traits))
	tasks := env.pendingPurges(t)
	require.Len(t, tasks, 1)
	claimed, err := jobs.Claim(env.ctx, jobs.Job{JobID: tasks[0].JobID}, false, "node-1", time.Now().UTC(),
		time.Minute)
	require.NoError(t, err)
	require.NoError(t, jobs.Finish(env.ctx, *claimed))

	_, err = env.svc.AddProfileSchemaAttributesForScope(env.ctx, []model.ProfileSchemaAttribute{trait("traits.tier")},
		constants.Traits, env.orgID)
	_ = requireClientErr(t, err, http.StatusConflict)

	_, err = env.db.Exec(`UPDATE background_jobs SET updated_at = ?`, time.Now().UTC().Add(-jobs.DoneRetention))
	require.NoError(t, err)
	env.add(t, constants.Traits, trait("traits.tier"))
}
