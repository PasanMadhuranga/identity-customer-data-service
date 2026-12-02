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

package jobs

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wso2/identity-customer-data-service/internal/system/database"
	"github.com/wso2/identity-customer-data-service/internal/system/database/provider"
	"github.com/wso2/identity-customer-data-service/internal/system/database/scripts"
	"github.com/wso2/identity-customer-data-service/internal/system/log"
	"github.com/wso2/identity-customer-data-service/test/setup"
)

const testType = "test_job"

func newJobsDB(t *testing.T) *sql.DB {
	t.Helper()
	require.NoError(t, log.Init("ERROR"))
	testDB, err := setup.SetupTestSQLite()
	require.NoError(t, err)
	provider.SetTestDB(testDB.DB, database.TypeSQLite)
	ResetAvailabilityForTest()
	t.Cleanup(func() {
		provider.SetTestDB(nil, "")
		testDB.Terminate()
		ResetAvailabilityForTest()
	})
	return testDB.DB
}

func stored(t *testing.T, jobID string) *Job {
	t.Helper()
	job, err := one(context.Background(), scripts.LockBackgroundJob, jobID)
	require.NoError(t, err)
	return job
}

// isDone reports whether a job is kept as done.
func isDone(t *testing.T, jobID string) bool {
	t.Helper()
	job := stored(t, jobID)
	return job != nil && job.Status == StatusDone
}

func TestARequestWithTheSameKeyMergesIntoTheJob(t *testing.T) {
	newJobsDB(t)
	ctx := context.Background()

	first, err := Enqueue(ctx, testType, "tree-1", "org-a", "org-a", `{"n":1}`)
	require.NoError(t, err)
	second, err := Enqueue(ctx, testType, "tree-1", "org-a", "org-a", `{"n":2}`)
	require.NoError(t, err)
	other, err := Enqueue(ctx, testType, "", "org-a", "org-a", `{"n":3}`)
	require.NoError(t, err)

	assert.Equal(t, first.JobID, second.JobID)
	job := stored(t, first.JobID)
	assert.Equal(t, 2, job.Generation)
	assert.Equal(t, `{"n":2}`, job.Payload)
	assert.NotEqual(t, first.JobID, other.JobID, "an empty key never merges")
	assert.Equal(t, other.JobID, stored(t, other.JobID).JobKey)
}

func TestRequestsWithTheSameKeyAtOnceMakeOneJob(t *testing.T) {
	newJobsDB(t)
	ctx := context.Background()
	var requests sync.WaitGroup
	for i := 0; i < 8; i++ {
		requests.Add(1)
		go func() {
			defer requests.Done()
			_, err := Enqueue(ctx, testType, "tree-1", "org-a", "org-a", `{}`)
			assert.NoError(t, err)
		}()
	}
	requests.Wait()

	all, err := All(ctx)
	require.NoError(t, err)
	require.Len(t, all, 1)
	assert.Equal(t, 8, all[0].Generation)
}

func TestALeasedJobIsTakenOnlyOnceItsLeaseEnds(t *testing.T) {
	newJobsDB(t)
	ctx := context.Background()
	job, err := Enqueue(ctx, testType, "", "org-a", "org-a", `{}`)
	require.NoError(t, err)
	now := time.Now().UTC()

	first, err := Claim(ctx, job.JobID, "node-1", now, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, first)
	second, err := Claim(ctx, job.JobID, "node-2", now.Add(30*time.Second), time.Minute)
	require.NoError(t, err)
	assert.Nil(t, second, "node-1 holds the lease")

	saved, err := SaveProgress(ctx, *first, `{"at":5}`, now, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, saved)

	taken, err := Claim(ctx, job.JobID, "node-2", now.Add(2*time.Minute), time.Minute)
	require.NoError(t, err)
	require.NotNil(t, taken, "the lease of node-1 ended")
	assert.Equal(t, `{"at":5}`, taken.Progress, "node-2 resumes from the progress")

	_, err = SaveProgress(ctx, *first, `{"at":6}`, now.Add(2*time.Minute), time.Minute)
	assert.ErrorIs(t, err, ErrLost, "node-1 lost the job")
	require.NoError(t, Finish(ctx, *first))
	assert.NotNil(t, stored(t, job.JobID), "a node that lost the job does not finish it")

	require.NoError(t, Finish(ctx, *taken))
	assert.True(t, isDone(t, job.JobID))
}

