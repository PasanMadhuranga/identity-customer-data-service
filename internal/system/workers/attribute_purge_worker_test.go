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

package workers

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wso2/identity-customer-data-service/internal/profile_schema/purge"
	schemaStore "github.com/wso2/identity-customer-data-service/internal/profile_schema/store"
	"github.com/wso2/identity-customer-data-service/internal/system/cache"
	"github.com/wso2/identity-customer-data-service/internal/system/config"
	"github.com/wso2/identity-customer-data-service/internal/system/constants"
	"github.com/wso2/identity-customer-data-service/internal/system/jobs"
)

// purgeProfile stores a profile of an organization with traits, and the reference row a write locks.
func purgeProfile(t *testing.T, db *sql.DB, orgID, profileID, traits string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO profiles (profile_id, org_id, traits, identity_attributes, created_at, updated_at,
		location) VALUES (?, ?, ?, '{}', ?, ?, '')`, profileID, orgID, traits, time.Unix(1000, 0).UTC(),
		time.Unix(1000, 0).UTC())
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO profile_reference (profile_id, org_id, profile_status, reference_reason)
		VALUES (?, ?, 'REFERENCE_PROFILE', '')`, profileID, orgID)
	require.NoError(t, err)
}

func traitsOf(t *testing.T, db *sql.DB, profileID string) map[string]interface{} {
	t.Helper()
	var raw string
	require.NoError(t, db.QueryRow(`SELECT traits FROM profiles WHERE profile_id = ?`, profileID).Scan(&raw))
	traits := map[string]interface{}{}
	require.NoError(t, json.Unmarshal([]byte(raw), &traits))
	return traits
}

