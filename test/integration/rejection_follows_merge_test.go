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

	irModel "github.com/wso2/identity-customer-data-service/internal/identity_resolution/model"
	irService "github.com/wso2/identity-customer-data-service/internal/identity_resolution/service"
	irStore "github.com/wso2/identity-customer-data-service/internal/identity_resolution/store"
	irWorker "github.com/wso2/identity-customer-data-service/internal/identity_resolution/worker"
	profileModel "github.com/wso2/identity-customer-data-service/internal/profile/model"
	profileStore "github.com/wso2/identity-customer-data-service/internal/profile/store"
	profileSchema "github.com/wso2/identity-customer-data-service/internal/profile_schema/model"
	schemaService "github.com/wso2/identity-customer-data-service/internal/profile_schema/service"
	"github.com/wso2/identity-customer-data-service/internal/system/config"
	"github.com/wso2/identity-customer-data-service/internal/system/constants"
	dbmodel "github.com/wso2/identity-customer-data-service/internal/system/database/model"
	"github.com/wso2/identity-customer-data-service/internal/system/database/provider"
	"github.com/wso2/identity-customer-data-service/test/setup"
)

// rejectedPairFixture is an organization where an administrator has rejected anonymous profile A
// against profile X. A and X have similar names, which raised the pair for review; A also has a
// contact value, so a third profile with the same contact merges with A.
type rejectedPairFixture struct {
	ctx   context.Context
	org   string
	orgID string
	x     profileModel.Profile
	a     profileModel.Profile
}

func newRejectedPairFixture(t *testing.T, prefix string) rejectedPairFixture {
	t.Helper()
	conf := config.Config{}
	conf.IdentityResolution.FuzzyMatchingEnabled = true
	config.OverrideCDSRuntime(conf)

	ctx := context.Background()
	org := newOrg(prefix)
	ref := setup.TestOrg(t, org)

	// A merge leaves out the values of attributes the schema does not define, so the master
	// would lose the name it takes from A, and X would find no candidate at all.
	traits := make([]profileSchema.ProfileSchemaAttribute, 0, 2)
	for _, name := range []string{"traits.name", "traits.contact"} {
		traits = append(traits, profileSchema.ProfileSchemaAttribute{
			OrgID:         ref.ID,
			AttributeID:   uuid.NewString(),
			AttributeName: name,
			ValueType:     constants.StringDataType,
			MergeStrategy: "overwrite",
			Mutability:    constants.MutabilityReadWrite,
		})
	}
	if _, err := schemaService.GetProfileSchemaService().AddProfileSchemaAttributesForScope(ctx, traits,
		constants.Traits, ref.ID); err != nil {
		t.Fatalf("add traits to the schema: %v", err)
	}
	insertRule(t, org, "contact", "traits.contact", 1, constants.AttributeTypePrimitiveExact,
		constants.UnificationMethodDeterministic)
	insertRule(t, org, "name", "traits.name", 2, constants.AttributeTypeName, constants.UnificationMethodFuzzy)

	x := insertBareProfile(t, org, "", map[string]interface{}{"name": "Jonathan Smith"})
	resolve(t, ctx, ref.ID, x)
	a := insertBareProfile(t, org, "", map[string]interface{}{"name": "Jonathon Smith", "contact": "c1@rr.test"})
	resolve(t, ctx, ref.ID, a)

	pending := pendingTasks(t, ctx, ref.ID)
	if len(pending) != 1 {
		t.Fatalf("expected one review task for the similar names, got %d", len(pending))
	}
	if err := irService.GetIdentityResolutionService().ResolveReviewTask(ctx, ref.ID, pending[0].ID, false,
		"admin", "different people"); err != nil {
		t.Fatalf("reject task: %v", err)
	}

	f := rejectedPairFixture{ctx: ctx, org: org, orgID: ref.ID, x: x, a: a}
	// The rejection holds while A is a reference profile.
	resolve(t, ctx, ref.ID, x)
	if n := len(pendingTasks(t, ctx, ref.ID)); n != 0 {
		t.Fatalf("the rejected pair was raised again before any merge: %d pending tasks", n)
	}
	return f
}

func resolve(t *testing.T, ctx context.Context, orgID string, profile profileModel.Profile) {
	t.Helper()
	if err := irWorker.ResolveProfileAsync(ctx, orgID, profile); err != nil {
		t.Fatalf("resolve profile %s: %v", profile.ProfileID, err)
	}
}

