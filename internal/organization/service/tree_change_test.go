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
	"reflect"
	"sort"
	"sync"
	"testing"

	"github.com/wso2/identity-customer-data-service/internal/organization/model"
	"github.com/wso2/identity-customer-data-service/internal/organization/treechange"
	"github.com/wso2/identity-customer-data-service/internal/system/idp"
)

func TestOnlyAStatusChangeOfASubOrganizationIsReported(t *testing.T) {
	fake := &fakeIDP{orgs: tree()}
	ctx := setUp(t, fake)

	var mu sync.Mutex
	var changed []string
	treechange.SetListener(func(c treechange.Change) {
		mu.Lock()
		defer mu.Unlock()
		if !c.SubOrgOnly {
			t.Errorf("a change of the whole tree of %s is reported", c.OrgID)
		}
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
	setStatus := func(orgID, status string) {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		for i := range fake.orgs {
			if fake.orgs[i].ID == orgID {
				fake.orgs[i].Status = status
			}
		}
	}
	syncTree := func() {
		t.Helper()
		if _, err := StartTreeSync(ctx, primaryRef); err != nil {
			t.Fatal(err)
		}
		waitState(t, ctx, model.TreeSyncSynced)
		waitIdle(t)
	}
	event := func(name, orgID string) {
		t.Helper()
		if err := HandleSyncEvent(ctx, primaryHandle, model.SyncEvent{Event: name, OrgID: orgID}); err != nil {
			t.Fatal(err)
		}
	}

	// A first sync and a new organization have no profiles to index.
	syncTree()
	fake.mu.Lock()
	fake.orgs = append(fake.orgs, idp.Organization{ID: "teamb", Handle: "teamb", ParentID: "region1",
		Status: model.StatusActive})
	fake.mu.Unlock()
	event(model.EventOrgCreated, "teamb")
	// An update that keeps the status, and a delete, change no index.
	event(model.EventOrgUpdated, "teamb")
	event(model.EventOrgDeleted, "teama")
	if got := take(); len(got) != 0 {
		t.Fatalf("got %v, want no change", got)
	}

	setStatus("teamb", model.StatusDisabled)
	event(model.EventOrgUpdated, "teamb")
	if got := take(); len(got) != 1 || got[0] != "teamb" {
		t.Fatalf("status event: got %v, want a change of teamb", got)
	}

	// A sync reports each sub organization whose status changed, and a deleted one that is back.
	setStatus("region2", model.StatusDisabled)
	syncTree()
	got := take()
	sort.Strings(got)
	if want := []string{"region2", "teama"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("sync: got %v, want %v", got, want)
	}
}
