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

package integration

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	adminConfigModel "github.com/wso2/identity-customer-data-service/internal/admin_config/model"
	adminConfigStore "github.com/wso2/identity-customer-data-service/internal/admin_config/store"
	orgModel "github.com/wso2/identity-customer-data-service/internal/organization/model"
	"github.com/wso2/identity-customer-data-service/internal/system/audit"
	"github.com/wso2/identity-customer-data-service/internal/system/config"
	"github.com/wso2/identity-customer-data-service/internal/system/constants"
	"github.com/wso2/identity-customer-data-service/internal/system/idp"
	"github.com/wso2/identity-customer-data-service/internal/system/managers"
	systemUtils "github.com/wso2/identity-customer-data-service/internal/system/utils"
	"github.com/wso2/identity-customer-data-service/test/setup"
)

// b2bOrg is an organization of the tree of a b2bFixture.
type b2bOrg struct {
	ID     string
	Handle string
}

// b2bFixture is a primary organization R with this tree below it in the identity provider, with CDS
// enabled for R. The router is the one the server builds, with organization management on.
//
//	R
//	├── A
//	│   └── A1
//	├── B
//	└── C (DISABLED)
//
// No organization access policy exists, so no child organization can use CDS yet.
type b2bFixture struct {
	router *http.ServeMux
	idp    *setup.TreeIdentityProvider

	primary b2bOrg
	a       b2bOrg
	a1      b2bOrg
	b       b2bOrg
	c       b2bOrg

	// scopes holds every scope that the shipped configuration requires, space separated.
	scopes       string
	primaryToken string
}

// setUpUnsyncedB2BFixture builds a b2bFixture whose tree is not synced into CDS yet: CDS knows only
// the primary organization. Everything it changes is put back when the test ends.
func setUpUnsyncedB2BFixture(t *testing.T) *b2bFixture {
	t.Helper()
	ctx := context.Background()

	suffix := time.Now().UnixNano()
	primaryHandle := fmt.Sprintf("b2b-root-%d", suffix)
	f := &b2bFixture{
		primary: b2bOrg{ID: setup.TestOrgID(primaryHandle), Handle: primaryHandle},
		a:       b2bOrg{ID: uuid.New().String(), Handle: fmt.Sprintf("b2b-a-%d", suffix)},
		a1:      b2bOrg{ID: uuid.New().String(), Handle: fmt.Sprintf("b2b-a1-%d", suffix)},
		b:       b2bOrg{ID: uuid.New().String(), Handle: fmt.Sprintf("b2b-b-%d", suffix)},
		c:       b2bOrg{ID: uuid.New().String(), Handle: fmt.Sprintf("b2b-c-%d", suffix)},
		scopes:  orgScopeAllScopes(t),
	}

	// The auth server stub, the shipped scopes and the admin credentials of the sync endpoints.
	t.Cleanup(setUpOrgScopeAuth(t))
	// Organization management on. The cleanup above puts the previous configuration back.
	withOrgs := config.GetCDSRuntime().Config
	withOrgs.OrganizationManagement.Enabled = true
	config.OverrideCDSRuntime(withOrgs)

	f.idp = setup.NewTreeIdentityProvider(primaryHandle,
		idp.Organization{ID: f.a.ID, Handle: f.a.Handle, Name: "A", ParentID: f.primary.ID},
		idp.Organization{ID: f.a1.ID, Handle: f.a1.Handle, Name: "A1", ParentID: f.a.ID},
		idp.Organization{ID: f.b.ID, Handle: f.b.Handle, Name: "B", ParentID: f.primary.ID},
		idp.Organization{ID: f.c.ID, Handle: f.c.Handle, Name: "C", ParentID: f.primary.ID,
			Status: orgModel.StatusDisabled},
	)
	setup.InstallTreeIdentityProvider(t, f.idp)

	// The router registers the organization routes and sets these package resolvers.
	subOrgResolver, isSubOrgHandle, orgIDOf := systemUtils.SubOrgResolver, systemUtils.IsSubOrgHandle,
		audit.OrgIDOf
	t.Cleanup(func() {
		systemUtils.SubOrgResolver, systemUtils.IsSubOrgHandle, audit.OrgIDOf = subOrgResolver, isSubOrgHandle,
			orgIDOf
	})
	f.router = http.NewServeMux()
	require.NoError(t, managers.NewServiceManager(f.router).RegisterServices())

	f.primaryToken = f.token(t, map[string]interface{}{constants.OrgHandleClaim: primaryHandle})

	// The initial schema sync reads the claims of the identity server, which the test does not run, so
	// it is marked done. Enabling CDS through the API then stores the primary organization.
	setup.TestOrg(t, primaryHandle)
	require.NoError(t, adminConfigStore.UpdateAdminConfig(ctx, adminConfigModel.AdminConfig{
		OrgID:                 f.primary.ID,
		CDSEnabled:            false,
		InitialSchemaSyncDone: true,
	}, f.primary.ID))
	status, body := f.callPrimary(t, f.primaryToken, http.MethodPatch, "/config", `{"cds_enabled":true}`)
	require.Equal(t, http.StatusOK, status, string(body))
	return f
}