func pendingTasks(t *testing.T, db *sql.DB) int {
	t.Helper()
	var count int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM background_jobs WHERE status <> 'done'`).Scan(&count))
	return count
}

// TestPurgeRemovesTheValuesOfDeletedAttributesFromEveryOrganizationOfTheTree covers a trait and a sub-attribute
// deleted in the primary organization, and application data of one application. The values go from every
// profile of the tree, merged profiles included; the other values and the update time stay, and a sub
// organization that defines a trait of the same name keeps its values.
func TestPurgeRemovesTheValuesOfDeletedAttributesFromEveryOrganizationOfTheTree(t *testing.T) {
	db := candidateWorkerDB(t)
	ctx := context.Background()
	_, err := db.Exec(`INSERT INTO organizations (org_id, org_handle, primary_org_id, status)
		VALUES ('org-sub', 'sub', ?, 'ACTIVE'), ('org-zsub', 'zsub', ?, 'ACTIVE')`, tenantOrg.ID, tenantOrg.ID)
	require.NoError(t, err)
	schemaAttribute(t, db, "traits.city", "string", "")
	_, err = db.Exec(`INSERT INTO profile_schema (attribute_id, org_id, attribute_name, display_name, value_type,
		merge_strategy, application_identifier, mutability, scope) VALUES ('attr-sub-tier', 'org-sub',
		'traits.tier', 'tier', 'string', 'overwrite', '', 'readWrite', 'traits')`)
	require.NoError(t, err)

	purgeProfile(t, db, tenantOrg.ID, "p1", `{"tier":"gold","city":"Kandy","address":{"zip":"1","line":"a"}}`)
	purgeProfile(t, db, tenantOrg.ID, "p2", `{"city":"Galle"}`)
	purgeProfile(t, db, tenantOrg.ID, "p3", `{"tier":"silver"}`)
	_, err = db.Exec(`UPDATE profile_reference SET profile_status = 'MERGED_TO', reference_profile_id = 'p1'
		WHERE profile_id = 'p3'`)
	require.NoError(t, err)
	purgeProfile(t, db, "org-sub", "s1", `{"tier":"bronze"}`)
	purgeProfile(t, db, "org-zsub", "z1", `{"tier":"bronze","city":"Matara"}`)
	_, err = db.Exec(`INSERT INTO application_data (profile_id, app_id, application_data) VALUES
		('p1', 'app-1', '{"app_specific_data":{"theme":"dark","lang":"en"}}'),
		('p1', 'app-2', '{"app_specific_data":{"theme":"light"}}')`)
	require.NoError(t, err)

	_, err = purge.Record(ctx, tenantOrg.ID, tenantOrg.ID, constants.Traits, "",
		[]string{"traits.tier", "traits.address.zip"})
	require.NoError(t, err)
	_, err = purge.Record(ctx, tenantOrg.ID, tenantOrg.ID, constants.ApplicationData, "app-1",
		[]string{"application_data.theme"})
	require.NoError(t, err)

	jobs.RunOnce(ctx)

	assert.Equal(t, map[string]interface{}{"city": "Kandy", "address": map[string]interface{}{"line": "a"}},
		traitsOf(t, db, "p1"))
	assert.Equal(t, map[string]interface{}{"city": "Galle"}, traitsOf(t, db, "p2"))
	assert.Empty(t, traitsOf(t, db, "p3"), "a merged profile is purged too")
	assert.Equal(t, map[string]interface{}{"tier": "bronze"}, traitsOf(t, db, "s1"),
		"the sub organization defines its own tier")
	assert.Equal(t, map[string]interface{}{"city": "Matara"}, traitsOf(t, db, "z1"))

	var app1, app2 string
	require.NoError(t, db.QueryRow(`SELECT application_data FROM application_data WHERE profile_id = 'p1'
		AND app_id = 'app-1'`).Scan(&app1))
	require.NoError(t, db.QueryRow(`SELECT application_data FROM application_data WHERE profile_id = 'p1'
		AND app_id = 'app-2'`).Scan(&app2))
	assert.JSONEq(t, `{"app_specific_data":{"lang":"en"}}`, app1)
	assert.JSONEq(t, `{"app_specific_data":{"theme":"light"}}`, app2, "another application keeps its data")

	var updated time.Time
	require.NoError(t, db.QueryRow(`SELECT updated_at FROM profiles WHERE profile_id = 'p1'`).Scan(&updated))
	assert.True(t, updated.Equal(time.Unix(1000, 0)), "a purge is not an update of the profile")
	assert.Zero(t, pendingTasks(t, db))
}

// TestPurgeResumesFromItsCursor covers a node that stopped after the first profiles: the next run starts after
// the stored cursor and does not read the profiles before it again.
func TestPurgeResumesFromItsCursor(t *testing.T) {
	db := candidateWorkerDB(t)
	ctx := context.Background()
	purgeProfile(t, db, tenantOrg.ID, "p1", `{"tier":"gold"}`)
	purgeProfile(t, db, tenantOrg.ID, "p2", `{"tier":"gold"}`)
	task, err := purge.Record(ctx, tenantOrg.ID, tenantOrg.ID, constants.Traits, "", []string{"traits.tier"})
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE background_jobs SET progress = ?, status = 'running', lease_owner = 'node-gone',
		lease_until = ? WHERE job_id = ?`, `{"org_id":"`+tenantOrg.ID+`","state":{"profile_id":"p1"}}`,
		time.Now().UTC().Add(-time.Minute), task.JobID)
	require.NoError(t, err)

	jobs.RunOnce(ctx)

	assert.Equal(t, map[string]interface{}{"tier": "gold"}, traitsOf(t, db, "p1"), "before the cursor")
	assert.Empty(t, traitsOf(t, db, "p2"))
	assert.Zero(t, pendingTasks(t, db))
}

// TestPurgeLeavesATaskAnotherNodeHolds covers two nodes: the one without the lease does nothing.
func TestPurgeLeavesATaskAnotherNodeHolds(t *testing.T) {
	db := candidateWorkerDB(t)
	ctx := context.Background()
	purgeProfile(t, db, tenantOrg.ID, "p1", `{"tier":"gold"}`)
	task, err := purge.Record(ctx, tenantOrg.ID, tenantOrg.ID, constants.Traits, "", []string{"traits.tier"})
	require.NoError(t, err)
	_, err = jobs.Claim(ctx, jobs.Job{JobID: task.JobID}, false, "node-2", time.Now().UTC(), time.Minute)
	require.NoError(t, err)

	jobs.RunOnce(ctx)

	assert.Equal(t, map[string]interface{}{"tier": "gold"}, traitsOf(t, db, "p1"))
	assert.Equal(t, 1, pendingTasks(t, db))
}

