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

package scripts

// The statements of the attribute purge: the tasks that record the values of deleted schema attributes still
// stored on profiles, and the walk that removes them.

const attributePurgeTaskColumns = `task_id, org_id, primary_org_id, scope, application_identifier, attribute_names,
	cursor_org_id, cursor_profile_id, lease_owner, lease_until, created_at`

// InsertAttributePurgeTask records the attributes of a scope whose values are to be removed.
var InsertAttributePurgeTask = newQuery("CDS-APG-01",
	`INSERT INTO attribute_purge_tasks (task_id, org_id, primary_org_id, scope, application_identifier,
	attribute_names, created_at) VALUES ($1, $2, $3, $4, $5, $6, $7)`)

// GetAttributePurgeTasksOfPrimaryOrg returns the tasks of every organization under a primary organization.
var GetAttributePurgeTasksOfPrimaryOrg = newQuery("CDS-APG-02",
	`SELECT `+attributePurgeTaskColumns+` FROM attribute_purge_tasks WHERE primary_org_id = $1 ORDER BY created_at`)

// GetAttributePurgeTasks returns every task. The table holds a row only while a purge is pending, so it is small.
var GetAttributePurgeTasks = newQuery("CDS-APG-03",
	`SELECT `+attributePurgeTaskColumns+` FROM attribute_purge_tasks ORDER BY created_at`)

// LockAttributePurgeTask locks a task until the transaction ends, so that one node at a time takes or renews
// its lease. The inbuilt database takes its write lock when the transaction begins, so it needs no row lock.
var LockAttributePurgeTask = newQuery("CDS-APG-04",
	`SELECT `+attributePurgeTaskColumns+` FROM attribute_purge_tasks WHERE task_id = $1 FOR UPDATE`,
	`SELECT `+attributePurgeTaskColumns+` FROM attribute_purge_tasks WHERE task_id = $1`)

// UpdateAttributePurgeTaskProgress sets the lease and the cursor of a task.
var UpdateAttributePurgeTaskProgress = newQuery("CDS-APG-05",
	`UPDATE attribute_purge_tasks SET lease_owner = $1, lease_until = $2, cursor_org_id = $3,
	cursor_profile_id = $4 WHERE task_id = $5`)

// DeleteAttributePurgeTask removes a task that is done or cancelled.
var DeleteAttributePurgeTask = newQuery("CDS-APG-06",
	`DELETE FROM attribute_purge_tasks WHERE task_id = $1`)

// UpdateAttributePurgeTaskNames sets the attributes of a task, when some of them are cancelled.
var UpdateAttributePurgeTaskNames = newQuery("CDS-APG-07",
	`UPDATE attribute_purge_tasks SET attribute_names = $1 WHERE task_id = $2`)

// ListProfilesForAttributePurge returns up to $3 profiles of org $1 after profile $2, in profile ID order. Merged
// profiles are included: their rows hold values too.
var ListProfilesForAttributePurge = newQuery("CDS-APG-08",
	`SELECT profile_id, traits, identity_attributes FROM profiles
	WHERE org_id = $1 AND profile_id > $2
	ORDER BY profile_id
	LIMIT $3`)

// ListApplicationDataForAttributePurge returns up to $4 application data rows of application $2 of the profiles
// of org $1 after profile $3, in profile ID order.
var ListApplicationDataForAttributePurge = newQuery("CDS-APG-09",
	`SELECT a.profile_id, a.application_data FROM application_data a
	JOIN profiles p ON p.profile_id = a.profile_id
	WHERE p.org_id = $1 AND a.app_id = $2 AND a.profile_id > $3
	ORDER BY a.profile_id
	LIMIT $4`)

// GetProfileAttributesForPurge reads the attributes of one profile, after its reference is locked.
var GetProfileAttributesForPurge = newQuery("CDS-APG-10",
	`SELECT traits, identity_attributes FROM profiles WHERE profile_id = $1 AND org_id = $2`)

// UpdateProfileAttributesForPurge writes back the attributes of one profile without the purged values. The update
// time is kept: the profile did not change for its users.
var UpdateProfileAttributesForPurge = newQuery("CDS-APG-11",
	`UPDATE profiles SET traits = $1, identity_attributes = $2 WHERE profile_id = $3 AND org_id = $4`)

// GetApplicationDataForPurge reads the application data of one application of one profile.
var GetApplicationDataForPurge = newQuery("CDS-APG-12",
	`SELECT application_data FROM application_data WHERE profile_id = $1 AND app_id = $2`)

// UpdateApplicationDataForPurge writes back the application data of one application without the purged values.
var UpdateApplicationDataForPurge = newQuery("CDS-APG-13",
	`UPDATE application_data SET application_data = $1 WHERE profile_id = $2 AND app_id = $3`)

// GetStaleIdentityClaimNames returns the names of the identity attributes the identity server no longer reports,
// before they are deleted. The %s is the NOT IN list.
var GetStaleIdentityClaimNames = newQuery("CDS-APG-14",
	`SELECT attribute_name FROM profile_schema WHERE org_id = $1 AND scope = 'identity_attributes'
	AND attribute_id NOT IN (%s)`)

// ProbeAttributePurgeTasks reads no row of the task table. It fails when the table does not exist, as on a
// database created before the table was added.
var ProbeAttributePurgeTasks = newQuery("CDS-APG-15",
	`SELECT task_id FROM attribute_purge_tasks WHERE task_id = $1`)
