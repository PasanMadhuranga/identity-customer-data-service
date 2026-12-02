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
	"github.com/wso2/identity-customer-data-service/internal/organization/scope"
	sharingModel "github.com/wso2/identity-customer-data-service/internal/sharing/model"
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

func request(initiator string, reach scope.Scope) scope.Request {
	return scope.Request{InitiatorOrgID: initiator, Scope: reach}
}

func selected(orgs ...sharingModel.ChildOrg) scope.Scope {
	return scope.Scope{ChildOrgs: &sharingModel.ChildOrgs{Mode: sharingModel.ChildOrgsModeSelected, Orgs: orgs}}
}

func idsInScope(requests ...scope.Request) []string {
	orgs := ResolveScopes(scopeTree(), "P", requests)
	ids := make([]string, 0, len(orgs))
	for _, org := range orgs {
		ids = append(ids, org.OrgID)
	}
	return ids
}

func TestAScopeIsResolvedRelativeToItsInitiator(t *testing.T) {
	only := func(id string) scope.Scope {
		return selected(sharingModel.ChildOrg{OrgID: id, Reach: sharingModel.ReachOrg})
	}
	under := func(id string) scope.Scope {
		return selected(sharingModel.ChildOrg{OrgID: id, Reach: sharingModel.ReachSubtree})
	}
	for name, tc := range map[string]struct {
		request scope.Request
		want    []string
	}{
		"self":                        {request("S2", scope.Self), []string{"S2"}},
		"below a sub organization":    {request("S2", scope.Below), []string{"S2a", "S2a1", "S2b"}},
		"below the primary":           {request("P", scope.Below), []string{"S1", "S2", "S2a", "S2a1", "S2b", "S3"}},
		"subtree of a sub org":        {request("S2", scope.Subtree), []string{"S2", "S2a", "S2a1", "S2b"}},
		"a selected org only":         {request("P", only("S2")), []string{"S2"}},
		"a selected subtree":          {request("P", under("S2a")), []string{"S2a", "S2a1"}},
		"a selected org that is gone": {request("P", under("S9")), []string{}},
		"an empty scope":              {request("S2", scope.Scope{}), []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, idsInScope(tc.request))
		})
	}
}

func TestRequestsReachTheUnionOfTheirScopes(t *testing.T) {
	only := selected(sharingModel.ChildOrg{OrgID: "S2a", Reach: sharingModel.ReachOrg})
	assert.Equal(t, []string{"S1", "S2a", "S2a1"}, idsInScope(
		request("S1", scope.Self),
		request("P", only),
		request("S2a", scope.Below),
	))
	assert.Equal(t, []string{"S1", "S2", "S2a", "S2a1", "S2b", "S3"}, idsInScope(
		request("P", only),
		request("P", scope.Below),
	), "a selected organization whose subtree another request reaches is walked below too")
}

func TestAnInitiatorThatIsNotStoredIsItsOwnActiveTree(t *testing.T) {
	orgs := ResolveScopes(nil, "R", []scope.Request{request("R", scope.Subtree)})
	require.Len(t, orgs, 1)
	assert.Equal(t, "R", orgs[0].OrgID)
	assert.True(t, orgs[0].IsPrimary())
	assert.True(t, orgs[0].IsActive())
}
