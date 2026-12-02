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
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/wso2/identity-customer-data-service/internal/system/log"
	"github.com/wso2/identity-customer-data-service/internal/system/utils"
)

// The runner is dormant while no job is pending: Wake starts it on the node that recorded a job, and otherwise
// it only reads the small job table once per check, which is also how a job recorded on another node reaches it.
// The check runs apart from the jobs, so a long job does not hold it back.
const (
	// Check is how often a node reads the jobs.
	Check = 30 * time.Second
	// releaseTimeout bounds giving up the lease of a job when the server stops.
	releaseTimeout = 5 * time.Second
)

// Lease is how long a node holds a job without renewing it. While a run works, the runner renews
// the lease every quarter of it, so that a step that saves no progress for longer than the lease,
// such as the backfill of a large organization, keeps the job. A variable, so that the tests can
// shorten it.
var Lease = 2 * time.Minute

// SaveFunc stores the progress of a run and renews its lease. It returns the job as stored, or ErrLost when the job
// is gone or another node holds it.
type SaveFunc func(progress string) (*Job, error)

// Handler does the work of one job type.
type Handler interface {
	// Refresh is given every job of the type that is pending, running or failed, on each check of the runner. A type
	// keeps in memory what it needs from them, such as the values a pending job hides from reads.
	Refresh(ctx context.Context, jobs []Job)
	// Ordered reports whether the jobs of the type run in order: one batch at a time for each tree, from the oldest
	// job. Otherwise each job runs on its own, in parallel with the others.
	Ordered() bool
	// Run does the work of a claimed job, from its progress: the work of each job of its batch. It calls save after
	// each step it wants kept, and returns nil when the work is done, ErrLost when save reported it, or the error of
	// a step that failed.
	Run(ctx context.Context, job *Job, save SaveFunc) error
}

var registry struct {
	mu       sync.Mutex
	handlers map[string]Handler
	wake     func()
}

// Register sets the handler of a job type. The server registers each type before it starts the runner.
func Register(jobType string, handler Handler) {
	registry.mu.Lock()
	defer registry.mu.Unlock()
	if registry.handlers == nil {
		registry.handlers = map[string]Handler{}
	}
	registry.handlers[jobType] = handler
}

func handlers() map[string]Handler {
	registry.mu.Lock()
	defer registry.mu.Unlock()
	copied := make(map[string]Handler, len(registry.handlers))
	for jobType, handler := range registry.handlers {
		copied[jobType] = handler
	}
	return copied
}

// Wake tells the runner of this node that a job was recorded or changed, so that it starts it at once rather
// than at its next check.
func Wake() {
	registry.mu.Lock()
	wake := registry.wake
	registry.mu.Unlock()
	if wake != nil {
		wake()
	}
}

func setWake(wake func()) {
	registry.mu.Lock()
	defer registry.mu.Unlock()
	registry.wake = wake
}

