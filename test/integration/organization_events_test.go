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
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	orgModel "github.com/wso2/identity-customer-data-service/internal/organization/model"
)

const codeBadRequest = "CDS-10001"

// newB2BOrg returns an organization with a new ID and a unique handle.
func newB2BOrg(name string) b2bOrg {
	return b2bOrg{ID: uuid.New().String(), Handle: fmt.Sprintf("b2b-%s-%d", name, time.Now().UnixNano())}
}

// Test_Organization_Events sends the organization events of the identity server to the event sync
// endpoint, with the admin credentials, and checks the stored tree and the child organization path.
func Test_Organization_Events(t *testing.T) {
	t.Run("Events_before_the_first_sync_are_ignored", func(t *testing.T) {
		f := setUpUnsyncedB2BFixture(t)

		code, body := f.sendEvent(t, orgModel.EventOrgCreated, f.a.ID)
		assert.Equal(t, http.StatusNoContent, code, string(body))
		assert.Nil(t, storedOrg(t, f.a.ID))
	})

	t.Run("Created_updated_and_deleted", func(t *testing.T) {
		f := setUpB2BFixture(t)
		f.grantAccess(t, `{"mode":"all"}`)
		a2 := newB2BOrg("a2")
		token := f.childToken(t, a2)

		f.idp.Put(idpOrg(a2, "A2", f.a.ID, orgModel.StatusActive))
		code, body := f.sendEvent(t, orgModel.EventOrgCreated, a2.ID)
		require.Equal(t, http.StatusNoContent, code, string(body))
		org := storedOrg(t, a2.ID)
		require.NotNil(t, org)
		assert.Equal(t, a2.Handle, org.OrgHandle)
		assert.Equal(t, f.a.ID, org.ParentOrgID)
		assert.Equal(t, f.primary.ID, org.PrimaryOrgID)
		assert.Equal(t, orgModel.StatusActive, org.Status)
		code, body = f.callChild(t, a2, token, http.MethodGet, profileSchemaPath, "")
		assert.Equal(t, http.StatusOK, code, string(body))

		f.idp.Put(idpOrg(a2, "A2", f.a.ID, orgModel.StatusDisabled))
		code, body = f.sendEvent(t, orgModel.EventOrgUpdated, a2.ID)
		require.Equal(t, http.StatusNoContent, code, string(body))
		assert.Equal(t, orgModel.StatusDisabled, storedOrg(t, a2.ID).Status)
		code, body = f.callChild(t, a2, token, http.MethodGet, profileSchemaPath, "")
		assert.Equal(t, http.StatusBadRequest, code, string(body))
		assert.Equal(t, codeCDSNotEnabled, errorCode(t, body))

		f.idp.Put(idpOrg(a2, "A2 renamed", f.a.ID, orgModel.StatusActive))
		code, body = f.sendEvent(t, orgModel.EventOrgUpdated, a2.ID)
		require.Equal(t, http.StatusNoContent, code, string(body))
		org = storedOrg(t, a2.ID)
		assert.Equal(t, orgModel.StatusActive, org.Status)
		assert.Equal(t, "A2 renamed", org.OrgName)
		code, body = f.callChild(t, a2, token, http.MethodGet, profileSchemaPath, "")
		assert.Equal(t, http.StatusOK, code, string(body))

		f.idp.Remove(a2.ID)
		code, body = f.sendEvent(t, orgModel.EventOrgDeleted, a2.ID)
		require.Equal(t, http.StatusNoContent, code, string(body))
		assert.Equal(t, orgModel.StatusDeleted, storedOrg(t, a2.ID).Status)
		code, body = f.callChild(t, a2, token, http.MethodGet, profileSchemaPath, "")
		assert.Equal(t, http.StatusNotFound, code, string(body))
		assert.Equal(t, codeOrganizationNotFound, errorCode(t, body))
	})

	t.Run("Event_on_the_path_of_a_child_organization", func(t *testing.T) {
		// The identity server sends the event of an organization on the path of the organization
		// where the change happened.
		f := setUpB2BFixture(t)
		a2 := newB2BOrg("a2")
		f.idp.Put(idpOrg(a2, "A2", f.a.ID, orgModel.StatusActive))
		body := fmt.Sprintf(`{"event":%q,"org_id":%q}`, orgModel.EventOrgCreated, a2.ID)

		code, response := f.sendEventBody(t, fmt.Sprintf("/t/%s/o/%s", f.primary.Handle, f.a.ID),
			basicAuth(orgScopeAdminUser, orgScopeAdminPassword), body)
		require.Equal(t, http.StatusNoContent, code, string(response))
		org := storedOrg(t, a2.ID)
		require.NotNil(t, org)
		assert.Equal(t, f.a.ID, org.ParentOrgID)
	})

	t.Run("Events_that_do_not_apply_change_nothing", func(t *testing.T) {
		f := setUpB2BFixture(t)

		// The identity provider does not know the organization.
		unknown := uuid.New().String()
		code, body := f.sendEvent(t, orgModel.EventOrgCreated, unknown)
		assert.Equal(t, http.StatusNoContent, code, string(body))
		assert.Nil(t, storedOrg(t, unknown))

		// The parent of the organization is not stored.
		orphan := newB2BOrg("orphan")
		f.idp.Put(idpOrg(orphan, "Orphan", uuid.New().String(), orgModel.StatusActive))
		code, body = f.sendEvent(t, orgModel.EventOrgCreated, orphan.ID)
		assert.Equal(t, http.StatusNoContent, code, string(body))
		assert.Nil(t, storedOrg(t, orphan.ID))

		// A delete event never deletes the primary organization.
		code, body = f.sendEvent(t, orgModel.EventOrgDeleted, f.primary.ID)
		assert.Equal(t, http.StatusNoContent, code, string(body))
		assert.Equal(t, orgModel.StatusActive, storedOrg(t, f.primary.ID).Status)

		// A delete event of an organization that CDS does not store.
		code, body = f.sendEvent(t, orgModel.EventOrgDeleted, unknown)
		assert.Equal(t, http.StatusNoContent, code, string(body))
	})

	t.Run("Delete_event_from_another_tree_is_ignored", func(t *testing.T) {
		f := setUpB2BFixture(t)
		other := setUpB2BFixture(t)

		code, body := other.sendEvent(t, orgModel.EventOrgDeleted, f.a.ID)
		assert.Equal(t, http.StatusNoContent, code, string(body))
		assert.Equal(t, orgModel.StatusActive, storedOrg(t, f.a.ID).Status)
	})

	t.Run("Admin_credentials_are_required", func(t *testing.T) {
		f := setUpB2BFixture(t)
		body := fmt.Sprintf(`{"event":%q,"org_id":%q}`, orgModel.EventOrgDeleted, f.b.ID)

		for name, authorization := range map[string]string{
			"none":           "",
			"wrong_password": basicAuth(orgScopeAdminUser, "not-the-password"),
			"wrong_user":     basicAuth("someone", orgScopeAdminPassword),
			"bearer_token":   "Bearer " + f.primaryToken,
		} {
			code, response := f.sendEventBody(t, "/t/"+f.primary.Handle, authorization, body)
			assert.Equal(t, http.StatusUnauthorized, code, "%s: %s", name, response)
		}
		assert.Equal(t, orgModel.StatusActive, storedOrg(t, f.b.ID).Status)
	})

	t.Run("Invalid_events_are_refused", func(t *testing.T) {
		f := setUpB2BFixture(t)
		auth := basicAuth(orgScopeAdminUser, orgScopeAdminPassword)

		for name, body := range map[string]string{
			"unknown_event": fmt.Sprintf(`{"event":"ORG_MOVED","org_id":%q}`, f.a.ID),
			"no_org_id":     `{"event":"ORG_CREATED"}`,
			"no_event":      fmt.Sprintf(`{"org_id":%q}`, f.a.ID),
			"not_json":      `{"event":`,
		} {
			code, response := f.sendEventBody(t, "/t/"+f.primary.Handle, auth, body)
			assert.Equal(t, http.StatusBadRequest, code, "%s: %s", name, response)
			assert.Equal(t, codeBadRequest, errorCode(t, response), name)
		}
	})

	t.Run("Events_need_CDS_enabled", func(t *testing.T) {
		f := setUpB2BFixture(t)
		code, body := f.callPrimary(t, f.primaryToken, http.MethodPatch, "/config", `{"cds_enabled":false}`)
		require.Equal(t, http.StatusOK, code, string(body))

		code, body = f.sendEvent(t, orgModel.EventOrgDeleted, f.b.ID)
		assert.Equal(t, http.StatusBadRequest, code, string(body))
		assert.Equal(t, codeCDSNotEnabled, errorCode(t, body))
		assert.Equal(t, orgModel.StatusActive, storedOrg(t, f.b.ID).Status)
	})
}