// TestAWakeStartsThePurgeOfTheRunningWorker covers the worker as the server runs it: a delete wakes it, it
// removes the values without waiting for its next check, and it stops on shutdown.
func TestAWakeStartsThePurgeOfTheRunningWorker(t *testing.T) {
	db := candidateWorkerDB(t)
	ctx := context.Background()
	purgeProfile(t, db, tenantOrg.ID, "p1", `{"tier":"gold","city":"Kandy"}`)
	StartBackgroundJobWorker()
	t.Cleanup(func() {
		stopCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		require.NoError(t, StopBackgroundJobWorker(stopCtx))
	})

	_, err := purge.Record(ctx, tenantOrg.ID, tenantOrg.ID, constants.Traits, "", []string{"traits.tier"})
	require.NoError(t, err)
	jobs.Wake()

	require.Eventually(t, func() bool { return pendingTasks(t, db) == 0 }, 5*time.Second, 20*time.Millisecond)
	assert.Equal(t, map[string]interface{}{"city": "Kandy"}, traitsOf(t, db, "p1"))
}

// TestTwoNodesPurgingTheSameTaskAtOnce covers two nodes woken by the same delete: the lease lets one work on the
// task, each profile ends up purged, and the task is finished once.
func TestTwoNodesPurgingTheSameTaskAtOnce(t *testing.T) {
	db := candidateWorkerDB(t)
	ctx := context.Background()
	const profiles = 2*attributePurgeBatchSize + 100
	tx, err := db.Begin()
	require.NoError(t, err)
	for i := 0; i < profiles; i++ {
		id := fmt.Sprintf("p%04d", i)
		_, err = tx.Exec(`INSERT INTO profiles (profile_id, org_id, traits, identity_attributes, location)
			VALUES (?, ?, '{"tier":"gold","city":"Kandy"}', '{}', '')`, id, tenantOrg.ID)
		require.NoError(t, err)
		_, err = tx.Exec(`INSERT INTO profile_reference (profile_id, org_id, profile_status, reference_reason)
			VALUES (?, ?, 'REFERENCE_PROFILE', '')`, id, tenantOrg.ID)
		require.NoError(t, err)
	}
	require.NoError(t, tx.Commit())
	_, err = purge.Record(ctx, tenantOrg.ID, tenantOrg.ID, constants.Traits, "", []string{"traits.tier"})
	require.NoError(t, err)

	var nodes sync.WaitGroup
	for range 2 {
		nodes.Add(1)
		go func() {
			defer nodes.Done()
			jobs.RunOnce(ctx)
		}()
	}
	nodes.Wait()

	var left int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM profiles WHERE traits LIKE '%tier%'`).Scan(&left))
	assert.Zero(t, left)
	var kept int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM profiles WHERE traits LIKE '%Kandy%'`).Scan(&kept))
	assert.Equal(t, profiles, kept)
	assert.Zero(t, pendingTasks(t, db))
}

// identityProfiles stores profiles of the tenant with an identity attribute the identity server reports.
func identityProfiles(t *testing.T, db *sql.DB, count int) {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	for i := 0; i < count; i++ {
		id := fmt.Sprintf("p%05d", i)
		_, err = tx.Exec(`INSERT INTO profiles (profile_id, org_id, traits, identity_attributes, location)
			VALUES (?, ?, '{}', '{"phone":"111","email":"a@b.c"}', '')`, id, tenantOrg.ID)
		require.NoError(t, err)
		_, err = tx.Exec(`INSERT INTO profile_reference (profile_id, org_id, profile_status, reference_reason)
			VALUES (?, ?, 'REFERENCE_PROFILE', '')`, id, tenantOrg.ID)
		require.NoError(t, err)
	}
	require.NoError(t, tx.Commit())
}

