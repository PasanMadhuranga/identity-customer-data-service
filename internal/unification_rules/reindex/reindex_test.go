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
	"sync"
	"testing"
	"time"

	orgModel "github.com/wso2/identity-customer-data-service/internal/organization/model"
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
		rebuild              map[string]int
		remove, rebuilt, add []string
	}{
		{name: "no change", indexed: []string{email}, desired: []model.UnificationRule{exactEmail()}},
		{name: "rule starts to run", desired: []model.UnificationRule{exactEmail()}, add: []string{email}},
		{name: "rule stops to run", indexed: []string{email, phone}, desired: []model.UnificationRule{exactPhone()},
			remove: []string{email}},
		{name: "rule changed", indexed: []string{email}, desired: []model.UnificationRule{fuzzyEmail()},
			rebuild: map[string]int{email: 1}, rebuilt: []string{email}},
		{name: "changed rule with no keys is added", desired: []model.UnificationRule{exactEmail()},
			rebuild: map[string]int{email: 1}, add: []string{email}},
		{name: "changed rule that stopped to run is removed", indexed: []string{email},
			rebuild: map[string]int{email: 1}, remove: []string{email}},
		{name: "mixed", indexed: []string{email, phone}, desired: []model.UnificationRule{fuzzyEmail(), nameRule},
			rebuild: map[string]int{email: 2}, remove: []string{phone}, rebuilt: []string{email}, add: []string{name}},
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

func TestThePayloadKeepsWhatIsAskedUntilARunCoversIt(t *testing.T) {
	tree := change{OrgID: "primary"}
	first := jobs.Job{Payload: mergePayload(nil, tree, email), Generation: 1}
	if got := payloadOf(first); got.Tree != 1 || !reflect.DeepEqual(got.Rebuild, map[string]int{email: 1}) {
		t.Fatalf("first request: got %+v", got)
	}
	// A status change of a sub organization merges in and keeps what is asked.
	second := jobs.Job{Payload: mergePayload(&first, change{OrgID: "sub-a", SubOrgOnly: true}, ""),
		Generation: 2}
	// A rule change during a run that started at generation 2.
	third := jobs.Job{Payload: mergePayload(&second, tree, phone), Generation: 3}
	want := Payload{Tree: 3, Orgs: map[string]int{"sub-a": 2}, Rebuild: map[string]int{email: 1, phone: 3}}
	if got := payloadOf(third); !reflect.DeepEqual(got, want) {
		t.Fatalf("merged requests: got %+v, want %+v", got, want)
	}
	// The run that started at generation 2 did sub-a and email, but not the later change of the whole tree.
	want = Payload{Tree: 3, Rebuild: map[string]int{phone: 3}}
	if got := payloadOf(jobs.Job{Payload: dropDone(third, 2)}); !reflect.DeepEqual(got, want) {
		t.Fatalf("after the run: got %+v, want %+v", got, want)
	}
}

// fakeTree replaces the hooks of the package with an organization tree, rules, blocking keys, and
// one background job in memory.
type fakeTree struct {
	mu       sync.Mutex
	orgs     []orgModel.Organization
	rules    map[string][]model.UnificationRule
	keys     map[string]map[string]bool // org -> attributes with blocking keys
	failFill map[string]bool            // org|attribute whose backfill fails
	calls    []string

	job        *jobs.Job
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
	savedRunJob, savedAfterDelay, savedAvailable, savedEnqueue, savedWake, savedUpdate := runJob, afterDelay,
		jobsAvailable, enqueue, wake, updatePayload
	savedOrgByID, savedTreeOrgs, savedRulesOf, savedRuleOf, savedKeys, savedBackfill, savedRemove := orgByID,
		treeOrgs, rulesOf, ruleOf, keyAttributes, backfill, removeIndex
	t.Cleanup(func() {
		runJob, afterDelay, jobsAvailable, enqueue, wake, updatePayload = savedRunJob, savedAfterDelay,
			savedAvailable, savedEnqueue, savedWake, savedUpdate
		orgByID, treeOrgs, rulesOf, ruleOf, keyAttributes, backfill, removeIndex = savedOrgByID, savedTreeOrgs,
			savedRulesOf, savedRuleOf, savedKeys, savedBackfill, savedRemove
	})

	runJob = func(_ string, work func(context.Context)) bool {
		work(context.Background())
		return true
	}
	afterDelay = func(time.Duration, func()) {}
	jobsAvailable = func(context.Context) bool { return f.available }
	wake = func() {}
	enqueue = func(_ context.Context, jobType, jobKey, orgID, primaryOrgID string,
		payloadOf func(*jobs.Job) string) (jobs.Job, error) {
		if f.enqueueErr != nil {
			return jobs.Job{}, f.enqueueErr
		}
		if f.job == nil {
			f.job = &jobs.Job{JobID: "job", JobType: jobType, JobKey: jobKey, OrgID: orgID,
				PrimaryOrgID: primaryOrgID, Payload: payloadOf(nil), Generation: 1}
			return *f.job, nil
		}
		f.job.Payload = payloadOf(f.job)
		f.job.Generation++
		return *f.job, nil
	}
	updatePayload = func(_ context.Context, _ jobs.Job, update func(jobs.Job) string) error {
		f.job.Payload = update(*f.job)
		return nil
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
	treeOrgs = func(_ context.Context, _ string) ([]orgModel.Organization, error) { return f.orgs, nil }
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

// runJob runs the job as the job runner does: until it is done, or a run fails. A request that
// merged during a run makes it run again from the beginning.
func (f *fakeTree) runJob(t *testing.T) error {
	t.Helper()
	for f.job != nil {
		if f.job.RunGeneration == 0 {
			f.job.RunGeneration = f.job.Generation
		}
		claimed := *f.job
		save := func(progress string) (*jobs.Job, error) {
			f.job.Progress = progress
			if f.onSave != nil {
				f.onSave()
			}
			stored := *f.job
			return &stored, nil
		}
		if err := (handler{}).Run(context.Background(), &claimed, save); err != nil {
			return err
		}
		if f.job.Generation > f.job.RunGeneration {
			f.job.Progress, f.job.RunGeneration = "", 0
			continue
		}
		f.job = nil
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
	if f.job != nil {
		t.Errorf("the job is left after the run: %+v", f.job)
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
	if f.job == nil || f.job.Progress != `{"org_id":"sub-b","redo":["traits.email"]}` {
		t.Fatalf("the job after the failure: %+v", f.job)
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
	f.reconcile(t, change{OrgID: "sub-b", SubOrgOnly: true})
	assertCalls(t, f, "remove sub-b traits.email")

	// sub-b is active again: its existing profiles are indexed.
	f.orgs[2].Status = orgModel.StatusActive
	f.reconcile(t, change{OrgID: "sub-b", SubOrgOnly: true})
	assertCalls(t, f, "index sub-b traits.email deterministic")
}

func TestEachServiceChangeAsksForTheRightWork(t *testing.T) {
	f := newFakeTree(t)
	f.addSubOrg("sub-a")
	f.rules["primary"] = []model.UnificationRule{exactEmail(), exactPhone()}
	payload := func() Payload {
		t.Helper()
		if f.job == nil {
			t.Fatal("no job is recorded")
		}
		p := payloadOf(*f.job)
		f.job = nil
		return p
	}

	onSubOrgStatusChange("sub-a")
	if got := payload(); got.Tree != 0 || !reflect.DeepEqual(got.Orgs, map[string]int{"sub-a": 1}) {
		t.Errorf("status change: got %+v", got)
	}
	for name, report := range map[string]func(){
		"access": func() { onOrgAccessChange("primary") },
		"schema": func() { onSchemaChange("primary") },
		"policy of an attribute": func() {
			onPolicyChange("primary", "SCHEMA_ATTRIBUTE", "attr-1")
		},
		"rule change that keeps the shape": func() {
			onSharedRuleChange(urService.SharedRuleChange{OrgID: "primary", RuleID: exactEmail().RuleID,
				PropertyName: email})
		},
	} {
		report()
		if got := payload(); got.Tree != 1 || len(got.Orgs) != 0 || len(got.Rebuild) != 0 {
			t.Errorf("%s: got %+v, want the whole tree", name, got)
		}
	}
	for name, report := range map[string]func(){
		"policy of a rule": func() { onPolicyChange("primary", model.SharingResourceType, exactPhone().RuleID) },
		"shape change": func() {
			onSharedRuleChange(urService.SharedRuleChange{OrgID: "primary", RuleID: exactPhone().RuleID,
				PropertyName: phone, KeyShapeChanged: true})
		},
		"rule delete": func() {
			onSharedRuleChange(urService.SharedRuleChange{OrgID: "primary", RuleID: "gone", PropertyName: phone,
				Deleted: true})
		},
	} {
		report()
		if got := payload(); got.Tree != 1 || !reflect.DeepEqual(got.Rebuild, map[string]int{phone: 1}) {
			t.Errorf("%s: got %+v, want the whole tree and a rebuild of %s", name, got, phone)
		}
	}
}

func TestARequestRecordsTheJobBeforeItReturns(t *testing.T) {
	f := newFakeTree(t)
	f.addSubOrg("sub-a")
	runJob = func(string, func(context.Context)) bool { return false }
	submit(change{OrgID: "sub-a"})
	if f.job == nil || f.job.JobKey != "primary" {
		t.Fatalf("the job after the request: %+v", f.job)
	}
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

	// The first run rebuilds email in both, and phone in sub-b, which it reached after the change.
	// The run again for the change rebuilds phone in both, and not email.
	assertCalls(t, f,
		"remove sub-a traits.email", "index sub-a traits.email deterministic",
		"remove sub-b traits.email", "index sub-b traits.email deterministic",
		"remove sub-b traits.phone", "index sub-b traits.phone deterministic",
		"remove sub-a traits.phone", "index sub-a traits.phone deterministic",
		"remove sub-b traits.phone", "index sub-b traits.phone deterministic")
}

func TestARequestIsRecordedOnlyWhenTheJobTableExists(t *testing.T) {
	f := newFakeTree(t)
	f.addSubOrg("sub-a")
	f.available = false
	submit(change{OrgID: "sub-a"})
	if f.job != nil {
		t.Fatalf("a job is recorded without the table: %+v", f.job)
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

	// The next attempt that succeeds records the job for the primary organization.
	attempts := 0
	afterDelay = func(_ time.Duration, fn func()) {
		attempts++
		f.enqueueErr = nil
		fn()
	}
	submit(change{OrgID: "sub-a"})
	if attempts != 1 || f.job == nil || f.job.JobKey != "primary" {
		t.Fatalf("after %d retries, the job is %+v", attempts, f.job)
	}
}
