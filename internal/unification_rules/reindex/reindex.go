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

// Package reindex keeps the blocking index of each sub organization in line with the unification
// rules that run in it.
//
// A shared rule runs in each sub organization that it reaches, and the blocking index is per
// organization. What runs in a sub organization depends on the sharing policies of rules and schema
// attributes, the organization access, the schema of the primary organization, and the tree
// itself, so many changes can change it. Each of them reports the change through package
// treechange, and the tree is reconciled by a background job (package jobs): one job per tree,
// keyed by the primary organization, so the changes reported while it waits or runs merge into it.
//
// The reconcile walks the sub organizations in the order of their IDs, and stores the next one as
// its progress, so a run that stops resumes there. In each sub organization it compares the
// attributes that have blocking keys with the rules that run now:
//   - the keys of an attribute that no rule runs on are removed;
//   - a rule that runs and has no keys is indexed;
//   - a rule whose keys can have changed shape is indexed again. Only a change to the shared rule
//     itself can change the shape, so these changes name the rule, and the job keeps its attribute
//     in the payload until a run that started after the change finishes.
//
// Each step gives the same result when it runs again, so a sub organization that a stop cuts off is
// simply done again.
package reindex

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	irStore "github.com/wso2/identity-customer-data-service/internal/identity_resolution/store"
	"github.com/wso2/identity-customer-data-service/internal/identity_resolution/worker"
	orgModel "github.com/wso2/identity-customer-data-service/internal/organization/model"
	orgService "github.com/wso2/identity-customer-data-service/internal/organization/service"
	"github.com/wso2/identity-customer-data-service/internal/organization/treechange"
	"github.com/wso2/identity-customer-data-service/internal/system/config"
	"github.com/wso2/identity-customer-data-service/internal/system/constants"
	"github.com/wso2/identity-customer-data-service/internal/system/jobs"
	"github.com/wso2/identity-customer-data-service/internal/system/log"
	"github.com/wso2/identity-customer-data-service/internal/system/workers"
	"github.com/wso2/identity-customer-data-service/internal/unification_rules/model"
	urService "github.com/wso2/identity-customer-data-service/internal/unification_rules/service"
)

// JobType is the background job type of the reconcile of a tree.
const JobType = "blocking_index_reconcile"

const requestJobName = "sub organization index reconcile request"

// A request that cannot record its job is tried again after retryDelay, then after twice that, up
// to maxRetries times. A later change records the job in any case.
var (
	retryDelay = time.Minute
	maxRetries = 3
)

// Hooks for the tests.
var (
	runJob        = workers.RunIndexJob
	afterDelay    = func(d time.Duration, f func()) { time.AfterFunc(d, f) }
	jobsAvailable = jobs.Available
	enqueue       = jobs.EnqueueMerged
	wake          = jobs.Wake
	updatePayload = jobs.UpdatePayloadOf
	orgByID       = orgService.GetOrganizationByID
	treeOrgs      = orgService.GetTreeOrganizations
	rulesOf       = urService.GetUnificationRuleService().GetUnificationRules
	ruleOf        = urService.GetUnificationRuleService().GetUnificationRule
	keyAttributes = irStore.GetBlockingKeyAttributes
	backfill      = worker.BackfillAttribute
	removeIndex   = worker.DeleteAttributeIndex
)

// Start registers the job type and makes the reconcile listen for tree changes. It listens only
// when organization management is enabled, because otherwise no rule runs in a sub organization.
// The server calls it before it starts the job runner.
func Start() {
	jobs.Register(JobType, handler{})
	if !config.OrganizationManagementEnabled() {
		return
	}
	treechange.SetListener(Request)
}

// Request records the reconcile of the tree of the changed organization. It returns at once: the
// organization is read, and the job recorded, in the background, outside the transaction of the
// change.
func Request(change treechange.Change) {
	runJob(requestJobName, func(ctx context.Context) { request(ctx, change, 0) })
}

// request records the job. When that fails, it tries again after a delay, a limited number of
// times.
func request(ctx context.Context, change treechange.Change, attempt int) {
	err := record(ctx, change)
	if err == nil || ctx.Err() != nil {
		return
	}
	if attempt < maxRetries {
		log.GetLogger().Warn(fmt.Sprintf("Reindexer: failed to record the reconcile of the tree of organization "+
			"'%s'. Trying again later.", change.OrgID), log.Error(err))
		afterDelay(retryDelay*time.Duration(1<<attempt), func() {
			runJob(requestJobName, func(ctx context.Context) { request(ctx, change, attempt+1) })
		})
		return
	}
	log.GetLogger().Error(fmt.Sprintf("Reindexer: failed to record the reconcile of the tree of organization "+
		"'%s'. The tree is not reconciled until its next change.", change.OrgID), log.Error(err))
}

