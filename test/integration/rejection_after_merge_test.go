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
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	irModel "github.com/wso2/identity-customer-data-service/internal/identity_resolution/model"
	irService "github.com/wso2/identity-customer-data-service/internal/identity_resolution/service"
	irStore "github.com/wso2/identity-customer-data-service/internal/identity_resolution/store"
	irWorker "github.com/wso2/identity-customer-data-service/internal/identity_resolution/worker"
	profileModel "github.com/wso2/identity-customer-data-service/internal/profile/model"
	profileService "github.com/wso2/identity-customer-data-service/internal/profile/service"
	profileStore "github.com/wso2/identity-customer-data-service/internal/profile/store"
	schemaModel "github.com/wso2/identity-customer-data-service/internal/profile_schema/model"
	schemaService "github.com/wso2/identity-customer-data-service/internal/profile_schema/service"
	"github.com/wso2/identity-customer-data-service/internal/system/config"
	"github.com/wso2/identity-customer-data-service/internal/system/constants"
	"github.com/wso2/identity-customer-data-service/test/setup"
)

// mergeEnv is an organization that matches on an exact email and a tolerant name, with both in its
// profile schema so a merge keeps them.
type mergeEnv struct {
	t     *testing.T
	ctx   context.Context
	orgID string
}

func newMergeEnv(t *testing.T, prefix string) *mergeEnv {
	t.Helper()
	conf := config.GetCDSRuntime().Config
	conf.IdentityResolution.FuzzyMatchingEnabled = true
	config.OverrideCDSRuntime(conf)

	org := newOrg(prefix)
	ref := setup.TestOrg(t, org)
	attributes := make([]schemaModel.ProfileSchemaAttribute, 0, 2)
	for _, name := range []string{"traits.name", "traits.email"} {
		attributes = append(attributes, schemaModel.ProfileSchemaAttribute{OrgID: ref.ID,
			AttributeID: uuid.New().String(), AttributeName: name, ValueType: constants.StringDataType,
			MergeStrategy: "overwrite", Mutability: constants.MutabilityReadWrite})
	}
	_, err := schemaService.GetProfileSchemaService().AddProfileSchemaAttributesForScope(context.Background(),
		attributes, constants.Traits, ref.ID)
	require.NoError(t, err)
	insertRule(t, org, "email", "traits.email", 1, constants.AttributeTypeEmail,
		constants.UnificationMethodDeterministic)
	insertRule(t, org, "name", "traits.name", 2, constants.AttributeTypeName, constants.UnificationMethodFuzzy)
	return &mergeEnv{t: t, ctx: context.Background(), orgID: ref.ID}
}

// profile stores a reference profile. An empty id gets a random one.
func (e *mergeEnv) profile(id, userID string, traits map[string]interface{}) profileModel.Profile {
	e.t.Helper()
	if id == "" {
		id = uuid.New().String()
	}
	profile := profileModel.Profile{ProfileID: id, UserID: userID, OrgID: e.orgID, Traits: traits,
		IdentityAttributes: map[string]interface{}{}, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
		ProfileStatus: &profileModel.ProfileStatus{IsReferenceProfile: true}}
	require.NoError(e.t, profileStore.InsertProfile(e.ctx, e.orgID, profile))
	return profile
}

func (e *mergeEnv) resolve(profiles ...profileModel.Profile) {
	e.t.Helper()
	for _, profile := range profiles {
		require.NoError(e.t, irWorker.ResolveProfileAsync(e.ctx, e.orgID, profile))
	}
}

func (e *mergeEnv) pending() []irModel.ReviewTask {
	e.t.Helper()
	tasks, _, err := irStore.GetPendingReviewTasks(e.ctx, e.orgID, 50)
	require.NoError(e.t, err)
	return tasks
}

// rejectThePendingTask rejects the one pending task.
func (e *mergeEnv) rejectThePendingTask() {
	e.t.Helper()
	tasks := e.pending()
	require.Len(e.t, tasks, 1)
	require.NoError(e.t, irService.GetIdentityResolutionService().ResolveReviewTask(e.ctx, e.orgID, tasks[0].ID,
		false, "admin", "different people"))
}

func (e *mergeEnv) masterOf(profile profileModel.Profile) string {
	e.t.Helper()
	stored, err := profileStore.GetProfile(e.ctx, profile.ProfileID, e.orgID)
	require.NoError(e.t, err)
	require.NotNil(e.t, stored)
	if stored.ProfileStatus.ReferenceProfileID != "" {
		return stored.ProfileStatus.ReferenceProfileID
	}
	return stored.ProfileID
}

// assertNoTaskReturns evaluates the profile again and checks the review queue stays empty.
func (e *mergeEnv) assertNoTaskReturns(profile profileModel.Profile) {
	e.t.Helper()
	e.resolve(profile)
	for _, task := range e.pending() {
		e.t.Errorf("a rejected pair came back for review as %s and %s", task.IncomingProfileID,
			task.CandidateProfileID)
	}
}

const sameName = "Marcus Delacroix"

