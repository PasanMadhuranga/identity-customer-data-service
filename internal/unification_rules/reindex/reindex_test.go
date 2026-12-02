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

package reindex

import (
	"context"
	"errors"
	"reflect"
	"sort"
	"strconv"
	"sync"
	"testing"
	"time"

	orgModel "github.com/wso2/identity-customer-data-service/internal/organization/model"
	"github.com/wso2/identity-customer-data-service/internal/organization/scope"
	orgService "github.com/wso2/identity-customer-data-service/internal/organization/service"
	shareModel "github.com/wso2/identity-customer-data-service/internal/sharing/model"
	"github.com/wso2/identity-customer-data-service/internal/system/config"
	"github.com/wso2/identity-customer-data-service/internal/system/constants"
	"github.com/wso2/identity-customer-data-service/internal/system/jobs"
	"github.com/wso2/identity-customer-data-service/internal/system/log"
	"github.com/wso2/identity-customer-data-service/internal/unification_rules/model"
	urService "github.com/wso2/identity-customer-data-service/internal/unification_rules/service"
)

const (
	email = "traits.email"
	phone = "traits.phone"
	name  = "traits.name"

	primaryOrg = "primary"
)

func rule(property, attributeType, method string) model.UnificationRule {
	return model.UnificationRule{
		RuleID:            "rule-" + property,
		PropertyName:      property,
		AttributeType:     attributeType,
		UnificationMethod: method,
		IsActive:          true,
	}
}

func exactEmail() model.UnificationRule {
	return rule(email, constants.AttributeTypeEmail, constants.UnificationMethodDeterministic)
}

func fuzzyEmail() model.UnificationRule {
	return rule(email, constants.AttributeTypeEmail, constants.UnificationMethodFuzzy)
}

func exactPhone() model.UnificationRule {
	return rule(phone, constants.AttributeTypePhone, constants.UnificationMethodDeterministic)
}

func propertiesOf(rules []model.UnificationRule) []string {
	if len(rules) == 0 {
		return nil
	}
	names := make([]string, 0, len(rules))
	for _, r := range rules {
		names = append(names, r.PropertyName)
	}
	return names
}

func TestDiff(t *testing.T) {
	nameRule := rule(name, constants.AttributeTypeName, constants.UnificationMethodDeterministic)
	tests := []struct {
		name                 string
		indexed              []string
		desired              []model.UnificationRule
		rebuild              map[string]bool
		remove, rebuilt, add []string
	}{
		{name: "no change", indexed: []string{email}, desired: []model.UnificationRule{exactEmail()}},
		{name: "rule starts to run", desired: []model.UnificationRule{exactEmail()}, add: []string{email}},
		{name: "rule stops to run", indexed: []string{email, phone}, desired: []model.UnificationRule{exactPhone()},
			remove: []string{email}},
		{name: "rule changed", indexed: []string{email}, desired: []model.UnificationRule{fuzzyEmail()},
			rebuild: map[string]bool{email: true}, rebuilt: []string{email}},
		{name: "changed rule with no keys is added", desired: []model.UnificationRule{exactEmail()},
			rebuild: map[string]bool{email: true}, add: []string{email}},
		{name: "changed rule that stopped to run is removed", indexed: []string{email},
			rebuild: map[string]bool{email: true}, remove: []string{email}},
		{name: "mixed", indexed: []string{email, phone}, desired: []model.UnificationRule{fuzzyEmail(), nameRule},
			rebuild: map[string]bool{email: true}, remove: []string{phone}, rebuilt: []string{email},
			add: []string{name}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			desired := map[string]model.UnificationRule{}
			for _, r := range tt.desired {
				desired[r.PropertyName] = r
			}
			plan := Diff(tt.indexed, desired, tt.rebuild)
			if !reflect.DeepEqual(plan.Remove, tt.remove) {
				t.Errorf("remove: got %v, want %v", plan.Remove, tt.remove)
			}
			if got := propertiesOf(plan.Rebuild); !reflect.DeepEqual(got, tt.rebuilt) {
				t.Errorf("rebuild: got %v, want %v", got, tt.rebuilt)
			}
			if got := propertiesOf(plan.Add); !reflect.DeepEqual(got, tt.add) {
				t.Errorf("add: got %v, want %v", got, tt.add)
			}
		})
	}
}

