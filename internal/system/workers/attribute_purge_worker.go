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
	"os"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	schemaModel "github.com/wso2/identity-customer-data-service/internal/profile_schema/model"
	"github.com/wso2/identity-customer-data-service/internal/profile_schema/purge"
	schemaService "github.com/wso2/identity-customer-data-service/internal/profile_schema/service"
	schemaStore "github.com/wso2/identity-customer-data-service/internal/profile_schema/store"
	"github.com/wso2/identity-customer-data-service/internal/system/log"
	"github.com/wso2/identity-customer-data-service/internal/system/utils"
)

// The attribute purge worker removes the values of deleted schema attributes from the profiles. It is dormant
// while no purge is pending: a delete on this node wakes it, and otherwise it only reads the small task table
// once per check, which is also how a delete on another node reaches it. The check runs apart from the purging,
// so it goes on while a long purge runs. Every node runs it; the lease of a
// task lets one node at a time work on it, and another takes over when that node stops.
const (
	// attributePurgeCheck is how often a node reads the pending purges.
	attributePurgeCheck = 30 * time.Second
	// attributePurgeLease is how long a node holds a task without renewing it.
	attributePurgeLease = 2 * time.Minute
	// attributePurgeBatchSize is how many profiles one step of a purge reads.
	attributePurgeBatchSize = 500
	// attributePurgePause is the pause between two steps, so that a purge never crowds out other work.
	attributePurgePause = 50 * time.Millisecond
	// attributePurgeProgressEvery is how many profiles a purge reads between two progress logs.
	attributePurgeProgressEvery = 100000
)

