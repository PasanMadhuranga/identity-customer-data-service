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

// Package reindex keeps the blocking index of each organization in line with the unification rules
// that run in it: the rules of a primary organization, and the shared rules that reach a sub
// organization.
//
// A change of a rule changes the index of its own organization. A shared rule also runs in each sub
// organization that it reaches, and the blocking index is per organization. What runs in a sub
// organization depends on the sharing policies of rules and schema attributes, the organization
// access, the schema of the primary organization, and the status of the sub organization, so many
// changes can change it. The service of each reports its changes
// through a hook that Start registers, and each change records a background job (package jobs) for
// the tree, with the changed organization as its initiator. The jobs of a tree run in order: one
// run takes the jobs that wait, and a change reported during the run waits for the next. The scope
// of a job is the organizations that its change reaches: a change of a rule reaches its own
// organization, and the organizations below it when the rule is shared; a change of the status of a
// sub organization reaches only that sub organization; every other change reaches the
// organizations below the changed one.
//
// A database without the job table records no job. A change of a rule then reconciles its own
// organization at once, in the background of the node, as before the jobs.
//
// The reconcile walks the organizations in the order of their IDs, and stores the next one as
// its progress, so a run that stops resumes there. In each organization it compares the
// attributes that have blocking keys with the rules that run now:
//   - the keys of an attribute that no rule runs on are removed;
//   - a rule that runs and has no keys is indexed;
//   - a rule whose keys can have changed shape is indexed again. Only a change to the rule itself
//     can change the shape, so these changes name the attribute of the rule in the payload of their
//     job.
//
// Each step gives the same result when it runs again, so an organization that a stop cuts off is
// simply done again.
package reindex

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	irStore "github.com/wso2/identity-customer-data-service/internal/identity_resolution/store"
	"github.com/wso2/identity-customer-data-service/internal/identity_resolution/worker"
	orgModel "github.com/wso2/identity-customer-data-service/internal/organization/model"
	"github.com/wso2/identity-customer-data-service/internal/organization/scope"
	orgService "github.com/wso2/identity-customer-data-service/internal/organization/service"
	schemaService "github.com/wso2/identity-customer-data-service/internal/profile_schema/service"
	sharingService "github.com/wso2/identity-customer-data-service/internal/sharing/service"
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

// The actions of a reconcile job.
const (
	// ActionReconcile matches the blocking index of each organization of the scope to the rules that
	// run in it.
	ActionReconcile = "reconcile_blocking_keys"
	// ActionRebuild reconciles, and indexes again the attributes of its resource, whose keys can have
	// changed shape.
	ActionRebuild = "rebuild_blocking_keys"
)

const (
	requestJobName  = "index reconcile request"
	inMemoryJobName = "unification rule index reconcile"
)

// requestTimeout bounds the record of the job in the request of a change.
const requestTimeout = 10 * time.Second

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
	enqueue       = jobs.Enqueue
	wake          = jobs.Wake
	orgByID       = orgService.GetOrganizationByID
	orgsInScopes  = orgService.OrgsInScopes
	rulesOf       = urService.GetUnificationRuleService().GetUnificationRules
	ruleOf        = urService.GetUnificationRuleService().GetUnificationRule
	keyAttributes = irStore.GetBlockingKeyAttributes
	backfill      = worker.BackfillAttribute
	removeIndex   = worker.DeleteAttributeIndex
)

// change is a change that can change the rules that run in the organizations of a tree.
type change struct {
	// OrgID names the primary organization or any organization of its tree.
	OrgID string
	// RuleID names a unification rule of OrgID whose keys must be rebuilt where it runs. Its
	// attribute is read from OrgID when Property is empty.
	RuleID string
	// Property names the attribute of the rule, when the rule can no longer be read.
	Property string
	// Scope is the organizations that the change reaches, relative to OrgID.
	Scope scope.Scope
	// OwnRules says that OrgID changed its own rules. Only a primary organization writes rules, so
	// an OrgID that is not stored, as for an organization without sub organizations, is its own
	// tree. Without the job table, such a change is reconciled in the background of the node.
	OwnRules bool
}

