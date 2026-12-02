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
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	schemaModel "github.com/wso2/identity-customer-data-service/internal/profile_schema/model"
	schemaStore "github.com/wso2/identity-customer-data-service/internal/profile_schema/store"
	"github.com/wso2/identity-customer-data-service/internal/system/constants"
)

const (
	ageClaim      = "http://wso2.org/claims/age"
	scoreClaim    = "http://wso2.org/claims/score"
	verifiedClaim = "http://wso2.org/claims/verified"
	emailClaimURI = "http://wso2.org/claims/email"
)

func newTypedSyncEnv(t *testing.T) *profileHandlerEnv {
	t.Helper()
	env := newSyncEnv(t)
	env.addIdentityAttribute(t, "age", constants.IntegerDataType)
	env.addIdentityAttribute(t, "score", constants.DecimalDataType)
	env.addIdentityAttribute(t, "verified", constants.BooleanDataType)
	return env
}

func (e *profileHandlerEnv) addIdentityAttribute(t *testing.T, name, valueType string) {
	t.Helper()
	require.NoError(t, schemaStore.AddProfileSchemaAttributesForScope(context.Background(),
		[]schemaModel.ProfileSchemaAttribute{{
			AttributeID:   "attr-" + name,
			AttributeName: constants.IdentityAttributes + "." + name,
			Scope:         constants.IdentityAttributes,
			ValueType:     valueType,
			MergeStrategy: "overwrite",
			Mutability:    constants.MutabilityReadWrite,
		}}, constants.IdentityAttributes, e.orgID))
}

func claims(values map[string]interface{}) map[string]interface{} {
	return map[string]interface{}{"claims": values}
}

func typedClaims() map[string]interface{} {
	return claims(map[string]interface{}{
		emailClaimURI: "a@b.c",
		ageClaim:      "42",
		scoreClaim:    "1.0E7",
		verifiedClaim: "true",
	})
}

func assertTypedAttributes(t *testing.T, attributes map[string]interface{}) {
	t.Helper()
	assert.Equal(t, "a@b.c", attributes["email"])
	assert.Equal(t, float64(42), attributes["age"])
	assert.Equal(t, float64(10000000), attributes["score"])
	assert.Equal(t, true, attributes["verified"])
}

func TestAddUserStoresTheClaimsInTheTypesOfTheirAttributes(t *testing.T) {
	env := newTypedSyncEnv(t)

	recorder := env.sync(t, adminAuthorization(), env.event(constants.AddUserEvent, "u-1", typedClaims()))

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	profile := env.findUser(t, "u-1")
	require.NotNil(t, profile)
	assertTypedAttributes(t, profile.IdentityAttributes)
}

func TestAddUserWithTheCookieOfAnAnonymousProfileStoresTheClaimsInTheirTypes(t *testing.T) {
	env := newTypedSyncEnv(t)
	anonymous := env.createProfile(t, "Colombo")
	cookieID := env.createCookie(t, anonymous.ProfileID, true)
	event := typedClaims()
	event["profileCookie"] = cookieID

	recorder := env.sync(t, adminAuthorization(), env.event(constants.AddUserEvent, "u-1", event))

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	linked, err := env.svc.GetProfile(env.ctx, anonymous.ProfileID, env.orgID)
	require.NoError(t, err)
	assert.Equal(t, "u-1", linked.UserID)
	assertTypedAttributes(t, linked.IdentityAttributes)
}

func TestUpdateUserClaimsStoresTheClaimsInTheTypesOfTheirAttributes(t *testing.T) {
	for _, event := range []string{constants.UpdateUserClaimsEvent, constants.UpdateUserClaimEvent} {
		t.Run(event, func(t *testing.T) {
			env := newTypedSyncEnv(t)
			env.sync(t, adminAuthorization(), env.event(constants.AddUserEvent, "u-1", emailClaim("old@b.c")))

			recorder := env.sync(t, adminAuthorization(), env.event(event, "u-1", typedClaims()))

			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			assertTypedAttributes(t, env.findUser(t, "u-1").IdentityAttributes)
		})
	}
}

func TestUpdateUserClaimsWithAClearedClaimRemovesTheAttribute(t *testing.T) {
	env := newTypedSyncEnv(t)
	env.sync(t, adminAuthorization(), env.event(constants.AddUserEvent, "u-1", typedClaims()))

	recorder := env.sync(t, adminAuthorization(), env.event(constants.UpdateUserClaimsEvent, "u-1",
		claims(map[string]interface{}{ageClaim: "", scoreClaim: "", verifiedClaim: "", emailClaimURI: ""})))

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	attributes := env.findUser(t, "u-1").IdentityAttributes
	assert.NotContains(t, attributes, "age")
	assert.NotContains(t, attributes, "score")
	assert.NotContains(t, attributes, "verified")
	assert.Equal(t, "", attributes["email"], "a string attribute keeps an empty value, as before")
}