var attributePurgeWorker struct {
	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

// StartAttributePurgeWorker starts the worker. StopAttributePurgeWorker stops it.
func StartAttributePurgeWorker() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	wake := make(chan struct{}, 1)

	attributePurgeWorker.mu.Lock()
	attributePurgeWorker.cancel, attributePurgeWorker.done = cancel, done
	attributePurgeWorker.mu.Unlock()

	purge.SetWaker(func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	})
	runner := &attributePurgeRunner{owner: purgeOwner()}
	work := make(chan struct{}, 1)

	// The pending purges are loaded apart from the purging, so that a long purge does not hold back the reads of
	// this node from hiding the values of an attribute deleted meanwhile on another node.
	var running sync.WaitGroup
	running.Add(2)
	go func() {
		defer running.Done()
		defer utils.RecoverPanic("attribute purge refresh")
		ticker := time.NewTicker(attributePurgeCheck)
		defer ticker.Stop()
		for {
			if tasks, _ := runner.refresh(ctx); len(tasks) > 0 {
				select {
				case work <- struct{}{}:
				default:
				}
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
		defer running.Done()
		defer utils.RecoverPanic("attribute purge worker")
		for {
			select {
			case <-work:
				runner.run(ctx)
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() {
		running.Wait()
		close(done)
	}()
}

// StopAttributePurgeWorker stops the worker and waits for it. A purge cut off by the stop resumes from its
// cursor, on this node or another, once its lease ends.
func StopAttributePurgeWorker(ctx context.Context) error {
	attributePurgeWorker.mu.Lock()
	cancel, done := attributePurgeWorker.cancel, attributePurgeWorker.done
	attributePurgeWorker.cancel, attributePurgeWorker.done = nil, nil
	attributePurgeWorker.mu.Unlock()
	purge.SetWaker(nil)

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

// RunAttributePurgesOnce does one check of the worker in the caller's goroutine: it loads the pending purges and
// works on every task no other node holds, until each is done or fails. The worker runs it on every check.
func RunAttributePurgesOnce(ctx context.Context) {
	(&attributePurgeRunner{owner: purgeOwner()}).run(ctx)
}

// purgeOwner names this node in the lease of a task.
func purgeOwner() string {
	host, _ := os.Hostname()
	return host + "-" + uuid.New().String()[:8]
}

type attributePurgeRunner struct {
	owner string
}

// run loads the pending purges, then works on each task no other node holds.
func (r *attributePurgeRunner) run(ctx context.Context) {
	tasks, orgsByTask := r.refresh(ctx)
	for _, task := range tasks {
		if ctx.Err() != nil {
			return
		}
		r.runTask(ctx, task.TaskID, orgsByTask[task.TaskID])
	}
}

// refresh loads the pending purges into the memory of this node, and returns them with the organizations each
// covers.
func (r *attributePurgeRunner) refresh(ctx context.Context) ([]purge.Task, map[string][]string) {
	logger := log.GetLogger()
	if !purge.Available(ctx) {
		return nil, nil
	}
	tasks, err := purge.AllTasks(ctx)
	if err != nil {
		logger.Debug("Could not read the pending attribute purges", log.Error(err))
		return nil, nil
	}

	orgsByTask := make(map[string][]string, len(tasks))
	for _, task := range tasks {
		orgs, err := purge.OrgsOf(ctx, task)
		if err != nil {
			logger.Debug(fmt.Sprintf("Could not read the organizations of attribute purge %s", task.TaskID),
				log.Error(err))
			orgs = []string{task.OrgID}
		}
		orgsByTask[task.TaskID] = orgs
	}
	purge.SetPending(tasks, func(task purge.Task) []string { return orgsByTask[task.TaskID] })
	return tasks, orgsByTask
}

// runTask takes the lease of a task and removes its values from the profiles of each organization, a batch at a
// time, storing its cursor after each batch so that it resumes where it stopped.
func (r *attributePurgeRunner) runTask(ctx context.Context, taskID string, orgs []string) {
	logger := log.GetLogger()
	claimed, err := purge.Claim(ctx, taskID, r.owner, time.Now().UTC(), attributePurgeLease)
	if err != nil {
		logger.Debug(fmt.Sprintf("Could not take attribute purge %s", taskID), log.Error(err))
		return
	}
	if claimed == nil {
		return
	}
	task := *claimed
	started := time.Now()
	logger.Info(fmt.Sprintf("Attribute purge %s started: removing the values of %v from the profiles of %d "+
		"organizations, from organization %q profile %q", task.TaskID, task.AttributeNames, len(orgs),
		task.CursorOrgID, task.CursorProfileID))

	changed := 0
	stopped := func() {
		logger.Info(fmt.Sprintf("Attribute purge %s stopped after %s and %d changed profiles: it was cancelled, "+
			"another node took it over, it failed, or the server is stopping. It resumes from its cursor if it is "+
			"still pending", task.TaskID, time.Since(started).Round(time.Second), changed))
	}
	for i, orgID := range orgs {
		if orgID < task.CursorOrgID {
			continue
		}
		after := ""
		if orgID == task.CursorOrgID {
			after = task.CursorProfileID
		}
		org, ok := r.purgeOrg(ctx, &task, orgID, after)
		changed += org
		if !ok {
			stopped()
			return
		}
		if i+1 < len(orgs) {
			task.CursorOrgID, task.CursorProfileID = orgs[i+1], ""
			if !r.saveProgress(ctx, &task) {
				stopped()
				return
			}
		}
	}
	if err := purge.Finish(ctx, task); err != nil {
		logger.Warn(fmt.Sprintf("Could not finish attribute purge %s. It runs again at the next check",
			task.TaskID), log.Error(err))
		return
	}
	logger.Info(fmt.Sprintf("Attribute purge %s finished in %s: removed the values of %v from %d profiles",
		task.TaskID, time.Since(started).Round(time.Second), task.AttributeNames, changed))
}

// purgeOrg removes the values from the profiles of one organization, after profile after. It returns how many
// profiles it changed, and false when the task has to stop: it failed, was cancelled, or lost its lease.
func (r *attributePurgeRunner) purgeOrg(ctx context.Context, task *purge.Task, orgID, after string) (int, bool) {
	logger := log.GetLogger()
	changed, read := 0, 0
	// The schema cache of this node can predate the delete, which may have run on another node. A cached schema
	// that still has the attribute would make the purge skip the organization, so the organization that owned it
	// and this one are read afresh.
	schemaStore.InvalidateProfileSchemaCacheOf(ctx, task.OrgID)
	schemaStore.InvalidateProfileSchemaCacheOf(ctx, orgID)
	attrs, err := schemaService.GetEffectiveProfileSchemaAttributes(ctx, orgID)
	if err != nil {
		logger.Debug(fmt.Sprintf("Could not read the schema of organization %s for attribute purge %s",
			orgID, task.TaskID), log.Error(err))
		return changed, false
	}
	for {
		names := undefinedNames(attrs, *task)
		if len(names) == 0 {
			return changed, true
		}
		batch, err := purge.PurgeBatch(ctx, *task, orgID, names, after, attributePurgeBatchSize)
		changed += batch.Changed
		if errors.Is(err, purge.ErrTaskStopped) {
			// A cancel took some or all of the attributes. The cursor stays, so the batch is read again with the
			// attributes left; the profiles already purged hold no value and are skipped.
			if !r.saveProgress(ctx, task) {
				return changed, false
			}
			continue
		}
		if err != nil {
			logger.Warn(fmt.Sprintf("Attribute purge %s failed in organization %s. It resumes at the next check",
				task.TaskID, orgID), log.Error(err))
			return changed, false
		}
		if len(batch.ProfileIDs) == 0 {
			return changed, true
		}
		after = batch.ProfileIDs[len(batch.ProfileIDs)-1]
		task.CursorOrgID, task.CursorProfileID = orgID, after
		if !r.saveProgress(ctx, task) {
			return changed, false
		}
		read += len(batch.ProfileIDs)
		if read%attributePurgeProgressEvery < attributePurgeBatchSize {
			logger.Info(fmt.Sprintf("Attribute purge %s has read %d profiles of organization %s and changed %d",
				task.TaskID, read, orgID, changed))
		}
		if len(batch.ProfileIDs) < attributePurgeBatchSize {
			return changed, true
		}
		select {
		case <-time.After(attributePurgePause):
		case <-ctx.Done():
			return changed, false
		}
	}
}

// saveProgress stores the cursor of the task and takes up the attributes still to purge. It reports false when
// the task stops: it is gone or another node holds it.
func (r *attributePurgeRunner) saveProgress(ctx context.Context, task *purge.Task) bool {
	stored, err := purge.SaveProgress(ctx, *task, time.Now().UTC(), attributePurgeLease)
	if err != nil {
		log.GetLogger().Debug(fmt.Sprintf("Could not store the progress of attribute purge %s", task.TaskID),
			log.Error(err))
		return false
	}
	if stored == nil {
		return false
	}
	*task = *stored
	return true
}

// undefinedNames returns the attributes of the task that the schema of an organization, attrs, does not define.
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