// Start registers the job type, and the hooks of the services whose changes can change the rules
// that run in an organization. A change of a rule changes the index of its own organization, so
// its hook is always registered. The other hooks are registered only when organization management
// is enabled, because otherwise no rule runs in a sub organization. The server calls it before it
// starts the job runner.
func Start() {
	jobs.Register(JobType, handler{})
	urService.RegisterRuleChangeFunc(onRuleChange)
	if !config.OrganizationManagementEnabled() {
		return
	}
	orgService.RegisterSubOrgStatusChangeFunc(onSubOrgStatusChange)
	sharingService.RegisterOrgAccessChangeFunc(onOrgAccessChange)
	sharingService.RegisterPolicyChangeFunc(onPolicyChange)
	schemaService.RegisterSchemaChangeFunc(onSchemaChange)
}

// A status change of a sub organization changes only what runs in it.
func onSubOrgStatusChange(orgID string) {
	submit(change{OrgID: orgID, Scope: scope.Self})
}

func onOrgAccessChange(primaryOrgID string) {
	submit(change{OrgID: primaryOrgID, Scope: scope.Below})
}

// A policy of a rule changes where the rule runs, so its keys are rebuilt where it still runs. A
// policy of a schema attribute changes where rules on the attribute can run.
func onPolicyChange(ownerOrgID, resourceType, resourceID string) {
	if resourceType == model.SharingResourceType {
		submit(change{OrgID: ownerOrgID, RuleID: resourceID, Scope: scope.Below})
		return
	}
	submit(change{OrgID: ownerOrgID, Scope: scope.Below})
}

func onSchemaChange(orgID string) {
	submit(change{OrgID: orgID, Scope: scope.Below})
}

// A change of a rule reconciles its own organization, and the organizations below it when the rule
// is shared. A rule whose key shape changed, or that was deleted, is rebuilt where it runs: a rule
// that is deleted and created again before the job runs can have another shape.
func onRuleChange(c urService.RuleChange) {
	reach := scope.Self
	if c.Shared {
		reach = scope.Subtree
	}
	property := ""
	if c.KeyShapeChanged || c.Deleted {
		property = c.PropertyName
	}
	submit(change{OrgID: c.OrgID, Property: property, Scope: reach, OwnRules: true})
}

// Stop removes the hooks that Start registered.
func Stop() {
	urService.RegisterRuleChangeFunc(nil)
	orgService.RegisterSubOrgStatusChangeFunc(nil)
	sharingService.RegisterOrgAccessChangeFunc(nil)
	sharingService.RegisterPolicyChangeFunc(nil)
	schemaService.RegisterSchemaChangeFunc(nil)
}

// submit records the reconcile of the tree of the changed organization. The service calls it after
// its write is stored, and it returns after the job is recorded, so a server that stops after the
// request lost no change. It runs outside the transaction of the change. When the job cannot be
// recorded, it is tried again in the background.
func submit(c change) {
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()
	if err := record(ctx, c); err != nil {
		retryLater(c, 0, err)
	}
}

// retryLater tries again to record the job after a delay that doubles with each attempt, a limited
// number of times.
func retryLater(c change, attempt int, err error) {
	if attempt >= maxRetries {
		log.GetLogger().Error(fmt.Sprintf("Reindexer: failed to record the reconcile of the tree of organization "+
			"'%s'. The tree is not reconciled until its next change.", c.OrgID), log.Error(err))
		return
	}
	log.GetLogger().Warn(fmt.Sprintf("Reindexer: failed to record the reconcile of the tree of organization "+
		"'%s'. Trying again later.", c.OrgID), log.Error(err))
	afterDelay(retryDelay*time.Duration(1<<attempt), func() {
		runJob(requestJobName, func(ctx context.Context) {
			if err := record(ctx, c); err != nil && ctx.Err() == nil {
				retryLater(c, attempt+1, err)
			}
		})
	})
}

