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
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/wso2/identity-customer-data-service/internal/system/cache"
	"github.com/wso2/identity-customer-data-service/internal/system/constants"
	errors2 "github.com/wso2/identity-customer-data-service/internal/system/errors"
	"github.com/wso2/identity-customer-data-service/internal/system/log"
)

// userClaimsScope is the scope of the token that GetUserClaims reads a user with: the claim
// mappings that turn SCIM attributes into claims, and the user. Only GetUserClaims asks for
// internal_user_mgt_view, so no other call of CDS can read users.
var userClaimsScope = strings.Join([]string{
	"internal_claim_meta_view",
	"internal_user_mgt_view",
}, constants.SpaceSeparator)

// scimCoreDialect holds the common attributes of a SCIM resource (id, externalId, meta). Its
// attributes, and those of the User dialect, are at the top level of a SCIM user. The attributes
// of every other dialect are under the URI of that dialect.
const (
	scimCoreDialect = "urn:ietf:params:scim:schemas:core:2.0"
	scimUserDialect = "urn:ietf:params:scim:schemas:core:2.0:User"
)

// claimMappingTTL is how long the SCIM claim mappings of an organization are reused by default. A claim
// mapping changed in the identity server reaches the claims of a fetched user within it.
const claimMappingTTL = 5 * time.Minute

const claimMappingsCacheName = "scim_claim_mappings"

// excludedUserClaims are claims that GetUserClaims never returns: memberships, not attributes of
// the user, which the identity server does not send with a user either.
var excludedUserClaims = map[string]bool{
	"http://wso2.org/claims/groups": true,
	"http://wso2.org/claims/roles":  true,
	"http://wso2.org/claims/role":   true,
}

// identityClaimPrefix starts the URI of every identity claim: a claim that the identity server keeps
// about the account of the user, such as accountLocked or lastPasswordUpdateTime, and not an attribute of
// the user. GetUserClaims never returns one. The identity server cannot leave them out of a SCIM user, as
// they share the urn:scim:wso2:schema extension with attributes of the user such as country.
const identityClaimPrefix = "http://wso2.org/claims/identity/"

// scimClaimMapping maps one attribute of a SCIM dialect to a local claim.
type scimClaimMapping struct {
	DialectURI string
	// Path is the attribute in the dialect, as the claim URI names it after the dialect URI:
	// "userName", "name.givenName", "emails.work" or "addresses#home.locality".
	Path     string
	LocalURI string
}

// claimMappingCache holds the SCIM claim mappings of each organization, keyed by org handle.
var claimMappingCache = cache.Disabled[[]scimClaimMapping](claimMappingsCacheName)

// InitializeCache gets the claim mapping cache from the cache manager.
func InitializeCache(cm cache.CacheManagerInterface) {
	claimMappingCache = cache.GetCache[[]scimClaimMapping](cm, claimMappingsCacheName, claimMappingTTL)
}

// GetUserClaims returns the claims of a user of a primary organization, keyed by local claim URI,
// with the values as the identity server sends the claims of a new user: strings, with the values
// of a multi-valued claim separated by commas. It reads the user over SCIM and maps the attributes
// with the SCIM claim mappings of the organization. found is false when the identity server has no
// such user.
func (c *IdentityClient) GetUserClaims(ctx context.Context, orgHandle, userID string) (map[string]interface{},
	bool, error) {
	if strings.TrimSpace(userID) == "" {
		return nil, false, fmt.Errorf("a user ID is required to fetch the claims of a user")
	}
	token, err := c.fetchTokenWithScope(orgHandle, userClaimsScope)
	if err != nil {
		return nil, false, err
	}

	endpoint, err := orgEndpoint(c.BaseURL, orgHandle, "/t/"+orgHandle+"/scim2/Users/"+url.PathEscape(userID))
	if err != nil {
		return nil, false, err
	}
	var user map[string]interface{}
	status, err := c.getJSONWithToken(endpoint, token, &user)
	if status == http.StatusNotFound {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, userClaimsError(fmt.Sprintf("Failed to fetch a user of the organization:%s",
			orgHandle), withoutUserURL(status, err))
	}

	mappings, err := c.scimClaimMappings(ctx, orgHandle, token)
	if err != nil {
		return nil, false, err
	}
	return scimUserToClaims(user, mappings), true, nil
}