func record(ctx context.Context, change treechange.Change) error {
	if !jobsAvailable(ctx) {
		return nil
	}
	org, err := orgByID(ctx, change.OrgID)
	if err != nil || org == nil {
		return err
	}
	property := change.Property
	if property == "" && change.RuleID != "" {
		// A rule that cannot be read is gone, and the reconcile removes its keys without being told.
		if rule, err := ruleOf(ctx, change.RuleID, change.OrgID); err == nil && rule != nil {
			property = rule.PropertyName
		}
	}
	if _, err := enqueue(ctx, JobType, org.PrimaryOrgID, org.PrimaryOrgID, org.PrimaryOrgID,
		func(existing *jobs.Job) string { return mergePayload(existing, property) }); err != nil {
		return err
	}
	wake()
	return nil
}

// Payload is the payload of a reconcile job.
type Payload struct {
	// Rebuild holds the attributes whose keys can have changed shape, each with the generation of
	// the job that asked for it.
	Rebuild map[string]int `json:"rebuild,omitempty"`
}

// Progress is how far a run of a reconcile job got: the sub organization it does next.
type Progress struct {
	OrgID string `json:"org_id"`
}

func payloadOf(job jobs.Job) Payload {
	var p Payload
	if job.Payload != "" {
		if err := json.Unmarshal([]byte(job.Payload), &p); err != nil {
			log.GetLogger().Warn(fmt.Sprintf("Reindexer: could not read the payload of job %s. No attribute is "+
				"rebuilt by it.", job.JobID), log.Error(err))
		}
	}
	return p
}

func encode(v any) string {
	encoded, _ := json.Marshal(v)
	return string(encoded)
}

// mergePayload adds property to the payload of the job that a request merges into, with the
// generation that the request gives the job.
func mergePayload(existing *jobs.Job, property string) string {
	p, generation := Payload{}, 1
	if existing != nil {
		p, generation = payloadOf(*existing), existing.Generation+1
	}
	if property != "" {
		if p.Rebuild == nil {
			p.Rebuild = map[string]int{}
		}
		p.Rebuild[property] = generation
	}
	return encode(p)
}

// dropDone removes from the payload the attributes that a run, which started at runGeneration,
// rebuilt in every sub organization.
func dropDone(stored jobs.Job, runGeneration int) string {
	p := payloadOf(stored)
	for property, generation := range p.Rebuild {
		if generation <= runGeneration {
			delete(p.Rebuild, property)
		}
	}
	return encode(p)
}

type handler struct{}

// Refresh keeps nothing in memory: the reconcile changes nothing that reads see.
func (handler) Refresh(context.Context, []jobs.Job) {}

