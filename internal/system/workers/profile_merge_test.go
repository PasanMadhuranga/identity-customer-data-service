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

package workers

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	irStore "github.com/wso2/identity-customer-data-service/internal/identity_resolution/store"
	profileModel "github.com/wso2/identity-customer-data-service/internal/profile/model"
	profileStore "github.com/wso2/identity-customer-data-service/internal/profile/store"
)

// referenceOf returns the status and the parent of a profile's reference row.
func referenceOf(t *testing.T, db *sql.DB, profileID string) (string, string) {
	t.Helper()
	var status string
	var parent sql.NullString
	require.NoError(t, db.QueryRow(`SELECT profile_status, reference_profile_id FROM profile_reference
		WHERE profile_id = ?`, profileID).Scan(&status, &parent))
	return status, parent.String
}

// TestMergeOfAPairAnotherJobMergedIsStale covers two workers that matched overlapping pairs. The
// candidate was merged into another master after this job matched it, so the merge must write
// nothing and report the pair as stale rather than attach the incoming profile to a child.
func TestMergeOfAPairAnotherJobMergedIsStale(t *testing.T) {
	db := candidateWorkerDB(t)
	workerProfile(t, db, "other-master", "same-user", `{"email":"a"}`, 3*time.Hour)
	candidate := workerProfile(t, db, "candidate", "same-user", `{"email":"b"}`, 2*time.Hour)
	incoming := workerProfile(t, db, "incoming", "same-user", `{"email":"c"}`, time.Hour)

	// Another job merges the candidate after this job matched it.
	_, err := db.Exec(`UPDATE profile_reference SET profile_status = 'MERGED_TO',
		reference_profile_id = 'other-master' WHERE profile_id = 'candidate'`)
	require.NoError(t, err)

	master, err := MergeMatchedProfiles(context.Background(), tenantOrg.ID, candidate, incoming, "test")

	require.ErrorIs(t, err, ErrMergeStale)
	require.Nil(t, master)
	status, parent := referenceOf(t, db, "incoming")
	require.Equal(t, "REFERENCE_PROFILE", status)
	require.Empty(t, parent)
}

// TestMergeThatFailsWritesNothing covers a merge that fails after it has rewritten the reference
// rows. Before merges ran in one transaction, the incoming profile stayed a child of a master
// that never received its data, and a second delivery skipped it as a child.
func TestMergeThatFailsWritesNothing(t *testing.T) {
	db := candidateWorkerDB(t)
	candidate := workerProfile(t, db, "candidate", "same-user", `{"email":"a"}`, time.Hour)
	incoming := workerProfile(t, db, "incoming", "same-user", `{"email":"b"}`, 0)

	// Writing the merged attributes to the master fails, after the references are rewritten.
	_, err := db.Exec(`CREATE TRIGGER fail_master_update BEFORE UPDATE ON profiles
		WHEN NEW.profile_id = 'candidate'
		BEGIN SELECT RAISE(ABORT, 'the master cannot be written'); END`)
	require.NoError(t, err)

	master, err := MergeMatchedProfiles(context.Background(), tenantOrg.ID, candidate, incoming, "test")

	require.Error(t, err)
	require.NotErrorIs(t, err, ErrMergeStale)
	require.Nil(t, master)
	status, parent := referenceOf(t, db, "incoming")
	require.Equal(t, "REFERENCE_PROFILE", status)
	require.Empty(t, parent)
}

// TestMergeOfAPairStillMerges is the case the transaction must not change: both profiles are
// reference profiles when the merge locks them, so the incoming one becomes a child.
func TestMergeOfAPairStillMerges(t *testing.T) {
	db := candidateWorkerDB(t)
	candidate := workerProfile(t, db, "candidate", "same-user", `{"email":"a"}`, time.Hour)
	incoming := workerProfile(t, db, "incoming", "same-user", `{"email":"b"}`, 0)

	master, err := MergeMatchedProfiles(context.Background(), tenantOrg.ID, candidate, incoming, "test")

	require.NoError(t, err)
	require.NotNil(t, master)
	require.Equal(t, "candidate", master.ProfileID)
	status, parent := referenceOf(t, db, "incoming")
	require.Equal(t, "MERGED_TO", status)
	require.Equal(t, "candidate", parent)
}

