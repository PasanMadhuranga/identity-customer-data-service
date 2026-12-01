/*
 * Copyright (c) (2025-2026), Choreo Labs LLC. (https://choreolabs.com).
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

// Package purge removes the values of deleted profile schema attributes from the profiles.
//
// Deleting an attribute removes only its schema row. Its values stay on every profile that holds one, so the
// delete records a task, and a worker removes the values in the background, a batch of profiles at a time. Until
// the task is done, the values are hidden from reads, and an attribute of the same name cannot be created, so
// that the old values never come back under a new attribute.
package purge

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	profileStore "github.com/wso2/identity-customer-data-service/internal/profile/store"
	dbModel "github.com/wso2/identity-customer-data-service/internal/system/database/model"
	"github.com/wso2/identity-customer-data-service/internal/system/database/rows"
	"github.com/wso2/identity-customer-data-service/internal/system/database/scripts"
)

// Task is a purge that has not finished: the attributes of one scope, and of one application for application
// data, whose values are removed from the profiles of every organization under the primary organization.
type Task struct {
	TaskID                string
	OrgID                 string
	PrimaryOrgID          string
	Scope                 string
	ApplicationIdentifier string
	// AttributeNames are full attribute names, such as "traits.tier".
	AttributeNames []string
	// CursorOrgID and CursorProfileID are the last profile the purge finished.
	CursorOrgID     string
	CursorProfileID string
	LeaseOwner      string
	LeaseUntil      time.Time
	CreatedAt       time.Time
}

// leased reports whether another node holds the lease of the task at now.
func (t Task) leased(owner string, now time.Time) bool {
	return t.LeaseOwner != "" && t.LeaseOwner != owner && t.LeaseUntil.After(now)
}

// CreateTask records the attributes of a scope whose values are to be removed. It runs in the transaction of ctx
// when there is one, so that the task is recorded with the delete that needs it.
func CreateTask(ctx context.Context, orgID, primaryOrgID, scope, applicationIdentifier string,
	names []string) (Task, error) {
	task := Task{
		TaskID:                uuid.New().String(),
		OrgID:                 orgID,
		PrimaryOrgID:          primaryOrgID,
		Scope:                 scope,
		ApplicationIdentifier: applicationIdentifier,
		AttributeNames:        names,
		CreatedAt:             time.Now().UTC(),
	}
	if len(names) == 0 {
		return task, nil
	}
	namesJSON, err := json.Marshal(names)
	if err != nil {
		return task, fmt.Errorf("encode the attributes of a purge task: %w", err)
	}
	if err := exec(ctx, scripts.InsertAttributePurgeTask, task.TaskID, orgID, primaryOrgID, scope,
		applicationIdentifier, string(namesJSON), task.CreatedAt); err != nil {
		return task, fmt.Errorf("record the purge of %v in organization %s: %w", names, orgID, err)
	}
	return task, nil
}

// TasksOfPrimaryOrg returns the tasks of every organization under a primary organization.
func TasksOfPrimaryOrg(ctx context.Context, primaryOrgID string) ([]Task, error) {
	return query(ctx, scripts.GetAttributePurgeTasksOfPrimaryOrg, primaryOrgID)
}

// AllTasks returns every task.
func AllTasks(ctx context.Context) ([]Task, error) {
	return query(ctx, scripts.GetAttributePurgeTasks)
}

// IsPending reports whether a purge of the attribute is pending under the primary organization. An attribute of
// that name cannot be created until it is done.
func IsPending(ctx context.Context, primaryOrgID, scope, applicationIdentifier, name string) (bool, error) {
	tasks, err := TasksOfPrimaryOrg(ctx, primaryOrgID)
	if err != nil {
		return false, err
	}
	for _, task := range tasks {
		if task.Scope == scope && task.ApplicationIdentifier == applicationIdentifier &&
			slices.Contains(task.AttributeNames, name) {
			return true, nil
		}
	}
	return false, nil
}

// Cancel removes attributes from the pending tasks of a scope, so that their values are kept. It is for the
// identity attributes the identity server reports again: it owns their values and sends them anew.
func Cancel(ctx context.Context, primaryOrgID, scope string, names []string) error {
	if len(names) == 0 {
		return nil
	}
	tasks, err := TasksOfPrimaryOrg(ctx, primaryOrgID)
	if err != nil {
		return err
	}
	for _, task := range tasks {
		if task.Scope != scope {
			continue
		}
		kept := slices.DeleteFunc(slices.Clone(task.AttributeNames), func(name string) bool {
			return slices.Contains(names, name)
		})
		switch {
		case len(kept) == len(task.AttributeNames):
			continue
		case len(kept) == 0:
			err = exec(ctx, scripts.DeleteAttributePurgeTask, task.TaskID)
		default:
			namesJSON, _ := json.Marshal(kept)
			err = exec(ctx, scripts.UpdateAttributePurgeTaskNames, string(namesJSON), task.TaskID)
		}
		if err != nil {
			return fmt.Errorf("cancel the purge of %v in task %s: %w", names, task.TaskID, err)
		}
	}
	return nil
}

// Claim takes the lease of a task for owner until now + lease, and returns the task. It returns nil when the task
// is done or another node holds its lease.
func Claim(ctx context.Context, taskID, owner string, now time.Time, lease time.Duration) (*Task, error) {
	var claimed *Task
	err := profileStore.RunInTransaction(ctx, func(txCtx context.Context) error {
		task, err := lock(txCtx, taskID)
		if err != nil || task == nil || task.leased(owner, now) {
			return err
		}
		task.LeaseOwner, task.LeaseUntil = owner, now.Add(lease)
		if err := saveProgress(txCtx, *task); err != nil {
			return err
		}
		claimed = task
		return nil
	})
	return claimed, err
}

// SaveProgress stores the cursor of a task and renews its lease. It returns the task as stored, whose attributes
// can have changed when some were cancelled. It returns nil when the task is gone, because it was cancelled, or
// when another node took it over; the caller then stops.
func SaveProgress(ctx context.Context, task Task, now time.Time, lease time.Duration) (*Task, error) {
	var kept *Task
	err := profileStore.RunInTransaction(ctx, func(txCtx context.Context) error {
		stored, err := lock(txCtx, task.TaskID)
		if err != nil || stored == nil || stored.LeaseOwner != task.LeaseOwner {
			return err
		}
		stored.CursorOrgID, stored.CursorProfileID = task.CursorOrgID, task.CursorProfileID
		stored.LeaseUntil = now.Add(lease)
		if err := saveProgress(txCtx, *stored); err != nil {
			return err
		}
		kept = stored
		return nil
	})
	return kept, err
}

// Finish removes a task that is done, unless another node took it over.
func Finish(ctx context.Context, task Task) error {
	return profileStore.RunInTransaction(ctx, func(txCtx context.Context) error {
		stored, err := lock(txCtx, task.TaskID)
		if err != nil || stored == nil || stored.LeaseOwner != task.LeaseOwner {
			return err
		}
		return exec(txCtx, scripts.DeleteAttributePurgeTask, task.TaskID)
	})
}

func lock(ctx context.Context, taskID string) (*Task, error) {
	tasks, err := query(ctx, scripts.LockAttributePurgeTask, taskID)
	if err != nil || len(tasks) == 0 {
		return nil, err
	}
	return &tasks[0], nil
}

func saveProgress(ctx context.Context, task Task) error {
	return exec(ctx, scripts.UpdateAttributePurgeTaskProgress, task.LeaseOwner, task.LeaseUntil,
		nullable(task.CursorOrgID), nullable(task.CursorProfileID), task.TaskID)
}

// nullable stores an empty cursor as NULL, which Oracle does for an empty string anyway.
func nullable(value string) interface{} {
	if value == "" {
		return nil
	}
	return value
}

func query(ctx context.Context, statement dbModel.DBQuery, args ...interface{}) ([]Task, error) {
	results, err := run(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	tasks := make([]Task, 0, len(results))
	for _, row := range results {
		task := Task{
			TaskID:                rows.String(row, "task_id"),
			OrgID:                 rows.String(row, "org_id"),
			PrimaryOrgID:          rows.String(row, "primary_org_id"),
			Scope:                 rows.String(row, "scope"),
			ApplicationIdentifier: rows.String(row, "application_identifier"),
			CursorOrgID:           rows.String(row, "cursor_org_id"),
			CursorProfileID:       rows.String(row, "cursor_profile_id"),
			LeaseOwner:            rows.String(row, "lease_owner"),
			LeaseUntil:            rows.Time(row, "lease_until"),
			CreatedAt:             rows.Time(row, "created_at"),
		}
		if err := json.Unmarshal([]byte(rows.String(row, "attribute_names")), &task.AttributeNames); err != nil {
			return nil, fmt.Errorf("read the attributes of purge task %s: %w", task.TaskID, err)
		}
		tasks = append(tasks, task)
	}
	return tasks, nil
}