// setUpB2BFixture builds a b2bFixture and syncs the tree into CDS.
func setUpB2BFixture(t *testing.T) *b2bFixture {
	t.Helper()
	f := setUpUnsyncedB2BFixture(t)
	f.syncTree(t)
	return f
}

// syncTree starts a tree sync and waits until it ends.
func (f *b2bFixture) syncTree(t *testing.T) {
	t.Helper()
	before := f.treeSyncStatus(t).FinishedAt
	status, body := f.callPrimary(t, f.primaryToken, http.MethodPost, "/organizations/sync", "")
	require.Equal(t, http.StatusAccepted, status, string(body))
	require.Eventually(t, func() bool {
		current := f.treeSyncStatus(t)
		return current.State == orgModel.TreeSyncSynced && current.FinishedAt != nil &&
			(before == nil || current.FinishedAt.After(*before))
	}, 10*time.Second, 20*time.Millisecond, "the tree sync did not end")
}

// treeSyncStatus returns the tree sync status of the primary organization.
func (f *b2bFixture) treeSyncStatus(t *testing.T) orgModel.TreeSyncStatus {
	t.Helper()
	status, body := f.callPrimary(t, f.primaryToken, http.MethodGet, "/organizations/sync-status", "")
	require.Equal(t, http.StatusOK, status, string(body))
	var syncStatus orgModel.TreeSyncStatus
	require.NoError(t, json.Unmarshal(body, &syncStatus))
	return syncStatus
}

// token returns a JWT with every scope of the shipped configuration and the claims.
func (f *b2bFixture) token(t *testing.T, claims map[string]interface{}) string {
	t.Helper()
	merged := jwt.MapClaims{
		"sub":   "b2b-subject-" + uuid.New().String(),
		"aud":   "iam-cds",
		"exp":   time.Now().Add(time.Hour).Unix(),
		"scope": f.scopes,
	}
	for name, value := range claims {
		merged[name] = value
	}
	return setup.SignJWT(t, merged)
}

// childToken returns a token that the identity server issues for the child organization.
func (f *b2bFixture) childToken(t *testing.T, org b2bOrg) string {
	t.Helper()
	return f.token(t, map[string]interface{}{constants.OrgIDClaim: org.ID})
}

// callPrimary calls the API of the primary organization. path starts after /cds/api/v1.
func (f *b2bFixture) callPrimary(t *testing.T, token, method, path, body string) (int, []byte) {
	t.Helper()
	return f.send(t, fmt.Sprintf("/t/%s%s/v1%s", f.primary.Handle, constants.APIBasePath, path),
		"Bearer "+token, method, body)
}

