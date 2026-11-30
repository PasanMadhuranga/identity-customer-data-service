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
package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wso2/identity-customer-data-service/internal/profile/model"
)

// newPutEnv is the environment of the PUT tests: an email identity attribute in the schema, and the caller a system
// application, so that the response is not filtered.
func newPutEnv(t *testing.T) *profileHandlerEnv {
	t.Helper()
	env := newSyncEnv(t)
	env.markConsoleSystemApp(t)
	return env
}

func (e *profileHandlerEnv) put(t *testing.T, profileID, body string) *httptest.ResponseRecorder {
	t.Helper()
	return e.call(t, e.h.UpdateProfile, http.MethodPut, e.auth.ValidToken, "", body, profileIDOf(profileID))
}

func (e *profileHandlerEnv) stored(t *testing.T, profileID string) *model.ProfileResponse {
	t.Helper()
	profile, err := e.svc.GetProfile(e.ctx, profileID, e.orgID)
	require.NoError(t, err)
	return profile
}

// The user, email and city of the profile that createLinkedProfile stores.
const (
	linkedUserID = "u-1"
	linkedEmail  = "a@b.c"
	linkedCity   = "Colombo"
)

// createLinkedProfile stores a profile of linkedUserID with an email from the identity provider.
func (e *profileHandlerEnv) createLinkedProfile(t *testing.T) *model.ProfileResponse {
	t.Helper()
	created, err := e.svc.CreateProfile(e.ctx, model.ProfileRequest{
		UserID:             linkedUserID,
		IdentityAttributes: map[string]interface{}{"email": linkedEmail},
		Traits:             map[string]interface{}{"city": linkedCity},
	}, e.orgID)
	require.NoError(t, err)
	return created
}

// Only a link or the identity server sync sets the user ID of a profile, so a PUT cannot set, change or clear it.
func TestUpdateProfileRefusesAUserID(t *testing.T) {
	env := newPutEnv(t)
	anonymous := env.createProfile(t, "Kandy")
	linked := env.createLinkedProfile(t)

	for name, attempt := range map[string]struct{ profileID, body, wantUserID string }{
		"setting the user of another profile": {anonymous.ProfileID,
			`{"user_id":"u-1","traits":{"city":"Galle"}}`, ""},
		"clearing the user of a linked profile": {linked.ProfileID,
			`{"user_id":"","traits":{"city":"Galle"}}`, "u-1"},
		"changing the user of a linked profile": {linked.ProfileID,
			`{"user_id":"u-2","traits":{"city":"Galle"}}`, "u-1"},
	} {
		t.Run(name, func(t *testing.T) {
			recorder := env.put(t, attempt.profileID, attempt.body)

			assert.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
			got := env.stored(t, attempt.profileID)
			assert.Equal(t, attempt.wantUserID, got.UserID, "the user ID is unchanged")
			assert.NotEqual(t, "Galle", got.Traits["city"], "nothing else in the request is written")
		})
	}
}

// The identity attributes of a profile linked to a user come from the identity provider, as with PATCH.
func TestUpdateProfileRefusesTheIdentityAttributesOfALinkedProfile(t *testing.T) {
	env := newPutEnv(t)
	linked := env.createLinkedProfile(t)

	recorder := env.put(t, linked.ProfileID, `{"identity_attributes":{"email":"x@y.z"},"traits":{"city":"Galle"}}`)

	assert.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
	assert.Contains(t, recorder.Body.String(), "Identity attributes cannot be updated")
	got := env.stored(t, linked.ProfileID)
	assert.Equal(t, "a@b.c", got.IdentityAttributes["email"])
	assert.Equal(t, "Colombo", got.Traits["city"])
}

// A PUT that leaves out the identity attributes of a linked profile keeps them, and keeps its user.
func TestUpdateProfileKeepsTheUserAndIdentityAttributesOfALinkedProfile(t *testing.T) {
	env := newPutEnv(t)
	linked := env.createLinkedProfile(t)

	for name, body := range map[string]string{
		"no identity attributes":          `{"traits":{"city":"Galle"}}`,
		"an empty identity attribute set": `{"identity_attributes":{},"traits":{"city":"Galle"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			recorder := env.put(t, linked.ProfileID, body)

			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			got := env.stored(t, linked.ProfileID)
			assert.Equal(t, "u-1", got.UserID)
			assert.Equal(t, "a@b.c", got.IdentityAttributes["email"])
			assert.Equal(t, "Galle", got.Traits["city"], "the traits are replaced")
		})
	}
}

// An anonymous profile has no identity provider, so a PUT replaces its identity attributes, as PATCH does.
func TestUpdateProfileReplacesTheIdentityAttributesOfAnAnonymousProfile(t *testing.T) {
	env := newPutEnv(t)
	anonymous := env.createProfile(t, "Kandy")

	recorder := env.put(t, anonymous.ProfileID, `{"identity_attributes":{"email":"x@y.z"},"traits":{"city":"Galle"}}`)

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	got := env.stored(t, anonymous.ProfileID)
	assert.Empty(t, got.UserID)
	assert.Equal(t, "x@y.z", got.IdentityAttributes["email"])
	assert.Equal(t, "Galle", got.Traits["city"])
}

// A PUT of a merged profile writes its master, and keeps the user and the identity attributes of the master.
func TestUpdateProfileOfAMergedProfileKeepsTheUserOfItsMaster(t *testing.T) {
	env := newPutEnv(t)
	master := env.createLinkedProfile(t)
	child := env.createProfile(t, "Kandy")
	env.mergeInto(t, master, child)

	recorder := env.put(t, child.ProfileID, `{"traits":{"city":"Galle"}}`)

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	got := env.stored(t, master.ProfileID)
	assert.Equal(t, "u-1", got.UserID)
	assert.Equal(t, "a@b.c", got.IdentityAttributes["email"])
	assert.Equal(t, "Galle", got.Traits["city"], "the write goes to the master")
}
