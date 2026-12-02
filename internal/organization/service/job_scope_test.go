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

package service

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wso2/identity-customer-data-service/internal/organization/model"
	sharingModel "github.com/wso2/identity-customer-data-service/internal/sharing/model"
	"github.com/wso2/identity-customer-data-service/internal/system/jobs"
)

// scopeTree is P with S1 and S2 below it, S2a and S2b below S2, and S2a1 below S2a. S3 is stored without its
// parent.
func scopeTree() []model.Organization {
	org := func(id, parent string) model.Organization {
		return model.Organization{OrgID: id, ParentOrgID: parent, PrimaryOrgID: "P"}
	}
	return []model.Organization{org("P", ""), org("S1", "P"), org("S2", "P"), org("S2a", "S2"), org("S2b", "S2"),
		org("S2a1", "S2a"), org("S3", "")}
}

func scopeJob(t *testing.T, initiator string, scope *jobs.Scope) jobs.Job {
	t.Helper()
	payload := `{"action":"test"}`
	if scope != nil {
		var err error
		payload, err = jobs.NewPayload("test", *scope, nil)
		require.NoError(t, err)
	}
	return jobs.Job{JobID: initiator, InitiatorOrgID: initiator, PrimaryOrgID: "P", Payload: payload}
}

func selected(orgs ...sharingModel.ChildOrg) *jobs.Scope {
	return &jobs.Scope{ChildOrgs: &sharingModel.ChildOrgs{Mode: sharingModel.ChildOrgsModeSelected, Orgs: orgs}}
}

func idsInScope(t *testing.T, batch ...jobs.Job) []string {
	t.Helper()
	orgs, err := OrgsInScope(scopeTree(), "P", batch)
	require.NoError(t, err)
	ids := make([]string, 0, len(orgs))
	for _, org := range orgs {
		ids = append(ids, org.OrgID)
	}
	return ids
}

func TestTheScopeOfAJobIsReadRelativeToItsInitiator(t *testing.T) {
	self, below, subtree := jobs.ScopeSelf, jobs.ScopeBelow, jobs.ScopeSubtree
	only := func(id string) *jobs.Scope {
		return selected(sharingModel.ChildOrg{OrgID: id, Reach: sharingModel.ReachOrg})
	}
	under := func(id string) *jobs.Scope {
		return selected(sharingModel.ChildOrg{OrgID: id, Reach: sharingModel.ReachSubtree})
	}
	for name, tc := range map[string]struct {
		job  jobs.Job
		want []string
	}{
		"self":                        {scopeJob(t, "S2", &self), []string{"S2"}},
		"below a sub organization":    {scopeJob(t, "S2", &below), []string{"S2a", "S2a1", "S2b"}},
		"below the primary":           {scopeJob(t, "P", &below), []string{"S1", "S2", "S2a", "S2a1", "S2b", "S3"}},
		"subtree of a sub org":        {scopeJob(t, "S2", &subtree), []string{"S2", "S2a", "S2a1", "S2b"}},
		"no scope is the subtree":     {scopeJob(t, "S2", nil), []string{"S2", "S2a", "S2a1", "S2b"}},
		"a selected org only":         {scopeJob(t, "P", only("S2")), []string{"S2"}},
		"a selected subtree":          {scopeJob(t, "P", under("S2a")), []string{"S2a", "S2a1"}},
		"a selected org that is gone": {scopeJob(t, "P", under("S9")), []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, idsInScope(t, tc.job))
		})
	}
}

func TestABatchChangesTheUnionOfTheScopesOfItsJobs(t *testing.T) {
	self, below := jobs.ScopeSelf, jobs.ScopeBelow
	assert.Equal(t, []string{"S1", "S2a", "S2a1"}, idsInScope(t,
		scopeJob(t, "S1", &self),
		scopeJob(t, "P", selected(sharingModel.ChildOrg{OrgID: "S2a", Reach: sharingModel.ReachOrg})),
		scopeJob(t, "S2a", &below),
	))
	assert.Equal(t, []string{"S1", "S2", "S2a", "S2a1", "S2b", "S3"}, idsInScope(t,
		scopeJob(t, "P", selected(sharingModel.ChildOrg{OrgID: "S2a", Reach: sharingModel.ReachOrg})),
		scopeJob(t, "P", &below),
	), "a selected organization whose subtree another job reaches is walked below too")
}

func TestAnInitiatorThatIsNotStoredIsItsOwnTree(t *testing.T) {
	subtree := jobs.ScopeSubtree
	orgs, err := OrgsInScope(nil, "R", []jobs.Job{{JobID: "j", InitiatorOrgID: "R", PrimaryOrgID: "R",
		Payload: mustPayload(t, subtree)}})
	require.NoError(t, err)
	require.Len(t, orgs, 1)
	assert.Equal(t, "R", orgs[0].OrgID)
	assert.True(t, orgs[0].IsPrimary())
}

func mustPayload(t *testing.T, scope jobs.Scope) string {
	t.Helper()
	payload, err := jobs.NewPayload("test", scope, nil)
	require.NoError(t, err)
	return payload
}