func TestUpdateUserClaimsOnlyClearsTheClaimsOfTheEvent(t *testing.T) {
	env := newTypedSyncEnv(t)
	env.sync(t, adminAuthorization(), env.event(constants.AddUserEvent, "u-1", typedClaims()))

	recorder := env.sync(t, adminAuthorization(), env.event(constants.UpdateUserClaimsEvent, "u-1",
		claims(map[string]interface{}{ageClaim: ""})))

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	attributes := env.findUser(t, "u-1").IdentityAttributes
	assert.NotContains(t, attributes, "age")
	assert.Equal(t, true, attributes["verified"])
	assert.Equal(t, float64(10000000), attributes["score"])
}

func TestAClearedClaimOfAUserWithoutTheAttributeChangesNothing(t *testing.T) {
	env := newTypedSyncEnv(t)
	env.sync(t, adminAuthorization(), env.event(constants.AddUserEvent, "u-1", emailClaim("a@b.c")))

	recorder := env.sync(t, adminAuthorization(), env.event(constants.UpdateUserClaimsEvent, "u-1",
		claims(map[string]interface{}{ageClaim: ""})))

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	attributes := env.findUser(t, "u-1").IdentityAttributes
	assert.NotContains(t, attributes, "age")
	assert.Equal(t, "a@b.c", attributes["email"])
}

func TestUpdateUserClaimsRefusesAClaimThatIsNotOfTheTypeOfItsAttribute(t *testing.T) {
	cases := map[string]map[string]interface{}{
		"word as integer":    {ageClaim: "forty-two"},
		"fraction as int":    {ageClaim: "4.2"},
		"word as decimal":    {scoreClaim: "high"},
		"word as boolean":    {verifiedClaim: "yes"},
		"with a valid claim": {emailClaimURI: "new@b.c", verifiedClaim: "yes"},
	}
	for name, values := range cases {
		t.Run(name, func(t *testing.T) {
			env := newTypedSyncEnv(t)
			env.sync(t, adminAuthorization(), env.event(constants.AddUserEvent, "u-1", typedClaims()))

			recorder := env.sync(t, adminAuthorization(), env.event(constants.UpdateUserClaimsEvent, "u-1",
				claims(values)))

			assert.Equal(t, http.StatusBadRequest, recorder.Code)
			assert.Contains(t, recorder.Body.String(), "type mismatch")
			assertTypedAttributes(t, env.findUser(t, "u-1").IdentityAttributes)
		})
	}
}

func TestUpdateUserClaimsCreatesTheProfileFromFetchedClaimsInTheirTypes(t *testing.T) {
	env := newTypedSyncEnv(t)
	env.addUsernameAttribute(t)
	fake := &userClaimsIDP{found: true, claims: map[string]interface{}{
		"http://wso2.org/claims/username": "kim",
		ageClaim:                          "41",
		scoreClaim:                        "1.0E7",
	}}
	installUserClaimsIDP(t, fake)

	recorder := env.sync(t, adminAuthorization(), env.event(constants.UpdateUserClaimsEvent, "u-1",
		claims(map[string]interface{}{ageClaim: "42", verifiedClaim: "true"})))

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	created := env.findUser(t, "u-1")
	require.NotNil(t, created)
	assert.Equal(t, "kim", created.IdentityAttributes["username"])
	assert.Equal(t, float64(42), created.IdentityAttributes["age"], "the changed claim of the event wins")
	assert.Equal(t, float64(10000000), created.IdentityAttributes["score"])
	assert.Equal(t, true, created.IdentityAttributes["verified"])
}

func TestAuthenticationSuccessLinksTheAnonymousProfileWithFetchedClaimsInTheirTypes(t *testing.T) {
	env := newTypedSyncEnv(t)
	fake := &userClaimsIDP{found: true, claims: map[string]interface{}{
		emailClaimURI: "a@b.c",
		ageClaim:      "42",
		scoreClaim:    "1.0E7",
		verifiedClaim: "true",
	}}
	installUserClaimsIDP(t, fake)
	anonymous := env.createProfile(t, "Colombo")
	cookieID := env.createCookie(t, anonymous.ProfileID, true)

	recorder := env.sync(t, adminAuthorization(), env.event(constants.AuthenticationSuccess, "u-1",
		map[string]interface{}{"profileCookie": cookieID}))

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	linked, err := env.svc.GetProfile(env.ctx, anonymous.ProfileID, env.orgID)
	require.NoError(t, err)
	assert.Equal(t, "u-1", linked.UserID)
	assertTypedAttributes(t, linked.IdentityAttributes)
}

func TestDeleteNestedMapValue(t *testing.T) {
	attributes := map[string]interface{}{
		"age":     float64(42),
		"address": map[string]interface{}{"zip": float64(10115), "city": "Berlin"},
	}

	deleteNestedMapValue(attributes, "address.zip")
	deleteNestedMapValue(attributes, "age")
	deleteNestedMapValue(attributes, "missing.path")
	deleteNestedMapValue(attributes, "age.under.a.value")

	assert.Equal(t, map[string]interface{}{"address": map[string]interface{}{"city": "Berlin"}}, attributes)
}
