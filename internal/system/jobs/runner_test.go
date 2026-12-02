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
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stepHandler is a job type for the tests: each run saves progress once per step, then ends with outcome.
type stepHandler struct {
	mu        sync.Mutex
	steps     int
	outcome   error
	ordered   bool
	runs      int
	batches   [][]string
	refreshed []Job
}

func (h *stepHandler) Ordered() bool { return h.ordered }

func (h *stepHandler) Refresh(_ context.Context, jobs []Job) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.refreshed = jobs
}

func (h *stepHandler) Run(_ context.Context, job *Job, save SaveFunc) error {
	h.mu.Lock()
	h.runs++
	h.batches = append(h.batches, jobIDs(job.Batch))
	steps, outcome := h.steps, h.outcome
	h.mu.Unlock()
	for i := 1; i <= steps; i++ {
		if _, err := save(`{"step":` + string(rune('0'+i)) + `}`); err != nil {
			return err
		}
	}
	return outcome
}

func registerForTest(t *testing.T, handler Handler) {
	t.Helper()
	Register(testType, handler)
	t.Cleanup(func() {
		registry.mu.Lock()
		delete(registry.handlers, testType)
		registry.mu.Unlock()
	})
}

func TestTheRunnerFinishesFailsOrLeavesAJobByHowItsRunEnds(t *testing.T) {
	for name, tc := range map[string]struct {
		outcome    error
		wantGone   bool
		wantStatus string
		wantTries  int
	}{
		"done":   {outcome: nil, wantGone: true},
		"failed": {outcome: errors.New("boom"), wantStatus: StatusRunning, wantTries: 1},
		"lost":   {outcome: ErrLost, wantStatus: StatusRunning},
	} {
		t.Run(name, func(t *testing.T) {
			newJobsDB(t)
			ctx := context.Background()
			handler := &stepHandler{steps: 2, outcome: tc.outcome}
			registerForTest(t, handler)
			job, err := Enqueue(ctx, testType, "org-a", "org-a", `{}`)
			require.NoError(t, err)

			RunOnce(ctx)

			assert.Equal(t, 1, handler.runs)
			assert.Len(t, handler.refreshed, 1, "the type is given its jobs")
			after := stored(t, job.JobID)
			if tc.wantGone {
				assert.True(t, isDone(t, job.JobID))
				return
			}
			require.NotNil(t, after)
			assert.Equal(t, tc.wantStatus, after.Status)
			assert.Equal(t, tc.wantTries, after.Attempts)
			assert.Equal(t, `{"step":2}`, after.Progress)
		})
	}
}

func TestTheStartedRunnerRunsAJobItIsWokenFor(t *testing.T) {
	newJobsDB(t)
	ctx := context.Background()
	handler := &stepHandler{steps: 1}
	registerForTest(t, handler)
	Start()
	t.Cleanup(func() {
		stopCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		require.NoError(t, Stop(stopCtx))
	})

	job, err := Enqueue(ctx, testType, "org-a", "org-a", `{}`)
	require.NoError(t, err)
	Wake()

	require.Eventually(t, func() bool { return isDone(t, job.JobID) }, 5*time.Second, 10*time.Millisecond)
}

// blockingHandler saves progress, then waits for the server to stop.
type blockingHandler struct {
	saved chan struct{}
}

func (h *blockingHandler) Refresh(context.Context, []Job) {}

func (h *blockingHandler) Ordered() bool { return false }

func (h *blockingHandler) Run(ctx context.Context, _ *Job, save SaveFunc) error {
	if _, err := save(`{"step":1}`); err != nil {
		return err
	}
	close(h.saved)
	<-ctx.Done()
	return ctx.Err()
}

// TestAGracefulStopLeavesTheJobRunningAndReleased covers a server that stops while a job runs: the run is not a
// failure, and the job gives up its lease, so a node resumes it from its progress at once.
func TestAGracefulStopLeavesTheJobRunningAndReleased(t *testing.T) {
	newJobsDB(t)
	ctx := context.Background()
	handler := &blockingHandler{saved: make(chan struct{})}
	registerForTest(t, handler)
	Start()
	job, err := Enqueue(ctx, testType, "org-a", "org-a", `{}`)
	require.NoError(t, err)
	Wake()
	select {
	case <-handler.saved:
	case <-time.After(5 * time.Second):
		t.Fatal("the job did not start")
	}

	stopCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	require.NoError(t, Stop(stopCtx))

	after := stored(t, job.JobID)
	require.NotNil(t, after)
	assert.Equal(t, StatusRunning, after.Status)
	assert.Zero(t, after.Attempts, "a stop is not a failed attempt")
	assert.Empty(t, after.LastError)
	assert.Empty(t, after.LeaseOwner, "the lease is released")
	assert.Equal(t, `{"step":1}`, after.Progress)
	resumed, err := Claim(ctx, job, false, "node-2", time.Now().UTC(), time.Minute)
	require.NoError(t, err)
	assert.NotNil(t, resumed, "another node takes it at once")
}

