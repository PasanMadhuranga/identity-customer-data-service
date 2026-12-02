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
	"context"
	"sort"

	"github.com/wso2/identity-customer-data-service/internal/organization/model"
	"github.com/wso2/identity-customer-data-service/internal/organization/store"
	sharingModel "github.com/wso2/identity-customer-data-service/internal/sharing/model"
	"github.com/wso2/identity-customer-data-service/internal/system/jobs"
)

// OrgsOfJobs returns the organizations that the jobs change, sorted by ID: the union of the scope of each job,
// relative to its initiator, in the tree of the primary organization. An initiator that is not stored, such as a
// primary organization without sub organizations, is its own tree.
func OrgsOfJobs(ctx context.Context, primaryOrgID string, batch []jobs.Job) ([]model.Organization, error) {
	var tree []model.Organization
	if selfOnly, err := onlySelf(batch); err != nil {
		return nil, err
	} else if selfOnly {
		// Each job changes only its initiator, so the tree is not read.
		for _, job := range batch {
			org, err := store.GetOrganizationByID(ctx, job.InitiatorOrgID)
			if err != nil {
				return nil, err
			}
			if org != nil && org.PrimaryOrgID == primaryOrgID {
				tree = append(tree, *org)
			}
		}
	} else if tree, err = store.GetOrganizationsByPrimaryOrg(ctx, primaryOrgID); err != nil {
		return nil, err
	}
	return OrgsInScope(tree, primaryOrgID, batch)
}

// onlySelf reports whether each job of the batch changes only its initiator.
func onlySelf(batch []jobs.Job) (bool, error) {
	for _, job := range batch {
		payload, err := jobs.PayloadOf(job)
		if err != nil {
			return false, err
		}
		if payload.ScopeOrDefault().ChildOrgs != nil {
			return false, nil
		}
	}
	return true, nil
}

// OrgsInScope is OrgsOfJobs over the organizations of a tree that the caller has read.
func OrgsInScope(tree []model.Organization, primaryOrgID string, batch []jobs.Job) ([]model.Organization,
	error) {
	byID := make(map[string]model.Organization, len(tree))
	children := map[string][]string{}
	for _, org := range tree {
		byID[org.OrgID] = org
		parent := org.ParentOrgID
		if parent == "" {
			// A sub organization stored without its parent is below the primary organization at least.
			parent = primaryOrgID
		}
		if parent != org.OrgID {
			children[parent] = append(children[parent], org.OrgID)
		}
	}
	in := map[string]model.Organization{}
	add := func(orgID string) {
		if org, ok := byID[orgID]; ok {
			in[orgID] = org
		}
	}
	// expanded holds the organizations whose subtree is in, so that each subtree is walked once.
	expanded := map[string]bool{}
	var addBelow func(orgID string)
	addBelow = func(orgID string) {
		if expanded[orgID] {
			return
		}
		expanded[orgID] = true
		for _, child := range children[orgID] {
			add(child)
			addBelow(child)
		}
	}
	for _, job := range batch {
		payload, err := jobs.PayloadOf(job)
		if err != nil {
			return nil, err
		}
		scope := payload.ScopeOrDefault()
		initiator := job.InitiatorOrgID
		if scope.Self {
			if _, stored := byID[initiator]; stored {
				add(initiator)
			} else {
				// An organization that is not stored, such as a primary organization without sub
				// organizations, is active: the request that changed it reached it.
				in[initiator] = model.Organization{OrgID: initiator, PrimaryOrgID: primaryOrgID,
					Status: model.StatusActive}
			}
		}
		if scope.ChildOrgs == nil {
			continue
		}
		if scope.ChildOrgs.Mode == sharingModel.ChildOrgsModeAll {
			addBelow(initiator)
			continue
		}
		for _, selected := range scope.ChildOrgs.Orgs {
			add(selected.OrgID)
			if selected.Reach == sharingModel.ReachSubtree {
				addBelow(selected.OrgID)
			}
		}
	}
	orgs := make([]model.Organization, 0, len(in))
	for _, org := range in {
		orgs = append(orgs, org)
	}
	sort.Slice(orgs, func(i, j int) bool { return orgs[i].OrgID < orgs[j].OrgID })
	return orgs, nil
}
