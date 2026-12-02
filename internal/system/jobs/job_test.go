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
	"strconv"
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

func TestEachRequestIsAJobInSeqOrder(t *testing.T) {
	newJobsDB(t)
	ctx := context.Background()

	first, err := Enqueue(ctx, testType, "org-a", "org-a", `{"n":1}`)
	require.NoError(t, err)
	second, err := Enqueue(ctx, testType, "sub-b", "org-a", `{"n":1}`)
	require.NoError(t, err)

	all, err := All(ctx)
	require.NoError(t, err)
	require.Len(t, all, 2, "the same request twice makes two jobs")
	assert.Equal(t, []string{first.JobID, second.JobID}, []string{all[0].JobID, all[1].JobID})
	assert.Less(t, all[0].Seq, all[1].Seq)
	assert.Equal(t, "sub-b", all[1].InitiatorOrgID)
	assert.Equal(t, "org-a", all[1].PrimaryOrgID)
	assert.Equal(t, StatusPending, all[1].Status)
}

func TestRequestsAtOnceEachMakeAJob(t *testing.T) {
	newJobsDB(t)
	ctx := context.Background()
	var requests sync.WaitGroup
	for i := 0; i < 8; i++ {
		requests.Add(1)
		go func() {
			defer requests.Done()
			_, err := Enqueue(ctx, testType, "org-a", "org-a", `{}`)
			assert.NoError(t, err)
		}()
	}
	requests.Wait()

	all, err := All(ctx)
	require.NoError(t, err)
	require.Len(t, all, 8)
	seqs := map[int64]bool{}
	for _, job := range all {
		seqs[job.Seq] = true
	}
	assert.Len(t, seqs, 8, "each job has its own seq")
}

func TestALeasedJobIsTakenOnlyOnceItsLeaseEnds(t *testing.T) {
	newJobsDB(t)
	ctx := context.Background()
	job, err := Enqueue(ctx, testType, "org-a", "org-a", `{}`)
	require.NoError(t, err)
	now := time.Now().UTC()

	first, err := Claim(ctx, job, false, "node-1", now, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, first)
	assert.Equal(t, StatusRunning, stored(t, job.JobID).Status)
	second, err := Claim(ctx, job, false, "node-2", now.Add(30*time.Second), time.Minute)
	require.NoError(t, err)
	assert.Nil(t, second, "node-1 holds the lease")

	saved, err := SaveProgress(ctx, *first, `{"at":5}`, now, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, saved)

	taken, err := Claim(ctx, job, false, "node-2", now.Add(2*time.Minute), time.Minute)
	require.NoError(t, err)
	require.NotNil(t, taken, "the lease of node-1 ended")
	assert.Equal(t, `{"at":5}`, taken.Progress, "node-2 resumes from the progress")

	_, err = SaveProgress(ctx, *first, `{"at":6}`, now.Add(2*time.Minute), time.Minute)
	assert.ErrorIs(t, err, ErrLost, "node-1 lost the job")
	require.NoError(t, Finish(ctx, *first))
	assert.False(t, isDone(t, job.JobID), "a node that lost the job does not finish it")

	require.NoError(t, Finish(ctx, *taken))
	assert.True(t, isDone(t, job.JobID))
}

func jobIDs(list []Job) []string {
	ids := make([]string, 0, len(list))
	for _, job := range list {
		ids = append(ids, job.JobID)
	}
	return ids
}

func statusOf(t *testing.T, list ...Job) []string {
	t.Helper()
	statuses := make([]string, 0, len(list))
	for _, job := range list {
		statuses = append(statuses, stored(t, job.JobID).Status)
	}
	return statuses
}

func TestAnOrderedLaneRunsOneBatchAtATimeFromItsOldestJob(t *testing.T) {
	newJobsDB(t)
	ctx := context.Background()
	// After the jobs recorded below, which can start from when they are recorded.
	now := time.Now().UTC().Add(time.Second)
	lane := make([]Job, 0, 4)
	for _, initiator := range []string{"org-a", "sub-b", "sub-c"} {
		job, err := Enqueue(ctx, testType, initiator, "org-a", `{}`)
		require.NoError(t, err)
		lane = append(lane, job)
	}
	otherTree, err := Enqueue(ctx, testType, "org-z", "org-z", `{}`)
	require.NoError(t, err)

	notHead, err := Claim(ctx, lane[1], true, "node-1", now, time.Minute)
	require.NoError(t, err)
	assert.Nil(t, notHead, "only the oldest job of a lane starts it")

	run, err := Claim(ctx, lane[0], true, "node-1", now, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, run)
	assert.Equal(t, jobIDs(lane), jobIDs(run.Batch), "the pending jobs of the lane run together")
	assert.Equal(t, []string{StatusRunning, StatusRunning, StatusRunning}, statusOf(t, lane...))

	later, err := Enqueue(ctx, testType, "sub-b", "org-a", `{}`)
	require.NoError(t, err)
	blocked, err := Claim(ctx, later, true, "node-2", now, time.Minute)
	require.NoError(t, err)
	assert.Nil(t, blocked, "a job recorded during the run waits for the batch")
	elsewhere, err := Claim(ctx, otherTree, true, "node-2", now, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, elsewhere, "another tree has its own lane")
	assert.Equal(t, []string{otherTree.JobID}, jobIDs(elsewhere.Batch))

	saved, err := SaveProgress(ctx, *run, `{"at":1}`, now, time.Minute)
	require.NoError(t, err)
	assert.Equal(t, jobIDs(lane), jobIDs(saved.Batch), "the batch is kept through a save")
	require.NoError(t, Finish(ctx, *saved))
	assert.Equal(t, []string{StatusDone, StatusDone, StatusDone, StatusPending}, statusOf(t, append(lane, later)...))

	next, err := Claim(ctx, later, true, "node-2", now, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, next, "the job recorded during the run starts the next batch")
	assert.Equal(t, []string{later.JobID}, jobIDs(next.Batch))
}