// profilesHolding counts the profiles whose identity attributes hold the key.
func profilesHolding(t *testing.T, db *sql.DB, key string) int {
	t.Helper()
	var count int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM profiles WHERE identity_attributes LIKE ?`,
		`%"`+key+`"%`).Scan(&count))
	return count
}

// TestABatchStopsAtTheNextProfileOnceTheTaskIsCancelled covers a cancel that commits while a batch runs: the
// rows the batch reaches afterwards keep their values, and only the attributes still purged are removed.
func TestABatchStopsAtTheNextProfileOnceTheTaskIsCancelled(t *testing.T) {
	db := candidateWorkerDB(t)
	ctx := context.Background()
	identityProfiles(t, db, 3)
	task, err := purge.Record(ctx, tenantOrg.ID, tenantOrg.ID, constants.IdentityAttributes, "",
		[]string{"identity_attributes.phone", "identity_attributes.email"})
	require.NoError(t, err)
	names := task.AttributeNames

	require.NoError(t, purge.Cancel(ctx, tenantOrg.ID, constants.IdentityAttributes,
		[]string{"identity_attributes.phone"}))
	batch, err := purge.PurgeBatch(ctx, task, tenantOrg.ID, names, "", attributePurgeBatchSize)
	require.NoError(t, err)
	assert.Equal(t, 3, batch.Changed)
	assert.Equal(t, 3, profilesHolding(t, db, "phone"), "a cancelled attribute stays")
	assert.Zero(t, profilesHolding(t, db, "email"))

	_, err = db.Exec(`UPDATE profiles SET identity_attributes = '{"phone":"111","email":"a@b.c"}'`)
	require.NoError(t, err)
	require.NoError(t, purge.Cancel(ctx, tenantOrg.ID, constants.IdentityAttributes,
		[]string{"identity_attributes.email"}))
	_, err = purge.PurgeBatch(ctx, task, tenantOrg.ID, names, "", attributePurgeBatchSize)
	require.ErrorIs(t, err, purge.ErrTaskStopped)
	assert.Equal(t, 3, profilesHolding(t, db, "email"), "the task is gone")
}

// TestNoProfileLosesItsValueAfterTheCancelCommits runs a purge and cancels it while it runs, as the identity
// server does when it reports an attribute again: once the cancel has returned, no more values are removed. The
// purge is held after its first batch, so the cancel always lands while batches remain.
func TestNoProfileLosesItsValueAfterTheCancelCommits(t *testing.T) {
	db := candidateWorkerDB(t)
	ctx := context.Background()
	identityProfiles(t, db, 3*attributePurgeBatchSize)
	_, err := purge.Record(ctx, tenantOrg.ID, tenantOrg.ID, constants.IdentityAttributes, "",
		[]string{"identity_attributes.phone"})
	require.NoError(t, err)

	held, release := make(chan struct{}), make(chan struct{})
	var hold, releaseOnce sync.Once
	afterAttributePurgeBatch = func() {
		hold.Do(func() {
			close(held)
			<-release
		})
	}
	t.Cleanup(func() { afterAttributePurgeBatch = func() {} })
	done := make(chan struct{})
	go func() {
		defer close(done)
		jobs.RunOnce(ctx)
	}()
	resume := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(func() {
		resume()
		<-done
	})

	select {
	case <-held:
	case <-time.After(10 * time.Second):
		t.Fatal("the purge did not finish its first batch")
	}
	require.NoError(t, purge.Cancel(ctx, tenantOrg.ID, constants.IdentityAttributes,
		[]string{"identity_attributes.phone"}))
	afterCancel := profilesHolding(t, db, "phone")
	resume()
	<-done

	assert.Equal(t, 2*attributePurgeBatchSize, afterCancel, "the cancel came after the first batch only")
	assert.Equal(t, afterCancel, profilesHolding(t, db, "phone"))
	assert.Zero(t, pendingTasks(t, db))
}

// TestThePurgeDoesNotTrustAStaleSchemaCache covers a delete made on another node: the schema cache of this node
// still holds the attribute, and the purge must not take it as defined and skip the organization.
func TestThePurgeDoesNotTrustAStaleSchemaCache(t *testing.T) {
	db := candidateWorkerDB(t)
	ctx := context.Background()
	enabled, disabled := true, false
	cm, err := cache.Initialize(config.CacheConfig{Enabled: &enabled})
	require.NoError(t, err)
	schemaStore.InitializeCache(cm)
	t.Cleanup(func() {
		off, err := cache.Initialize(config.CacheConfig{Enabled: &disabled})
		require.NoError(t, err)
		schemaStore.InitializeCache(off)
	})
	schemaAttribute(t, db, "traits.tier", "string", "")
	cached, err := schemaStore.GetProfileSchemaAttributesForOrg(ctx, tenantOrg.ID)
	require.NoError(t, err)
	require.Len(t, cached, 1, "the attribute is cached on this node")
	purgeProfile(t, db, tenantOrg.ID, "p1", `{"tier":"gold","city":"Kandy"}`)

	// Another node deletes the attribute and records the purge; the cache of this node does not hear of it.
	_, err = db.Exec(`DELETE FROM profile_schema WHERE attribute_name = 'traits.tier'`)
	require.NoError(t, err)
	_, err = purge.Record(ctx, tenantOrg.ID, tenantOrg.ID, constants.Traits, "", []string{"traits.tier"})
	require.NoError(t, err)

	jobs.RunOnce(ctx)

	assert.Equal(t, map[string]interface{}{"city": "Kandy"}, traitsOf(t, db, "p1"))
}

// TestThePurgeRemovesTheBlockingKeysOfTheDeletedAttribute covers the identity resolution index, which holds the
// values too: the keys of the deleted attribute go, the keys of other attributes stay, and so do the keys of an
// organization that defines its own attribute of that name.
func TestThePurgeRemovesTheBlockingKeysOfTheDeletedAttribute(t *testing.T) {
	db := candidateWorkerDB(t)
	ctx := context.Background()
	_, err := db.Exec(`INSERT INTO organizations (org_id, org_handle, primary_org_id, status)
		VALUES ('org-sub', 'sub', ?, 'ACTIVE')`, tenantOrg.ID)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO profile_schema (attribute_id, org_id, attribute_name, display_name, value_type,
		merge_strategy, application_identifier, mutability, scope) VALUES ('attr-sub-tier', 'org-sub',
		'traits.tier', 'tier', 'string', 'overwrite', '', 'readWrite', 'traits')`)
	require.NoError(t, err)
	purgeProfile(t, db, tenantOrg.ID, "p1", `{"tier":"gold","city":"Kandy"}`)
	purgeProfile(t, db, "org-sub", "s1", `{"tier":"bronze"}`)
	for _, key := range []struct{ profile, org, attribute, value string }{
		{"p1", tenantOrg.ID, "traits.tier", "gold"},
		{"p1", tenantOrg.ID, "traits.city", "kandy"},
		{"s1", "org-sub", "traits.tier", "bronze"},
	} {
		_, err = db.Exec(`INSERT INTO blocking_keys (profile_id, attribute_name, key_value, org_id)
			VALUES (?, ?, ?, ?)`,
			key.profile, key.attribute, key.value, key.org)
		require.NoError(t, err)
	}
	_, err = purge.Record(ctx, tenantOrg.ID, tenantOrg.ID, constants.Traits, "", []string{"traits.tier"})
	require.NoError(t, err)

	jobs.RunOnce(ctx)

	keys := map[string]bool{}
	rows, err := db.Query(`SELECT org_id, attribute_name, key_value FROM blocking_keys`)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var org, attribute, value string
		require.NoError(t, rows.Scan(&org, &attribute, &value))
		keys[org+"|"+attribute+"|"+value] = true
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, map[string]bool{
		tenantOrg.ID + "|traits.city|kandy": true,
		"org-sub|traits.tier|bronze":        true,
	}, keys)
}

