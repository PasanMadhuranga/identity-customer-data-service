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

// Package jobs runs durable background jobs: work that outlives the request that asked for it, such as the purge
// of the values of deleted schema attributes.
//
// A job is a row of background_jobs, and each request is one job, in the order of job_seq. Every node runs the same
// runner. It claims a job under a lease, so one node at a time works on it, and another takes over when the lease
// ends. The job stores its progress as it goes, so a run that stops resumes where it stopped. A failed run is tried
// again after a delay that grows with each attempt, and the job stops as failed after the last attempt.
//
// The handler of a job type says whether its jobs run in parallel or in order. The jobs of a type that runs in
// order form one lane for each tree. The runner starts the lane at its oldest job, the head, and takes the pending
// jobs after it into the same run: a batch, whose jobs are running until the run ends. A job recorded during the
// run stays pending, and the next batch starts with it.
package jobs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	dbModel "github.com/wso2/identity-customer-data-service/internal/system/database/model"
	"github.com/wso2/identity-customer-data-service/internal/system/database/provider"
	"github.com/wso2/identity-customer-data-service/internal/system/database/rows"
	"github.com/wso2/identity-customer-data-service/internal/system/database/scripts"
)

// The statuses of a job.
const (
	// StatusPending is a job that waits for its run.
	StatusPending = "pending"
	// StatusRunning is a job that a run took, alone or in a batch. It stays running, without a lease, while it
	// waits to be tried again after a failure.
	StatusRunning = "running"
	// StatusFailed is a job whose last attempt failed. It is kept, with its error, until it is removed.
	StatusFailed = "failed"
	// StatusDone is a job that did all its work. It is kept for DoneRetention, so that every node sees it end.
	StatusDone = "done"
)

// DoneRetention is how long a done job is kept. Each node reads the jobs once per Check, so after twice that,
// every node has seen the job end and dropped what it kept in memory for it. A job type can rely on the done row
// until then; the attribute purge, for one, holds the attribute name until no node hides its values any more.
var DoneRetention = 2 * Check

// The retries of a failed run, and the size of a batch.
const (
	// MaxAttempts is how many runs of a job can fail before it stops as failed.
	MaxAttempts = 10
	// firstRetryDelay is the delay before the second attempt. Each attempt doubles it, up to maxRetryDelay.
	firstRetryDelay = 30 * time.Second
	maxRetryDelay   = 30 * time.Minute
	// maxErrorLength bounds the stored error to its column.
	maxErrorLength = 1024
)

// MaxBatch is how many jobs of a lane one run takes at most.
var MaxBatch = 100

// Job is a row of background_jobs.
type Job struct {
	JobSeq         int
	JobID          string
	JobType        string
	PrimaryOrgID   string
	InitiatorOrgID string
	Status         string
	// Payload is what the job does, as JSON its type defines.
	Payload string
	// Progress is how far the run got, as JSON its type defines. It is empty for a run that has not started.
	Progress   string
	Attempts   int
	LastError  string
	NotBefore  time.Time
	LeaseOwner string
	LeaseUntil time.Time
	CreatedAt  time.Time
	UpdatedAt  time.Time
	// Batch holds the jobs of a run, in job_seq order: the job itself first, and for a type that runs in order the
	// jobs of the lane that run with it. Only a claimed job has it.
	Batch []Job

	ordered bool
}

// leasedByAnother reports whether another node holds the lease of the job at now.
func (j Job) leasedByAnother(owner string, now time.Time) bool {
	return j.LeaseOwner != "" && j.LeaseOwner != owner && j.LeaseUntil.After(now)
}

// startable reports whether a node can start or resume the run of the job at now.
func (j Job) startable(owner string, now time.Time) bool {
	return (j.Status == StatusPending || j.Status == StatusRunning) && !j.NotBefore.After(now) &&
		!j.leasedByAnother(owner, now)
}

// ErrLost says the job is gone, because it was cancelled, or another node took it over.
var ErrLost = errors.New("the background job was cancelled or taken over")

// Enqueue records a pending job of a type for the tree of a primary organization, asked for by an organization of
// that tree. It runs in the transaction of ctx when there is one, so the job is recorded with the change that needs
// it.
func Enqueue(ctx context.Context, jobType, initiatorOrgID, primaryOrgID, payload string) (Job, error) {
	now := time.Now().UTC()
	job := Job{JobID: uuid.New().String(), JobType: jobType, PrimaryOrgID: primaryOrgID,
		InitiatorOrgID: initiatorOrgID, Status: StatusPending, Payload: payload, NotBefore: now, CreatedAt: now,
		UpdatedAt: now}
	if err := exec(ctx, scripts.InsertBackgroundJob, job.JobID, jobType, primaryOrgID, initiatorOrgID, payload,
		now); err != nil {
		return job, fmt.Errorf("record a %s job for organization %s: %w", jobType, initiatorOrgID, err)
	}
	return job, nil
}

