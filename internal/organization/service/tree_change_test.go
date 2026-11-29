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
	"sync"
	"testing"

	"github.com/wso2/identity-customer-data-service/internal/organization/model"
	"github.com/wso2/identity-customer-data-service/internal/organization/treechange"
	"github.com/wso2/identity-customer-data-service/internal/system/idp"
)

func TestSyncAndEventsReportATreeChange(t *testing.T) {
	fake := &fakeIDP{orgs: tree()}
	ctx := setUp(t, fake)

	var mu sync.Mutex
	var changed []string
	treechange.SetListener(func(c treechange.Change) {
		mu.Lock()
		defer mu.Unlock()
		changed = append(changed, c.OrgID)
	})
	t.Cleanup(func() { treechange.SetListener(nil) })
	take := func() []string {
		mu.Lock()
		defer mu.Unlock()
		got := changed
		changed = nil
		return got
	}

	if _, err := StartTreeSync(ctx, primaryRef); err != nil {
		t.Fatal(err)
	}
	waitState(t, ctx, model.TreeSyncSynced)
	waitIdle(t)
	if got := take(); len(got) != 1 || got[0] != primaryID {
		t.Fatalf("tree sync: got %v, want one change of %s", got, primaryID)
	}

	fake.mu.Lock()
	fake.orgs = append(fake.orgs, idp.Organization{ID: "teamb", Handle: "teamb", ParentID: "region1",
		Status: model.StatusDisabled})
	fake.mu.Unlock()
	if err := HandleSyncEvent(ctx, primaryHandle, model.SyncEvent{Event: model.EventOrgUpdated,
		OrgID: "teamb"}); err != nil {
		t.Fatal(err)
	}
	if err := HandleSyncEvent(ctx, primaryHandle, model.SyncEvent{Event: model.EventOrgDeleted,
		OrgID: "teama"}); err != nil {
		t.Fatal(err)
	}
	if got := take(); len(got) != 2 || got[0] != primaryID || got[1] != primaryID {
		t.Fatalf("events: got %v, want two changes of %s", got, primaryID)
	}

	// An event of an organization outside the tree changes nothing.
	if err := HandleSyncEvent(ctx, primaryHandle, model.SyncEvent{Event: model.EventOrgDeleted,
		OrgID: "unknown"}); err != nil {
		t.Fatal(err)
	}
	if got := take(); len(got) != 0 {
		t.Fatalf("ignored event: got %v, want no change", got)
	}
}
