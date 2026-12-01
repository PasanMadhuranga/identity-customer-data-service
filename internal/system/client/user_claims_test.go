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

package client

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wso2/identity-customer-data-service/internal/system/cache"
	"github.com/wso2/identity-customer-data-service/internal/system/config"
)

const (
	enterpriseDialect = "urn:ietf:params:scim:schemas:extension:enterprise:2.0:User"
	wso2Dialect       = "urn:scim:wso2:schema"
)

// scimUser is a user as IS returns it from GET /scim2/Users/{id}.
const scimUser = `{
  "id": "u-1",
  "userName": "kim",
  "name": {"givenName": "Kim", "familyName": "Lee"},
  "emails": ["kim@example.com", {"type": "work", "value": "kim@work.example.com"}],
  "phoneNumbers": [{"type": "mobile", "value": "+94 77 000 0000"}],
  "addresses": [{"type": "home", "locality": "Colombo", "country": "LK"}],
  "groups": [{"display": "admins", "value": "g-1"}],
  "roles": [{"display": "admin", "value": "r-1"}],
  "meta": {
    "created": "2026-01-01T00:00:00.000Z",
    "lastModified": "2026-02-01T00:00:00.000Z",
    "location": "https://localhost:9443/scim2/Users/u-1",
    "resourceType": "User"
  },
  "urn:ietf:params:scim:schemas:extension:enterprise:2.0:User": {"employeeNumber": "E-7"},
  "urn:scim:wso2:schema": {"country": "Sri Lanka", "accountLocked": false,
    "lastPasswordUpdateTime": "1796088473574"},
  "schemas": ["urn:ietf:params:scim:schemas:core:2.0:User"]
}`

func scimMappings() []scimClaimMapping {
	m := func(dialect, path, local string) scimClaimMapping {
		return scimClaimMapping{DialectURI: dialect, Path: path, LocalURI: "http://wso2.org/claims/" + local}
	}
	return []scimClaimMapping{
		m(scimCoreDialect, "id", "userid"),
		m(scimCoreDialect, "meta.created", "created"),
		m(scimCoreDialect, "meta.lastModified", "modified"),
		m(scimCoreDialect, "meta.location", "location"),
		m(scimCoreDialect, "meta.resourceType", "resourceType"),
		m(scimUserDialect, "userName", "username"),
		m(scimUserDialect, "name.givenName", "givenname"),
		m(scimUserDialect, "name.familyName", "lastname"),
		m(scimUserDialect, "emails", "emailaddress"),
		m(scimUserDialect, "emails.work", "emails.work"),
		m(scimUserDialect, "emails.home", "emails.home"),
		m(scimUserDialect, "phoneNumbers.mobile", "mobile"),
		m(scimUserDialect, "addresses#home.locality", "locality"),
		m(scimUserDialect, "addresses#work.locality", "worklocality"),
		m(scimUserDialect, "groups", "groups"),
		m(scimUserDialect, "roles.default", "roles"),
		m(scimUserDialect, "nickName", "nickname"),
		m(enterpriseDialect, "employeeNumber", "employeeNumber"),
		m(wso2Dialect, "country", "country"),
		m(wso2Dialect, "accountLocked", "identity/accountLocked"),
		m(wso2Dialect, "lastPasswordUpdateTime", "identity/lastPasswordUpdateTime"),
	}
}

func TestSCIMUserToClaimsMapsEachAttributeToItsClaim(t *testing.T) {
	var user map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(scimUser), &user))

	claims := scimUserToClaims(user, scimMappings())

	assert.Equal(t, map[string]interface{}{
		"http://wso2.org/claims/userid":         "u-1",
		"http://wso2.org/claims/created":        "2026-01-01T00:00:00.000Z",
		"http://wso2.org/claims/modified":       "2026-02-01T00:00:00.000Z",
		"http://wso2.org/claims/location":       "https://localhost:9443/scim2/Users/u-1",
		"http://wso2.org/claims/resourceType":   "User",
		"http://wso2.org/claims/username":       "kim",
		"http://wso2.org/claims/givenname":      "Kim",
		"http://wso2.org/claims/lastname":       "Lee",
		"http://wso2.org/claims/emailaddress":   "kim@example.com",
		"http://wso2.org/claims/emails.work":    "kim@work.example.com",
		"http://wso2.org/claims/mobile":         "+94 77 000 0000",
		"http://wso2.org/claims/locality":       "Colombo",
		"http://wso2.org/claims/employeeNumber": "E-7",
		"http://wso2.org/claims/country":        "Sri Lanka",
	}, claims, "groups, roles and identity claims are not attributes of the user, and a value the user "+
		"lacks gives no claim")
}

func TestSCIMUserToClaimsLeavesOutIdentityClaims(t *testing.T) {
	user := map[string]interface{}{wso2Dialect: map[string]interface{}{
		"country": "Sri Lanka", "accountLocked": true, "lastPasswordUpdateTime": "1796088473574",
	}}

	claims := scimUserToClaims(user, []scimClaimMapping{
		{DialectURI: wso2Dialect, Path: "country", LocalURI: "http://wso2.org/claims/country"},
		{DialectURI: wso2Dialect, Path: "accountLocked", LocalURI: "http://wso2.org/claims/identity/accountLocked"},
		{DialectURI: wso2Dialect, Path: "lastPasswordUpdateTime",
			LocalURI: "http://wso2.org/claims/identity/lastPasswordUpdateTime"},
	})

	assert.Equal(t, map[string]interface{}{"http://wso2.org/claims/country": "Sri Lanka"}, claims,
		"an attribute of the user is kept, while the identity claims in the same extension are left out")
}

