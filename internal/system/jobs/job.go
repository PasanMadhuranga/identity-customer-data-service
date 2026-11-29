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
// A job is a row of background_jobs. Every node runs the same runner. It claims a job under a lease, so one node
// at a time works on it, and another takes over when the lease ends. The job stores its progress as it goes, so a
// run that stops resumes where it stopped. A failed run is tried again after a delay that grows with each
// attempt, and the job stops as failed after the last attempt. A request for work that a job already covers
// merges into it, by the job's type and key: the job takes the new payload and its next generation, and a run that
// started before the merge runs again.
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
	// StatusPending is a job that has work left, running or not.
	StatusPending = "pending"
	// StatusFailed is a job whose last attempt failed. It is kept, with its error, until it is removed.
	StatusFailed = "failed"
	// StatusDone is a job that did all its work. It is kept for DoneRetention, so that every node sees it end.
	StatusDone = "done"
)

// DoneRetention is how long a done job is kept. Each node reads the jobs once per Check, so after twice that,
// every node has seen the job end and dropped what it kept in memory for it. A job type can rely on the done row
// until then; the attribute purge, for one, holds the attribute name until no node hides its values any more.
var DoneRetention = 2 * Check

// The retries of a failed run.
const (
	// MaxAttempts is how many runs of a job can fail before it stops as failed.
	MaxAttempts = 10
	// firstRetryDelay is the delay before the second attempt. Each attempt doubles it, up to maxRetryDelay.
	firstRetryDelay = 30 * time.Second
	maxRetryDelay   = 30 * time.Minute
	// maxErrorLength bounds the stored error to its column.
	maxErrorLength = 1024
)

// Job is a row of background_jobs.
type Job struct {
	JobID        string
	JobType      string
	JobKey       string
	OrgID        string
	PrimaryOrgID string
	Status       string
	// Payload is what the job does, as JSON its type defines.
	Payload string
	// Progress is how far the run got, as JSON its type defines. It is empty for a run that has not started.
	Progress      string
	Generation    int
	RunGeneration int
	Attempts      int
	LastError     string
	NotBefore     time.Time
	LeaseOwner    string
	LeaseUntil    time.Time
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// leasedByAnother reports whether another node holds the lease of the job at now.
func (j Job) leasedByAnother(owner string, now time.Time) bool {
	return j.LeaseOwner != "" && j.LeaseOwner != owner && j.LeaseUntil.After(now)
}

// claimable reports whether a node can claim the job at now.
func (j Job) claimable(owner string, now time.Time) bool {
	return j.Status == StatusPending && !j.NotBefore.After(now) && !j.leasedByAnother(owner, now)
}

// ErrLost says the job is gone, because it was cancelled, or another node took it over.
var ErrLost = errors.New("the background job was cancelled or taken over")

// Enqueue records a pending job of a type, or merges the request into the job of the same type and key. A merged
// job takes the payload and its next generation, and is pending again. It runs in the transaction of ctx when
// there is one, so the job is recorded with the change that needs it.
//
// An empty key is the job's own ID, so the job never merges. Two requests with the same key that start at once
// can both find no job; the second insert then fails on the unique key, and outside a transaction of the caller
// the request is made again, which merges it.
func Enqueue(ctx context.Context, jobType, jobKey, orgID, primaryOrgID, payload string) (Job, error) {
	return EnqueueMerged(ctx, jobType, jobKey, orgID, primaryOrgID, func(*Job) string { return payload })
}

// EnqueueMerged is Enqueue with a payload made from the job that the request merges into, or from nil when there
// is none. A job type whose requests add to the work of a pending job, rather than replace it, joins the two
// payloads in it. The job is locked while it runs, so no other request merges in between.
func EnqueueMerged(ctx context.Context, jobType, jobKey, orgID, primaryOrgID string,
	payloadOf func(existing *Job) string) (Job, error) {
	job, err := enqueue(ctx, jobType, jobKey, orgID, primaryOrgID, payloadOf)
	if err != nil && jobKey != "" && dbModel.TxFromContext(ctx) == nil {
		job, err = enqueue(ctx, jobType, jobKey, orgID, primaryOrgID, payloadOf)
	}
	if err != nil {
		return job, fmt.Errorf("record a %s job for organization %s: %w", jobType, orgID, err)
	}
	return job, nil
}

func enqueue(ctx context.Context, jobType, jobKey, orgID, primaryOrgID string,
	payloadOf func(existing *Job) string) (Job, error) {
	now := time.Now().UTC()
	var job Job
	err := runInTransaction(ctx, func(txCtx context.Context) error {
		var existing *Job
		if jobKey != "" {
			var err error
			if existing, err = one(txCtx, scripts.LockBackgroundJobByKey, jobType, jobKey); err != nil {
				return err
			}
		}
		payload := payloadOf(existing)
		if existing != nil {
			if err := exec(txCtx, scripts.MergeBackgroundJob, payload, now, existing.JobID); err != nil {
				return err
			}
			if existing.Status == StatusDone {
				// The work of a done job starts again from the beginning.
				if err := exec(txCtx, scripts.RestartBackgroundJob, now, existing.JobID); err != nil {
					return err
				}
				existing.Progress, existing.RunGeneration = "", 0
			}
			job = *existing
			job.Payload, job.Generation, job.Status, job.Attempts, job.LastError = payload,
				existing.Generation+1, StatusPending, 0, ""
			job.NotBefore, job.UpdatedAt = now, now
			return nil
		}
		job = Job{JobID: uuid.New().String(), JobType: jobType, JobKey: jobKey, OrgID: orgID,
			PrimaryOrgID: primaryOrgID, Status: StatusPending, Payload: payload, Generation: 1, NotBefore: now,
			CreatedAt: now, UpdatedAt: now}
		if job.JobKey == "" {
			job.JobKey = job.JobID
		}
		return exec(txCtx, scripts.InsertBackgroundJob, job.JobID, jobType, job.JobKey, orgID, primaryOrgID,
			payload, now)
	})
	return job, err
}

// All returns every job, of every type and status.
func All(ctx context.Context) ([]Job, error) {
	return query(ctx, scripts.GetBackgroundJobs)
}

// OfTree returns the jobs of a type for the organizations under a primary organization.
func OfTree(ctx context.Context, primaryOrgID, jobType string) ([]Job, error) {
	return query(ctx, scripts.GetBackgroundJobsOfTree, primaryOrgID, jobType)
}

// Lock locks a job until the transaction of ctx ends, and returns it, or nil when it is gone. A job type uses it
// to see changes to its payload while it runs.
func Lock(ctx context.Context, jobID string) (*Job, error) {
	return one(ctx, scripts.LockBackgroundJob, jobID)
}

// UpdatePayload sets the payload of a job, in the transaction of ctx when there is one.
func UpdatePayload(ctx context.Context, jobID, payload string) error {
	return exec(ctx, scripts.UpdateBackgroundJobPayload, payload, time.Now().UTC(), jobID)
}

// UpdatePayloadOf sets the payload of a job that this node holds to what update makes of the stored job, with the
// job locked, so that no request merges in between. It does nothing when the job is gone or another node holds it.
func UpdatePayloadOf(ctx context.Context, job Job, update func(stored Job) string) error {
	return runInTransaction(ctx, func(txCtx context.Context) error {
		stored, err := Lock(txCtx, job.JobID)
		if err != nil || stored == nil || stored.LeaseOwner != job.LeaseOwner {
			return err
		}
		return UpdatePayload(txCtx, job.JobID, update(*stored))
	})
}

// Delete removes a job, in the transaction of ctx when there is one.
func Delete(ctx context.Context, jobID string) error {
	return exec(ctx, scripts.DeleteBackgroundJob, jobID)
}

// Claim takes the lease of a job for owner until now + lease, and returns the job. A run that starts records the
// generation it starts from. It returns nil when the job is gone or cannot be claimed.
func Claim(ctx context.Context, jobID, owner string, now time.Time, lease time.Duration) (*Job, error) {
	var claimed *Job
	err := runInTransaction(ctx, func(txCtx context.Context) error {
		job, err := Lock(txCtx, jobID)
		if err != nil || job == nil || !job.claimable(owner, now) {
			return err
		}
		job.LeaseOwner, job.LeaseUntil = owner, now.Add(lease)
		if job.RunGeneration == 0 {
			job.RunGeneration = job.Generation
		}
		if err := saveRun(txCtx, *job, now); err != nil {
			return err
		}
		claimed = job
		return nil
	})
	return claimed, err
}

// SaveProgress stores the progress of the run of a job and renews its lease. It returns the job as stored, whose
// payload can have changed. It returns ErrLost when the job is gone or another node holds it.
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
		saved = stored
		return nil
	})
	return saved, err
}

