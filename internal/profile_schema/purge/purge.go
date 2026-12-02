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
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	profileStore "github.com/wso2/identity-customer-data-service/internal/profile/store"
	"github.com/wso2/identity-customer-data-service/internal/system/constants"
	dbModel "github.com/wso2/identity-customer-data-service/internal/system/database/model"
	"github.com/wso2/identity-customer-data-service/internal/system/database/provider"
	"github.com/wso2/identity-customer-data-service/internal/system/database/rows"
	"github.com/wso2/identity-customer-data-service/internal/system/database/scripts"
	"github.com/wso2/identity-customer-data-service/internal/system/jobs"
)

// Batch is what one step of a purge read: the profile IDs it went through, in order, and how many of them it
// changed.
type Batch struct {
	ProfileIDs []string
	Changed    int
}

// PurgeBatch removes the values of the attributes from up to limit profiles of an organization after profile
// after, or from the first profile when after is empty, and returns the profiles it went through. Every profile
// ID sorts after the empty string; Oracle reads it as NULL, which its statement tests for.
//
// The rows are read without a lock, and each one that holds a value is written again in a transaction of its
// own, under the reference lock that the writes and merges of the profile take, so that the purge never
// overwrites a change made meanwhile.
//
// Each of those transactions also locks the task and reads its attributes again, so that a cancel stops the
// purge at the next profile: the cancel waits for the profile in progress, and no profile loses a value once
// the cancel has committed. It then returns ErrTaskStopped.
func PurgeBatch(ctx context.Context, task Task, orgID string, names []string, after string,
	limit int) (Batch, error) {
	if task.Scope == constants.ApplicationData {
		return purgeApplicationData(ctx, task, orgID, names, after, limit)
	}
	return purgeProfiles(ctx, task, orgID, names, after, limit)
}

// ErrTaskStopped says the task was cancelled, or lost the attributes being purged, while a batch ran.
var ErrTaskStopped = errors.New("the attribute purge was cancelled")

// liveNames locks the job of the purge in the transaction of ctx and returns the attributes of names it still
// purges. It returns ErrTaskStopped when none is left.
func liveNames(ctx context.Context, jobID string, names []string) ([]string, error) {
	job, err := jobs.Lock(ctx, jobID)
	if err != nil {
		return nil, err
	}
	if job == nil {
		return nil, ErrTaskStopped
	}
	task, err := TaskOf(*job)
	if err != nil {
		return nil, err
	}
	live := make([]string, 0, len(names))
	for _, name := range names {
		if slices.Contains(task.AttributeNames, name) {
			live = append(live, name)
		}
	}
	if len(live) == 0 {
		return nil, ErrTaskStopped
	}
	return live, nil
}

func purgeProfiles(ctx context.Context, task Task, orgID string, names []string, after string,
	limit int) (Batch, error) {
	var batch Batch
	scope, paths := task.Scope, pathsOf(task.Scope, names)
	results, err := run(ctx, scripts.ListProfilesForAttributePurge, orgID, after, limit)
	if err != nil {
		return batch, fmt.Errorf("list the profiles of organization %s to purge: %w", orgID, err)
	}
	for _, row := range results {
		profileID := rows.String(row, "profile_id")
		batch.ProfileIDs = append(batch.ProfileIDs, profileID)
		values, err := decode(row, scopeColumn(scope))
		if err != nil {
			return batch, err
		}
		if !holdsAny(values, paths) {
			continue
		}
		changed, err := purgeProfile(ctx, task, orgID, profileID, names)
		if err != nil {
			return batch, err
		}
		if changed {
			batch.Changed++
		}
	}
	return batch, nil
}

