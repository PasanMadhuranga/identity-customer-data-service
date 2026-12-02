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
	"testing"
	"time"

	"github.com/wso2/identity-customer-data-service/internal/organization/scope"
	"github.com/wso2/identity-customer-data-service/internal/system/database"
	"github.com/wso2/identity-customer-data-service/internal/system/database/provider"
	"github.com/wso2/identity-customer-data-service/internal/system/jobs"
	"github.com/wso2/identity-customer-data-service/internal/unification_rules/model"
	"github.com/wso2/identity-customer-data-service/test/setup"
)

// TestABackfillLongerThanTheLeaseKeepsItsJob runs a reconcile through the job runner, with a
// backfill of a sub organization that takes three leases and saves no progress, as the backfill of
// a large organization does. The runner renews the lease meanwhile, so no other node takes the job
// over and does the same work at once.
func TestABackfillLongerThanTheLeaseKeepsItsJob(t *testing.T) {
	f := newFakeTree(t)
	testDB, err := setup.SetupTestSQLite()
	if err != nil {
		t.Fatalf("set up the database: %v", err)
	}
	provider.SetTestDB(testDB.DB, database.TypeSQLite)
	jobs.ResetAvailabilityForTest()
	t.Cleanup(func() {
		provider.SetTestDB(nil, "")
		testDB.Terminate()
		jobs.ResetAvailabilityForTest()
	})
	savedLease := jobs.Lease
	jobs.Lease = 300 * time.Millisecond
	t.Cleanup(func() { jobs.Lease = savedLease })
	jobs.Register(JobType, handler{})
	enqueue, jobsAvailable = jobs.Enqueue, jobs.Available

	f.addSubOrg("sub-a")
	f.rules["sub-a"] = []model.UnificationRule{exactEmail()}
	fake := backfill
	started, stopped := make(chan struct{}), make(chan error, 1)
	backfill = func(ctx context.Context, orgID string, rule model.UnificationRule) error {
		close(started)
		select {
		case <-time.After(3 * jobs.Lease):
		case <-ctx.Done():
			stopped <- ctx.Err()
			return ctx.Err()
		}
		stopped <- nil
		return fake(ctx, orgID, rule)
	}

	submit(change{OrgID: primaryOrg, Scope: scope.Below})
	recorded, err := jobs.OfTree(context.Background(), primaryOrg, JobType)
	if err != nil || len(recorded) != 1 {
		t.Fatalf("the recorded jobs: %+v, %v", recorded, err)
	}
	runs := make(chan struct{})
	go func() {
		defer close(runs)
		jobs.RunOnce(context.Background())
	}()

	<-started
	for i := 1; i <= 2; i++ {
		time.Sleep(jobs.Lease)
		taken, err := jobs.Claim(context.Background(), recorded[0], true, "node-2", time.Now().UTC(), time.Minute)
		if err != nil || taken != nil {
			t.Fatalf("%d leases into the backfill, another node took the job: %+v, %v", i, taken, err)
		}
	}
	<-runs
	if err := <-stopped; err != nil {
		t.Fatalf("the backfill stopped: %v", err)
	}
	assertCalls(t, f, "index sub-a traits.email deterministic")
	after, err := jobs.OfTree(context.Background(), primaryOrg, JobType)
	if err != nil || len(after) != 1 || after[0].Status != jobs.StatusDone {
		t.Fatalf("the job after the run: %+v, %v", after, err)
	}
}