// Run reconciles the sub organizations of the tree, from the progress of the job. It stops at the
// first sub organization that fails, so the retry of the job starts there.
func (handler) Run(ctx context.Context, job *jobs.Job, save jobs.SaveFunc) error {
	var progress Progress
	if job.Progress != "" {
		if err := json.Unmarshal([]byte(job.Progress), &progress); err != nil {
			return fmt.Errorf("read the progress of job %s: %w", job.JobID, err)
		}
	}
	subOrgs, err := subOrgsOf(ctx, job.PrimaryOrgID)
	if err != nil {
		return err
	}
	payload := payloadOf(*job)
	for i, org := range subOrgs {
		if org.OrgID < progress.OrgID {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := reconcileOrg(ctx, org, payload.Rebuild); err != nil {
			return fmt.Errorf("reconcile the blocking index of sub organization %s: %w", org.OrgID, err)
		}
		if i+1 < len(subOrgs) {
			// A request that merged during the run can have added an attribute to rebuild.
			stored, err := save(encode(Progress{OrgID: subOrgs[i+1].OrgID}))
			if err != nil {
				return err
			}
			payload = payloadOf(*stored)
		}
	}
	return updatePayload(ctx, *job, func(stored jobs.Job) string { return dropDone(stored, job.RunGeneration) })
}

// subOrgsOf returns the sub organizations of the tree, sorted by ID.
func subOrgsOf(ctx context.Context, primaryID string) ([]orgModel.Organization, error) {
	orgs, err := treeOrgs(ctx, primaryID)
	if err != nil {
		return nil, fmt.Errorf("read the organizations of %s: %w", primaryID, err)
	}
	subOrgs := make([]orgModel.Organization, 0, len(orgs))
	for _, org := range orgs {
		if !org.IsPrimary() {
			subOrgs = append(subOrgs, org)
		}
	}
	sort.Slice(subOrgs, func(i, j int) bool { return subOrgs[i].OrgID < subOrgs[j].OrgID })
	return subOrgs, nil
}

// reconcileOrg changes the blocking index of the organization to match the rules that run in it.
func reconcileOrg(ctx context.Context, org orgModel.Organization, rebuild map[string]int) error {
	indexed, err := keyAttributes(ctx, org.OrgID)
	if err != nil {
		return err
	}
	desired := map[string]model.UnificationRule{}
	if org.IsActive() {
		if desired, err = activeRules(ctx, org.OrgID); err != nil {
			return err
		}
	}
	plan := Diff(indexed, desired, rebuild)
	if plan.IsEmpty() {
		return nil
	}
	log.GetLogger().Info(fmt.Sprintf("Reindexer: sub organization '%s' — %d attributes to remove, %d to rebuild, "+
		"%d to add", org.OrgID, len(plan.Remove), len(plan.Rebuild), len(plan.Add)))
	return apply(ctx, org.OrgID, plan)
}

// Plan is the index work for one organization.
type Plan struct {
	// Remove holds the attributes whose keys go out of the index.
	Remove []string
	// Rebuild holds the rules whose keys can have changed shape. Their keys go out, and then come back.
	Rebuild []model.UnificationRule
	// Add holds the rules that have no keys.
	Add []model.UnificationRule
}

// IsEmpty reports whether the plan has no work.
func (p Plan) IsEmpty() bool {
	return len(p.Remove) == 0 && len(p.Rebuild) == 0 && len(p.Add) == 0
}

// Diff returns the index work that changes the index, which has keys for the indexed attributes,
// into the index of the rules that run. The rules carry the key shape that the resolution worker
// writes. A rule of an attribute in rebuild is indexed again.
func Diff(indexed []string, desired map[string]model.UnificationRule, rebuild map[string]int) Plan {
	var plan Plan
	has := make(map[string]bool, len(indexed))
	for _, property := range indexed {
		has[property] = true
	}
	for _, property := range sortedKeys(has) {
		if _, ok := desired[property]; !ok {
			plan.Remove = append(plan.Remove, property)
		}
	}
	for _, property := range sortedKeys(desired) {
		rule := desired[property]
		_, changed := rebuild[property]
		switch {
		case !has[property]:
			plan.Add = append(plan.Add, rule)
		case changed:
			plan.Rebuild = append(plan.Rebuild, rule)
		}
	}
	return plan
}

// apply runs the plan for the organization. It continues after a failed step and returns the
// first error.
func apply(ctx context.Context, orgID string, plan Plan) error {
	var firstErr error
	keep := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	for _, property := range plan.Remove {
		keep(removeIndex(ctx, orgID, property))
	}
	for _, rule := range plan.Rebuild {
		if err := removeIndex(ctx, orgID, rule.PropertyName); err != nil {
			keep(err)
			continue
		}
		keep(backfill(ctx, orgID, rule))
	}
	for _, rule := range plan.Add {
		keep(backfill(ctx, orgID, rule))
	}
	return firstErr
}

// activeRules returns the rules that run in the organization, by property name, with the key shape
// that the resolution worker writes for them: the same defaults, and exact matching when the server
// has tolerant matching switched off.
func activeRules(ctx context.Context, orgID string) (map[string]model.UnificationRule, error) {
	raw, err := rulesOf(ctx, orgID)
	if err != nil {
		return nil, err
	}
	rules := model.ActiveSortedByPriority(raw, constants.AttributeTypePrimitiveExact,
		constants.UnificationMethodDeterministic, constants.DefaultMatchStrength,
		constants.DefaultMismatchStrength)
	if !config.GetCDSRuntime().Config.IdentityResolution.FuzzyMatchingEnabled {
		rules = model.AsExactMatching(rules)
	}
	byProperty := make(map[string]model.UnificationRule, len(rules))
	for _, rule := range rules {
		// The rules are in evaluation order. The first rule of a property is the one that runs.
		if _, ok := byProperty[rule.PropertyName]; !ok {
			byProperty[rule.PropertyName] = rule
		}
	}
	return byProperty, nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