// purgeProfile removes the values from one profile under its reference lock, if the task still purges them.
func purgeProfile(ctx context.Context, task Task, orgID, profileID string, names []string) (bool, error) {
	scope := task.Scope
	changed := false
	err := profileStore.RunInTransaction(ctx, func(txCtx context.Context) error {
		if err := lockReference(txCtx, orgID, profileID); err != nil {
			return err
		}
		live, err := liveNames(txCtx, task.JobID, names)
		if err != nil {
			return err
		}
		paths := pathsOf(scope, live)
		results, err := run(txCtx, scripts.GetProfileAttributesForPurge, profileID, orgID)
		if err != nil || len(results) == 0 {
			return err
		}
		traits, err := decode(results[0], "traits")
		if err != nil {
			return err
		}
		identity, err := decode(results[0], "identity_attributes")
		if err != nil {
			return err
		}
		values := traits
		if scope == constants.IdentityAttributes {
			values = identity
		}
		if !removePaths(values, paths) {
			return nil
		}
		changed = true
		traitsJSON, _ := json.Marshal(traits)
		identityJSON, _ := json.Marshal(identity)
		return exec(txCtx, scripts.UpdateProfileAttributesForPurge, traitsJSON, identityJSON, profileID, orgID)
	})
	if err != nil && !errors.Is(err, ErrTaskStopped) {
		err = fmt.Errorf("purge profile %s: %w", profileID, err)
	}
	return changed, err
}

func purgeApplicationData(ctx context.Context, task Task, orgID string, names []string, after string,
	limit int) (Batch, error) {
	var batch Batch
	appID, paths := task.ApplicationIdentifier, pathsOf(task.Scope, names)
	results, err := run(ctx, scripts.ListProfileIDsForAttributePurge, orgID, after, limit)
	if err != nil {
		return batch, fmt.Errorf("list the profiles of organization %s to purge: %w", orgID, err)
	}
	if len(results) == 0 {
		return batch, nil
	}
	args := make([]interface{}, 0, len(results)+1)
	args = append(args, appID)
	placeholders := make([]string, 0, len(results))
	for i, row := range results {
		profileID := rows.String(row, "profile_id")
		batch.ProfileIDs = append(batch.ProfileIDs, profileID)
		args = append(args, profileID)
		placeholders = append(placeholders, fmt.Sprintf("$%d", i+2))
	}
	appData, err := run(ctx, scripts.ListApplicationDataForAttributePurge.Format(strings.Join(placeholders, ",")),
		args...)
	if err != nil {
		return batch, fmt.Errorf("read the application data of organization %s to purge: %w", orgID, err)
	}
	for _, row := range appData {
		data, err := decodeAppData(row)
		if err != nil {
			return batch, err
		}
		if !holdsAny(data, paths) {
			continue
		}
		changed, err := purgeAppDatum(ctx, task, orgID, rows.String(row, "profile_id"), names)
		if err != nil {
			return batch, err
		}
		if changed {
			batch.Changed++
		}
	}
	return batch, nil
}

// purgeAppDatum removes the values from the application data of one application of one profile, under the
// reference lock of the profile, if the task still purges them.
func purgeAppDatum(ctx context.Context, task Task, orgID, profileID string, names []string) (bool, error) {
	appID := task.ApplicationIdentifier
	changed := false
	err := profileStore.RunInTransaction(ctx, func(txCtx context.Context) error {
		if err := lockReference(txCtx, orgID, profileID); err != nil {
			return err
		}
		live, err := liveNames(txCtx, task.JobID, names)
		if err != nil {
			return err
		}
		paths := pathsOf(task.Scope, live)
		results, err := run(txCtx, scripts.GetApplicationDataForPurge, profileID, appID)
		if err != nil || len(results) == 0 {
			return err
		}
		var stored map[string]interface{}
		if err := json.Unmarshal([]byte(rows.String(results[0], "application_data")), &stored); err != nil {
			return fmt.Errorf("read the application data of profile %s: %w", profileID, err)
		}
		data, _ := stored[appSpecificData].(map[string]interface{})
		if !removePaths(data, paths) {
			return nil
		}
		changed = true
		storedJSON, _ := json.Marshal(stored)
		return exec(txCtx, scripts.UpdateApplicationDataForPurge, storedJSON, profileID, appID)
	})
	if err != nil && !errors.Is(err, ErrTaskStopped) {
		err = fmt.Errorf("purge the application data of profile %s: %w", profileID, err)
	}
	return changed, err
}