var running struct {
	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

// ErrShutdownIncomplete says the runner had not stopped when the shutdown deadline passed.
var ErrShutdownIncomplete = errors.New("the background job runner did not stop in time")

// ordered reports whether the registered handler of a job type runs its jobs in order.
func ordered(registered map[string]Handler) func(jobType string) bool {
	return func(jobType string) bool {
		handler, ok := registered[jobType]
		return ok && handler.Ordered()
	}
}

// Start starts the runner of this node. Stop stops it.
func Start() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	wake := make(chan struct{}, 1)
	work := make(chan struct{}, 1)
	signal := func(ch chan struct{}) {
		select {
		case ch <- struct{}{}:
		default:
		}
	}

	running.mu.Lock()
	running.cancel, running.done = cancel, done
	running.mu.Unlock()
	setWake(func() { signal(wake) })
	r := &runner{owner: owner()}

	var loops sync.WaitGroup
	loops.Add(2)
	go func() {
		defer loops.Done()
		defer utils.RecoverPanic("background job check")
		ticker := time.NewTicker(Check)
		defer ticker.Stop()
		for {
			if r.hasClaimable(r.refresh(ctx)) {
				signal(work)
			}
			select {
			case <-ticker.C:
			case <-wake:
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() {
		defer loops.Done()
		defer utils.RecoverPanic("background job runner")
		for {
			select {
			case <-work:
				if r.run(ctx) {
					// A run can leave work: the next batch of its lane, or jobs recorded during it.
					signal(work)
				}
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() {
		loops.Wait()
		close(done)
	}()
}

// Stop stops the runner and waits for it. A job cut off by the stop resumes from its progress, on this node or
// another, once its lease ends.
func Stop(ctx context.Context) error {
	running.mu.Lock()
	cancel, done := running.cancel, running.done
	running.cancel, running.done = nil, nil
	running.mu.Unlock()
	setWake(nil)
	if cancel == nil {
		return nil
	}
	cancel()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ErrShutdownIncomplete
	}
}

// RunOnce does one check of the runner in the caller's goroutine: it gives each type its jobs, and runs every job
// and the head of every lane that no other node holds, until each is done, failed or lost.
func RunOnce(ctx context.Context) {
	(&runner{owner: owner()}).run(ctx)
}

// owner names this node in the lease of a job.
func owner() string {
	host, _ := os.Hostname()
	return host + "-" + uuid.New().String()[:8]
}

type runner struct {
	owner string
}

// refresh gives each type its jobs, and returns them all.
func (r *runner) refresh(ctx context.Context) []Job {
	if !Available(ctx) {
		return nil
	}
	if err := removeDone(ctx, time.Now().UTC()); err != nil {
		log.GetLogger().Debug("Could not remove the done background jobs", log.Error(err))
	}
	all, err := All(ctx)
	if err != nil {
		log.GetLogger().Debug("Could not read the background jobs", log.Error(err))
		return nil
	}
	// A done job has nothing left for its type to keep in memory.
	byType := map[string][]Job{}
	for _, job := range all {
		if job.Status != StatusDone {
			byType[job.JobType] = append(byType[job.JobType], job)
		}
	}
	for jobType, handler := range handlers() {
		handler.Refresh(ctx, byType[jobType])
	}
	return all
}

func (r *runner) hasClaimable(all []Job) bool {
	registered := handlers()
	for _, job := range heads(all, ordered(registered), r.owner, time.Now().UTC()) {
		if _, ok := registered[job.JobType]; ok {
			return true
		}
	}
	return false
}

// run refreshes the jobs and runs each one this node can claim. It reports whether any ran.
func (r *runner) run(ctx context.Context) bool {
	ran := false
	registered := handlers()
	for _, job := range heads(r.refresh(ctx), ordered(registered), r.owner, time.Now().UTC()) {
		if ctx.Err() != nil {
			return ran
		}
		handler, ok := registered[job.JobType]
		if !ok {
			continue
		}
		if r.runJob(ctx, handler, job) {
			ran = true
		}
	}
	return ran
}

// runJob claims a job and runs it, then records how the run ended. It reports whether it ran the job.
func (r *runner) runJob(ctx context.Context, handler Handler, head Job) bool {
	logger := log.GetLogger()
	claimed, err := Claim(ctx, head, handler.Ordered(), r.owner, time.Now().UTC(), Lease)
	if err != nil {
		logger.Debug(fmt.Sprintf("Could not claim background job %s", head.JobID), log.Error(err))
		return false
	}
	if claimed == nil {
		return false
	}
	job := claimed
	started := time.Now()
	// The run stops when the runner finds that another node took the job over, or that it was
	// cancelled, so that two nodes never do its work at once.
	runCtx, stopRun := context.WithCancelCause(ctx)
	defer stopRun(nil)
	stopRenewal := r.keepLease(runCtx, job.JobID, stopRun)
	save := func(progress string) (*Job, error) {
		stored, err := SaveProgress(ctx, *job, progress, time.Now().UTC(), Lease)
		if err != nil {
			return nil, err
		}
		*job = *stored
		return stored, nil
	}

	err = handler.Run(runCtx, job, save)
	stopRenewal()
	if err != nil && ctx.Err() == nil && errors.Is(context.Cause(runCtx), ErrLost) {
		err = ErrLost
	}
	elapsed := time.Since(started).Round(time.Second)
	switch {
	case err == nil:
		if err := Finish(ctx, *job); err != nil {
			logger.Warn(fmt.Sprintf("Could not finish background job %s (%s). It runs again", job.JobID,
				job.JobType), log.Error(err))
			return true
		}
		logger.Info(fmt.Sprintf("Background job %s (%s) finished in %s, with %d jobs in its batch", job.JobID,
			job.JobType, elapsed, len(job.Batch)))
	case errors.Is(err, ErrLost):
		logger.Info(fmt.Sprintf("Background job %s (%s) stopped after %s: it was cancelled, or another node took "+
			"it over", job.JobID, job.JobType, elapsed))
	case ctx.Err() != nil:
		// The server is stopping. The job gives up its lease, so that a node, this one once it is back, resumes it
		// from its progress at once.
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
		defer cancel()
		if err := Release(releaseCtx, *job); err != nil {
			logger.Debug(fmt.Sprintf("Could not release background job %s (%s). Another node resumes it once its "+
				"lease ends", job.JobID, job.JobType), log.Error(err))
		}
		logger.Info(fmt.Sprintf("Background job %s (%s) stopped after %s because the server is stopping. It "+
			"resumes from its progress", job.JobID, job.JobType, elapsed))
	default:
		failed, failErr := Fail(context.WithoutCancel(ctx), *job, err, time.Now().UTC())
		if failErr != nil {
			logger.Warn(fmt.Sprintf("Background job %s (%s) failed, and the failure could not be stored",
				job.JobID, job.JobType), log.Error(err))
			return true
		}
		if failed.Status == StatusFailed {
			logger.Error(fmt.Sprintf("Background job %s (%s) failed %d times and stopped. Its last error is kept "+
				"in background_jobs", job.JobID, job.JobType, failed.Attempts), log.Error(err))
		} else {
			logger.Warn(fmt.Sprintf("Background job %s (%s) failed, attempt %d of %d. It runs again from its "+
				"progress after %s", job.JobID, job.JobType, failed.Attempts, MaxAttempts,
				RetryDelay(failed.Attempts)), log.Error(err))
		}
	}
	return true
}

// keepLease renews the lease of the job every quarter of Lease until the returned function is called. When
// the job is gone, or another node holds it, it stops the run with ErrLost. A renewal that fails for
// another reason is tried again at the next tick; if the lease ends meanwhile, the next renewal
// finds the job lost.
func (r *runner) keepLease(ctx context.Context, jobID string, lost context.CancelCauseFunc) func() {
	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		defer utils.RecoverPanic("background job lease renewal")
		ticker := time.NewTicker(Lease / 4)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				err := RenewLease(ctx, jobID, r.owner, time.Now().UTC(), Lease)
				switch {
				case errors.Is(err, ErrLost):
					log.GetLogger().Warn(fmt.Sprintf("Background job %s was cancelled, or another node took it "+
						"over. Its run stops", jobID))
					lost(ErrLost)
					return
				case err != nil && ctx.Err() == nil:
					log.GetLogger().Debug(fmt.Sprintf("Could not renew the lease of background job %s", jobID),
						log.Error(err))
				}
			}
		}
	}()
	return func() {
		close(done)
		<-finished
	}
}