// Test_ARejectionHoldsAfterEitherSideIsMerged checks that a pair an administrator rejected stays out
// of review once one of the two is merged into a master, whichever profile of the merge survives.
func Test_ARejectionHoldsAfterEitherSideIsMerged(t *testing.T) {
	// A and X have the same name and different emails, so they are held for review and rejected.
	rejectedPair := func(e *mergeEnv) (profileModel.Profile, profileModel.Profile) {
		a := e.profile("", "", map[string]interface{}{"name": sameName, "email": "marcus.d@cdsfuzz.io"})
		e.resolve(a)
		x := e.profile("", "", map[string]interface{}{"name": sameName, "email": "mdelacroix@othermail.io"})
		e.resolve(x)
		e.rejectThePendingTask()
		return a, x
	}

	t.Run("a permanent profile that comes in absorbs the anonymous one", func(t *testing.T) {
		e := newMergeEnv(t, "reject-perm-incoming")
		a, x := rejectedPair(e)
		p := e.profile("", "user-p", map[string]interface{}{"email": "marcus.d@cdsfuzz.io"})
		e.resolve(p)
		require.Equal(t, p.ProfileID, e.masterOf(a))

		e.assertNoTaskReturns(x)
		e.assertNoTaskReturns(profileModel.Profile{ProfileID: p.ProfileID, OrgID: e.orgID})
	})

	t.Run("the anonymous profile that comes in is absorbed by a permanent one", func(t *testing.T) {
		e := newMergeEnv(t, "reject-anon-incoming")
		a, x := rejectedPair(e)
		require.NoError(t, irStore.DeleteBlockingKeys(e.ctx, e.orgID, a.ProfileID))
		p := e.profile("", "user-p", map[string]interface{}{"email": "marcus.d@cdsfuzz.io"})
		e.resolve(p) // indexes P alone, as A's keys are gone
		e.resolve(a)
		require.Equal(t, p.ProfileID, e.masterOf(a))

		e.assertNoTaskReturns(x)
	})

	t.Run("two anonymous profiles move under a new master", func(t *testing.T) {
		e := newMergeEnv(t, "reject-new-master")
		a, x := rejectedPair(e)
		b := e.profile("", "", map[string]interface{}{"email": "marcus.d@cdsfuzz.io"})
		e.resolve(b)
		master := e.masterOf(a)
		require.NotEqual(t, a.ProfileID, master)
		require.Equal(t, master, e.masterOf(b))

		e.assertNoTaskReturns(x)
		e.assertNoTaskReturns(profileModel.Profile{ProfileID: master, OrgID: e.orgID})
	})

	t.Run("the merge that absorbs the rejected profile does not raise the pair again", func(t *testing.T) {
		// P has the name too, so its own evaluation finds X beside A, and holds X for review only
		// after it has merged A.
		e := newMergeEnv(t, "reject-remaining")
		_, x := rejectedPair(e)
		p := e.profile("", "user-p", map[string]interface{}{"name": sameName, "email": "marcus.d@cdsfuzz.io"})
		e.resolve(p)

		assert.Empty(t, e.pending(), "the merge raised the pair its other profile had rejected")
		e.assertNoTaskReturns(x)
	})
}

// Test_TwoRejectionsOfTheSamePairDoNotStopAMerge checks a merge of two profiles that both have a
// rejection against the same profile. The two rejections name the same pair once the merge is done,
// which once failed the merge on PostgreSQL.
func Test_TwoRejectionsOfTheSamePairDoNotStopAMerge(t *testing.T) {
	e := newMergeEnv(t, "reject-same-pair")
	// The ids put the two rejections in the same order, as one row each would have after a move.
	a := e.profile("11111111-"+uuid.New().String()[9:], "", map[string]interface{}{"email": "shared@cdsfuzz.io"})
	p := e.profile("22222222-"+uuid.New().String()[9:], "user-p", map[string]interface{}{"email": "shared@cdsfuzz.io"})
	x := e.profile("ffffffff-"+uuid.New().String()[9:], "", map[string]interface{}{"email": "x@elsewhere.io"})
	for _, other := range []profileModel.Profile{a, p} {
		require.NoError(t, irStore.InsertRejectionPair(e.ctx, e.orgID, x.ProfileID, other.ProfileID, "admin", 0.8,
			map[string]float64{"traits.name": 1.0}))
	}

	require.NoError(t, irStore.DeleteBlockingKeys(e.ctx, e.orgID, a.ProfileID))
	e.resolve(p, a)

	assert.Equal(t, p.ProfileID, e.masterOf(a), "the merge failed")
	assert.Empty(t, e.pending())
	rejections, err := irStore.GetRejectionsForProfile(e.ctx, e.orgID, x.ProfileID)
	require.NoError(t, err)
	assert.Contains(t, rejections, p.ProfileID)
}

// Test_TheRejectionOfADeletedChildStaysWithItsMaster checks that deleting a child whose master stays
// keeps what an administrator decided about it.
func Test_TheRejectionOfADeletedChildStaysWithItsMaster(t *testing.T) {
	e := newMergeEnv(t, "reject-delete-child")
	a := e.profile("", "", map[string]interface{}{"name": sameName, "email": "marcus.d@cdsfuzz.io"})
	e.resolve(a)
	x := e.profile("", "", map[string]interface{}{"name": sameName, "email": "mdelacroix@othermail.io"})
	e.resolve(x)
	e.rejectThePendingTask()
	p := e.profile("", "user-p", map[string]interface{}{"email": "marcus.d@cdsfuzz.io"})
	b := e.profile("", "", map[string]interface{}{"email": "marcus.d@cdsfuzz.io"})
	e.resolve(p, b)
	require.Equal(t, p.ProfileID, e.masterOf(a))
	require.Equal(t, p.ProfileID, e.masterOf(b))

	require.NoError(t, profileService.GetProfilesService().DeleteProfile(e.ctx, a.ProfileID, e.orgID))

	rejections, err := irStore.GetRejectionsForProfile(e.ctx, e.orgID, p.ProfileID)
	require.NoError(t, err)
	assert.Contains(t, rejections, x.ProfileID, "the rejection of the deleted child was lost")
	e.assertNoTaskReturns(x)
}