func TestSCIMUserToClaimsJoinsTheValuesOfAMultiValuedAttribute(t *testing.T) {
	user := map[string]interface{}{"emails": []interface{}{"a@example.com", "b@example.com"}}

	claims := scimUserToClaims(user, []scimClaimMapping{{DialectURI: scimUserDialect, Path: "emails",
		LocalURI: "http://wso2.org/claims/emailaddress"}})

	assert.Equal(t, "a@example.com,b@example.com", claims["http://wso2.org/claims/emailaddress"])
}

// userClaimsServer is a stub IS with a user, and the core and User SCIM dialects.
func userClaimsServer(t *testing.T, org string, userStatus int) (*identityServer, *IdentityClient, *int) {
	t.Helper()
	useClaimMappingCache(t)
	is, c := newIdentityServer(t, false)
	dialectReads := 0
	is.handle("/t/"+org+"/scim2/Users/u-1", func(w http.ResponseWriter, r *http.Request) {
		requireToken(t, r, false)
		if userStatus != http.StatusOK {
			writeJSON(w, userStatus, map[string]string{"detail": "no"})
			return
		}
		w.Header().Set("Content-Type", "application/scim+json")
		_, _ = w.Write([]byte(scimUser))
	})
	is.handle("/t/"+org+"/api/server/v1/claim-dialects", func(w http.ResponseWriter, r *http.Request) {
		requireToken(t, r, false)
		dialectReads++
		writeJSON(w, http.StatusOK, []map[string]string{
			{"id": "d-local", "dialectURI": "http://wso2.org/claims"},
			{"id": "d-core", "dialectURI": scimCoreDialect},
			{"id": "d-user", "dialectURI": scimUserDialect},
			{"id": "d-v1", "dialectURI": "urn:scim:schemas:core:1.0"},
		})
	})
	claim := func(dialect, path, local string) map[string]string {
		return map[string]string{"claimURI": dialect + ":" + path, "mappedLocalClaimURI": local}
	}
	is.handle("/t/"+org+"/api/server/v1/claim-dialects/d-core/claims", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, []map[string]string{
			claim(scimCoreDialect, "id", "http://wso2.org/claims/userid"),
		})
	})
	is.handle("/t/"+org+"/api/server/v1/claim-dialects/d-user/claims", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, []map[string]string{
			claim(scimUserDialect, "userName", "http://wso2.org/claims/username"),
			claim(scimUserDialect, "emails", "http://wso2.org/claims/emailaddress"),
		})
	})
	return is, c, &dialectReads
}

func TestGetUserClaimsReadsTheUserWithTheUserManagementScope(t *testing.T) {
	is, c, dialectReads := userClaimsServer(t, "acme", http.StatusOK)

	claims, found, err := c.GetUserClaims(context.Background(), "acme", "u-1")

	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, map[string]interface{}{
		"http://wso2.org/claims/userid":       "u-1",
		"http://wso2.org/claims/username":     "kim",
		"http://wso2.org/claims/emailaddress": "kim@example.com",
	}, claims)
	require.Len(t, is.tokenRequests, 1, "one token serves the user and the claim mappings")
	assert.ElementsMatch(t, []string{"internal_claim_meta_view", "internal_user_mgt_view"},
		strings.Fields(is.tokenRequests[0].Get("scope")))

	_, _, err = c.GetUserClaims(context.Background(), "acme", "u-1")
	require.NoError(t, err)
	assert.Equal(t, 1, *dialectReads, "the claim mappings of the organization are cached")
}

func TestGetUserClaimsReportsAUserTheIdentityServerDoesNotHave(t *testing.T) {
	_, c, _ := userClaimsServer(t, "acme", http.StatusNotFound)

	claims, found, err := c.GetUserClaims(context.Background(), "acme", "u-1")

	require.NoError(t, err)
	assert.False(t, found)
	assert.Nil(t, claims)
}

func TestGetUserClaimsFailsWhenTheUserCannotBeRead(t *testing.T) {
	_, c, _ := userClaimsServer(t, "acme", http.StatusInternalServerError)

	_, found, err := c.GetUserClaims(context.Background(), "acme", "u-1")

	requireServerError(t, err)
	assert.False(t, found)
}

func TestGetUserClaimsRefusesAnInvalidOrganizationOrUser(t *testing.T) {
	_, c := newIdentityServer(t, false)

	_, _, err := c.GetUserClaims(context.Background(), "acme", " ")
	assert.Error(t, err)
	_, _, err = c.GetUserClaims(context.Background(), "../acme", "u-1")
	assert.Error(t, err)
}

func TestGetUserClaimsErrorsDoNotCarryTheUserID(t *testing.T) {
	is, c := newIdentityServer(t, false)
	is.handle("/t/acme/scim2/Users/", func(w http.ResponseWriter, r *http.Request) {
		// Drop the connection, so the request fails with an error that names the URL.
		conn, _, err := w.(http.Hijacker).Hijack()
		require.NoError(t, err)
		_ = conn.Close()
	})

	_, _, err := c.GetUserClaims(context.Background(), "acme", "secret-user-id")

	require.Error(t, err)
	assert.NotContains(t, err.Error(), "secret-user-id")
}

// useClaimMappingCache installs an empty, enabled claim mapping cache for the test, as the server does
// at start, and restores the previous cache after it.
func useClaimMappingCache(t *testing.T) {
	t.Helper()
	cm, err := cache.Initialize(config.CacheConfig{})
	require.NoError(t, err)
	previous := claimMappingCache
	InitializeCache(cm)
	t.Cleanup(func() { claimMappingCache = previous })
}