func record(ctx context.Context, c change) error {
	available := jobsAvailable(ctx)
	if !available && !c.OwnRules {
		return nil
	}
	org, err := orgByID(ctx, c.OrgID)
	if err != nil {
		return err
	}
	primaryOrgID := c.OrgID
	switch {
	case org != nil:
		primaryOrgID = org.PrimaryOrgID
	case !c.OwnRules:
		return nil
	}
	property := c.Property
	if property == "" && c.RuleID != "" {
		// A rule that cannot be read is gone, and the reconcile removes its keys without being told.
		if rule, err := ruleOf(ctx, c.RuleID, c.OrgID); err == nil && rule != nil {
			property = rule.PropertyName
		}
	}
	reach := c.Scope
	if reach.IsEmpty() {
		// A change without a scope reaches the organizations below the changed one.
		reach = scope.Below
	}
	action := ActionReconcile
	var res *Resource
	if property != "" {
		action, res = ActionRebuild, &Resource{AttributeNames: []string{property}}
	}
	payload, err := newPayload(action, reach, res)
	if err != nil {
		return err
	}
	if !available {
		reconcileInMemory(jobs.Job{JobID: "in-memory-" + c.OrgID, JobType: JobType, PrimaryOrgID: primaryOrgID,
			InitiatorOrgID: c.OrgID, Payload: payload})
		return nil
	}
	if _, err := enqueue(ctx, JobType, c.OrgID, primaryOrgID, payload); err != nil {
		return err
	}
	wake()
	return nil
}

// inMemory runs the reconciles of a database without the job table one at a time, so that two of
// them never write the same index at once.
var inMemory sync.Mutex

// reconcileInMemory runs the job in the background of this node, with its progress kept in memory,
// for a database without the job table. A stop of the node loses it, as it did before the jobs.
func reconcileInMemory(job jobs.Job) {
	runJob(inMemoryJobName, func(ctx context.Context) {
		inMemory.Lock()
		defer inMemory.Unlock()
		save := func(progress string) (*jobs.Job, error) {
			job.Progress = progress
			stored := job
			return &stored, nil
		}
		if err := (handler{}).Run(ctx, &job, save); err != nil && ctx.Err() == nil {
			log.GetLogger().Warn(fmt.Sprintf("Reindexer: failed to reconcile the index of organization '%s'. It "+
				"is reconciled at its next change.", job.InitiatorOrgID), log.Error(err))
		}
	})
}

// newPayload writes a payload, and leaves out a nil resource.
func newPayload(action string, reach scope.Scope, res *Resource) (string, error) {
	if res == nil {
		return jobs.NewPayload(action, reach, nil)
	}
	return jobs.NewPayload(action, reach, res)
}

// Resource is the resource of a rebuild: the attributes whose keys can have changed shape.
type Resource struct {
	AttributeNames []string `json:"attribute_names"`
}

// OrgState is the state of a run in the sub organization that it is in: the attributes that it
// started to index there. A backfill that stops leaves some keys of its attribute, which look like a
// complete index, so a run that resumes at the sub organization indexes these attributes again.
type OrgState struct {
	Redo []string `json:"redo,omitempty"`
}

// rebuildOf returns the attributes that the jobs of a batch rebuild.
func rebuildOf(batch []jobs.Job) map[string]bool {
	rebuild := map[string]bool{}
	for _, job := range batch {
		payload, err := jobs.PayloadOf(job)
		if err == nil {
			var res Resource
			err = payload.ResourceAs(&res)
			for _, name := range res.AttributeNames {
				rebuild[name] = true
			}
		}
		if err != nil {
			log.GetLogger().Warn(fmt.Sprintf("Reindexer: could not read the payload of job %s. It reconciles the "+
				"initiator and the organizations below it, and rebuilds no attribute.", job.JobID), log.Error(err))
		}
	}
	return rebuild
}

type handler struct{}

// Refresh keeps nothing in memory: the reconcile changes nothing that reads see.
func (handler) Refresh(context.Context, []jobs.Job) {}

// Ordered reports true: the jobs of a tree run one batch at a time, so one run writes the index of a
// sub organization.
func (handler) Ordered() bool { return true }

