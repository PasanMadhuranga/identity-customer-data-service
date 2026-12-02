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
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wso2/identity-customer-data-service/internal/system/constants"
	"github.com/wso2/identity-customer-data-service/internal/system/database"
	"github.com/wso2/identity-customer-data-service/internal/system/database/provider"
	"github.com/wso2/identity-customer-data-service/internal/system/log"
	"github.com/wso2/identity-customer-data-service/test/setup"
)

func TestRemovePathsRemovesNestedValuesAndThoseInArrays(t *testing.T) {
	values := map[string]interface{}{
		"tier":     "gold",
		"city":     "Kandy",
		"address":  map[string]interface{}{"zip": "20000", "city": "Kandy"},
		"contacts": []interface{}{map[string]interface{}{"phone": "1", "email": "a"}, "x"},
	}
	paths := pathsOf(constants.Traits, []string{"traits.tier", "traits.address.zip", "traits.contacts.phone",
		"traits.missing", "identity_attributes.city"})

	require.True(t, holdsAny(values, paths))
	require.True(t, removePaths(values, paths))

	assert.Equal(t, map[string]interface{}{
		"city":     "Kandy",
		"address":  map[string]interface{}{"city": "Kandy"},
		"contacts": []interface{}{map[string]interface{}{"email": "a"}, "x"},
	}, values)
	assert.False(t, holdsAny(values, paths))
	assert.False(t, removePaths(values, paths), "nothing is left to remove")
}

func TestHidePendingHidesOnlyTheAttributesOfTheOrganizationAndDoesNotChangeItsInput(t *testing.T) {
	SetPending([]Task{
		{Scope: constants.Traits, AttributeNames: []string{"traits.tier", "traits.address.zip"}},
		{Scope: constants.ApplicationData, ApplicationIdentifier: "app-1",
			AttributeNames: []string{"application_data.theme"}},
	}, func(Task) []string { return []string{"org-a"} })
	t.Cleanup(func() { SetPending(nil, nil) })

	address := map[string]interface{}{"zip": "20000", "city": "Kandy"}
	traits := map[string]interface{}{"tier": "gold", "address": address}
	appData := map[string]map[string]interface{}{"app-1": {"theme": "dark"}, "app-2": {"theme": "light"}}

	identity, hiddenTraits, hiddenAppData := HidePending("org-a", nil, traits, appData)

	assert.Nil(t, identity)
	assert.Equal(t, map[string]interface{}{"address": map[string]interface{}{"city": "Kandy"}}, hiddenTraits)
	assert.Equal(t, map[string]map[string]interface{}{"app-2": {"theme": "light"}}, hiddenAppData)
	assert.Equal(t, map[string]interface{}{"zip": "20000", "city": "Kandy"}, address, "the input is not changed")
	assert.Contains(t, traits, "tier")

	_, otherOrg, _ := HidePending("org-b", nil, traits, nil)
	assert.Equal(t, traits, otherOrg, "another organization has no pending purge")
}

func TestFilterOnPendingMatchesTheAttributeAndItsSubAttributes(t *testing.T) {
	SetPending([]Task{
		{Scope: constants.Traits, AttributeNames: []string{"traits.address"}},
		{Scope: constants.ApplicationData, ApplicationIdentifier: "app-1",
			AttributeNames: []string{"application_data.theme"}},
	}, func(Task) []string { return []string{"org-a"} })
	t.Cleanup(func() { SetPending(nil, nil) })

	for field, want := range map[string]bool{
		"traits.address":                  true,
		"traits.address.zip":              true,
		"traits.addresses":                false,
		"application_data.app-1.theme":    true,
		"application_data.app-2.theme":    false,
		"application_data.*.theme":        true,
		"application_data.*.theme.dark":   true,
		"application_data.theme":          true,
		"application_data.*.mode":         false,
		"application_data.mode":           false,
		"identity_attributes.address.zip": false,
	} {
		assert.Equal(t, want, FilterOnPending("org-a", field), field)
	}
	assert.False(t, FilterOnPending("org-b", "traits.address"))
}

func newPurgeDB(t *testing.T) {
	t.Helper()
	require.NoError(t, log.Init("ERROR"))
	testDB, err := setup.SetupTestSQLite()
	require.NoError(t, err)
	provider.SetTestDB(testDB.DB, database.TypeSQLite)
	t.Cleanup(func() {
		provider.SetTestDB(nil, "")
		testDB.Terminate()
	})
}

func TestCancelKeepsTheValuesOfTheAttributesReportedAgain(t *testing.T) {
	newPurgeDB(t)
	ctx := context.Background()
	_, err := Record(ctx, "org-a", "org-a", constants.IdentityAttributes, "",
		[]string{"identity_attributes.phone", "identity_attributes.nickname"})
	require.NoError(t, err)
	_, err = Record(ctx, "org-a", "org-a", constants.Traits, "", []string{"traits.phone"})
	require.NoError(t, err)

	require.NoError(t, Cancel(ctx, "org-a", constants.IdentityAttributes, []string{"identity_attributes.phone"}))

	pending, err := IsPending(ctx, "org-a", constants.IdentityAttributes, "", "identity_attributes.phone")
	require.NoError(t, err)
	assert.False(t, pending)
	pending, err = IsPending(ctx, "org-a", constants.IdentityAttributes, "", "identity_attributes.nickname")
	require.NoError(t, err)
	assert.True(t, pending)
	pending, err = IsPending(ctx, "org-a", constants.Traits, "", "traits.phone")
	require.NoError(t, err)
	assert.True(t, pending, "another scope is not cancelled")

	require.NoError(t, Cancel(ctx, "org-a", constants.IdentityAttributes, []string{"identity_attributes.nickname"}))
	tasks, err := TasksOfPrimaryOrg(ctx, "org-a")
	require.NoError(t, err)
	require.Len(t, tasks, 1, "a task with no attribute left is removed")
	assert.Equal(t, constants.Traits, tasks[0].Scope)
}

// TestCancelsAtOnceDoNotUndoEachOther covers two schema syncs that cancel different attributes of one purge at the
// same time: each cancel applies to what the other left, so neither cancelled attribute comes back.
func TestCancelsAtOnceDoNotUndoEachOther(t *testing.T) {
	newPurgeDB(t)
	ctx := context.Background()
	for round := 0; round < 20; round++ {
		task, err := Record(ctx, "org-a", "org-a", constants.IdentityAttributes, "",
			[]string{"identity_attributes.phone", "identity_attributes.nickname", "identity_attributes.city"})
		require.NoError(t, err)

		var cancels sync.WaitGroup
		for _, name := range []string{"identity_attributes.phone", "identity_attributes.nickname"} {
			cancels.Add(1)
			go func() {
				defer cancels.Done()
				assert.NoError(t, Cancel(ctx, "org-a", constants.IdentityAttributes, []string{name}))
			}()
		}
		cancels.Wait()

		tasks, err := TasksOfPrimaryOrg(ctx, "org-a")
		require.NoError(t, err)
		require.Len(t, tasks, 1)
		require.Equal(t, []string{"identity_attributes.city"}, tasks[0].AttributeNames, "round %d", round)
		require.NoError(t, Cancel(ctx, "org-a", constants.IdentityAttributes, []string{"identity_attributes.city"}))
		require.Empty(t, mustTasks(t, ctx), "round %d: %s", round, task.JobID)
	}
}

func mustTasks(t *testing.T, ctx context.Context) []Task {
	t.Helper()
	tasks, err := TasksOfPrimaryOrg(ctx, "org-a")
	require.NoError(t, err)
	return tasks
}
