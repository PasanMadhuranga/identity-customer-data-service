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

package purge

import (
	"context"

	orgService "github.com/wso2/identity-customer-data-service/internal/organization/service"
	orgStore "github.com/wso2/identity-customer-data-service/internal/organization/store"
	"github.com/wso2/identity-customer-data-service/internal/system/jobs"
)

// PrimaryOrgID returns the primary organization of an organization: the tree a purge covers. An organization
// that is not stored is its own tree.
func PrimaryOrgID(ctx context.Context, orgID string) (string, error) {
	org, err := orgStore.GetOrganizationByID(ctx, orgID)
	if err != nil {
		return "", err
	}
	if org == nil || org.PrimaryOrgID == "" {
		return orgID, nil
	}
	return org.PrimaryOrgID, nil
}

// OrgsOf returns the organizations that the purge of a job covers, sorted by org ID: the organization that
// deleted the attributes and every organization below it, since a shared or inherited attribute leaves values in
// them too. The organization that deleted them is one of them, stored or not.
func OrgsOf(ctx context.Context, job jobs.Job) ([]string, error) {
	requests, err := jobs.ScopeRequests([]jobs.Job{job})
	if err != nil {
		return nil, err
	}
	orgs, err := orgService.OrgsInScopes(ctx, job.PrimaryOrgID, requests)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(orgs))
	for _, org := range orgs {
		ids = append(ids, org.OrgID)
	}
	return ids, nil
}