// makeChild points a profile at a master, as a merge does.
func makeChild(t *testing.T, db *sql.DB, profileID, masterID string) {
	t.Helper()
	_, err := db.Exec(`UPDATE profile_reference SET profile_status = 'MERGED_TO', reference_profile_id = ?,
		reference_reason = 'earlier' WHERE profile_id = ?`, masterID, profileID)
	require.NoError(t, err)
}

// TestAMasterMatchedAgainTakesTheOtherProfile covers a master that is evaluated again after a
// merge and matches a temporary profile. The master keeps its children and takes the other
// profile as one more, rather than both moving under a new master and leaving the children a
// level below it.
func TestAMasterMatchedAgainTakesTheOtherProfile(t *testing.T) {
	db := candidateWorkerDB(t)
	loner := workerProfile(t, db, "loner", "", `{"email":"a"}`, 2*time.Hour)
	master := workerProfile(t, db, "master", "", `{"email":"a"}`, time.Hour)
	workerProfile(t, db, "kid", "", `{"email":"a"}`, 0)
	makeChild(t, db, "kid", "master")

	survivor, err := MergeMatchedProfiles(context.Background(), tenantOrg.ID, loner, master, "test")

	require.NoError(t, err)
	require.NotNil(t, survivor)
	require.Equal(t, "master", survivor.ProfileID)
	for _, child := range []string{"loner", "kid"} {
		status, parent := referenceOf(t, db, child)
		require.Equal(t, "MERGED_TO", status, child)
		require.Equal(t, "master", parent, child)
	}
}

// TestAMasterDemotedUnderAPermanentProfileHandsOverItsChildren covers a temporary master that
// becomes the child of a permanent profile. Its children move to the permanent profile, so that
// every child points at a reference profile.
func TestAMasterDemotedUnderAPermanentProfileHandsOverItsChildren(t *testing.T) {
	db := candidateWorkerDB(t)
	permanent := workerProfile(t, db, "permanent", "user-1", `{"email":"a"}`, 2*time.Hour)
	master := workerProfile(t, db, "master", "", `{"email":"a"}`, time.Hour)
	workerProfile(t, db, "kid", "", `{"email":"a"}`, 0)
	makeChild(t, db, "kid", "master")

	survivor, err := MergeMatchedProfiles(context.Background(), tenantOrg.ID, permanent, master, "test")

	require.NoError(t, err)
	require.NotNil(t, survivor)
	require.Equal(t, "permanent", survivor.ProfileID)
	for _, child := range []string{"master", "kid"} {
		status, parent := referenceOf(t, db, child)
		require.Equal(t, "MERGED_TO", status, child)
		require.Equal(t, "permanent", parent, child)
	}
	var kidReason string
	require.NoError(t, db.QueryRow(`SELECT reference_reason FROM profile_reference WHERE profile_id = 'kid'`).
		Scan(&kidReason))
	require.Equal(t, "earlier", kidReason, "a moved child keeps the reason it was merged for")
}