// TestASubOrganizationWithItsOwnAttributeKeepsShowingItsValues covers a purge of the primary organization's trait
// while a sub organization defines its own trait of that name. The purge keeps the sub organization's values, so
// its reads and filters must keep showing them; the primary organization's are hidden.
func TestASubOrganizationWithItsOwnAttributeKeepsShowingItsValues(t *testing.T) {
	db := candidateWorkerDB(t)
	ctx := context.Background()
	_, err := db.Exec(`INSERT INTO organizations (org_id, org_handle, primary_org_id, status)
		VALUES ('org-sub', 'sub', ?, 'ACTIVE'), ('org-other', 'other', ?, 'ACTIVE')`, tenantOrg.ID, tenantOrg.ID)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO profile_schema (attribute_id, org_id, attribute_name, display_name, value_type,
		merge_strategy, application_identifier, mutability, scope) VALUES ('attr-sub-tier', 'org-sub',
		'traits.tier', 'tier', 'string', 'overwrite', '', 'readWrite', 'traits')`)
	require.NoError(t, err)
	task, err := purge.Record(ctx, tenantOrg.ID, tenantOrg.ID, constants.Traits, "", []string{"traits.tier"})
	require.NoError(t, err)
	t.Cleanup(func() { purge.SetPending(nil, nil) })

	job, err := jobs.OfTree(ctx, tenantOrg.ID, purge.JobType)
	require.NoError(t, err)
	require.Len(t, job, 1)
	attributePurgeHandler{}.Refresh(ctx, job)

	traits := map[string]interface{}{"tier": "gold", "city": "Kandy"}
	for orgID, want := range map[string]map[string]interface{}{
		tenantOrg.ID: {"city": "Kandy"},
		"org-other":  {"city": "Kandy"},
		"org-sub":    {"tier": "gold", "city": "Kandy"},
	} {
		_, got, _ := purge.HidePending(orgID, nil, traits, nil)
		assert.Equal(t, want, got, orgID)
	}
	assert.True(t, purge.FilterOnPending(tenantOrg.ID, "traits.tier"))
	assert.False(t, purge.FilterOnPending("org-sub", "traits.tier"), "%s", task.JobID)
}