func TestABatchRebuildsTheUnionOfTheAttributesOfItsJobs(t *testing.T) {
	job := func(action string, scope scope.Scope, res *Resource) jobs.Job {
		payload, err := newPayload(action, scope, res)
		if err != nil {
			t.Fatal(err)
		}
		return jobs.Job{JobID: action, InitiatorOrgID: primaryOrg, PrimaryOrgID: primaryOrg, Payload: payload}
	}
	got := rebuildOf([]jobs.Job{
		job(ActionRebuild, scope.Below, &Resource{AttributeNames: []string{email}}),
		job(ActionReconcile, scope.Self, nil),
		job(ActionRebuild, scope.Below, &Resource{AttributeNames: []string{phone, email}}),
	})
	if want := map[string]bool{email: true, phone: true}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if got := rebuildOf([]jobs.Job{job(ActionReconcile, scope.Below, nil)}); len(got) != 0 {
		t.Fatalf("a reconcile rebuilds nothing: got %v", got)
	}
}

// fakeTree replaces the hooks of the package with an organization tree, rules, blocking keys, and
// the background jobs of the tree in memory.
type fakeTree struct {
	mu       sync.Mutex
	orgs     []orgModel.Organization
	rules    map[string][]model.UnificationRule
	keys     map[string]map[string]bool // org -> attributes with blocking keys
	failFill map[string]bool            // org|attribute whose backfill fails
	calls    []string

	pending    []jobs.Job // recorded, in seq order
	batch      []jobs.Job // the batch that runs, head first
	runs       int
	onSave     func()
	enqueueErr error
	available  bool
}

func newFakeTree(t *testing.T) *fakeTree {
	t.Helper()
	if err := log.Init("ERROR"); err != nil {
		t.Fatalf("failed to set up the logger: %v", err)
	}
	config.OverrideCDSRuntime(config.Config{})
	f := &fakeTree{
		orgs: []orgModel.Organization{
			{OrgID: "primary", PrimaryOrgID: "primary", Status: orgModel.StatusActive},
		},
		rules:     map[string][]model.UnificationRule{},
		keys:      map[string]map[string]bool{},
		failFill:  map[string]bool{},
		available: true,
	}
	savedRunJob, savedAfterDelay, savedAvailable, savedEnqueue, savedWake := runJob, afterDelay,
		jobsAvailable, enqueue, wake
	savedOrgByID, savedOrgsInScopes, savedRulesOf, savedRuleOf, savedKeys, savedBackfill, savedRemove := orgByID,
		orgsInScopes, rulesOf, ruleOf, keyAttributes, backfill, removeIndex
	t.Cleanup(func() {
		runJob, afterDelay, jobsAvailable, enqueue, wake = savedRunJob, savedAfterDelay,
			savedAvailable, savedEnqueue, savedWake
		orgByID, orgsInScopes, rulesOf, ruleOf, keyAttributes, backfill, removeIndex = savedOrgByID, savedOrgsInScopes,
			savedRulesOf, savedRuleOf, savedKeys, savedBackfill, savedRemove
	})

	runJob = func(_ string, work func(context.Context)) bool {
		work(context.Background())
		return true
	}
	afterDelay = func(time.Duration, func()) {}
	jobsAvailable = func(context.Context) bool { return f.available }
	wake = func() {}
	enqueue = func(_ context.Context, jobType, initiatorOrgID, primaryOrgID, payload string) (jobs.Job, error) {
		if f.enqueueErr != nil {
			return jobs.Job{}, f.enqueueErr
		}
		seq := len(f.pending) + len(f.batch) + f.runs + 1
		job := jobs.Job{JobSeq: seq, JobID: "job-" + strconv.Itoa(seq), JobType: jobType,
			InitiatorOrgID: initiatorOrgID, PrimaryOrgID: primaryOrgID, Status: jobs.StatusPending, Payload: payload}
		f.pending = append(f.pending, job)
		return job, nil
	}
	orgByID = func(_ context.Context, id string) (*orgModel.Organization, error) {
		for _, o := range f.orgs {
			if o.OrgID == id {
				found := o
				return &found, nil
			}
		}
		return nil, nil
	}
	orgsInScopes = func(_ context.Context, primaryID string, requests []scope.Request) ([]orgModel.Organization,
		error) {
		return orgService.ResolveScopes(f.orgs, primaryID, requests), nil
	}
	rulesOf = func(_ context.Context, orgID string) ([]model.UnificationRule, error) { return f.rules[orgID], nil }
	ruleOf = func(_ context.Context, ruleID, orgID string) (*model.UnificationRule, error) {
		for _, r := range f.rules[orgID] {
			if r.RuleID == ruleID {
				found := r
				return &found, nil
			}
		}
		return nil, errors.New("not found")
	}
	keyAttributes = func(_ context.Context, orgID string) ([]string, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		return sortedKeys(f.keys[orgID]), nil
	}
	backfill = func(_ context.Context, orgID string, r model.UnificationRule) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.calls = append(f.calls, "index "+orgID+" "+r.PropertyName+" "+r.UnificationMethod)
		// A backfill that fails has written the keys of its first batches.
		if f.keys[orgID] == nil {
			f.keys[orgID] = map[string]bool{}
		}
		f.keys[orgID][r.PropertyName] = true
		if f.failFill[orgID+"|"+r.PropertyName] {
			return errors.New("backfill failed")
		}
		return nil
	}
	removeIndex = func(_ context.Context, orgID, attribute string) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.calls = append(f.calls, "remove "+orgID+" "+attribute)
		delete(f.keys[orgID], attribute)
		return nil
	}
	return f
}

