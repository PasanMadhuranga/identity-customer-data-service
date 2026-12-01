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
	"slices"
	"sync"

	orgStore "github.com/wso2/identity-customer-data-service/internal/organization/store"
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

// OrgsOf returns every organization a task covers, sorted by org ID: the organizations of its tree, since a
// shared or inherited attribute leaves values in sub organizations too. The organization of the task is always
// one of them, stored or not.
func OrgsOf(ctx context.Context, task Task) ([]string, error) {
	orgs, err := orgStore.GetOrganizationsByPrimaryOrg(ctx, task.PrimaryOrgID)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(orgs)+1)
	for _, org := range orgs {
		ids = append(ids, org.OrgID)
	}
	if !slices.Contains(ids, task.OrgID) {
		ids = append(ids, task.OrgID)
	}
	// The worker resumes by skipping the organizations that sort before its cursor, so the order is Go's, not the
	// collation of the database.
	slices.Sort(ids)
	return ids, nil
}

var waker struct {
	mu   sync.Mutex
	wake func()
}

// SetWaker sets what Wake calls. The worker sets it when it starts.
func SetWaker(wake func()) {
	waker.mu.Lock()
	defer waker.mu.Unlock()
	waker.wake = wake
}

// Wake tells the worker of this node that a task was recorded or cancelled, so that it loads the pending purges
// and starts at once rather than at its next check.
func Wake() {
	waker.mu.Lock()
	wake := waker.wake
	waker.mu.Unlock()
	if wake != nil {
		wake()
	}
}
