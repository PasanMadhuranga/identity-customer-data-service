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
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wso2/identity-customer-data-service/internal/profile/model"
	"github.com/wso2/identity-customer-data-service/internal/system/constants"
	errors2 "github.com/wso2/identity-customer-data-service/internal/system/errors"
)

func (e *profileHandlerEnv) link(t *testing.T, profileID, userID string) *httptest.ResponseRecorder {
	t.Helper()
	return e.call(t, e.h.LinkProfile, http.MethodPost, e.auth.ValidToken, "",
		fmt.Sprintf(`{"profile_id":%q,"user_id":%q}`, profileID, userID), nil)
}

func TestLinkProfileMakesTheAnonymousProfilePermanentForAUserWithoutOne(t *testing.T) {
	env := newSyncEnv(t)
	env.addUsernameAttribute(t)
	fake := &userClaimsIDP{claims: idpClaims("idp@b.c"), found: true}
	installUserClaimsIDP(t, fake)
	anonymous := env.createProfile(t, "Colombo")

	recorder := env.link(t, anonymous.ProfileID, "u-1")

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	assert.JSONEq(t, fmt.Sprintf(`{"profile_id":%q,"user_id":"u-1"}`, anonymous.ProfileID), recorder.Body.String())
	assert.Equal(t, [][2]string{{env.handle, "u-1"}}, fake.calls)
	linked, err := env.svc.GetProfile(env.ctx, anonymous.ProfileID, env.orgID)
	require.NoError(t, err)
	assert.Equal(t, "u-1", linked.UserID)
	assert.Equal(t, "idp@b.c", linked.IdentityAttributes["email"])
	assert.Equal(t, "kim", linked.IdentityAttributes["username"])
	assert.Equal(t, "Colombo", linked.Traits["city"], "the anonymous activity is kept")
}

func TestLinkProfileReportsAUserTheIdentityProviderDoesNotHave(t *testing.T) {
	env := newSyncEnv(t)
	installUserClaimsIDP(t, &userClaimsIDP{found: false})
	anonymous := env.createProfile(t, "Colombo")

	recorder := env.link(t, anonymous.ProfileID, "unknown-user")

	require.Equal(t, http.StatusNotFound, recorder.Code, recorder.Body.String())
	assert.Contains(t, recorder.Body.String(), errors2.LinkUserNotFound.Code)
	assert.Contains(t, recorder.Body.String(), errors2.LinkUserNotFound.Message)
	assertStillAnonymous(t, env, anonymous.ProfileID)
}

func TestLinkProfileReportsAUserItCannotVerify(t *testing.T) {
	env := newSyncEnv(t)
	installUserClaimsIDP(t, &userClaimsIDP{err: errors.New("unreachable")})
	anonymous := env.createProfile(t, "Colombo")

	recorder := env.link(t, anonymous.ProfileID, "u-1")

	require.Equal(t, http.StatusInternalServerError, recorder.Code, recorder.Body.String())
	assert.NotContains(t, recorder.Body.String(), errors2.LinkUserNotFound.Code,
		"a user that cannot be read is not reported as missing")
	assertStillAnonymous(t, env, anonymous.ProfileID)
	assert.Nil(t, env.findUser(t, "u-1"))
}

func TestLinkProfileFetchesNothingForAUserWithAPermanentProfile(t *testing.T) {
	env := newSyncEnv(t)
	env.sync(t, adminAuthorization(), env.event(constants.AddUserEvent, "u-1", emailClaim("idp@b.c")))
	fake := &userClaimsIDP{claims: idpClaims("other@b.c"), found: true}
	installUserClaimsIDP(t, fake)
	anonymous := env.createProfile(t, "Colombo")

	recorder := env.link(t, anonymous.ProfileID, "u-1")

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	assert.Empty(t, fake.calls)
}

func TestLinkProfileRefusesAProfileThatAnotherUserGotDuringTheFetch(t *testing.T) {
	env := newSyncEnv(t)
	anonymous := env.createProfile(t, "Colombo")
	fake := &userClaimsIDP{claims: idpClaims("idp@b.c"), found: true}
	fake.onFetch = func() {
		_, err := env.svc.LinkProfile(env.ctx, anonymous.ProfileID, env.orgID, model.ProfileRequest{UserID: "u-2"})
		require.NoError(t, err)
	}
	installUserClaimsIDP(t, fake)

	recorder := env.link(t, anonymous.ProfileID, "u-1")

	require.Equal(t, http.StatusConflict, recorder.Code, recorder.Body.String())
	assert.Contains(t, recorder.Body.String(), errors2.ProfileAlreadyLinked.Code)
	stored, err := env.svc.GetProfile(env.ctx, anonymous.ProfileID, env.orgID)
	require.NoError(t, err)
	assert.Equal(t, "u-2", stored.UserID, "the first link is kept")
}

func TestLinkProfileWithAFetchDoesNotLogTheUserIDAboveDebug(t *testing.T) {
	env := newSyncEnv(t)
	const user = "user-c41d09"
	for name, fake := range map[string]*userClaimsIDP{
		"fetched":   {claims: idpClaims("idp@b.c"), found: true},
		"not found": {found: false},
		"failed":    {err: errors.New("unreachable")},
	} {
		t.Run(name, func(t *testing.T) {
			installUserClaimsIDP(t, fake)
			anonymous := env.createProfile(t, "Colombo")
			read := captureAppLog(t)

			env.link(t, anonymous.ProfileID, user)

			assertLogValues(t, read(), nil, []string{user})
		})
	}
}

func assertStillAnonymous(t *testing.T, env *profileHandlerEnv, profileID string) {
	t.Helper()
	stored, err := env.svc.GetProfile(env.ctx, profileID, env.orgID)
	require.NoError(t, err)
	assert.Empty(t, stored.UserID, "the anonymous profile stays anonymous")
}
