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
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	schemaModel "github.com/wso2/identity-customer-data-service/internal/profile_schema/model"
	schemaStore "github.com/wso2/identity-customer-data-service/internal/profile_schema/store"
	"github.com/wso2/identity-customer-data-service/internal/system/constants"
	"github.com/wso2/identity-customer-data-service/internal/system/idp"
)

// userClaimsIDP is the test identity provider, which also gives the claims of a user.
type userClaimsIDP struct {
	idp.Adapter
	claims map[string]interface{}
	found  bool
	err    error
	// onFetch, when set, runs during each fetch.
	onFetch func()
	// calls holds the primary organization and the user of every fetch.
	calls [][2]string
}

func (f *userClaimsIDP) FetchUserClaims(_ context.Context, primaryHandle, userID string) (map[string]interface{},
	bool, error) {
	f.calls = append(f.calls, [2]string{primaryHandle, userID})
	if f.onFetch != nil {
		f.onFetch()
	}
	return f.claims, f.found, f.err
}

// KeepsClaim filters the claims as the identity provider it wraps does.
func (f *userClaimsIDP) KeepsClaim(localClaimURI string) bool {
	filter, ok := f.Adapter.(idp.IdentityClaimFilter)
	return !ok || filter.KeepsClaim(localClaimURI)
}

// installUserClaimsIDP installs an identity provider that gives the claims of a user.
func installUserClaimsIDP(t *testing.T, fake *userClaimsIDP) {
	t.Helper()
	previousAdapter := idp.GetAdapter()
	fake.Adapter = previousAdapter
	idp.SetAdapter(fake)
	t.Cleanup(func() { idp.SetAdapter(previousAdapter) })
}

func idpClaims(email string) map[string]interface{} {
	return map[string]interface{}{
		"http://wso2.org/claims/email":    email,
		"http://wso2.org/claims/username": "kim",
	}
}

func TestAuthenticationSuccessMakesTheAnonymousProfilePermanentWithTheFetchedAttributes(t *testing.T) {
	env := newSyncEnv(t)
	env.addUsernameAttribute(t)
	fake := &userClaimsIDP{claims: idpClaims("idp@b.c"), found: true}
	installUserClaimsIDP(t, fake)
	anonymous := env.createProfile(t, "Colombo")
	cookieID := env.createCookie(t, anonymous.ProfileID, true)

	recorder := env.sync(t, adminAuthorization(), env.event(constants.AuthenticationSuccess, "u-1",
		map[string]interface{}{"profileCookie": cookieID}))

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	assert.Equal(t, [][2]string{{env.handle, "u-1"}}, fake.calls)
	linked, err := env.svc.GetProfile(env.ctx, anonymous.ProfileID, env.orgID)
	require.NoError(t, err)
	assert.Equal(t, "u-1", linked.UserID)
	assert.Equal(t, "idp@b.c", linked.IdentityAttributes["email"])
	assert.Equal(t, "kim", linked.IdentityAttributes["username"])
	assert.Equal(t, "Colombo", linked.Traits["city"], "the anonymous activity is kept")
}

// unfetchableUsers are identity providers that cannot give the claims of the user.
func unfetchableUsers() map[string]*userClaimsIDP {
	return map[string]*userClaimsIDP{
		"the identity provider fails": {err: errors.New("unreachable")},
		"the user does not exist":     {found: false},
	}
}

func TestAuthenticationSuccessKeepsTheProfileTemporaryWhenTheUserCannotBeFetched(t *testing.T) {
	for name, fake := range unfetchableUsers() {
		t.Run(name, func(t *testing.T) {
			env := newSyncEnv(t)
			installUserClaimsIDP(t, fake)
			anonymous := env.createProfile(t, "Colombo")
			cookieID := env.createCookie(t, anonymous.ProfileID, true)

			recorder := env.sync(t, adminAuthorization(), env.event(constants.AuthenticationSuccess, "u-1",
				map[string]interface{}{"profileCookie": cookieID}))

			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			require.Len(t, fake.calls, 1)
			kept, err := env.svc.GetProfile(env.ctx, anonymous.ProfileID, env.orgID)
			require.NoError(t, err)
			assert.Empty(t, kept.UserID, "no permanent profile with part of the attributes")
			assert.Nil(t, env.findUser(t, "u-1"))
		})
	}
}

func TestAuthenticationSuccessFetchesNothingForAUserWithAPermanentProfile(t *testing.T) {
	env := newSyncEnv(t)
	env.sync(t, adminAuthorization(), env.event(constants.AddUserEvent, "u-1", emailClaim("idp@b.c")))
	require.NotNil(t, env.findUser(t, "u-1"))
	fake := &userClaimsIDP{claims: idpClaims("other@b.c"), found: true}
	installUserClaimsIDP(t, fake)
	anonymous := env.createProfile(t, "Colombo")
	cookieID := env.createCookie(t, anonymous.ProfileID, true)

	recorder := env.sync(t, adminAuthorization(), env.event(constants.AuthenticationSuccess, "u-1",
		map[string]interface{}{"profileCookie": cookieID}))

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	assert.Empty(t, fake.calls)
	stitched, err := env.svc.GetProfile(env.ctx, anonymous.ProfileID, env.orgID)
	require.NoError(t, err)
	assert.Equal(t, "u-1", stitched.UserID, "the anonymous profile is still stitched to the permanent one")
}