// runJob runs the jobs of the tree as the job runner does, until none is left or a run fails: a
// batch of the jobs that wait, then a batch of those recorded during the run. A failed batch stays,
// and the next call resumes it from its progress.
func (f *fakeTree) runJob(t *testing.T) error {
	t.Helper()
	for len(f.batch) > 0 || len(f.pending) > 0 {
		if len(f.batch) == 0 {
			f.batch, f.pending = f.pending, nil
		}
		f.runs++
		head := f.batch[0]
		head.Batch = f.batch
		save := func(progress string) (*jobs.Job, error) {
			f.batch[0].Progress = progress
			if f.onSave != nil {
				f.onSave()
			}
			stored := f.batch[0]
			stored.Batch = f.batch
			return &stored, nil
		}
		if err := (handler{}).Run(context.Background(), &head, save); err != nil {
			return err
		}
		f.batch = nil
	}
	return nil
}

func (f *fakeTree) reconcile(t *testing.T, c change) {
	t.Helper()
	submit(c)
	if err := f.runJob(t); err != nil {
		t.Fatalf("the job failed: %v", err)
	}
}

func (f *fakeTree) addSubOrg(id string) {
	f.orgs = append(f.orgs, orgModel.Organization{OrgID: id, PrimaryOrgID: "primary", ParentOrgID: "primary",
		Status: orgModel.StatusActive})
}

func (f *fakeTree) setKeys(orgID string, properties ...string) {
	f.keys[orgID] = map[string]bool{}
	for _, p := range properties {
		f.keys[orgID][p] = true
	}
}

func assertCalls(t *testing.T, f *fakeTree, want ...string) {
	t.Helper()
	f.mu.Lock()
	got := f.calls
	f.calls = nil
	f.mu.Unlock()
	sort.Strings(got)
	sort.Strings(want)
	if len(got) == 0 && len(want) == 0 {
		return
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("index work:\n got  %v\n want %v", got, want)
	}
}

func withFuzzy(t *testing.T, enabled bool) {
	t.Helper()
	conf := config.Config{}
	conf.IdentityResolution.FuzzyMatchingEnabled = enabled
	config.OverrideCDSRuntime(conf)
}