// All returns every job, of every type and status, in job_seq order.
func All(ctx context.Context) ([]Job, error) {
	return query(ctx, scripts.GetBackgroundJobs)
}

// OfTree returns the jobs of a type for the organizations under a primary organization, in job_seq order.
func OfTree(ctx context.Context, primaryOrgID, jobType string) ([]Job, error) {
	return query(ctx, scripts.GetBackgroundJobsOfTree, primaryOrgID, jobType)
}

// Lock locks a job until the transaction of ctx ends, and returns it, or nil when it is gone.
func Lock(ctx context.Context, jobID string) (*Job, error) {
	return one(ctx, scripts.LockBackgroundJob, jobID)
}

// UpdatePayload sets the payload of a job, in the transaction of ctx when there is one.
func UpdatePayload(ctx context.Context, jobID, payload string) error {
	return exec(ctx, scripts.UpdateBackgroundJobPayload, payload, time.Now().UTC(), jobID)
}

// Delete removes a job, in the transaction of ctx when there is one.
func Delete(ctx context.Context, jobID string) error {
	return exec(ctx, scripts.DeleteBackgroundJob, jobID)
}

// heads returns the jobs that a node can claim at now: each job of a type that runs in parallel that can start,
// and the head of each lane of a type that runs in order. The head of a lane is its oldest running job when it has
// one, as a batch runs until it ends, and its oldest pending job otherwise.
func heads(all []Job, ordered func(jobType string) bool, owner string, now time.Time) []Job {
	type lane struct{ jobType, primaryOrgID string }
	head := map[lane]Job{}
	var order []lane
	var claimable []Job
	for _, job := range all {
		if job.Status != StatusPending && job.Status != StatusRunning {
			continue
		}
		if !ordered(job.JobType) {
			if job.startable(owner, now) {
				claimable = append(claimable, job)
			}
			continue
		}
		key := lane{job.JobType, job.PrimaryOrgID}
		current, seen := head[key]
		if !seen {
			order = append(order, key)
		}
		if !seen || job.Status == StatusRunning && (current.Status != StatusRunning || job.JobSeq < current.JobSeq) ||
			job.Status == current.Status && job.JobSeq < current.JobSeq {
			head[key] = job
		}
	}
	for _, key := range order {
		if job := head[key]; job.startable(owner, now) {
			claimable = append(claimable, job)
		}
	}
	return claimable
}

// Claim takes the lease of a job for owner until now + lease, and returns the job with its batch. A job of a type
// that runs in order is claimed only when it is the head of its lane: it resumes the batch that is running, or
// starts a batch of the pending jobs from it, up to MaxBatch. It returns nil when the job is gone or cannot be
// claimed.
func Claim(ctx context.Context, job Job, ordered bool, owner string, now time.Time, lease time.Duration) (*Job,
	error) {
	var claimed *Job
	err := runInTransaction(ctx, func(txCtx context.Context) error {
		var err error
		if ordered {
			claimed, err = claimHead(txCtx, job, owner, now, lease)
			return err
		}
		stored, err := Lock(txCtx, job.JobID)
		if err != nil || stored == nil || !stored.startable(owner, now) {
			return err
		}
		stored.Status, stored.LeaseOwner, stored.LeaseUntil = StatusRunning, owner, now.Add(lease)
		if err := saveRun(txCtx, *stored, now); err != nil {
			return err
		}
		stored.Batch = []Job{*stored}
		claimed = stored
		return nil
	})
	return claimed, err
}

// claimHead claims the head of a lane, with the lane locked so that no other node starts a batch of it at once.
func claimHead(ctx context.Context, job Job, owner string, now time.Time, lease time.Duration) (*Job, error) {
	lane, err := query(ctx, scripts.LockBackgroundJobLane, job.JobType, job.PrimaryOrgID)
	if err != nil || len(lane) == 0 {
		return nil, err
	}
	batch := runningOf(lane)
	switch {
	case len(batch) > 0 && batch[0].JobID != job.JobID:
		return nil, nil
	case len(batch) == 0:
		// No batch runs: the pending jobs from the oldest one make the next.
		if lane[0].JobID != job.JobID || !lane[0].startable(owner, now) {
			return nil, nil
		}
		last := lane[min(len(lane), MaxBatch)-1]
		if err := exec(ctx, scripts.StartBackgroundJobBatch, job.JobType, job.PrimaryOrgID, last.JobSeq,
			now); err != nil {
			return nil, err
		}
		// A job recorded before the lock and stored after it can have a lower job_seq than the last. It is in the
		// batch too, and heads it, so the batch is read again.
		if lane, err = query(ctx, scripts.LockBackgroundJobLane, job.JobType, job.PrimaryOrgID); err != nil {
			return nil, err
		}
		if batch = runningOf(lane); len(batch) == 0 {
			return nil, nil
		}
	}
	head := batch[0]
	if !head.startable(owner, now) {
		return nil, nil
	}
	head.Status, head.LeaseOwner, head.LeaseUntil = StatusRunning, owner, now.Add(lease)
	if err := saveRun(ctx, head, now); err != nil {
		return nil, err
	}
	batch[0] = head
	head.Batch, head.ordered = batch, true
	return &head, nil
}

