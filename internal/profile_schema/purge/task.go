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

// Package purge removes the values of deleted profile schema attributes from the profiles.
//
// Deleting an attribute removes only its schema row. Its values stay on every profile that holds one, so the
// delete records an attribute purge, a background job (internal/system/jobs), and the job removes the values, a
// batch of profiles at a time. Until the job is done, the values are hidden from reads, and an attribute of the
// same name cannot be created, so that the old values never come back under a new attribute.
package purge

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/wso2/identity-customer-data-service/internal/organization/scope"
	profileStore "github.com/wso2/identity-customer-data-service/internal/profile/store"
	"github.com/wso2/identity-customer-data-service/internal/system/jobs"
)

// JobType is the background job type of an attribute purge.
const JobType = "attribute_purge"

// Action is the action of the job of an attribute purge.
const Action = "purge_attribute_values"

// Task is an attribute purge: the attributes of one attribute scope, and of one application for application data,
// whose values are removed from the profiles of the organization that deleted them and every organization below
// it.
type Task struct {
	JobID        string
	OrgID        string
	PrimaryOrgID string
	// Scope is the attribute scope, such as "traits".
	Scope string
	// ApplicationIdentifier is the application of application data, and empty for another scope.
	ApplicationIdentifier string
	// AttributeNames are full attribute names, such as "traits.tier".
	AttributeNames []string
	// done is set on a purge that finished, while its name is still held.
	done bool
}

// resource is the resource of the job of a purge: the attributes whose values it removes.
type resource struct {
	AttributeScope        string   `json:"attribute_scope"`
	ApplicationIdentifier string   `json:"application_identifier,omitempty"`
	AttributeNames        []string `json:"attribute_names"`
}

// OrgState is the state of a purge in the organization that it is in: the last profile it finished there.
type OrgState struct {
	ProfileID string `json:"profile_id,omitempty"`
}

// TaskOf reads the purge of a job.
func TaskOf(job jobs.Job) (Task, error) {
	payload, err := jobs.PayloadOf(job)
	if err != nil {
		return Task{}, err
	}
	var r resource
	if err := payload.ResourceAs(&r); err != nil {
		return Task{}, fmt.Errorf("read the attribute purge of job %s: %w", job.JobID, err)
	}
	return Task{JobID: job.JobID, OrgID: job.InitiatorOrgID, PrimaryOrgID: job.PrimaryOrgID, Scope: r.AttributeScope,
		ApplicationIdentifier: r.ApplicationIdentifier, AttributeNames: r.AttributeNames}, nil
}

// encodePayload writes the payload of the job of a purge. A purge changes the organization that deleted the
// attributes and every organization below it, as a shared or inherited attribute leaves values in them too.
func encodePayload(task Task) (string, error) {
	return jobs.NewPayload(Action, scope.Subtree, resource{AttributeScope: task.Scope,
		ApplicationIdentifier: task.ApplicationIdentifier, AttributeNames: task.AttributeNames})
}

// Record records the purge of the values of the attributes of a scope. It runs in the transaction of ctx when
// there is one, so that the purge is recorded with the delete that needs it. A purge never merges into another:
// each delete has its own.
func Record(ctx context.Context, orgID, primaryOrgID, scope, applicationIdentifier string,
	names []string) (Task, error) {
	task := Task{OrgID: orgID, PrimaryOrgID: primaryOrgID, Scope: scope,
		ApplicationIdentifier: applicationIdentifier, AttributeNames: names}
	if len(names) == 0 {
		return task, nil
	}
	payload, err := encodePayload(task)
	if err != nil {
		return task, err
	}
	job, err := jobs.Enqueue(ctx, JobType, orgID, primaryOrgID, payload)
	if err != nil {
		return task, err
	}
	task.JobID = job.JobID
	return task, nil
}

// TasksOfPrimaryOrg returns the purges of every organization under a primary organization that still hold their
// attributes: pending or failed, or done so recently that a node may still hide their values.
func TasksOfPrimaryOrg(ctx context.Context, primaryOrgID string) ([]Task, error) {
	list, err := jobs.OfTree(ctx, primaryOrgID, JobType)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	tasks := make([]Task, 0, len(list))
	for _, job := range list {
		if !job.Holds(now) {
			continue
		}
		task, err := TaskOf(job)
		if err != nil {
			return nil, err
		}
		task.done = job.Status == jobs.StatusDone
		tasks = append(tasks, task)
	}
	return tasks, nil
}

// IsPending reports whether a purge of the attribute holds its name under the primary organization. An attribute
// of that name cannot be created until no node hides the old values any more.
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

// Cancel removes attributes from the pending purges of a scope, so that their values are kept. It is for the
// identity attributes the identity server reports again: it owns their values and sends them anew. A purge that
// is running stops at its next profile.
//
// Each purge is locked and read again before it is changed, so that two cancels at once apply one after the
// other, each to what the other left.
func Cancel(ctx context.Context, primaryOrgID, scope string, names []string) error {
	if len(names) == 0 {
		return nil
	}
	tasks, err := TasksOfPrimaryOrg(ctx, primaryOrgID)
	if err != nil {
		return err
	}
	cancelled := func(name string) bool { return slices.Contains(names, name) }
	for _, listed := range tasks {
		if listed.done || listed.Scope != scope || !slices.ContainsFunc(listed.AttributeNames, cancelled) {
			continue
		}
		err := profileStore.RunInTransaction(ctx, func(txCtx context.Context) error {
			job, err := jobs.Lock(txCtx, listed.JobID)
			if err != nil || job == nil || job.Status == jobs.StatusDone {
				return err
			}
			task, err := TaskOf(*job)
			if err != nil {
				return err
			}
			kept := slices.DeleteFunc(slices.Clone(task.AttributeNames), cancelled)
			switch {
			case len(kept) == len(task.AttributeNames):
				return nil
			case len(kept) == 0:
				return jobs.Delete(txCtx, task.JobID)
			default:
				task.AttributeNames = kept
				payload, err := encodePayload(task)
				if err != nil {
					return err
				}
				return jobs.UpdatePayload(txCtx, task.JobID, payload)
			}
		})
		if err != nil {
			return fmt.Errorf("cancel the purge of %v in job %s: %w", names, listed.JobID, err)
		}
	}
	return nil
}