// TestADoneJobIsKeptUntilEveryNodeHasSeenItEnd covers the done row: a type is not given a done job, so each node
// drops what it kept for it at its next check, and the row goes after DoneRetention.
func TestADoneJobIsKeptUntilEveryNodeHasSeenItEnd(t *testing.T) {
	db := newJobsDB(t)
	ctx := context.Background()
	handler := &stepHandler{}
	registerForTest(t, handler)
	job, err := Enqueue(ctx, testType, "org-a", "org-a", `{}`)
	require.NoError(t, err)

	RunOnce(ctx)
	require.True(t, isDone(t, job.JobID))
	done := stored(t, job.JobID)
	assert.True(t, done.Holds(time.Now().UTC()), "a node may not have seen it end yet")
	assert.False(t, done.Holds(time.Now().UTC().Add(DoneRetention)))

	RunOnce(ctx)
	assert.Empty(t, handler.refreshed, "a type is not given a done job")
	require.NotNil(t, stored(t, job.JobID), "the row is kept for DoneRetention")

	_, err = db.Exec(`UPDATE background_jobs SET updated_at = ? WHERE job_id = ?`,
		time.Now().UTC().Add(-DoneRetention-time.Second), job.JobID)
	require.NoError(t, err)
	RunOnce(ctx)
	assert.Nil(t, stored(t, job.JobID))
}

func TestTheRunnerRunsEachLaneOfAnOrderedTypeAsOneBatch(t *testing.T) {
	newJobsDB(t)
	ctx := context.Background()
	handler := &stepHandler{steps: 1, ordered: true}
	registerForTest(t, handler)
	treeA := make([]Job, 0, 3)
	for _, initiator := range []string{"org-a", "sub-b", "sub-b"} {
		job, err := Enqueue(ctx, testType, initiator, "org-a", `{}`)
		require.NoError(t, err)
		treeA = append(treeA, job)
	}
	treeZ, err := Enqueue(ctx, testType, "org-z", "org-z", `{}`)
	require.NoError(t, err)

	RunOnce(ctx)

	assert.Equal(t, [][]string{jobIDs(treeA), {treeZ.JobID}}, handler.batches, "one run for each tree")
	for _, job := range append(treeA, treeZ) {
		assert.True(t, isDone(t, job.JobID))
	}
}

// shortLease shortens the lease, and so its renewal, for a test.
func shortLease(t *testing.T, lease time.Duration) {
	t.Helper()
	saved := Lease
	Lease = lease
	t.Cleanup(func() { Lease = saved })
}

// slowHandler runs one long step that saves no progress, as the backfill of a large organization
// does, until hold ends or its run stops.
type slowHandler struct {
	hold    time.Duration
	started chan struct{}
	ended   chan error
}

func (h *slowHandler) Refresh(context.Context, []Job) {}

func (h *slowHandler) Ordered() bool { return true }

func (h *slowHandler) Run(ctx context.Context, _ *Job, _ SaveFunc) error {
	close(h.started)
	select {
	case <-time.After(h.hold):
		h.ended <- nil
		return nil
	case <-ctx.Done():
		h.ended <- ctx.Err()
		return ctx.Err()
	}
}

func TestARunLongerThanTheLeaseKeepsItsJob(t *testing.T) {
	newJobsDB(t)
	ctx := context.Background()
	shortLease(t, 300*time.Millisecond)
	handler := &slowHandler{hold: 1200 * time.Millisecond, started: make(chan struct{}), ended: make(chan error, 1)}
	registerForTest(t, handler)
	job, err := Enqueue(ctx, testType, "org-a", "org-a", `{}`)
	require.NoError(t, err)

	runs := make(chan struct{})
	go func() {
		defer close(runs)
		RunOnce(ctx)
	}()
	<-handler.started
	// Well past the lease of the claim, another node still cannot take the job.
	for i := 0; i < 3; i++ {
		time.Sleep(Lease)
		taken, err := Claim(ctx, job, true, "node-2", time.Now().UTC(), time.Minute)
		require.NoError(t, err)
		require.Nil(t, taken, "the lease is renewed while the step runs, %d leases after the claim", i+1)
	}
	<-runs
	assert.NoError(t, <-handler.ended, "the step runs to its end")
	assert.True(t, isDone(t, job.JobID))
}

func TestARunThatLosesItsJobStops(t *testing.T) {
	db := newJobsDB(t)
	ctx := context.Background()
	shortLease(t, 400*time.Millisecond)
	handler := &slowHandler{hold: time.Minute, started: make(chan struct{}), ended: make(chan error, 1)}
	registerForTest(t, handler)
	job, err := Enqueue(ctx, testType, "org-a", "org-a", `{}`)
	require.NoError(t, err)

	runs := make(chan struct{})
	go func() {
		defer close(runs)
		RunOnce(ctx)
	}()
	<-handler.started
	// Another node takes the job over, as after a lease that ended while this node could not renew it.
	_, err = db.Exec(`UPDATE background_jobs SET lease_owner = 'node-2', lease_until = ? WHERE job_id = ?`,
		time.Now().UTC().Add(time.Hour), job.JobID)
	require.NoError(t, err)

	select {
	case <-runs:
	case <-time.After(5 * time.Second):
		t.Fatal("the run did not stop")
	}
	assert.ErrorIs(t, <-handler.ended, context.Canceled, "the step stops")
	after := stored(t, job.JobID)
	require.NotNil(t, after)
	assert.Equal(t, "node-2", after.LeaseOwner, "the node that took the job keeps it")
	assert.Equal(t, StatusRunning, after.Status)
	assert.Zero(t, after.Attempts, "a lost job is not a failed attempt")
}