func TestReconcileFollowsTheRulesThatRun(t *testing.T) {
	f := newFakeTree(t)
	f.addSubOrg("sub-a")
	f.addSubOrg("sub-b")

	// The rule is shared with both sub organizations.
	f.rules["primary"] = []model.UnificationRule{exactEmail()}
	f.rules["sub-a"] = []model.UnificationRule{exactEmail()}
	f.rules["sub-b"] = []model.UnificationRule{exactEmail()}
	f.reconcile(t, change{OrgID: "primary"})
	assertCalls(t, f, "index sub-a traits.email deterministic", "index sub-b traits.email deterministic")

	// Nothing changed: nothing to do.
	f.reconcile(t, change{OrgID: "sub-a"})
	assertCalls(t, f)

	// The policy of the rule no longer reaches sub-b.
	f.rules["sub-b"] = nil
	f.reconcile(t, change{OrgID: "primary", RuleID: exactEmail().RuleID})
	assertCalls(t, f, "remove sub-a traits.email", "index sub-a traits.email deterministic",
		"remove sub-b traits.email")

	// The rule changes to fuzzy matching. Only a change that names the rule rebuilds its keys.
	withFuzzy(t, true)
	f.rules["primary"] = []model.UnificationRule{fuzzyEmail()}
	f.rules["sub-a"] = []model.UnificationRule{fuzzyEmail()}
	f.reconcile(t, change{OrgID: "primary", RuleID: fuzzyEmail().RuleID})
	assertCalls(t, f, "remove sub-a traits.email", "index sub-a traits.email fuzzy")

	// A deleted rule can no longer be read. Its keys go because it no longer runs.
	f.rules["primary"], f.rules["sub-a"] = nil, nil
	f.reconcile(t, change{OrgID: "primary", RuleID: fuzzyEmail().RuleID, Property: email})
	assertCalls(t, f, "remove sub-a traits.email")
	if len(f.pending)+len(f.batch) > 0 {
		t.Errorf("jobs are left after the run: %+v %+v", f.pending, f.batch)
	}
}

func TestReconcileUsesTheKeyShapeThatTheWorkerWrites(t *testing.T) {
	f := newFakeTree(t)
	f.addSubOrg("sub-a")

	defaults := model.UnificationRule{RuleID: "r", PropertyName: email, IsActive: true}
	conflicted := exactPhone()
	conflicted.State = shareModel.StateConflicted
	inactive := rule(name, constants.AttributeTypeName, constants.UnificationMethodDeterministic)
	inactive.IsActive = false

	// With tolerant matching switched off, a fuzzy rule writes exact keys. The second rule of a
	// property, a CONFLICTED rule, and an inactive rule do not run.
	withFuzzy(t, false)
	f.rules["sub-a"] = []model.UnificationRule{fuzzyEmail(), defaults, conflicted, inactive}
	f.reconcile(t, change{OrgID: "primary"})
	assertCalls(t, f, "index sub-a traits.email deterministic")

	// Defaults apply to a rule with no type or method.
	f.setKeys("sub-a")
	f.rules["sub-a"] = []model.UnificationRule{defaults}
	f.reconcile(t, change{OrgID: "primary"})
	assertCalls(t, f, "index sub-a traits.email deterministic")
}

func TestAnOrganizationThatStopsBeingActiveLosesItsKeys(t *testing.T) {
	f := newFakeTree(t)
	f.addSubOrg("sub-a")
	f.rules["sub-a"] = []model.UnificationRule{exactEmail()}
	f.reconcile(t, change{OrgID: "primary"})
	assertCalls(t, f, "index sub-a traits.email deterministic")

	f.orgs[1].Status = "INACTIVE"
	f.reconcile(t, change{OrgID: "primary"})
	assertCalls(t, f, "remove sub-a traits.email")

	// An inactive organization with no keys has nothing to do.
	f.reconcile(t, change{OrgID: "primary"})
	assertCalls(t, f)
}

