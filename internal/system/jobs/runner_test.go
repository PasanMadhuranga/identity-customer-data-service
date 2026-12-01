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
	runs      int
	refreshed []Job
}

func (h *stepHandler) Refresh(_ context.Context, jobs []Job) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.refreshed = jobs
}

func (h *stepHandler) Run(_ context.Context, job *Job, save SaveFunc) error {
	h.mu.Lock()
	h.runs++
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
		"failed": {outcome: errors.New("boom"), wantStatus: StatusPending, wantTries: 1},
		"lost":   {outcome: ErrLost, wantStatus: StatusPending},
	} {
		t.Run(name, func(t *testing.T) {
			newJobsDB(t)
			ctx := context.Background()
			handler := &stepHandler{steps: 2, outcome: tc.outcome}
			registerForTest(t, handler)
			job, err := Enqueue(ctx, testType, "", "org-a", "org-a", `{}`)
			require.NoError(t, err)

			RunOnce(ctx)

			assert.Equal(t, 1, handler.runs)
			assert.Len(t, handler.refreshed, 1, "the type is given its jobs")
			after := stored(t, job.JobID)
			if tc.wantGone {
				assert.Nil(t, after)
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

	job, err := Enqueue(ctx, testType, "", "org-a", "org-a", `{}`)
	require.NoError(t, err)
	Wake()

	require.Eventually(t, func() bool { return stored(t, job.JobID) == nil }, 5*time.Second, 10*time.Millisecond)
}
