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

// Test_BackgroundJobLifecycle runs a job through the store on the datasource of the suite: a merge, a run that a
// merge makes start again, a failed attempt, a run released on a stop, and the end. The engines store the numbers,
// the text and the times of a job in different types, so each one is covered.
func Test_BackgroundJobLifecycle(t *testing.T) {
	ctx := context.Background()
	key := fmt.Sprintf("lifecycle-%d", time.Now().UnixNano())
	org := "org-" + key

	job, err := jobs.Enqueue(ctx, "integration_test", key, org, org, `{"n":1}`)
	require.NoError(t, err)
	merged, err := jobs.Enqueue(ctx, "integration_test", key, org, org, `{"n":2}`)
	require.NoError(t, err)
	require.Equal(t, job.JobID, merged.JobID)
	require.Equal(t, 2, merged.Generation)

	now := time.Now().UTC()
	run, err := jobs.Claim(ctx, job.JobID, "node-1", now, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, run)
	require.Equal(t, 2, run.RunGeneration)
	require.Equal(t, `{"n":2}`, run.Payload)
	run, err = jobs.SaveProgress(ctx, *run, `{"at":3}`, now, time.Minute)
	require.NoError(t, err)
	other, err := jobs.Claim(ctx, job.JobID, "node-2", now, time.Minute)
	require.NoError(t, err)
	require.Nil(t, other, "node-1 holds the job")

	_, err = jobs.Enqueue(ctx, "integration_test", key, org, org, `{"n":3}`)
	require.NoError(t, err)
	require.NoError(t, jobs.Finish(ctx, *run))
	list, err := jobs.OfTree(ctx, org, "integration_test")
	require.NoError(t, err)
	require.Len(t, list, 1, "a request merged during the run makes it run again")
	require.Empty(t, list[0].Progress)
	require.Equal(t, 3, list[0].Generation)

	now = time.Now().UTC()
	rerun, err := jobs.Claim(ctx, job.JobID, "node-2", now, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, rerun)
	failed, err := jobs.Fail(ctx, *rerun, errors.New("boom"), now)
	require.NoError(t, err)
	require.Equal(t, 1, failed.Attempts)
	list, err = jobs.OfTree(ctx, org, "integration_test")
	require.NoError(t, err)
	require.Equal(t, "boom", list[0].LastError)
	require.Equal(t, jobs.StatusPending, list[0].Status)
	early, err := jobs.Claim(ctx, job.JobID, "node-2", now, time.Minute)
	require.NoError(t, err)
	require.Nil(t, early, "not before the retry delay")

	retryAt := list[0].NotBefore.Add(time.Second)
	stopped, err := jobs.Claim(ctx, job.JobID, "node-2", retryAt, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, stopped)
	require.NoError(t, jobs.Release(ctx, *stopped))
	last, err := jobs.Claim(ctx, job.JobID, "node-3", retryAt, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, last, "a released job is taken at once")
	require.NoError(t, jobs.Finish(ctx, *last))
	list, err = jobs.OfTree(ctx, org, "integration_test")
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Equal(t, jobs.StatusDone, list[0].Status, "a done job is kept until every node has seen it end")
	require.True(t, list[0].Holds(time.Now().UTC()))
	require.False(t, list[0].Holds(time.Now().UTC().Add(jobs.DoneRetention)))
}