func TestAFailedRunResumesAtTheOrganizationThatFailed(t *testing.T) {
	f := newFakeTree(t)
	for _, id := range []string{"sub-c", "sub-a", "sub-b"} {
		f.addSubOrg(id)
		f.rules[id] = []model.UnificationRule{exactEmail()}
		f.setKeys(id, email)
	}
	f.rules["primary"] = []model.UnificationRule{exactEmail()}
	f.failFill["sub-b|"+email] = true

	// The rule changed, so its keys are rebuilt in the order of the organization IDs. The run stops
	// at sub-b.
	submit(change{OrgID: "primary", RuleID: exactEmail().RuleID})
	if err := f.runJob(t); err == nil {
		t.Fatal("the run did not fail")
	}
	assertCalls(t, f, "remove sub-a traits.email", "index sub-a traits.email deterministic",
		"remove sub-b traits.email", "index sub-b traits.email deterministic")
	if len(f.batch) == 0 || f.batch[0].Progress != `{"org_id":"sub-b","state":{"redo":["traits.email"]}}` {
		t.Fatalf("the batch after the failure: %+v", f.batch)
	}

	// The retry starts at sub-b, and sub-a is not rebuilt again.
	delete(f.failFill, "sub-b|"+email)
	if err := f.runJob(t); err != nil {
		t.Fatalf("the retry failed: %v", err)
	}
	assertCalls(t, f, "remove sub-b traits.email", "index sub-b traits.email deterministic",
		"remove sub-c traits.email", "index sub-c traits.email deterministic")
}

func TestABackfillThatStopsIsDoneAgain(t *testing.T) {
	f := newFakeTree(t)
	f.addSubOrg("sub-a")
	f.addSubOrg("sub-b")
	f.rules["sub-a"] = []model.UnificationRule{exactEmail()}
	f.rules["sub-b"] = []model.UnificationRule{exactEmail()}
	f.failFill["sub-b|"+email] = true

	// The rule starts to run. The backfill of sub-b fails after it wrote some keys.
	submit(change{OrgID: "primary"})
	if err := f.runJob(t); err == nil {
		t.Fatal("the run did not fail")
	}
	assertCalls(t, f, "index sub-a traits.email deterministic", "index sub-b traits.email deterministic")

	// The keys of sub-b look like a complete index, but the retry indexes sub-b again.
	delete(f.failFill, "sub-b|"+email)
	if err := f.runJob(t); err != nil {
		t.Fatalf("the retry failed: %v", err)
	}
	assertCalls(t, f, "remove sub-b traits.email", "index sub-b traits.email deterministic")
}

func TestAStatusChangeReconcilesOnlyItsSubOrganization(t *testing.T) {
	f := newFakeTree(t)
	f.addSubOrg("sub-a")
	f.addSubOrg("sub-b")
	f.rules["sub-a"] = []model.UnificationRule{exactEmail()}
	f.rules["sub-b"] = []model.UnificationRule{exactEmail()}
	f.reconcile(t, change{OrgID: "primary"})
	assertCalls(t, f, "index sub-a traits.email deterministic", "index sub-b traits.email deterministic")

	// Both sub organizations stop being active, but only sub-b reports it, so only sub-b is checked.
	f.orgs[1].Status, f.orgs[2].Status = orgModel.StatusDisabled, orgModel.StatusDisabled
	f.reconcile(t, change{OrgID: "sub-b", Scope: scope.Self})
	assertCalls(t, f, "remove sub-b traits.email")

	// sub-b is active again: its existing profiles are indexed.
	f.orgs[2].Status = orgModel.StatusActive
	f.reconcile(t, change{OrgID: "sub-b", Scope: scope.Self})
	assertCalls(t, f, "index sub-b traits.email deterministic")
}