// scimClaimMappings returns the SCIM claim mappings of the organization, from the cache when it
// has them.
func (c *IdentityClient) scimClaimMappings(ctx context.Context, orgHandle, token string) ([]scimClaimMapping, error) {
	if mappings, ok := claimMappingCache.Get(ctx, cache.CacheKey{Key: orgHandle}); ok {
		return mappings, nil
	}

	endpoint, err := orgEndpoint(c.BaseURL, orgHandle, "/t/"+orgHandle+"/api/server/v1/claim-dialects")
	if err != nil {
		return nil, err
	}
	var dialects []map[string]interface{}
	if _, err := c.getJSONWithToken(endpoint, token, &dialects); err != nil {
		return nil, userClaimsError(fmt.Sprintf("Failed to fetch the claim dialects of the organization:%s",
			orgHandle), err)
	}

	var mappings []scimClaimMapping
	for _, dialect := range dialects {
		dialectURI := fmt.Sprintf("%v", dialect["dialectURI"])
		dialectID := fmt.Sprintf("%v", dialect["id"])
		if !strings.HasPrefix(dialectURI, "urn:scim:") && !strings.HasPrefix(dialectURI, "urn:ietf:") {
			continue
		}
		if dialectURI == "urn:scim:schemas:core:1.0" {
			continue
		}
		endpoint, err := orgEndpoint(c.BaseURL, orgHandle,
			"/t/"+orgHandle+"/api/server/v1/claim-dialects/"+url.PathEscape(dialectID)+"/claims")
		if err != nil {
			return nil, err
		}
		var claims []map[string]interface{}
		if _, err := c.getJSONWithToken(endpoint, token, &claims); err != nil {
			// A user with part of the claims is what fetching the user avoids, so a dialect that
			// cannot be read fails the fetch.
			return nil, userClaimsError(fmt.Sprintf("Failed to fetch the claims of the dialect %s of the "+
				"organization:%s", dialectURI, orgHandle), err)
		}
		for _, claim := range claims {
			claimURI := fmt.Sprintf("%v", claim["claimURI"])
			localURI := fmt.Sprintf("%v", claim["mappedLocalClaimURI"])
			if !strings.HasPrefix(claimURI, dialectURI+":") || localURI == "" {
				continue
			}
			mappings = append(mappings, scimClaimMapping{
				DialectURI: dialectURI,
				Path:       strings.TrimPrefix(claimURI, dialectURI+":"),
				LocalURI:   localURI,
			})
		}
	}
	_ = claimMappingCache.Set(ctx, cache.CacheKey{Key: orgHandle}, mappings)
	return mappings, nil
}

// withoutUserURL returns the cause of a failed user request without the request URL, which holds the user
// ID: the status of the response, or the error of a request that got none.
func withoutUserURL(status int, err error) error {
	if status != 0 {
		return fmt.Errorf("status %d", status)
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return urlErr.Err
	}
	return errors.New("the request failed")
}

func userClaimsError(description string, cause error) error {
	log.GetLogger().Debug(description, log.Error(cause))
	return errors2.NewServerError(errors2.ErrorMessage{
		Code:        errors2.GetUserClaimsFailed.Code,
		Message:     errors2.GetUserClaimsFailed.Message,
		Description: description,
	}, cause)
}

// scimUserToClaims maps the attributes of a SCIM user to local claims. An attribute with no
// mapping, a mapping with no value in the user, or a mapping to an excluded or identity claim gives
// no claim.
func scimUserToClaims(user map[string]interface{}, mappings []scimClaimMapping) map[string]interface{} {
	claims := make(map[string]interface{})
	for _, mapping := range mappings {
		if excludedUserClaims[mapping.LocalURI] || strings.HasPrefix(mapping.LocalURI, identityClaimPrefix) {
			continue
		}
		var source interface{}
		switch mapping.DialectURI {
		case scimCoreDialect, scimUserDialect:
			source = user
		default:
			source = user[mapping.DialectURI]
		}
		values := resolveSCIMPath(source, strings.Split(mapping.Path, "."))
		if len(values) == 0 {
			continue
		}
		claims[mapping.LocalURI] = strings.Join(values, ",")
	}
	return claims
}

// resolveSCIMPath returns the values at the path in a SCIM node. A segment "name#type" takes the
// values of a multi-valued attribute that have that type. A segment on a multi-valued attribute
// takes its values of that type when there are any ("emails.work"), and otherwise that
// sub-attribute of each value ("addresses.locality").
func resolveSCIMPath(node interface{}, segments []string) []string {
	if len(segments) == 0 {
		return leafValues(node)
	}
	segment := segments[0]
	rest := segments[1:]

	switch value := node.(type) {
	case map[string]interface{}:
		name, valueType, typed := strings.Cut(segment, "#")
		child, ok := value[name]
		if !ok {
			return nil
		}
		if typed {
			child = valuesOfType(child, valueType)
		}
		return resolveSCIMPath(child, rest)
	case []interface{}:
		if ofType := valuesOfType(value, segment); len(ofType) > 0 {
			return resolveSCIMPath(ofType, rest)
		}
		var result []string
		for _, element := range value {
			if _, isMap := element.(map[string]interface{}); isMap {
				result = append(result, resolveSCIMPath(element, segments)...)
			}
		}
		return result
	default:
		return nil
	}
}

// valuesOfType returns the values of a multi-valued attribute that have the type, without the type,
// as they are the values the claim of that type holds.
func valuesOfType(node interface{}, valueType string) []interface{} {
	list, ok := node.([]interface{})
	if !ok {
		return nil
	}
	var result []interface{}
	for _, element := range list {
		m, ok := element.(map[string]interface{})
		if !ok || fmt.Sprintf("%v", m["type"]) != valueType {
			continue
		}
		untyped := make(map[string]interface{}, len(m))
		for key, value := range m {
			if key != "type" {
				untyped[key] = value
			}
		}
		result = append(result, untyped)
	}
	return result
}

// leafValues returns the values of a node that a claim holds. A multi-valued attribute gives its
// plain values, and the value of each of its complex values that has no type: a typed value has a
// claim of its own. A complex attribute gives its value, if it has one.
func leafValues(node interface{}) []string {
	switch value := node.(type) {
	case nil:
		return nil
	case string:
		if value == "" {
			return nil
		}
		return []string{value}
	case bool, float64:
		return []string{fmt.Sprintf("%v", value)}
	case map[string]interface{}:
		if inner, ok := value["value"]; ok {
			return leafValues(inner)
		}
		return nil
	case []interface{}:
		var result []string
		for _, element := range value {
			if m, ok := element.(map[string]interface{}); ok {
				if _, typed := m["type"]; typed {
					continue
				}
			}
			result = append(result, leafValues(element)...)
		}
		return result
	default:
		return nil
	}
}