func TestUpdateUserClaimsCreatesThePermanentProfileWithTheFetchedAttributes(t *testing.T) {
	env := newSyncEnv(t)
	env.addUsernameAttribute(t)
	fake := &userClaimsIDP{claims: idpClaims("old@b.c"), found: true}
	installUserClaimsIDP(t, fake)

	recorder := env.sync(t, adminAuthorization(), env.event(constants.UpdateUserClaimsEvent, "u-1",
		emailClaim("new@b.c")))

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	assert.Equal(t, [][2]string{{env.handle, "u-1"}}, fake.calls)
	created := env.findUser(t, "u-1")
	require.NotNil(t, created)
	assert.Equal(t, "kim", created.IdentityAttributes["username"], "the attributes the event lacks are fetched")
	assert.Equal(t, "new@b.c", created.IdentityAttributes["email"], "the changed claim of the event wins")
}

// The fetched user carries the user ID, meta and identity claims, which do not become identity attributes.
func TestUpdateUserClaimsLeavesOutTheFetchedClaimsThatAreNotIdentityAttributes(t *testing.T) {
	env := newSyncEnv(t)
	env.addUsernameAttribute(t)
	claims := idpClaims("old@b.c")
	claims["http://wso2.org/claims/userid"] = "u-1"
	claims["http://wso2.org/claims/created"] = "2026-01-01T00:00:00.000Z"
	claims["http://wso2.org/claims/identity/accountLocked"] = "false"
	installUserClaimsIDP(t, &userClaimsIDP{claims: claims, found: true})

	recorder := env.sync(t, adminAuthorization(), env.event(constants.UpdateUserClaimsEvent, "u-1",
		emailClaim("new@b.c")))

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	created := env.findUser(t, "u-1")
	require.NotNil(t, created)
	assert.Equal(t, map[string]interface{}{"email": "new@b.c", "username": "kim"}, created.IdentityAttributes)
}

// An update of only claims that are not identity attributes creates no profile, and fetches nothing.
func TestUpdateUserClaimsOfOnlyIdentityClaimsFetchesNothing(t *testing.T) {
	env := newSyncEnv(t)
	fake := &userClaimsIDP{claims: idpClaims("a@b.c"), found: true}
	installUserClaimsIDP(t, fake)

	recorder := env.sync(t, adminAuthorization(), env.event(constants.UpdateUserClaimsEvent, "u-1",
		map[string]interface{}{"claims": map[string]interface{}{
			"http://wso2.org/claims/identity/lastLoginTime": "1764460800000",
		}}))

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	assert.Empty(t, fake.calls)
	assert.Nil(t, env.findUser(t, "u-1"))
}

func TestUpdateUserClaimsCreatesNothingWhenTheUserCannotBeFetched(t *testing.T) {
	for name, fake := range unfetchableUsers() {
		t.Run(name, func(t *testing.T) {
			env := newSyncEnv(t)
			installUserClaimsIDP(t, fake)

			recorder := env.sync(t, adminAuthorization(), env.event(constants.UpdateUserClaimsEvent, "u-1",
				emailClaim("a@b.c")))

			assert.Equal(t, http.StatusNotFound, recorder.Code, recorder.Body.String())
			require.Len(t, fake.calls, 1)
			assert.Nil(t, env.findUser(t, "u-1"), "no permanent profile with only the changed claims")
		})
	}
}

func TestUpdateUserClaimsFetchesNothingForAUserWithAPermanentProfile(t *testing.T) {
	env := newSyncEnv(t)
	env.sync(t, adminAuthorization(), env.event(constants.AddUserEvent, "u-1", emailClaim("idp@b.c")))
	fake := &userClaimsIDP{claims: idpClaims("other@b.c"), found: true}
	installUserClaimsIDP(t, fake)

	recorder := env.sync(t, adminAuthorization(), env.event(constants.UpdateUserClaimsEvent, "u-1",
		emailClaim("new@b.c")))

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	assert.Empty(t, fake.calls)
	assert.Equal(t, "new@b.c", env.findUser(t, "u-1").IdentityAttributes["email"])
}

// addUsernameAttribute adds the string identity attribute username to the profile schema.
func (e *profileHandlerEnv) addUsernameAttribute(t *testing.T) {
	t.Helper()
	const name = "username"
	require.NoError(t, schemaStore.AddProfileSchemaAttributesForScope(context.Background(),
		[]schemaModel.ProfileSchemaAttribute{{
			AttributeID:   "attr-" + name,
			AttributeName: constants.IdentityAttributes + "." + name,
			Scope:         constants.IdentityAttributes,
			ValueType:     constants.StringDataType,
			MergeStrategy: "overwrite",
			Mutability:    constants.MutabilityReadWrite,
		}}, constants.IdentityAttributes, e.orgID))
}
