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
	"errors"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wso2/identity-customer-data-service/internal/organization/scope"
)

type walkState struct {
	At int `json:"at,omitempty"`
}

// walk runs WalkOrgs over orgs from progress, with a step that saves its state once and fails in failAt. It
// returns the organizations it entered with their state, and the progress that each save stored.
func walk(t *testing.T, progress string, orgs []string, failAt string) ([]string, []string, error) {
	t.Helper()
	job := &Job{JobID: "job", Progress: progress}
	var entered, saved []string
	save := func(p string) (*Job, error) {
		saved = append(saved, p)
		job.Progress = p
		return job, nil
	}
	err := WalkOrgs(context.Background(), job, orgs, save,
		func(_ context.Context, orgID string, state walkState, saveState func(walkState) error) error {
			entered = append(entered, orgID+"@"+strconv.Itoa(state.At))
			if err := saveState(walkState{At: state.At + 1}); err != nil {
				return err
			}
			if orgID == failAt {
				return errors.New("boom")
			}
			return nil
		})
	return entered, saved, err
}

func TestWalkOrgsGoesInTheOrderOfTheIDsAndSavesTheNextOrganization(t *testing.T) {
	entered, saved, err := walk(t, "", []string{"c", "a", "b", "a"}, "")
	require.NoError(t, err)
	assert.Equal(t, []string{"a@0", "b@0", "c@0"}, entered, "sorted, once each, from the zero state")
	assert.Equal(t, []string{
		`{"org_id":"a","state":{"at":1}}`, `{"org_id":"b"}`,
		`{"org_id":"b","state":{"at":1}}`, `{"org_id":"c"}`,
		`{"org_id":"c","state":{"at":1}}`,
	}, saved)
}

func TestWalkOrgsResumesInTheOrganizationItStoppedInWithItsState(t *testing.T) {
	entered, saved, err := walk(t, "", []string{"a", "b", "c"}, "b")
	require.Error(t, err)
	assert.Equal(t, []string{"a@0", "b@0"}, entered)
	last := saved[len(saved)-1]
	assert.Equal(t, `{"org_id":"b","state":{"at":1}}`, last)

	entered, _, err = walk(t, last, []string{"a", "b", "c"}, "")
	require.NoError(t, err)
	assert.Equal(t, []string{"b@1", "c@0"}, entered, "the saved state is given only in the organization it is for")
}

func TestWalkOrgsSkipsAnOrganizationThatWasRemovedWhereItStopped(t *testing.T) {
	entered, _, err := walk(t, `{"org_id":"b","state":{"at":4}}`, []string{"a", "c"}, "")
	require.NoError(t, err)
	assert.Equal(t, []string{"c@0"}, entered)
}

func TestWalkOrgsRejectsAProgressItCannotRead(t *testing.T) {
	_, _, err := walk(t, `not json`, []string{"a"}, "")
	assert.Error(t, err)
}

func TestAPayloadKeepsItsActionScopeAndResource(t *testing.T) {
	type resource struct {
		Names []string `json:"names"`
	}
	encoded, err := NewPayload("purge_things", scope.Subtree, resource{Names: []string{"x"}})
	require.NoError(t, err)
	assert.JSONEq(t, `{"action":"purge_things","scope":{"self":true,"child_orgs":{"mode":"all"}},`+
		`"resource":{"names":["x"]}}`, encoded)

	payload, err := PayloadOf(Job{Payload: encoded})
	require.NoError(t, err)
	assert.Equal(t, "purge_things", payload.Action)
	assert.Equal(t, scope.Subtree, payload.ScopeOrDefault())
	var got resource
	require.NoError(t, payload.ResourceAs(&got))
	assert.Equal(t, []string{"x"}, got.Names)

	bare, err := NewPayload("reconcile_things", scope.Self, nil)
	require.NoError(t, err)
	assert.JSONEq(t, `{"action":"reconcile_things","scope":{"self":true}}`, bare, "no resource is written")
	none, err := PayloadOf(Job{Payload: `{"action":"old"}`})
	require.NoError(t, err)
	assert.Equal(t, scope.Subtree, none.ScopeOrDefault(), "a payload without a scope reaches the subtree")
}

func TestScopeRequestsReadTheScopeOfEachJobRelativeToItsInitiator(t *testing.T) {
	self, err := NewPayload("a", scope.Self, nil)
	require.NoError(t, err)
	requests, err := ScopeRequests([]Job{
		{JobID: "1", InitiatorOrgID: "S2", Payload: self},
		{JobID: "2", InitiatorOrgID: "P", Payload: `{"action":"old"}`},
	})
	require.NoError(t, err)
	assert.Equal(t, []scope.Request{
		{InitiatorOrgID: "S2", Scope: scope.Self},
		{InitiatorOrgID: "P", Scope: scope.Subtree},
	}, requests, "a job without a scope reaches the subtree of its initiator")

	_, err = ScopeRequests([]Job{{JobID: "bad", Payload: "not json"}})
	assert.Error(t, err)
}