func TestEachServiceChangeAsksForTheRightWork(t *testing.T) {
	f := newFakeTree(t)
	f.addSubOrg("sub-a")
	f.rules["primary"] = []model.UnificationRule{exactEmail(), exactPhone()}
	recorded := func() (string, string) {
		t.Helper()
		if len(f.pending) != 1 {
			t.Fatalf("recorded jobs: %+v", f.pending)
		}
		job := f.pending[0]
		f.pending = nil
		if job.PrimaryOrgID != f.orgs[0].OrgID {
			t.Errorf("the job is for the tree of %s", job.PrimaryOrgID)
		}
		return job.InitiatorOrgID, job.Payload
	}

	onSubOrgStatusChange("sub-a")
	if initiator, got := recorded(); initiator != "sub-a" ||
		got != `{"action":"reconcile_blocking_keys","scope":{"self":true}}` {
		t.Errorf("status change: got %s %+v", initiator, got)
	}
	for name, report := range map[string]func(){
		"access": func() { onOrgAccessChange("primary") },
		"schema": func() { onSchemaChange("primary") },
		"policy of an attribute": func() {
			onPolicyChange("primary", "SCHEMA_ATTRIBUTE", "attr-1")
		},
	} {
		report()
		if initiator, got := recorded(); initiator != primaryOrg ||
			got != `{"action":"reconcile_blocking_keys","scope":{"child_orgs":{"mode":"all"}}}` {
			t.Errorf("%s: got %s %+v, want the whole tree", name, initiator, got)
		}
	}
	onPolicyChange("primary", model.SharingResourceType, exactPhone().RuleID)
	if _, got := recorded(); got != `{"action":"rebuild_blocking_keys","scope":{"child_orgs":{"mode":"all"}},`+
		`"resource":{"attribute_names":["traits.phone"]}}` {
		t.Errorf("policy of a rule: got %+v, want the organizations below and a rebuild of %s", got, phone)
	}

	// A change of a rule reaches its own organization, and the organizations below it when the
	// rule is shared.
	const (
		self    = `"scope":{"self":true}`
		subtree = `"scope":{"self":true,"child_orgs":{"mode":"all"}}`
		rebuild = `,"resource":{"attribute_names":["traits.phone"]}`
	)
	for name, tc := range map[string]struct {
		change urService.RuleChange
		want   string
	}{
		"a rule is added": {urService.RuleChange{RuleID: "r", PropertyName: phone},
			`{"action":"reconcile_blocking_keys",` + self + `}`},
		"a rule changes, and keeps its shape": {urService.RuleChange{RuleID: "r", PropertyName: phone},
			`{"action":"reconcile_blocking_keys",` + self + `}`},
		"the shape of a rule changes": {urService.RuleChange{RuleID: "r", PropertyName: phone,
			KeyShapeChanged: true}, `{"action":"rebuild_blocking_keys",` + self + rebuild + `}`},
		"a rule is deleted": {urService.RuleChange{RuleID: "r", PropertyName: phone, Deleted: true},
			`{"action":"rebuild_blocking_keys",` + self + rebuild + `}`},
		"a shared rule changes": {urService.RuleChange{RuleID: "r", PropertyName: phone, Shared: true},
			`{"action":"reconcile_blocking_keys",` + subtree + `}`},
		"the shape of a shared rule changes": {urService.RuleChange{RuleID: "r", PropertyName: phone,
			KeyShapeChanged: true, Shared: true}, `{"action":"rebuild_blocking_keys",` + subtree + rebuild + `}`},
		"a shared rule is deleted": {urService.RuleChange{RuleID: "r", PropertyName: phone, Deleted: true,
			Shared: true}, `{"action":"rebuild_blocking_keys",` + subtree + rebuild + `}`},
	} {
		tc.change.OrgID = primaryOrg
		onRuleChange(tc.change)
		if initiator, got := recorded(); initiator != primaryOrg || got != tc.want {
			t.Errorf("%s: got %s %s, want %s", name, initiator, got, tc.want)
		}
	}
}