func pendingTasks(t *testing.T, ctx context.Context, orgID string) []irModel.ReviewTask {
	t.Helper()
	tasks, _, err := irStore.GetPendingReviewTasks(ctx, orgID, 10)
	if err != nil {
		t.Fatalf("list tasks: %v", err)
	}
	return tasks
}

// masterOf returns the master of a profile, or the profile itself when it is a reference profile.
func masterOf(t *testing.T, ctx context.Context, orgID, profileID string) string {
	t.Helper()
	stored, err := profileStore.GetProfile(ctx, profileID, orgID)
	if err != nil || stored == nil {
		t.Fatalf("load profile %s: %v", profileID, err)
	}
	if stored.ProfileStatus != nil && stored.ProfileStatus.ReferenceProfileID != "" {
		return stored.ProfileStatus.ReferenceProfileID
	}
	return profileID
}

var blockingKeysOfProfile = dbmodel.DBQuery{
	ID:    "TEST-REJECTION-01",
	Query: `SELECT profile_id FROM blocking_keys WHERE org_id = $1 AND profile_id = $2`,
}

func blockingKeyCount(t *testing.T, orgID, profileID string) int {
	t.Helper()
	dbClient, err := provider.NewDBProvider().GetDBClient()
	if err != nil {
		t.Fatalf("db client: %v", err)
	}
	defer func() { _ = dbClient.Close() }()
	rows, err := dbClient.ExecuteQueryContext(context.Background(), blockingKeysOfProfile, orgID, profileID)
	if err != nil {
		t.Fatalf("count blocking keys: %v", err)
	}
	return len(rows)
}

// assertRejectionFollowedTheMerge checks what an administrator sees after A was merged into master:
// the rejection names the master, A leaves nothing in the index, and evaluating X again through the
// master raises nothing.
func (f rejectedPairFixture) assertRejectionFollowedTheMerge(t *testing.T, master string) {
	t.Helper()
	if got := masterOf(t, f.ctx, f.orgID, f.a.ProfileID); got != master {
		t.Fatalf("A belongs to %s, want the master %s", got, master)
	}

	onMaster, err := irStore.GetRejectionsForProfile(f.ctx, f.orgID, master)
	if err != nil {
		t.Fatalf("load rejections: %v", err)
	}
	if _, moved := onMaster[f.x.ProfileID]; !moved {
		t.Errorf("the rejection of A and X was not moved to the master %s", master)
	}
	onChild, err := irStore.GetRejectionsForProfile(f.ctx, f.orgID, f.a.ProfileID)
	if err != nil {
		t.Fatalf("load rejections: %v", err)
	}
	if len(onChild) != 0 {
		t.Errorf("the rejection was left on the child A: %v", onChild)
	}
	if n := blockingKeyCount(t, f.orgID, f.a.ProfileID); n != 0 {
		t.Errorf("the child A still has %d blocking keys", n)
	}
	if n := blockingKeyCount(t, f.orgID, master); n == 0 {
		t.Fatal("the master has no blocking keys, so X could not find it and the check below proves nothing")
	}

	resolve(t, f.ctx, f.orgID, f.x)
	if pending := pendingTasks(t, f.ctx, f.orgID); len(pending) != 0 {
		t.Fatalf("the pair an administrator rejected was raised again through the master: %s -> %s",
			pending[0].IncomingProfileID, pending[0].CandidateProfileID)
	}
}

// Test_Rejection_FollowsATemporaryProfileTakenOverByAPermanentOne covers anonymous profile A,
// rejected against X, being merged into a permanent profile P whose evaluation found A. P becomes the
// master and the existing profile A the child, which is the shape where only the incoming profile's
// rejections used to be moved: the incoming profile was the master itself, so nothing moved, and the
// rejected pair came back through P.
func Test_Rejection_FollowsATemporaryProfileTakenOverByAPermanentOne(t *testing.T) {
	f := newRejectedPairFixture(t, "reject-follows-perm")

	p := insertBareProfile(t, f.org, "user-p", map[string]interface{}{"contact": "c1@rr.test"})
	resolve(t, f.ctx, f.orgID, p)

	if got := masterOf(t, f.ctx, f.orgID, p.ProfileID); got != p.ProfileID {
		t.Fatalf("the permanent profile P became a child of %s, want it to be the master", got)
	}
	f.assertRejectionFollowedTheMerge(t, p.ProfileID)
}