func TestABatchTakesAtMostMaxBatchJobs(t *testing.T) {
	newJobsDB(t)
	ctx := context.Background()
	defer func(size int) { MaxBatch = size }(MaxBatch)
	MaxBatch = 2
	var lane []Job
	for i := 0; i < 3; i++ {
		job, err := Enqueue(ctx, testType, "org-a", "org-a", `{}`)
		require.NoError(t, err)
		lane = append(lane, job)
	}

	run, err := Claim(ctx, lane[0], true, "node-1", time.Now().UTC(), time.Minute)
	require.NoError(t, err)
	require.NotNil(t, run)
	assert.Equal(t, jobIDs(lane[:2]), jobIDs(run.Batch))
	assert.Equal(t, StatusPending, stored(t, lane[2].JobID).Status)
}

func TestTheHeadOfALaneIsItsOldestRunningJobThenItsOldestPendingJob(t *testing.T) {
	now := time.Now().UTC()
	ordered := func(jobType string) bool { return jobType == "ordered" }
	job := func(seq int64, jobType, tree, status string) Job {
		return Job{Seq: seq, JobID: strconv.FormatInt(seq, 10), JobType: jobType, PrimaryOrgID: tree, Status: status,
			NotBefore: now}
	}
	all := make([]Job, 0, 14)
	all = append(all,
		job(1, "ordered", "t1", StatusDone),
		job(2, "ordered", "t1", StatusPending),
		job(3, "ordered", "t1", StatusRunning),
		job(4, "ordered", "t1", StatusRunning),
		job(5, "ordered", "t2", StatusFailed),
		job(6, "ordered", "t2", StatusPending),
		job(7, "ordered", "t2", StatusPending),
		job(8, "parallel", "t1", StatusPending),
		job(9, "parallel", "t1", StatusRunning),
		job(10, "parallel", "t1", StatusFailed),
	)
	leased := job(11, "ordered", "t3", StatusRunning)
	leased.LeaseOwner, leased.LeaseUntil = "node-2", now.Add(time.Minute)
	waiting := job(12, "ordered", "t4", StatusRunning)
	waiting.NotBefore = now.Add(time.Minute)
	all = append(all, leased, job(13, "ordered", "t3", StatusPending), waiting, job(14, "ordered", "t4", StatusPending))

	found := heads(all, ordered, "node-1", now)
	seqs := make([]int64, 0, len(found))
	for _, head := range found {
		seqs = append(seqs, head.Seq)
	}
	assert.ElementsMatch(t, []int64{3, 6, 8, 9}, seqs,
		"a running batch, the oldest pending job, and each startable job of a parallel type; a lane whose head "+
			"another node holds or that waits for a retry starts nothing")
}

func TestAFailedRunIsTriedAgainLaterAndStopsAfterTheLastAttempt(t *testing.T) {
	newJobsDB(t)
	ctx := context.Background()
	job, err := Enqueue(ctx, testType, "org-a", "org-a", `{}`)
	require.NoError(t, err)
	now := time.Now().UTC()

	for attempt := 1; attempt <= MaxAttempts; attempt++ {
		claimed, err := Claim(ctx, job, false, "node-1", now, time.Minute)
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
		if attempt < MaxAttempts {
			assert.Equal(t, StatusRunning, retry.Status, "a job waits for its retry as running")
		}
		notYet, err := Claim(ctx, job, false, "node-1", now, time.Minute)
		require.NoError(t, err)
		assert.Nil(t, notYet, "not before the retry delay")
		now = retry.NotBefore
	}
	assert.Equal(t, StatusFailed, stored(t, job.JobID).Status)
	never, err := Claim(ctx, job, false, "node-1", now.Add(24*time.Hour), time.Minute)
	require.NoError(t, err)
	assert.Nil(t, never, "a failed job is not run again")
}

func TestABatchIsTriedAgainTogetherAndStopsTogether(t *testing.T) {
	newJobsDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Add(time.Second)
	var lane []Job
	for i := 0; i < 2; i++ {
		job, err := Enqueue(ctx, testType, "org-a", "org-a", `{}`)
		require.NoError(t, err)
		lane = append(lane, job)
	}

	for attempt := 1; attempt <= MaxAttempts; attempt++ {
		run, err := Claim(ctx, lane[0], true, "node-1", now, time.Minute)
		require.NoError(t, err)
		require.NotNil(t, run, "attempt %d", attempt)
		assert.Equal(t, jobIDs(lane), jobIDs(run.Batch), "a retry has the same batch")
		_, err = Fail(ctx, *run, errors.New("boom"), now)
		require.NoError(t, err)
		other, err := Claim(ctx, lane[1], true, "node-2", now.Add(time.Hour), time.Minute)
		require.NoError(t, err)
		assert.Nil(t, other, "only the head resumes the batch")
		now = stored(t, lane[0].JobID).NotBefore
	}
	assert.Equal(t, []string{StatusFailed, StatusFailed}, statusOf(t, lane...), "the batch stops with its head")

	next, err := Enqueue(ctx, testType, "org-a", "org-a", `{}`)
	require.NoError(t, err)
	run, err := Claim(ctx, next, true, "node-1", now, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, run, "a failed batch does not hold back the next job of the lane")
	assert.Equal(t, []string{next.JobID}, jobIDs(run.Batch))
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
