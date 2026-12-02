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

package workers

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	irStore "github.com/wso2/identity-customer-data-service/internal/identity_resolution/store"
	schemaModel "github.com/wso2/identity-customer-data-service/internal/profile_schema/model"
	"github.com/wso2/identity-customer-data-service/internal/profile_schema/purge"
	schemaService "github.com/wso2/identity-customer-data-service/internal/profile_schema/service"
	schemaStore "github.com/wso2/identity-customer-data-service/internal/profile_schema/store"
	"github.com/wso2/identity-customer-data-service/internal/system/jobs"
	"github.com/wso2/identity-customer-data-service/internal/system/log"
)

// The attribute purge is the background job that removes the values of deleted schema attributes from the
// profiles. The jobs runner claims it, renews its lease, and retries it after a failure; the handler here walks
// the profiles of each organization of the tree, a batch at a time, and stores its progress after each batch.
const (
	// attributePurgeBatchSize is how many profiles one step of a purge reads.
	attributePurgeBatchSize = 500
	// attributePurgePause is the pause between two steps, so that a purge never crowds out other work.
	attributePurgePause = 50 * time.Millisecond
	// attributePurgeProgressEvery is how many profiles a purge reads between two progress logs.
	attributePurgeProgressEvery = 100000
)

// afterAttributePurgeBatch runs once the progress of a batch is stored. Tests set it to hold a purge between batches.
var afterAttributePurgeBatch = func() {}

func init() {
	jobs.Register(purge.JobType, attributePurgeHandler{})
}

// StartBackgroundJobWorker starts the background job runner of this node. StopBackgroundJobWorker stops it.
func StartBackgroundJobWorker() {
	jobs.Start()
	log.GetLogger().Info(fmt.Sprintf("Background job runner started. It checks every %s", jobs.Check))
}

// StopBackgroundJobWorker stops the background job runner and waits for it. A job cut off by the stop resumes
// from its progress once its lease ends.
func StopBackgroundJobWorker(ctx context.Context) error {
	if err := jobs.Stop(ctx); err != nil {
		return ErrShutdownIncomplete
	}
	return nil
}

// RunBackgroundJobsOnce does one check of the runner in the caller's goroutine, and runs every job no other node
// holds until each is done, failed or lost.
func RunBackgroundJobsOnce(ctx context.Context) {
	jobs.RunOnce(ctx)
}

type attributePurgeHandler struct{}

// Refresh loads the pending purges into the memory of this node, so that reads hide their values. Each
// organization of the tree hides the attributes it does not define, which are those the purge removes from it: an
// organization that defines its own attribute of the same name keeps its values, and reads must show them. When the
// schema of an organization cannot be read, it hides every attribute of the purge, as hiding a value for a while
// is safer than showing one that is being removed.
func (attributePurgeHandler) Refresh(ctx context.Context, list []jobs.Job) {
	logger := log.GetLogger()
	byOrg := map[string][]purge.Task{}
	schemas := map[string][]schemaModel.ProfileSchemaAttribute{}
	for _, job := range list {
		task, err := purge.TaskOf(job)
		if err != nil {
			logger.Debug(fmt.Sprintf("Could not read attribute purge %s", job.JobID), log.Error(err))
			continue
		}
		orgs, err := purge.OrgsOf(ctx, job)
		if err != nil {
			logger.Debug(fmt.Sprintf("Could not read the organizations of attribute purge %s", job.JobID),
				log.Error(err))
			orgs = []string{task.OrgID}
		}
		for _, orgID := range orgs {
			hidden := task
			attrs, read := schemas[orgID]
			if !read {
				if attrs, err = schemaService.GetEffectiveProfileSchemaAttributes(ctx, orgID); err != nil {
					logger.Debug(fmt.Sprintf("Could not read the schema of organization %s", orgID), log.Error(err))
					attrs = nil
				}
				schemas[orgID] = attrs
			}
			hidden.AttributeNames = undefinedNames(attrs, task)
			if len(hidden.AttributeNames) > 0 {
				byOrg[orgID] = append(byOrg[orgID], hidden)
			}
		}
	}
	purge.SetPendingByOrg(byOrg)
}

// Ordered reports false: each purge removes the values of its own attributes, so purges do not wait for each other.
func (attributePurgeHandler) Ordered() bool { return false }

