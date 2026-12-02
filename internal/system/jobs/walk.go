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
	"encoding/json"
	"fmt"
	"slices"
)

// OrgProgress is the common shape of the progress of a job that walks organizations: the organization that the
// run is in, and the state of the job type in it.
type OrgProgress struct {
	OrgID string          `json:"org_id"`
	State json.RawMessage `json:"state,omitempty"`
}

// OrgStep does the work of a job in one organization, from the state that a stopped run saved there, or from the
// zero state. It calls save to keep its state as it goes.
type OrgStep[S any] func(ctx context.Context, orgID string, state S, save func(S) error) error

// WalkOrgs runs step in each organization, in the order of their IDs, from the progress of the job. A run that
// resumes skips the organizations before the one it stopped in, and gives that one its saved state. After each
// organization, it saves the next one with the zero state. The IDs are sorted and compared here, in Go, so the
// order does not depend on the collation of the database.
func WalkOrgs[S any](ctx context.Context, job *Job, orgIDs []string, save SaveFunc, step OrgStep[S]) error {
	var at OrgProgress
	if job.Progress != "" {
		if err := json.Unmarshal([]byte(job.Progress), &at); err != nil {
			return fmt.Errorf("read the progress of job %s: %w", job.JobID, err)
		}
	}
	orgIDs = slices.Clone(orgIDs)
	slices.Sort(orgIDs)
	orgIDs = slices.Compact(orgIDs)
	for i, orgID := range orgIDs {
		if orgID < at.OrgID {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		var state S
		if orgID == at.OrgID && len(at.State) > 0 {
			if err := json.Unmarshal(at.State, &state); err != nil {
				return fmt.Errorf("read the progress of job %s in organization %s: %w", job.JobID, orgID, err)
			}
		}
		saveState := func(state S) error {
			encoded, err := json.Marshal(state)
			if err != nil {
				return err
			}
			return saveProgress(save, OrgProgress{OrgID: orgID, State: encoded})
		}
		if err := step(ctx, orgID, state, saveState); err != nil {
			return err
		}
		if i+1 < len(orgIDs) {
			if err := saveProgress(save, OrgProgress{OrgID: orgIDs[i+1]}); err != nil {
				return err
			}
		}
	}
	return nil
}

func saveProgress(save SaveFunc, progress OrgProgress) error {
	encoded, err := json.Marshal(progress)
	if err != nil {
		return err
	}
	_, err = save(string(encoded))
	return err
}
