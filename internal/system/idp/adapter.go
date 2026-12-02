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

// Package idp defines the adapter that reads data from the identity provider.
package idp

import (
	"context"
	"fmt"
	"strings"
	"sync"
)

// Organization holds the details of an organization that the identity provider returns.
type Organization struct {
	ID       string
	Handle   string
	Name     string
	ParentID string // Empty for a primary organization.
	Status   string
}

// Adapter reads data from the identity provider.
type Adapter interface {
	// GetPrimaryOrganization returns the primary organization with the handle.
	GetPrimaryOrganization(ctx context.Context, primaryHandle string) (Organization, error)
	// ListDescendants returns all organizations below the primary organization, each with its
	// parent.
	ListDescendants(ctx context.Context, primaryHandle string) ([]Organization, error)
	// GetOrganization returns one organization below the primary organization. It returns nil when
	// the organization does not exist.
	GetOrganization(ctx context.Context, primaryHandle, orgID string) (*Organization, error)
	// IdentityAttributeSourceHandle returns the handle of the organization that holds the identity
	// attributes of a sub organization.
	IdentityAttributeSourceHandle(orgHandle, primaryHandle string) string
}

// ServiceCredentialsVerifier is implemented by the adapter of an identity provider that sends CDS
// the service credentials CDS calls it with, one pair per primary organization. CDS stores a pair
// only after the adapter verifies it, and refuses an encryption key for any other adapter.
type ServiceCredentialsVerifier interface {
	// VerifyServiceCredentials returns the primary organization that the identity provider issues
	// a token for to the client, read with that token, and a client error when it refuses the
	// client. CDS keys the credentials by the ID of that organization.
	VerifyServiceCredentials(ctx context.Context, orgHandle, clientID, clientSecret string) (Organization,
		error)
}

// TokenIntrospector is implemented by the adapter of an identity provider that
// introspects tokens itself, as with the service credentials of the
// organization. CDS introspects tokens through it when the adapter implements it.
type TokenIntrospector interface {
	// IntrospectToken returns the introspection response of the token, for the
	// organization of the request path orgHandle. primaryHandle is the primary
	// organization of that path.
	IntrospectToken(ctx context.Context, token, orgHandle, primaryHandle string) (map[string]interface{}, error)
}

// UserClaimsFetcher is implemented by the adapter of an identity provider that CDS can read the
// attributes of a user from. CDS reads them when it creates the permanent profile of a user from an
// event that does not carry all of them: a sign-in, or a claim update.
type UserClaimsFetcher interface {
	// FetchUserClaims returns the claims of a user of the primary organization primaryHandle, keyed
	// by claim URI, as the identity provider sends the claims of a new user. found is false when the
	// identity provider has no such user.
	FetchUserClaims(ctx context.Context, primaryHandle, userID string) (claims map[string]interface{},
		found bool, err error)
}

// SigningKeyPublisher is implemented by the adapter of an identity provider that publishes the
// keys its JWTs are signed with, as a JWKS. CDS checks the signature of every JWT with those keys,
// which it caches. For any other adapter, CDS relies on introspection alone.
type SigningKeyPublisher interface {
	// JWKSEndpoint returns the URL of the JWKS that holds the keys of the tokens of the primary
	// organization primaryHandle.
	JWKSEndpoint(primaryHandle string) (string, error)
	// FetchJWKS returns the JWKS document at endpoint, a URL that JWKSEndpoint returned.
	FetchJWKS(endpoint string) ([]byte, error)
}

// IdentityClaimFilter is implemented by the adapter of an identity provider whose user claims include
// claims that CDS does not keep as identity attributes. CDS applies it to the claims of the profile
// schema and of the users it syncs.
type IdentityClaimFilter interface {
	// KeepsClaim reports whether CDS keeps the claim with the local claim URI as an identity
	// attribute.
	KeepsClaim(localClaimURI string) bool
}

// KeepsIdentityClaim reports whether the configured adapter keeps the claim with the local claim URI
// as an identity attribute. An adapter that does not filter claims keeps every claim.
func KeepsIdentityClaim(localClaimURI string) bool {
	filter, ok := GetAdapter().(IdentityClaimFilter)
	return !ok || filter.KeepsClaim(localClaimURI)
}

// KeptIdentityClaims returns the claims, keyed by local claim URI, that the configured adapter keeps
// as identity attributes.
func KeptIdentityClaims(claims map[string]interface{}) map[string]interface{} {
	filter, ok := GetAdapter().(IdentityClaimFilter)
	if !ok || claims == nil {
		return claims
	}
	kept := make(map[string]interface{}, len(claims))
	for uri, value := range claims {
		if filter.KeepsClaim(uri) {
			kept[uri] = value
		}
	}
	return kept
}

var (
	adapterMu sync.RWMutex
	adapter   Adapter
)

// GetAdapter returns the configured adapter.
func GetAdapter() Adapter {
	adapterMu.RLock()
	a := adapter
	adapterMu.RUnlock()
	if a != nil {
		return a
	}
	return NewWSO2ISAdapter()
}

// Identity provider types of the idp.type setting.
const (
	TypeWSO2IS = "wso2is"
)

// NewAdapter returns the adapter of the identity provider type. An empty type selects the default
// adapter.
func NewAdapter(idpType string) (Adapter, error) {
	switch strings.ToLower(strings.TrimSpace(idpType)) {
	case "", TypeWSO2IS:
		return NewWSO2ISAdapter(), nil
	default:
		return nil, fmt.Errorf("the identity provider type '%s' is not supported. Use %s", idpType, TypeWSO2IS)
	}
}

// SetAdapter replaces the adapter.
func SetAdapter(a Adapter) {
	adapterMu.Lock()
	adapter = a
	adapterMu.Unlock()
}