func TestARuleChangeReconcilesTheIndexOfItsOwnOrganization(t *testing.T) {
	f := newFakeTree(t)
	f.addSubOrg("sub-a")
	f.rules["sub-a"] = []model.UnificationRule{exactEmail()}
	f.setKeys("sub-a", email)
	ruleChange := func(c urService.RuleChange) {
		t.Helper()
		c.OrgID, c.RuleID, c.PropertyName = primaryOrg, exactEmail().RuleID, email
		onRuleChange(c)
		if err := f.runJob(t); err != nil {
			t.Fatalf("the job failed: %v", err)
		}
	}

	// A rule that is added, or switched on, indexes the existing profiles of the organization.
	f.rules[primaryOrg] = []model.UnificationRule{exactEmail()}
	ruleChange(urService.RuleChange{})
	assertCalls(t, f, "index primary traits.email deterministic")

	// A rule that keeps its shape changes nothing more. A rule that is not shared leaves the
	// sub organizations alone.
	ruleChange(urService.RuleChange{})
	assertCalls(t, f)

	// A change of the method indexes the rule again.
	withFuzzy(t, true)
	f.rules[primaryOrg] = []model.UnificationRule{fuzzyEmail()}
	ruleChange(urService.RuleChange{KeyShapeChanged: true})
	assertCalls(t, f, "remove primary traits.email", "index primary traits.email fuzzy")

	// A shared rule also reconciles the sub organizations it reaches.
	f.rules["sub-a"] = []model.UnificationRule{fuzzyEmail()}
	ruleChange(urService.RuleChange{KeyShapeChanged: true, Shared: true})
	assertCalls(t, f, "remove primary traits.email", "index primary traits.email fuzzy",
		"remove sub-a traits.email", "index sub-a traits.email fuzzy")

	// A rule that is switched off, or deleted, loses its index.
	f.rules[primaryOrg], f.rules["sub-a"] = nil, nil
	ruleChange(urService.RuleChange{Deleted: true, Shared: true})
	assertCalls(t, f, "remove primary traits.email", "remove sub-a traits.email")
}

func TestARuleChangeOfAnOrganizationWithoutSubOrganizationsIsItsOwnTree(t *testing.T) {
	f := newFakeTree(t)
	const solo = "solo"
	f.rules[solo] = []model.UnificationRule{exactEmail()}

	onRuleChange(urService.RuleChange{OrgID: solo, RuleID: exactEmail().RuleID, PropertyName: email})
	if len(f.pending) != 1 || f.pending[0].PrimaryOrgID != solo || f.pending[0].InitiatorOrgID != solo {
		t.Fatalf("the jobs after the change: %+v", f.pending)
	}
	if err := f.runJob(t); err != nil {
		t.Fatalf("the job failed: %v", err)
	}
	assertCalls(t, f, "index solo traits.email deterministic")

	// Another change of an organization that is not stored records nothing.
	onSchemaChange("unknown")
	onSubOrgStatusChange("unknown")
	if len(f.pending) != 0 {
		t.Fatalf("jobs for an organization that is not stored: %+v", f.pending)
	}
}

func TestWithoutTheJobTableARuleChangeIsReconciledInTheBackground(t *testing.T) {
	f := newFakeTree(t)
	f.addSubOrg("sub-a")
	f.rules[primaryOrg] = []model.UnificationRule{exactEmail()}
	f.rules["sub-a"] = []model.UnificationRule{exactEmail()}
	f.available = false

	onRuleChange(urService.RuleChange{OrgID: primaryOrg, RuleID: exactEmail().RuleID, PropertyName: email,
		Shared: true})
	if len(f.pending) != 0 {
		t.Fatalf("a job is recorded without the table: %+v", f.pending)
	}
	assertCalls(t, f, "index primary traits.email deterministic", "index sub-a traits.email deterministic")

	// Other changes need the table, as before.
	onSchemaChange(primaryOrg)
	assertCalls(t, f)
}

func TestARequestRecordsTheJobBeforeItReturns(t *testing.T) {
	f := newFakeTree(t)
	f.addSubOrg("sub-a")
	runJob = func(string, func(context.Context)) bool { return false }
	submit(change{OrgID: "sub-a"})
	if len(f.pending) != 1 || f.pending[0].PrimaryOrgID != "primary" || f.pending[0].InitiatorOrgID != "sub-a" {
		t.Fatalf("the jobs after the request: %+v", f.pending)
	}
}