// Finish ends a run that did all its work. The job is marked done, unless a request merged into it during the run:
// then it runs again from the beginning. It does nothing when another node holds the job.
func Finish(ctx context.Context, job Job) error {
	return runInTransaction(ctx, func(txCtx context.Context) error {
		stored, err := Lock(txCtx, job.JobID)
		if err != nil || stored == nil || stored.LeaseOwner != job.LeaseOwner {
			return err
		}
		if stored.Generation > stored.RunGeneration {
			return exec(txCtx, scripts.RestartBackgroundJob, time.Now().UTC(), job.JobID)
		}
		return exec(txCtx, scripts.MarkBackgroundJobDone, time.Now().UTC(), job.JobID)
	})
}

// Holds reports whether a job still holds what it covers at now: it is pending or failed, or it is done but some
// node may not have seen that yet.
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

// Fail records a failed run. The job is tried again from its progress after a delay that doubles with each
// attempt, or stops as failed after MaxAttempts. It does nothing when another node holds the job.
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
		failed.Status = StatusPending
		if failed.Attempts >= MaxAttempts {
			failed.Status = StatusFailed
		}
		failed.NotBefore = now.Add(RetryDelay(failed.Attempts))
		return exec(txCtx, scripts.FailBackgroundJob, failed.Status, failed.Attempts, failed.LastError,
			failed.NotBefore, now, job.JobID)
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
	return exec(ctx, scripts.UpdateBackgroundJobRun, nullable(job.LeaseOwner), leaseUntil,
		nullable(job.Progress), job.RunGeneration, now, job.JobID)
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
			JobID:         rows.String(row, "job_id"),
			JobType:       rows.String(row, "job_type"),
			JobKey:        rows.String(row, "job_key"),
			OrgID:         rows.String(row, "org_id"),
			PrimaryOrgID:  rows.String(row, "primary_org_id"),
			Status:        rows.String(row, "status"),
			Payload:       rows.String(row, "payload"),
			Progress:      rows.String(row, "progress"),
			Generation:    rows.Int(row, "generation"),
			RunGeneration: rows.Int(row, "run_generation"),
			Attempts:      rows.Int(row, "attempts"),
			LastError:     rows.String(row, "last_error"),
			NotBefore:     rows.Time(row, "not_before"),
			LeaseOwner:    rows.String(row, "lease_owner"),
			LeaseUntil:    rows.Time(row, "lease_until"),
			CreatedAt:     rows.Time(row, "created_at"),
			UpdatedAt:     rows.Time(row, "updated_at"),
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