func TestAJobMergedDuringARunRunsAgainFromTheStart(t *testing.T) {
	newJobsDB(t)
	ctx := context.Background()
	job, err := Enqueue(ctx, testType, "tree-1", "org-a", "org-a", `{"n":1}`)
	require.NoError(t, err)
	running, err := Claim(ctx, job.JobID, "node-1", time.Now().UTC(), time.Minute)
	require.NoError(t, err)
	running, err = SaveProgress(ctx, *running, `{"at":5}`, time.Now().UTC(), time.Minute)
	require.NoError(t, err)

	_, err = Enqueue(ctx, testType, "tree-1", "org-a", "org-a", `{"n":2}`)
	require.NoError(t, err)
	require.NoError(t, Finish(ctx, *running))

	again := stored(t, job.JobID)
	require.NotNil(t, again, "the merged request is not done yet")
	assert.Equal(t, StatusPending, again.Status)
	assert.Empty(t, again.Progress, "the next run starts from the beginning")
	assert.Empty(t, again.LeaseOwner)

	rerun, err := Claim(ctx, job.JobID, "node-1", time.Now().UTC(), time.Minute)
	require.NoError(t, err)
	assert.Equal(t, 2, rerun.RunGeneration)
	require.NoError(t, Finish(ctx, *rerun))
	assert.True(t, isDone(t, job.JobID))
}

func TestAFailedRunIsTriedAgainLaterAndStopsAfterTheLastAttempt(t *testing.T) {
	newJobsDB(t)
	ctx := context.Background()
	job, err := Enqueue(ctx, testType, "", "org-a", "org-a", `{}`)
	require.NoError(t, err)
	now := time.Now().UTC()

	for attempt := 1; attempt <= MaxAttempts; attempt++ {
		claimed, err := Claim(ctx, job.JobID, "node-1", now, time.Minute)
		require.NoError(t, err)
		require.NotNil(t, claimed, "attempt %d", attempt)
		claimed, err = SaveProgress(ctx, *claimed, `{"at":7}`, now, time.Minute)
		require.NoError(t, err)
		failed, err := Fail(ctx, *claimed, errors.New("boom"), now)
		require.NoError(t, err)
		assert.Equal(t, attempt, failed.Attempts)

		retry := stored(t, job.JobID)
		assert.Equal(t, "boom", retry.LastError)
		assert.Equal(t, `{"at":7}`, retry.Progress, "a retry resumes from the progress")
		assert.Empty(t, retry.LeaseOwner)
		notYet, err := Claim(ctx, job.JobID, "node-1", now, time.Minute)
		require.NoError(t, err)
		assert.Nil(t, notYet, "not before the retry delay")
		now = retry.NotBefore
	}
	assert.Equal(t, StatusFailed, stored(t, job.JobID).Status)
	never, err := Claim(ctx, job.JobID, "node-1", now.Add(24*time.Hour), time.Minute)
	require.NoError(t, err)
	assert.Nil(t, never, "a failed job is not run again")

	_, err = Enqueue(ctx, testType, job.JobKey, "org-a", "org-a", `{}`)
	require.NoError(t, err)
	revived := stored(t, job.JobID)
	assert.Equal(t, StatusPending, revived.Status, "a new request makes a failed job pending again")
	assert.Zero(t, revived.Attempts)
}

func TestRetryDelayDoublesUpToItsLimit(t *testing.T) {
	assert.Equal(t, 30*time.Second, RetryDelay(1))
	assert.Equal(t, time.Minute, RetryDelay(2))
	assert.Equal(t, 8*time.Minute, RetryDelay(5))
	assert.Equal(t, 30*time.Minute, RetryDelay(MaxAttempts))
}

func TestWithoutTheTableNothingRuns(t *testing.T) {
	db := newJobsDB(t)
	_, err := db.Exec(`DROP TABLE background_jobs`)
	require.NoError(t, err)
	ResetAvailabilityForTest()

	assert.False(t, Available(context.Background()))
	RunOnce(context.Background())
}
