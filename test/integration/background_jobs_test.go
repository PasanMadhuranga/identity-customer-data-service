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
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wso2/identity-customer-data-service/internal/system/jobs"
)

// Test_BackgroundJobLifecycle runs jobs through the store on the datasource of the suite: a lane of a type that runs
// in order, with a batch, a job recorded during the run, a failed attempt, a run released on a stop, and the end;
// and a job of a type that runs in parallel. The engines store the numbers, the text and the times of a job in
// different types, give the seq in different ways, and lock the lane in different ways, so each one is covered.
func Test_BackgroundJobLifecycle(t *testing.T) {
	ctx := context.Background()
	org := fmt.Sprintf("org-lifecycle-%d", time.Now().UnixNano())
	const jobType = "integration_test"
	statuses := func() []string {
		t.Helper()
		list, err := jobs.OfTree(ctx, org, jobType)
		require.NoError(t, err)
		got := make([]string, 0, len(list))
		for _, job := range list {
			got = append(got, job.Status)
		}
		return got
	}

	first, err := jobs.Enqueue(ctx, jobType, org, org, `{"n":1}`)
	require.NoError(t, err)
	second, err := jobs.Enqueue(ctx, jobType, "sub-"+org, org, `{"n":2}`)
	require.NoError(t, err)
	list, err := jobs.OfTree(ctx, org, jobType)
	require.NoError(t, err)
	require.Len(t, list, 2)
	require.Less(t, list[0].JobSeq, list[1].JobSeq)
	require.Equal(t, "sub-"+org, list[1].InitiatorOrgID)

	now := time.Now().UTC().Add(time.Second)
	notHead, err := jobs.Claim(ctx, second, true, "node-1", now, time.Minute)
	require.NoError(t, err)
	require.Nil(t, notHead, "only the oldest job of the lane starts it")
	run, err := jobs.Claim(ctx, first, true, "node-1", now, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, run)
	require.Len(t, run.Batch, 2, "the pending jobs of the lane run together")
	require.Equal(t, `{"n":2}`, run.Batch[1].Payload)
	run, err = jobs.SaveProgress(ctx, *run, `{"at":3}`, now, time.Minute)
	require.NoError(t, err)
	other, err := jobs.Claim(ctx, first, true, "node-2", now, time.Minute)
	require.NoError(t, err)
	require.Nil(t, other, "node-1 holds the batch")

	third, err := jobs.Enqueue(ctx, jobType, org, org, `{"n":3}`)
	require.NoError(t, err)
	waiting, err := jobs.Claim(ctx, third, true, "node-2", now, time.Minute)
	require.NoError(t, err)
	require.Nil(t, waiting, "a job recorded during the run waits for the batch")
	require.NoError(t, jobs.Finish(ctx, *run))
	require.Equal(t, []string{jobs.StatusDone, jobs.StatusDone, jobs.StatusPending}, statuses())

	now = time.Now().UTC().Add(time.Second)
	rerun, err := jobs.Claim(ctx, third, true, "node-2", now, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, rerun)
	require.Len(t, rerun.Batch, 1)
	failed, err := jobs.Fail(ctx, *rerun, errors.New("boom"), now)
	require.NoError(t, err)
	require.Equal(t, 1, failed.Attempts)
	list, err = jobs.OfTree(ctx, org, jobType)
	require.NoError(t, err)
	require.Equal(t, "boom", list[2].LastError)
	require.Equal(t, jobs.StatusRunning, list[2].Status, "a job waits for its retry as running")
	early, err := jobs.Claim(ctx, third, true, "node-2", now, time.Minute)
	require.NoError(t, err)
	require.Nil(t, early, "not before the retry delay")

	retryAt := list[2].NotBefore.Add(time.Second)
	stopped, err := jobs.Claim(ctx, third, true, "node-2", retryAt, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, stopped)
	require.NoError(t, jobs.Release(ctx, *stopped))
	last, err := jobs.Claim(ctx, third, true, "node-3", retryAt, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, last, "a released job is taken at once")
	require.NoError(t, jobs.Finish(ctx, *last))
	list, err = jobs.OfTree(ctx, org, jobType)
	require.NoError(t, err)
	require.Equal(t, jobs.StatusDone, list[2].Status, "a done job is kept until every node has seen it end")
	require.True(t, list[2].Holds(time.Now().UTC()))
	require.False(t, list[2].Holds(time.Now().UTC().Add(jobs.DoneRetention)))

	alone, err := jobs.Enqueue(ctx, jobType, org, org, `{"n":4}`)
	require.NoError(t, err)
	own, err := jobs.Claim(ctx, alone, false, "node-1", time.Now().UTC().Add(time.Second), time.Minute)
	require.NoError(t, err)
	require.NotNil(t, own)
	require.Len(t, own.Batch, 1, "a job of a type that runs in parallel runs on its own")
	require.NoError(t, jobs.Finish(ctx, *own))
	require.Equal(t, jobs.StatusDone, statuses()[3])
}