// Run reconciles the sub organizations of the tree, or only those that the jobs of the batch name,
// from the progress of the job. It stops at the first sub organization that fails, so the retry of
// the job starts there.
func (handler) Run(ctx context.Context, job *jobs.Job, save jobs.SaveFunc) error {
	batch := job.Batch
	if len(batch) == 0 {
		batch = []jobs.Job{*job}
	}
	rebuild := rebuildOf(batch)
	orgs, err := orgsToCheck(ctx, job.PrimaryOrgID, batch)
	if err != nil {
		return err
	}
	ids := make([]string, 0, len(orgs))
	for id := range orgs {
		ids = append(ids, id)
	}
	return jobs.WalkOrgs(ctx, job, ids, save,
		func(ctx context.Context, orgID string, state OrgState, saveState func(OrgState) error) error {
			org := orgs[orgID]
			plan, err := planOrg(ctx, org, withRedo(rebuild, state.Redo))
			if err != nil {
				return fmt.Errorf("plan the blocking index of organization %s: %w", orgID, err)
			}
			if indexing := plan.indexed(); len(indexing) > 0 {
				if err := saveState(OrgState{Redo: indexing}); err != nil {
					return err
				}
			}
			if !plan.IsEmpty() {
				log.GetLogger().Info(fmt.Sprintf("Reindexer: organization '%s' — %d attributes to remove, %d "+
					"to rebuild, %d to add", orgID, len(plan.Remove), len(plan.Rebuild), len(plan.Add)))
			}
			if err := apply(ctx, orgID, plan); err != nil {
				return fmt.Errorf("reconcile the blocking index of organization %s: %w", orgID, err)
			}
			return nil
		})
}

// withRedo adds the attributes to index again to those of the batch.
func withRedo(rebuild map[string]bool, redo []string) map[string]bool {
	if len(redo) == 0 {
		return rebuild
	}
	merged := make(map[string]bool, len(rebuild)+len(redo))
	for property := range rebuild {
		merged[property] = true
	}
	for _, property := range redo {
		merged[property] = true
	}
	return merged
}

// orgsToCheck returns the organizations that the jobs of the batch change, by ID: the union of
// their scopes.
func orgsToCheck(ctx context.Context, primaryID string, batch []jobs.Job) (map[string]orgModel.Organization,
	error) {
	requests, err := jobs.ScopeRequests(batch)
	if err != nil {
		return nil, err
	}
	list, err := orgsInScopes(ctx, primaryID, requests)
	if err != nil {
		return nil, fmt.Errorf("read the organizations of the jobs of %s: %w", primaryID, err)
	}
	orgs := make(map[string]orgModel.Organization, len(list))
	for _, org := range list {
		orgs[org.OrgID] = org
	}
	return orgs, nil
}

// planOrg returns the index work that matches the blocking index of the organization to the rules
// that run in it.
func planOrg(ctx context.Context, org orgModel.Organization, rebuild map[string]bool) (Plan, error) {
	indexed, err := keyAttributes(ctx, org.OrgID)
	if err != nil {
		return Plan{}, err
	}
	desired := map[string]model.UnificationRule{}
	if org.IsActive() {
		if desired, err = activeRules(ctx, org.OrgID); err != nil {
			return Plan{}, err
		}
	}
	return Diff(indexed, desired, rebuild), nil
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

// indexed returns the attributes that the plan indexes.
func (p Plan) indexed() []string {
	return append(propertyNames(p.Rebuild), propertyNames(p.Add)...)
}

func propertyNames(rules []model.UnificationRule) []string {
	names := make([]string, 0, len(rules))
	for _, rule := range rules {
		names = append(names, rule.PropertyName)
	}
	return names
}

// IsEmpty reports whether the plan has no work.
func (p Plan) IsEmpty() bool {
	return len(p.Remove) == 0 && len(p.Rebuild) == 0 && len(p.Add) == 0
}

// Diff returns the index work that changes the index, which has keys for the indexed attributes,
// into the index of the rules that run. The rules carry the key shape that the resolution worker
// writes. A rule of an attribute in rebuild is indexed again.
func Diff(indexed []string, desired map[string]model.UnificationRule, rebuild map[string]bool) Plan {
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
		changed := rebuild[property]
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