func runningOf(lane []Job) []Job {
	var batch []Job
	for _, job := range lane {
		if job.Status == StatusRunning {
			batch = append(batch, job)
		}
	}
	return batch
}

// SaveProgress stores the progress of the run of a job and renews its lease. It returns the job as stored, with
// its batch. It returns ErrLost when the job is gone or another node holds it.
func SaveProgress(ctx context.Context, job Job, progress string, now time.Time, lease time.Duration) (*Job,
	error) {
	var saved *Job
	err := runInTransaction(ctx, func(txCtx context.Context) error {
		stored, err := Lock(txCtx, job.JobID)
		if err != nil {
			return err
		}
		if stored == nil || stored.LeaseOwner != job.LeaseOwner {
			return ErrLost
		}
		stored.Progress, stored.LeaseUntil = progress, now.Add(lease)
		if err := saveRun(txCtx, *stored, now); err != nil {
			return err
		}
		stored.Batch, stored.ordered = job.Batch, job.ordered
		saved = stored
		return nil
	})
	return saved, err
}

// RenewLease extends the lease of a job that owner holds to now + lease. It returns ErrLost when the
// job is gone or another node holds it.
func RenewLease(ctx context.Context, jobID, owner string, now time.Time, lease time.Duration) error {
	return runInTransaction(ctx, func(txCtx context.Context) error {
		stored, err := Lock(txCtx, jobID)
		if err != nil {
			return err
		}
		if stored == nil || stored.LeaseOwner != owner {
			return ErrLost
		}
		return exec(txCtx, scripts.RenewBackgroundJobLease, now.Add(lease), now, jobID)
	})
}

// Finish ends a run that did all its work: the job is marked done, with the other jobs of its batch. It does
// nothing when another node holds the job.
func Finish(ctx context.Context, job Job) error {
	return runInTransaction(ctx, func(txCtx context.Context) error {
		stored, err := Lock(txCtx, job.JobID)
		if err != nil || stored == nil || stored.LeaseOwner != job.LeaseOwner {
			return err
		}
		now := time.Now().UTC()
		if job.ordered {
			return exec(txCtx, scripts.EndBackgroundJobBatch, StatusDone, now, job.JobType, job.PrimaryOrgID)
		}
		return exec(txCtx, scripts.MarkBackgroundJobDone, now, job.JobID)
	})
}

// Holds reports whether a job still holds what it covers at now: it is pending, running or failed, or it is done
// but some node may not have seen that yet.
func (j Job) Holds(now time.Time) bool {
	return j.Status != StatusDone || now.Sub(j.UpdatedAt) < DoneRetention
}

// removeDone removes the jobs that were done before DoneRetention.
func removeDone(ctx context.Context, now time.Time) error {
	return exec(ctx, scripts.DeleteDoneBackgroundJobs, now.Add(-DoneRetention))
}

// Release gives up the lease of a job that this node stopped running, as on a graceful stop, so that any node can
// resume it at once from its stored progress instead of after the lease ends. It does nothing when another node
// holds the job.
func Release(ctx context.Context, job Job) error {
	return runInTransaction(ctx, func(txCtx context.Context) error {
		stored, err := Lock(txCtx, job.JobID)
		if err != nil || stored == nil || stored.LeaseOwner != job.LeaseOwner {
			return err
		}
		stored.LeaseOwner, stored.LeaseUntil = "", time.Time{}
		return saveRun(txCtx, *stored, time.Now().UTC())
	})
}