// appSpecificData is the key that holds the attributes in a stored application data row.
const appSpecificData = "app_specific_data"

// lockReference locks the reference row of a profile, as a write of the profile does. A profile with no reference
// row has no writer to wait for.
func lockReference(ctx context.Context, orgID, profileID string) error {
	err := profileStore.LockProfileReferences(ctx, orgID, profileID)
	if errors.Is(err, profileStore.ErrProfileReferenceNotFound) {
		return nil
	}
	return err
}

func scopeColumn(scope string) string {
	if scope == constants.IdentityAttributes {
		return "identity_attributes"
	}
	return "traits"
}

func decode(row map[string]interface{}, column string) (map[string]interface{}, error) {
	values := map[string]interface{}{}
	raw := rows.String(row, column)
	if raw == "" {
		return values, nil
	}
	if err := json.Unmarshal([]byte(raw), &values); err != nil {
		return nil, fmt.Errorf("read the %s of a profile: %w", column, err)
	}
	return values, nil
}

func decodeAppData(row map[string]interface{}) (map[string]interface{}, error) {
	stored, err := decode(row, "application_data")
	if err != nil {
		return nil, err
	}
	data, _ := stored[appSpecificData].(map[string]interface{})
	return data, nil
}

// pathsOf splits full attribute names, such as "traits.address.zip", into their paths in the values of the scope.
func pathsOf(scope string, names []string) [][]string {
	paths := make([][]string, 0, len(names))
	for _, name := range names {
		if rest, ok := strings.CutPrefix(name, scope+"."); ok && rest != "" {
			paths = append(paths, strings.Split(rest, "."))
		}
	}
	return paths
}

// holdsAny reports whether the values hold a value at any of the paths.
func holdsAny(values map[string]interface{}, paths [][]string) bool {
	for _, path := range paths {
		if holds(values, path) {
			return true
		}
	}
	return false
}

func holds(value interface{}, path []string) bool {
	switch v := value.(type) {
	case map[string]interface{}:
		child, ok := v[path[0]]
		if !ok {
			return false
		}
		return len(path) == 1 || holds(child, path[1:])
	case []interface{}:
		for _, item := range v {
			if holds(item, path) {
				return true
			}
		}
	}
	return false
}

// removePaths removes the values at the paths, in nested objects and in each object of an array, and reports
// whether it removed any.
func removePaths(values map[string]interface{}, paths [][]string) bool {
	removed := false
	for _, path := range paths {
		if remove(values, path) {
			removed = true
		}
	}
	return removed
}

func remove(value interface{}, path []string) bool {
	switch v := value.(type) {
	case map[string]interface{}:
		if len(path) == 1 {
			_, ok := v[path[0]]
			delete(v, path[0])
			return ok
		}
		return remove(v[path[0]], path[1:])
	case []interface{}:
		removed := false
		for _, item := range v {
			if remove(item, path) {
				removed = true
			}
		}
		return removed
	}
	return false
}

func run(ctx context.Context, statement dbModel.DBQuery, args ...interface{}) ([]map[string]interface{}, error) {
	dbClient, err := provider.NewDBProvider().GetDBClient()
	if err != nil {
		return nil, fmt.Errorf("get the database client: %w", err)
	}
	defer func() { _ = dbClient.Close() }()
	return dbClient.ExecuteQueryContext(ctx, statement, args...)
}

func exec(ctx context.Context, statement dbModel.DBQuery, args ...interface{}) error {
	_, err := run(ctx, statement, args...)
	return err
}