// callChild calls the API of a child organization on its path below the primary organization.
func (f *b2bFixture) callChild(t *testing.T, org b2bOrg, token, method, path, body string) (int, []byte) {
	t.Helper()
	return f.callChildID(t, org.ID, token, method, path, body)
}

// callChildID calls the API on the child organization path of an organization ID.
func (f *b2bFixture) callChildID(t *testing.T, orgID, token, method, path, body string) (int, []byte) {
	t.Helper()
	return f.send(t, fmt.Sprintf("/t/%s/o/%s%s/v1%s", f.primary.Handle, orgID, constants.APIBasePath, path),
		"Bearer "+token, method, body)
}

// sendEvent sends an organization event with the admin credentials of the sync endpoints, as the
// identity server does, on the path of the primary organization.
func (f *b2bFixture) sendEvent(t *testing.T, event, orgID string) (int, []byte) {
	t.Helper()
	body, err := json.Marshal(orgModel.SyncEvent{Event: event, OrgID: orgID})
	require.NoError(t, err)
	return f.sendEventBody(t, "/t/"+f.primary.Handle, basicAuth(orgScopeAdminUser, orgScopeAdminPassword),
		string(body))
}

// sendEventBody posts the body to the event sync endpoint below orgPath, for example /t/{handle} or
// /t/{handle}/o/{org_id}, with the authorization header.
func (f *b2bFixture) sendEventBody(t *testing.T, orgPath, authorization, body string) (int, []byte) {
	t.Helper()
	return f.send(t, orgPath+constants.APIBasePath+"/v1/organizations/event-sync", authorization,
		http.MethodPost, body)
}

func (f *b2bFixture) send(t *testing.T, target, authorization, method, body string) (int, []byte) {
	t.Helper()
	request := httptest.NewRequest(method, target, strings.NewReader(body))
	if authorization != "" {
		request.Header.Set("Authorization", authorization)
	}
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	f.router.ServeHTTP(recorder, request)
	return recorder.Code, recorder.Body.Bytes()
}

// waitForTreeSync polls the sync status of the primary organization until it has the state.
func (f *b2bFixture) waitForTreeSync(t *testing.T, state string) {
	t.Helper()
	var last orgModel.TreeSyncStatus
	require.Eventually(t, func() bool {
		status, body := f.callPrimary(t, f.primaryToken, http.MethodGet, "/organizations/sync-status", "")
		if status != http.StatusOK || json.Unmarshal(body, &last) != nil {
			return false
		}
		return last.State == state
	}, 10*time.Second, 20*time.Millisecond, "the tree sync did not reach %s; last status: %+v", state, last)
}

// grantAccess creates the organization access policy of the primary organization and returns its ID.
func (f *b2bFixture) grantAccess(t *testing.T, childOrgs string) string {
	t.Helper()
	status, body := f.callPrimary(t, f.primaryToken, http.MethodPost, "/organizations/access-policies",
		`{"child_orgs":`+childOrgs+`}`)
	require.Equal(t, http.StatusCreated, status, string(body))
	var policy struct {
		ID string `json:"id"`
	}
	require.NoError(t, json.Unmarshal(body, &policy))
	require.NotEmpty(t, policy.ID)
	return policy.ID
}

// idpOrg returns the organization as the identity provider reports it.
func idpOrg(org b2bOrg, name, parentID, status string) idp.Organization {
	return idp.Organization{ID: org.ID, Handle: org.Handle, Name: name, ParentID: parentID, Status: status}
}

// selected returns a child_orgs value of the selected mode with one organization and its reach.
func selected(org b2bOrg, reach string) string {
	return fmt.Sprintf(`{"mode":"selected","orgs":[{"org_id":%q,"reach":%q}]}`, org.ID, reach)
}

// errorCode returns the code of an error response body.
func errorCode(t *testing.T, body []byte) string {
	t.Helper()
	var response struct {
		Code string `json:"code"`
	}
	require.NoError(t, json.Unmarshal(body, &response), string(body))
	return response.Code
}

func basicAuth(user, password string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+password))
}