// Fail records a failed run. The job stays running, with its batch, and is tried again from its progress after a
// delay that doubles with each attempt, or stops as failed after MaxAttempts, with its batch. It does nothing when
// another node holds the job.
func Fail(ctx context.Context, job Job, cause error, now time.Time) (Job, error) {
	var failed Job
	err := runInTransaction(ctx, func(txCtx context.Context) error {
		stored, err := Lock(txCtx, job.JobID)
		if err != nil || stored == nil || stored.LeaseOwner != job.LeaseOwner {
			return err
		}
		failed = *stored
		failed.Attempts++
		failed.LastError = cause.Error()
		if len(failed.LastError) > maxErrorLength {
			failed.LastError = failed.LastError[:maxErrorLength]
		}
		failed.Status = StatusRunning
		if failed.Attempts >= MaxAttempts {
			failed.Status = StatusFailed
		}
		failed.NotBefore = now.Add(RetryDelay(failed.Attempts))
		if err := exec(txCtx, scripts.FailBackgroundJob, failed.Status, failed.Attempts, failed.LastError,
			failed.NotBefore, now, job.JobID); err != nil {
			return err
		}
		if failed.Status == StatusFailed && job.ordered {
			// The batch stops with its head, so that the next job of the lane starts a new one.
			return exec(txCtx, scripts.EndBackgroundJobBatch, StatusFailed, now, job.JobType, job.PrimaryOrgID)
		}
		return nil
	})
	return failed, err
}

// RetryDelay is the delay before the attempt after the given number of failed attempts.
func RetryDelay(attempts int) time.Duration {
	delay := firstRetryDelay
	for i := 1; i < attempts && delay < maxRetryDelay; i++ {
		delay *= 2
	}
	return min(delay, maxRetryDelay)
}

func saveRun(ctx context.Context, job Job, now time.Time) error {
	var leaseUntil interface{}
	if !job.LeaseUntil.IsZero() {
		leaseUntil = job.LeaseUntil
	}
	return exec(ctx, scripts.UpdateBackgroundJobRun, job.Status, nullable(job.LeaseOwner), leaseUntil,
		nullable(job.Progress), now, job.JobID)
}

// nullable stores an empty value as NULL, which Oracle does for an empty string anyway.
func nullable(value string) interface{} {
	if value == "" {
		return nil
	}
	return value
}

func one(ctx context.Context, statement dbModel.DBQuery, args ...interface{}) (*Job, error) {
	jobs, err := query(ctx, statement, args...)
	if err != nil || len(jobs) == 0 {
		return nil, err
	}
	return &jobs[0], nil
}

func query(ctx context.Context, statement dbModel.DBQuery, args ...interface{}) ([]Job, error) {
	results, err := run(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	jobs := make([]Job, 0, len(results))
	for _, row := range results {
		jobs = append(jobs, Job{
			JobSeq:         rows.Int(row, "job_seq"),
			JobID:          rows.String(row, "job_id"),
			JobType:        rows.String(row, "job_type"),
			PrimaryOrgID:   rows.String(row, "primary_org_id"),
			InitiatorOrgID: rows.String(row, "initiator_org_id"),
			Status:         rows.String(row, "status"),
			Payload:        rows.String(row, "payload"),
			Progress:       rows.String(row, "progress"),
			Attempts:       rows.Int(row, "attempts"),
			LastError:      rows.String(row, "last_error"),
			NotBefore:      rows.Time(row, "not_before"),
			LeaseOwner:     rows.String(row, "lease_owner"),
			LeaseUntil:     rows.Time(row, "lease_until"),
			CreatedAt:      rows.Time(row, "created_at"),
			UpdatedAt:      rows.Time(row, "updated_at"),
		})
	}
	return jobs, nil
}

func run(ctx context.Context, statement dbModel.DBQuery, args ...interface{}) ([]map[string]interface{}, error) {
	dbClient, err := provider.NewDBProvider().GetDBClient()
	if err != nil {
		return nil, fmt.Errorf("get the database client: %w", err)
	}
	defer func() { _ = dbClient.Close() }()
	return dbClient.ExecuteQueryContext(ctx, statement, args...)
}

func exec(ctx context.Context, statement dbModel.DBQuery, args ...interface{}) error {
	_, err := run(ctx, statement, args...)
	return err
}

// runInTransaction runs work in a transaction, or in the transaction of ctx when there is one.
func runInTransaction(ctx context.Context, work func(ctx context.Context) error) (err error) {
	if dbModel.TxFromContext(ctx) != nil {
		return work(ctx)
	}
	dbClient, err := provider.NewDBProvider().GetDBClient()
	if err != nil {
		return fmt.Errorf("get the database client for a transaction: %w", err)
	}
	defer func() { _ = dbClient.Close() }()
	tx, err := dbClient.BeginTxContext(ctx)
	if err != nil {
		return fmt.Errorf("begin a transaction: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	if err := work(dbModel.ContextWithTx(ctx, tx)); err != nil {
		return err
	}
	committed = true
	return tx.Commit()
}
