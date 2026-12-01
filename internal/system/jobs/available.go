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

package jobs

import (
	"context"
	"sync"
	"time"

	"github.com/wso2/identity-customer-data-service/internal/system/database/scripts"
	"github.com/wso2/identity-customer-data-service/internal/system/log"
)

// recheckMissingTable is how long a node trusts that the job table is missing before it looks again, so that
// the jobs start soon after an operator creates the table, without a restart.
const recheckMissingTable = 30 * time.Second

var availability struct {
	mu        sync.Mutex
	available bool
	warned    bool
	checkedAt time.Time
}

// Available reports whether the job table exists. A database created before the table was added has no table
// until its operator creates it; until then, the work that would make a job is done as before the table, as a
// schema delete that leaves the values of the attribute on the profiles. Once the table is found, it is not
// looked for again.
//
// It must run outside a transaction: on PostgreSQL, a failed statement aborts the transaction it runs in.
func Available(ctx context.Context) bool {
	availability.mu.Lock()
	defer availability.mu.Unlock()
	if availability.available {
		return true
	}
	now := time.Now()
	if !availability.checkedAt.IsZero() && now.Sub(availability.checkedAt) < recheckMissingTable {
		return false
	}
	availability.checkedAt = now
	results, err := run(ctx, scripts.ProbeBackgroundJobs)
	if err != nil || len(results) == 0 || !present(results[0]["present"]) {
		if !availability.warned {
			log.GetLogger().Warn("The background_jobs table is missing, so background jobs do not run, and the "+
				"values of deleted schema attributes stay on the profiles. Create it from the dbscripts of this "+
				"release.", log.Error(err))
			availability.warned = true
		}
		return false
	}
	availability.available = true
	return true
}

// ResetAvailabilityForTest forgets the last check, for a test that drops or creates the table.
func ResetAvailabilityForTest() {
	availability.mu.Lock()
	defer availability.mu.Unlock()
	availability.available, availability.warned = false, false
	availability.checkedAt = time.Time{}
}

// present reads the probe's answer, which is a boolean on PostgreSQL and a number elsewhere.
func present(value interface{}) bool {
	switch v := value.(type) {
	case bool:
		return v
	case int64:
		return v > 0
	case float64:
		return v > 0
	case []byte:
		return string(v) != "0" && string(v) != "" && string(v) != "false"
	case string:
		return v != "0" && v != "" && v != "false"
	}
	return false
}