// reviewTask inserts a pending review task for a pair.
func reviewTask(t *testing.T, db *sql.DB, id, incomingID, candidateID string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO review_tasks (id, org_id, incoming_profile_id, candidate_profile_id, match_score)
		VALUES (?, 'org-id-tenant', ?, ?, 0.8)`, id, incomingID, candidateID)
	require.NoError(t, err)
}

// taskStatus returns the status of a review task.
func taskStatus(t *testing.T, db *sql.DB, id string) string {
	t.Helper()
	var status string
	require.NoError(t, db.QueryRow(`SELECT status FROM review_tasks WHERE id = ?`, id).Scan(&status))
	return status
}

// TestMergeCancelsThePendingReviewTasksOfBothProfiles covers the review tasks of two profiles that
// merge. Each was raised on the data of a profile before the merge changed it, so the merge
// cancels them, whichever side of the task the profile is on. A task of other profiles stays.
func TestMergeCancelsThePendingReviewTasksOfBothProfiles(t *testing.T) {
	db := candidateWorkerDB(t)
	candidate := workerProfile(t, db, "candidate", "same-user", `{"email":"a"}`, time.Hour)
	incoming := workerProfile(t, db, "incoming", "same-user", `{"email":"b"}`, 0)
	for _, id := range []string{"x", "y", "p", "q"} {
		workerProfile(t, db, id, "", `{"email":"`+id+`"}`, 0)
	}
	reviewTask(t, db, "task-incoming", "incoming", "x")
	reviewTask(t, db, "task-candidate", "y", "candidate")
	reviewTask(t, db, "task-unrelated", "p", "q")

	master, err := MergeMatchedProfiles(context.Background(), tenantOrg.ID, candidate, incoming, "test")

	require.NoError(t, err)
	require.NotNil(t, master)
	require.Equal(t, "CANCELLED", taskStatus(t, db, "task-incoming"))
	require.Equal(t, "CANCELLED", taskStatus(t, db, "task-candidate"))
	require.Equal(t, "PENDING", taskStatus(t, db, "task-unrelated"))
}

// TestMergeQueuesOnlyTheMasterAfterItCancelsReviewTasks covers the profiles that a merge queues
// after it cancels review tasks. Only the master is queued: its evaluation finds the other profiles
// of the cancelled tasks again. A job for each of them would raise the same tasks, which the next
// merge would cancel and queue again.
func TestMergeQueuesOnlyTheMasterAfterItCancelsReviewTasks(t *testing.T) {
	db := candidateWorkerDB(t)
	candidate := workerProfile(t, db, "candidate", "same-user", `{"email":"a"}`, time.Hour)
	incoming := workerProfile(t, db, "incoming", "same-user", `{"email":"b"}`, 0)
	for _, id := range []string{"x", "y", "z"} {
		workerProfile(t, db, id, "", `{"email":"`+id+`"}`, 0)
	}
	reviewTask(t, db, "task-x", "incoming", "x")
	reviewTask(t, db, "task-y", "y", "candidate")
	reviewTask(t, db, "task-z", "z", "incoming")

	q := &enqueueRecorder{}
	profileQueueMu.Lock()
	activeProfileQueue = q
	profileQueueMu.Unlock()
	t.Cleanup(func() {
		profileQueueMu.Lock()
		activeProfileQueue = nil
		profileQueueMu.Unlock()
	})

	master, err := MergeMatchedProfiles(context.Background(), tenantOrg.ID, candidate, incoming, "test")

	require.NoError(t, err)
	require.NotNil(t, master)
	require.Equal(t, "CANCELLED", taskStatus(t, db, "task-x"))
	require.Equal(t, []string{master.ProfileID}, q.enqueued)
}

// TestReviewedMergeApprovesItsOwnTask covers the merge of an approved review task. The merge marks
// that task approved in its transaction, and cancels the other tasks of the two profiles.
func TestReviewedMergeApprovesItsOwnTask(t *testing.T) {
	db := candidateWorkerDB(t)
	candidate := workerProfile(t, db, "candidate", "same-user", `{"email":"a"}`, time.Hour)
	incoming := workerProfile(t, db, "incoming", "same-user", `{"email":"b"}`, 0)
	workerProfile(t, db, "x", "", `{"email":"x"}`, 0)
	reviewTask(t, db, "task-approved", "incoming", "candidate")
	reviewTask(t, db, "task-other", "incoming", "x")

	master, err := MergeReviewedProfiles(context.Background(), tenantOrg.ID,
		ReviewApproval{TaskID: "task-approved", ResolvedBy: "admin", Notes: "same customer"},
		candidate, incoming, "test")

	require.NoError(t, err)
	require.NotNil(t, master)
	require.Equal(t, "APPROVED", taskStatus(t, db, "task-approved"))
	var resolvedBy, notes string
	require.NoError(t, db.QueryRow(`SELECT resolved_by, resolution_notes FROM review_tasks WHERE id = ?`,
		"task-approved").Scan(&resolvedBy, &notes))
	require.Equal(t, "admin", resolvedBy)
	require.Equal(t, "same customer", notes)
	require.Equal(t, "CANCELLED", taskStatus(t, db, "task-other"))
}

// TestReviewedMergeOfAResolvedTaskWritesNothing covers two administrators who approve the same task at
// once. The second merge finds the task resolved when it locks it, and writes nothing.
func TestReviewedMergeOfAResolvedTaskWritesNothing(t *testing.T) {
	db := candidateWorkerDB(t)
	candidate := workerProfile(t, db, "candidate", "same-user", `{"email":"a"}`, time.Hour)
	incoming := workerProfile(t, db, "incoming", "same-user", `{"email":"b"}`, 0)
	reviewTask(t, db, "task-approved", "incoming", "candidate")
	_, err := db.Exec(`UPDATE review_tasks SET status = 'APPROVED' WHERE id = 'task-approved'`)
	require.NoError(t, err)

	master, err := MergeReviewedProfiles(context.Background(), tenantOrg.ID,
		ReviewApproval{TaskID: "task-approved", ResolvedBy: "admin"}, candidate, incoming, "test")

	var notPending *irStore.ReviewTaskNotPendingError
	require.ErrorAs(t, err, &notPending)
	require.Equal(t, "APPROVED", notPending.Status)
	require.Nil(t, master)
	status, parent := referenceOf(t, db, "incoming")
	require.Equal(t, "REFERENCE_PROFILE", status)
	require.Empty(t, parent)
}

// TestMergeWhoseTasksCannotBeCancelledWritesNothing covers a merge that fails to cancel the review
// tasks of its profiles. The tasks are cancelled in the merge transaction, so the merge rolls back
// rather than leave a task pending for a pair that is merged.
func TestMergeWhoseTasksCannotBeCancelledWritesNothing(t *testing.T) {
	db := candidateWorkerDB(t)
	candidate := workerProfile(t, db, "candidate", "same-user", `{"email":"a"}`, time.Hour)
	incoming := workerProfile(t, db, "incoming", "same-user", `{"email":"b"}`, 0)
	workerProfile(t, db, "x", "", `{"email":"x"}`, 0)
	reviewTask(t, db, "task-incoming", "incoming", "x")
	_, err := db.Exec(`CREATE TRIGGER fail_task_cancel BEFORE UPDATE ON review_tasks
		BEGIN SELECT RAISE(ABORT, 'the task cannot be cancelled'); END`)
	require.NoError(t, err)

	master, err := MergeMatchedProfiles(context.Background(), tenantOrg.ID, candidate, incoming, "test")

	require.Error(t, err)
	require.Nil(t, master)
	status, parent := referenceOf(t, db, "incoming")
	require.Equal(t, "REFERENCE_PROFILE", status)
	require.Empty(t, parent)
	require.Equal(t, "PENDING", taskStatus(t, db, "task-incoming"))
}

// identityAttributesOf returns the stored identity attributes of a profile.
func identityAttributesOf(t *testing.T, profileID string) map[string]interface{} {
	t.Helper()
	p, err := profileStore.GetProfile(context.Background(), profileID, tenantOrg.ID)
	require.NoError(t, err)
	require.NotNil(t, p)
	return p.IdentityAttributes
}

// TestMergeKeepsTheIdentityAttributesOfTheLinkedProfile covers an anonymous profile merged with a
// profile linked to a user. The identity provider is the source of truth for the identity attributes
// of the linked profile, so its values are kept even under the overwrite strategy, whichever side
// each profile is on, and the anonymous profile only fills the attributes the linked one has no
// value for, nested ones included.
func TestMergeKeepsTheIdentityAttributesOfTheLinkedProfile(t *testing.T) {
	for _, linkedIsExisting := range []bool{true, false} {
		db := candidateWorkerDB(t)
		_, err := db.Exec(`INSERT INTO profile_schema (attribute_id, org_id, attribute_name, display_name,
			value_type, merge_strategy, application_identifier, mutability, scope)
			VALUES ('attr-email', 'org-id-tenant', 'identity_attributes.email', 'email', 'string', 'overwrite',
			'', 'readWrite', 'identity_attributes')`)
		require.NoError(t, err)
		schemaAttribute(t, db, "identity_attributes.phone", "string", "")
		schemaAttribute(t, db, "identity_attributes.name", "string", "")
		schemaAttribute(t, db, "identity_attributes.address", "complex", "",
			"identity_attributes.address.country", "identity_attributes.address.city")
		schemaAttribute(t, db, "identity_attributes.address.country", "string", "")
		schemaAttribute(t, db, "identity_attributes.address.city", "string", "")
		linked := workerProfile(t, db, "linked", "user-1",
			`{"email":"idp@b.c","address":{"country":"LK"},"name":""}`, 2*time.Hour)
		anonymous := workerProfile(t, db, "anonymous", "",
			`{"email":"anon@b.c","phone":"111","address":{"country":"IN","city":"Kandy"},"name":"Anon"}`, time.Hour)

		existing, incoming := linked, anonymous
		if !linkedIsExisting {
			existing, incoming = anonymous, linked
		}
		survivor, err := MergeMatchedProfiles(context.Background(), tenantOrg.ID, existing, incoming, "test")

		require.NoError(t, err)
		require.NotNil(t, survivor)
		require.Equal(t, "linked", survivor.ProfileID)
		want := map[string]interface{}{
			"email":   "idp@b.c",
			"phone":   "111",
			"address": map[string]interface{}{"country": "LK", "city": "Kandy"},
			"name":    "Anon",
		}
		require.Equal(t, want, survivor.IdentityAttributes)
		require.Equal(t, want, identityAttributesOf(t, "linked"))
	}
}

// TestMergeOfTwoAnonymousProfilesMergesTheirIdentityAttributes covers two anonymous profiles,
// which have no identity provider data, so their identity attributes merge as before.
func TestMergeOfTwoAnonymousProfilesMergesTheirIdentityAttributes(t *testing.T) {
	db := candidateWorkerDB(t)
	schemaAttribute(t, db, "identity_attributes.email", "string", "")
	schemaAttribute(t, db, "identity_attributes.phone", "string", "")
	first := workerProfile(t, db, "first", "", `{"email":"a@b.c"}`, time.Hour)
	second := workerProfile(t, db, "second", "", `{"phone":"111"}`, 0)

	survivor, err := MergeMatchedProfiles(context.Background(), tenantOrg.ID, first, second, "test")

	require.NoError(t, err)
	require.NotNil(t, survivor)
	require.Equal(t, "a@b.c", survivor.IdentityAttributes["email"])
	require.Equal(t, "111", survivor.IdentityAttributes["phone"])
}

// TestMergeLeavesOutTheValuesOfDeletedAttributes covers a trait deleted from the schema. Its values stay on
// the profiles, and the merged profile must not carry them on.
func TestMergeLeavesOutTheValuesOfDeletedAttributes(t *testing.T) {
	db := candidateWorkerDB(t)
	schemaAttribute(t, db, "identity_attributes.email", "string", "")
	schemaAttribute(t, db, "traits.city", "string", "")
	linked := workerProfile(t, db, "linked", "user-1", `{"email":"a@b.c"}`, 2*time.Hour)
	anonymous := workerProfile(t, db, "anonymous", "", `{"email":"x@b.c","phone":"111"}`, time.Hour)
	_, err := db.Exec(`UPDATE profiles SET traits = '{"city":"Kandy","tier":"gold"}' WHERE profile_id = 'anonymous'`)
	require.NoError(t, err)
	anonymous.Traits = map[string]interface{}{"city": "Kandy", "tier": "gold"}

	survivor, err := MergeMatchedProfiles(context.Background(), tenantOrg.ID, linked, anonymous, "test")

	require.NoError(t, err)
	require.NotNil(t, survivor)
	require.Equal(t, "linked", survivor.ProfileID)
	require.Equal(t, map[string]interface{}{"city": "Kandy"}, survivor.Traits)
	require.Equal(t, map[string]interface{}{"email": "a@b.c"}, survivor.IdentityAttributes)
	stored, err := profileStore.GetProfile(context.Background(), "linked", tenantOrg.ID)
	require.NoError(t, err)
	require.Equal(t, map[string]interface{}{"city": "Kandy"}, stored.Traits)
	require.Equal(t, map[string]interface{}{"email": "a@b.c"}, stored.IdentityAttributes)
}

// reindexCall is one call a merge made to the post-merge reindex.
type reindexCall struct {
	master     string
	mergedAway []string
}

// captureReindex records the calls merges make to the post-merge reindex for the rest of the test.
func captureReindex(t *testing.T) *[]reindexCall {
	t.Helper()
	calls := &[]reindexCall{}
	previous := reindexAfterMergeFunc
	RegisterReindexAfterMergeFunc(func(_ context.Context, masterID string, mergedAwayIDs []string, _ string,
		_ profileModel.Profile) {
		*calls = append(*calls, reindexCall{master: masterID, mergedAway: append([]string(nil), mergedAwayIDs...)})
	})
	t.Cleanup(func() { reindexAfterMergeFunc = previous })
	return calls
}

// TestEveryProfileThatBecomesAChildIsReindexed covers each merge shape. The profiles handed to the
// reindex are the ones that became children, whose index and rejections move to the master. That is not
// always the incoming profile: a permanent incoming profile takes over a temporary existing one, and two
// temporary profiles with no children both move under a new master. Handing over only the incoming
// profile left the rejections of a demoted existing profile on a child, where no evaluation reads them.
func TestEveryProfileThatBecomesAChildIsReindexed(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		existingUser, newUser string
		incomingHasChild      bool
		wantMaster            string // "" for a new master
		wantMergedAway        []string
	}{
		{name: "a permanent profile takes over a temporary one", existingUser: "", newUser: "u-1",
			wantMaster: "incoming", wantMergedAway: []string{"existing"}},
		{name: "a temporary profile joins a permanent one", existingUser: "u-1", newUser: "",
			wantMaster: "existing", wantMergedAway: []string{"incoming"}},
		{name: "two permanent profiles of one user", existingUser: "u-1", newUser: "u-1",
			wantMaster: "existing", wantMergedAway: []string{"incoming"}},
		{name: "a temporary master takes another temporary profile", existingUser: "", newUser: "",
			incomingHasChild: true, wantMaster: "incoming", wantMergedAway: []string{"existing"}},
		{name: "two temporary profiles move under a new master", existingUser: "", newUser: "",
			wantMaster: "", wantMergedAway: []string{"incoming", "existing"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := candidateWorkerDB(t)
			calls := captureReindex(t)
			existing := workerProfile(t, db, "existing", tc.existingUser, `{"email":"a"}`, time.Hour)
			incoming := workerProfile(t, db, "incoming", tc.newUser, `{"email":"a"}`, 0)
			if tc.incomingHasChild {
				workerProfile(t, db, "kid", "", `{"email":"a"}`, 2*time.Hour)
				makeChild(t, db, "kid", "incoming")
			}

			master, err := MergeMatchedProfiles(context.Background(), tenantOrg.ID, existing, incoming, "test")

			require.NoError(t, err)
			require.NotNil(t, master)
			if tc.wantMaster != "" {
				require.Equal(t, tc.wantMaster, master.ProfileID)
			} else {
				require.NotContains(t, []string{"existing", "incoming"}, master.ProfileID)
			}
			require.Len(t, *calls, 1)
			require.Equal(t, master.ProfileID, (*calls)[0].master)
			require.ElementsMatch(t, tc.wantMergedAway, (*calls)[0].mergedAway)
			for _, child := range tc.wantMergedAway {
				status, parent := referenceOf(t, db, child)
				require.Equal(t, "MERGED_TO", status, child)
				require.Equal(t, master.ProfileID, parent, child)
			}
		})
	}
}