// Run removes the values from the profiles of each organization of the scope of the job, from its progress.
func (attributePurgeHandler) Run(ctx context.Context, job *jobs.Job, save jobs.SaveFunc) error {
	logger := log.GetLogger()
	task, err := purge.TaskOf(*job)
	if err != nil {
		return err
	}
	orgs, err := purge.OrgsOf(ctx, *job)
	if err != nil {
		return err
	}
	logger.Info(fmt.Sprintf("Attribute purge %s started: removing the values of %v from the profiles of %d "+
		"organizations, from the progress %q", task.JobID, task.AttributeNames, len(orgs), job.Progress))

	run := &attributePurgeRun{job: job, task: task}
	err = jobs.WalkOrgs(ctx, job, orgs, save,
		func(ctx context.Context, orgID string, state purge.OrgState, saveState func(purge.OrgState) error) error {
			return run.purgeOrg(ctx, orgID, state.ProfileID, saveState)
		})
	if err != nil {
		return err
	}
	logger.Info(fmt.Sprintf("Attribute purge %s removed the values of %v from %d profiles", task.JobID,
		run.task.AttributeNames, run.changed))
	return nil
}

// attributePurgeRun is one run of a purge.
type attributePurgeRun struct {
	// job is the job as last stored. Each save of the progress reads it again.
	job     *jobs.Job
	task    purge.Task
	changed int
}

// takeUpTask takes up the attributes still to purge, which a cancel can have changed since the last save.
func (r *attributePurgeRun) takeUpTask() error {
	task, err := purge.TaskOf(*r.job)
	if err != nil {
		return err
	}
	r.task = task
	return nil
}

// purgeOrg removes the values from the profiles of one organization, after profile after.
func (r *attributePurgeRun) purgeOrg(ctx context.Context, orgID, after string,
	saveState func(purge.OrgState) error) error {
	logger := log.GetLogger()
	read := 0
	if err := r.takeUpTask(); err != nil {
		return err
	}
	saveProgress := func() error {
		if err := saveState(purge.OrgState{ProfileID: after}); err != nil {
			return err
		}
		return r.takeUpTask()
	}
	// The schema cache of this node can predate the delete, which may have run on another node. A cached schema
	// that still has the attribute would make the purge skip the organization, so the organization that owned it
	// and this one are read afresh.
	schemaStore.InvalidateProfileSchemaCacheOf(ctx, r.task.OrgID)
	schemaStore.InvalidateProfileSchemaCacheOf(ctx, orgID)
	attrs, err := schemaService.GetEffectiveProfileSchemaAttributes(ctx, orgID)
	if err != nil {
		return fmt.Errorf("read the schema of organization %s: %w", orgID, err)
	}
	// The blocking keys of identity resolution hold the values too, by attribute name. The unification rules on
	// a deleted attribute went with it, so no rule reads these keys any more.
	for _, name := range undefinedNames(attrs, r.task) {
		if err := irStore.DeleteBlockingKeysByAttribute(ctx, orgID, name); err != nil {
			return fmt.Errorf("delete the blocking keys of %s in organization %s: %w", name, orgID, err)
		}
	}
	for {
		names := undefinedNames(attrs, r.task)
		if len(names) == 0 {
			return nil
		}
		batch, err := purge.PurgeBatch(ctx, r.task, orgID, names, after, attributePurgeBatchSize)
		r.changed += batch.Changed
		if errors.Is(err, purge.ErrTaskStopped) {
			// A cancel took some or all of the attributes. The progress stays, so the batch is read again with the
			// attributes left; the profiles already purged hold no value and are skipped. A job that is gone
			// stops here.
			if err := saveProgress(); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return fmt.Errorf("purge organization %s: %w", orgID, err)
		}
		if len(batch.ProfileIDs) == 0 {
			return nil
		}
		after = batch.ProfileIDs[len(batch.ProfileIDs)-1]
		if err := saveProgress(); err != nil {
			return err
		}
		afterAttributePurgeBatch()
		read += len(batch.ProfileIDs)
		if read%attributePurgeProgressEvery < attributePurgeBatchSize {
			logger.Info(fmt.Sprintf("Attribute purge %s has read %d profiles of organization %s and changed %d",
				r.task.JobID, read, orgID, r.changed))
		}
		if len(batch.ProfileIDs) < attributePurgeBatchSize {
			return nil
		}
		select {
		case <-time.After(attributePurgePause):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// undefinedNames returns the attributes of the purge that the schema of an organization, attrs, does not define.
// An organization that defines an attribute of the same name, as its own or shared, keeps its values.
func undefinedNames(attrs []schemaModel.ProfileSchemaAttribute, task purge.Task) []string {
	names := make([]string, 0, len(task.AttributeNames))
	for _, name := range task.AttributeNames {
		defined := slices.ContainsFunc(attrs, func(attr schemaModel.ProfileSchemaAttribute) bool {
			return attr.AttributeName == name && attr.ApplicationIdentifier == task.ApplicationIdentifier
		})
		if !defined {
			names = append(names, name)
		}
	}
	return names
}