func TestChangesThatWaitRunAsOneBatch(t *testing.T) {
	f := newFakeTree(t)
	f.addSubOrg("sub-a")
	f.addSubOrg("sub-b")
	f.rules["primary"] = []model.UnificationRule{exactEmail(), exactPhone()}
	f.rules["sub-a"] = []model.UnificationRule{exactEmail(), exactPhone()}
	f.rules["sub-b"] = []model.UnificationRule{exactEmail(), exactPhone()}
	f.setKeys("sub-a", email, phone)
	f.setKeys("sub-b", email, phone)

	submit(change{OrgID: "primary", RuleID: exactEmail().RuleID})
	submit(change{OrgID: "sub-a", Scope: scope.Self})
	submit(change{OrgID: "primary", RuleID: exactEmail().RuleID})
	submit(change{OrgID: "primary", RuleID: exactPhone().RuleID})
	if err := f.runJob(t); err != nil {
		t.Fatalf("the run failed: %v", err)
	}
	if f.runs != 1 {
		t.Errorf("runs: got %d, want 1", f.runs)
	}
	assertCalls(t, f,
		"remove sub-a traits.email", "index sub-a traits.email deterministic",
		"remove sub-a traits.phone", "index sub-a traits.phone deterministic",
		"remove sub-b traits.email", "index sub-b traits.email deterministic",
		"remove sub-b traits.phone", "index sub-b traits.phone deterministic")
}

func TestARuleChangeDuringARunRebuildsInEveryOrganization(t *testing.T) {
	f := newFakeTree(t)
	for _, id := range []string{"sub-a", "sub-b"} {
		f.addSubOrg(id)
		f.rules[id] = []model.UnificationRule{exactEmail(), exactPhone()}
		f.setKeys(id, email, phone)
	}
	f.rules["primary"] = []model.UnificationRule{exactEmail(), exactPhone()}

	// The phone rule changes while the run of an email change is past sub-a.
	f.onSave = func() {
		f.onSave = nil
		submit(change{OrgID: "primary", RuleID: exactPhone().RuleID})
	}
	f.reconcile(t, change{OrgID: "primary", RuleID: exactEmail().RuleID})

	// The first run rebuilds email in both. The change during the run waits for the next batch,
	// which rebuilds phone in both, and not email.
	assertCalls(t, f,
		"remove sub-a traits.email", "index sub-a traits.email deterministic",
		"remove sub-b traits.email", "index sub-b traits.email deterministic",
		"remove sub-a traits.phone", "index sub-a traits.phone deterministic",
		"remove sub-b traits.phone", "index sub-b traits.phone deterministic")
	if f.runs != 2 {
		t.Errorf("runs: got %d, want 2", f.runs)
	}
}

func TestARequestIsRecordedOnlyWhenTheJobTableExists(t *testing.T) {
	f := newFakeTree(t)
	f.addSubOrg("sub-a")
	f.available = false
	submit(change{OrgID: "sub-a"})
	if len(f.pending) != 0 {
		t.Fatalf("a job is recorded without the table: %+v", f.pending)
	}
}

func TestARequestThatCannotBeRecordedIsTriedAgainABoundedNumberOfTimes(t *testing.T) {
	f := newFakeTree(t)
	f.addSubOrg("sub-a")
	f.enqueueErr = errors.New("database is down")
	var delays []time.Duration
	afterDelay = func(d time.Duration, fn func()) {
		delays = append(delays, d)
		fn()
	}
	submit(change{OrgID: "sub-a"})
	want := []time.Duration{retryDelay, 2 * retryDelay, 4 * retryDelay}
	if !reflect.DeepEqual(delays, want) {
		t.Fatalf("retry delays: got %v, want %v", delays, want)
	}

	// The next attempt that succeeds records the job for the tree.
	attempts := 0
	afterDelay = func(_ time.Duration, fn func()) {
		attempts++
		f.enqueueErr = nil
		fn()
	}
	submit(change{OrgID: "sub-a"})
	if attempts != 1 || len(f.pending) != 1 || f.pending[0].PrimaryOrgID != "primary" {
		t.Fatalf("after %d retries, the jobs are %+v", attempts, f.pending)
	}
}