// Test_Rejection_FollowsTemporaryProfilesUnderANewMaster covers anonymous profile A, rejected against
// X, being merged with another anonymous profile B. Neither has children, so both become children of
// a new master, and A's rejection has to move to it although A is not the profile that was evaluated.
func Test_Rejection_FollowsTemporaryProfilesUnderANewMaster(t *testing.T) {
	f := newRejectedPairFixture(t, "reject-follows-new")

	b := insertBareProfile(t, f.org, "", map[string]interface{}{"contact": "c1@rr.test"})
	resolve(t, f.ctx, f.orgID, b)

	master := masterOf(t, f.ctx, f.orgID, b.ProfileID)
	if master == b.ProfileID || master == f.a.ProfileID {
		t.Fatalf("expected a new master for two temporary profiles with no children, got %s", master)
	}
	f.assertRejectionFollowedTheMerge(t, master)
}

// insertProfileWithID writes a reference profile with a chosen ID, so a test controls the order the
// IDs of a rejection are stored in.
func insertProfileWithID(t *testing.T, orgID, profileID, userID string,
	traits map[string]interface{}) profileModel.Profile {
	t.Helper()
	profile := profileModel.Profile{
		ProfileID:          profileID,
		UserID:             userID,
		OrgID:              orgID,
		Traits:             traits,
		IdentityAttributes: map[string]interface{}{},
		CreatedAt:          time.Now().UTC(),
		UpdatedAt:          time.Now().UTC(),
		ProfileStatus:      &profileModel.ProfileStatus{IsReferenceProfile: true},
	}
	if err := profileStore.InsertProfile(context.Background(), orgID, profile); err != nil {
		t.Fatalf("insert profile: %v", err)
	}
	return profile
}

// Test_Rejection_MergeOfTwoProfilesRejectedAgainstTheSameOneSucceeds covers a temporary profile A
// joining a permanent profile P when an administrator rejected both against the same profile X.
// Moving A's rejection onto P makes the pair P and X twice, which the uniqueness of a pair refuses. On
// PostgreSQL the refused statement aborts the merge transaction, so the two profiles were never merged
// and every evaluation raised the failed merge for review instead.
func Test_Rejection_MergeOfTwoProfilesRejectedAgainstTheSameOneSucceeds(t *testing.T) {
	conf := config.Config{}
	conf.IdentityResolution.FuzzyMatchingEnabled = true
	config.OverrideCDSRuntime(conf)

	ctx := context.Background()
	org := newOrg("reject-duplicate")
	ref := setup.TestOrg(t, org)
	insertRule(t, org, "contact", "traits.contact", 1, constants.AttributeTypePrimitiveExact,
		constants.UnificationMethodDeterministic)

	// A rejection stores the lower ID first. With A < P < X, moving A onto P puts P where A was and
	// gives exactly the row P and X already have.
	suffix := uuid.NewString()[1:]
	x := insertProfileWithID(t, ref.ID, "f"+suffix, "", map[string]interface{}{"contact": "other@rr.test"})
	p := insertProfileWithID(t, ref.ID, "b"+suffix, "user-p", map[string]interface{}{"contact": "c1@rr.test"})
	a := insertProfileWithID(t, ref.ID, "a"+suffix, "", map[string]interface{}{"contact": "c1@rr.test"})
	if err := irStore.InsertRejectionPair(ctx, ref.ID, p.ProfileID, x.ProfileID, "admin", 0.8, nil); err != nil {
		t.Fatalf("reject P and X: %v", err)
	}
	if err := irStore.InsertRejectionPair(ctx, ref.ID, a.ProfileID, x.ProfileID, "admin", 0.9, nil); err != nil {
		t.Fatalf("reject A and X: %v", err)
	}

	// P is indexed before A is, so P finds nothing and A finds P.
	resolve(t, ctx, ref.ID, p)
	resolve(t, ctx, ref.ID, a)

	if got := masterOf(t, ctx, ref.ID, a.ProfileID); got != p.ProfileID {
		t.Fatalf("A belongs to %s, want it merged into the permanent profile P %s", got, p.ProfileID)
	}
	if pending := pendingTasks(t, ctx, ref.ID); len(pending) != 0 {
		t.Fatalf("the merge was held for review instead of made: %v", explanationCodes(pending[0]))
	}
	onX, err := irStore.GetRejectionsForProfile(ctx, ref.ID, x.ProfileID)
	if err != nil {
		t.Fatalf("load rejections: %v", err)
	}
	if len(onX) != 1 {
		t.Fatalf("X has %d rejections, want the one with the master: %v", len(onX), onX)
	}
	if kept, ok := onX[p.ProfileID]; !ok || kept.MatchScore != 0.9 {
		t.Errorf("the rejection kept is %v, want the one with P at the stronger 0.9", onX)
	}
}
