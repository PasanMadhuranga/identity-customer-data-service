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
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	sharingModel "github.com/wso2/identity-customer-data-service/internal/sharing/model"
)

const (
	codeSubOrgWriteNotAllowed  = "CDS-17013"
	codeSharedResourceReadOnly = "CDS-17015"
	originOwned                = "OWNED"
	originShared               = "SHARED"
	originInherited            = "INHERITED"
	schemaSharingApp           = "b2b-sharing-app"
)

// schemaSharingFixture is a b2bFixture whose access policy reaches every child organization, with
// these attributes in the primary organization: identity_attributes.email, traits.city, traits.tier,
// the complex traits.address with traits.address.city, and one application data attribute.
type schemaSharingFixture struct {
	*b2bFixture
	email, city, tier, address, addressCity, appData string
}

func setUpSchemaSharingFixture(t *testing.T) *schemaSharingFixture {
	t.Helper()
	f := &schemaSharingFixture{b2bFixture: setUpB2BFixture(t)}
	f.grantAccess(t, `{"mode":"all"}`)

	f.email = f.addIdentityAttribute(t, "identity_attributes.email").AttributeID
	traits := f.addTraits(t, "traits.city", "traits.tier", "traits.address.city")
	f.city, f.tier, f.addressCity = traits["traits.city"].AttributeID, traits["traits.tier"].AttributeID,
		traits["traits.address.city"].AttributeID
	f.address = f.addAttributes(t, "traits", fmt.Sprintf(`[{"attribute_name":"traits.address",`+
		`"value_type":"complex","merge_strategy":"combine","sub_attributes":[{"attribute_id":%q,`+
		`"attribute_name":"traits.address.city"}]}]`, f.addressCity))[0].AttributeID
	f.appData = f.addApplicationAttribute(t, "application_data.plan", schemaSharingApp).AttributeID
	return f
}

func traitPath(attributeID string) string { return "/profile-schema/traits/" + attributeID }

// Test_Organization_SchemaSharing shares the schema attributes of the primary organization with its
// child organizations, and reads the effective schema of each child organization.
func Test_Organization_SchemaSharing(t *testing.T) {
	t.Run("Policy_lifecycle", func(t *testing.T) {
		f := setUpSchemaSharingFixture(t)
		policies := traitPath(f.city) + "/sharing-policies"

		code, body := f.callPrimary(t, f.primaryToken, http.MethodPost, policies,
			`{"child_orgs":`+selected(f.a, "org")+`}`)
		require.Equal(t, http.StatusCreated, code, string(body))
		var created sharingModel.PolicyResponse
		require.NoError(t, json.Unmarshal(body, &created))
		assert.Equal(t, "SCHEMA_ATTRIBUTE", created.ResourceType)
		assert.Equal(t, f.city, created.ResourceID)
		assert.Equal(t, f.primary.ID, created.OwningOrgID)
		assert.Equal(t, f.primary.ID, created.InitiatingOrgID)
		policyPath := policies + "/" + created.ID

		code, body = f.callPrimary(t, f.primaryToken, http.MethodPost, policies, `{"child_orgs":{"mode":"all"}}`)
		assert.Equal(t, http.StatusConflict, code, string(body))
		assert.Equal(t, codeSharePolicyExists, errorCode(t, body))

		code, body = f.callPrimary(t, f.primaryToken, http.MethodGet, policies, "")
		require.Equal(t, http.StatusOK, code, string(body))
		var list sharingModel.PolicyList
		require.NoError(t, json.Unmarshal(body, &list))
		assert.Equal(t, 1, list.TotalResults)

		code, body = f.callPrimary(t, f.primaryToken, http.MethodGet, policyPath, "")
		require.Equal(t, http.StatusOK, code, string(body))

		code, body = f.callPrimary(t, f.primaryToken, http.MethodPut, policyPath,
			`{"child_orgs":`+selected(f.a, "subtree")+`}`)
		require.Equal(t, http.StatusOK, code, string(body))
		var updated sharingModel.PolicyResponse
		require.NoError(t, json.Unmarshal(body, &updated))
		assert.Equal(t, []sharingModel.ChildOrg{{OrgID: f.a.ID, Reach: "subtree"}}, updated.ChildOrgs.Orgs)

		code, body = f.callPrimary(t, f.primaryToken, http.MethodGet, policies+"/"+uuid.New().String(), "")
		assert.Equal(t, http.StatusNotFound, code, string(body))
		assert.Equal(t, codeSharePolicyNotFound, errorCode(t, body))

		code, body = f.callPrimary(t, f.primaryToken, http.MethodDelete, policyPath, "")
		require.Equal(t, http.StatusNoContent, code, string(body))
		code, body = f.callPrimary(t, f.primaryToken, http.MethodGet, policyPath, "")
		assert.Equal(t, http.StatusNotFound, code, string(body))
	})

	t.Run("Child_sees_owned_inherited_and_shared_attributes", func(t *testing.T) {
		f := setUpSchemaSharingFixture(t)
		f.share(t, traitPath(f.city), selected(f.a, "org"))

		schema := f.childSchema(t, f.a)
		assert.Equal(t, map[string]string{"traits.city": originShared}, origins(schema.Traits))
		assert.Equal(t, map[string]string{"identity_attributes.email": originInherited},
			origins(schema.IdentityAttributes))
		assert.Empty(t, schema.ApplicationData)

		code, body := f.callChild(t, f.a, f.childToken(t, f.a), http.MethodGet, traitPath(f.city), "")
		assert.Equal(t, http.StatusOK, code, string(body))
		code, body = f.callChild(t, f.a, f.childToken(t, f.a), http.MethodGet, traitPath(f.tier), "")
		assert.Equal(t, http.StatusNotFound, code, string(body))

		// The primary organization sees its own attributes as owned.
		code, body = f.callPrimary(t, f.primaryToken, http.MethodGet, "/profile-schema/traits", "")
		require.Equal(t, http.StatusOK, code, string(body))
		var traits []struct {
			AttributeName string `json:"attribute_name"`
			Origin        string `json:"origin"`
		}
		require.NoError(t, json.Unmarshal(body, &traits))
		for _, attr := range traits {
			assert.Contains(t, []string{originOwned, ""}, attr.Origin, attr.AttributeName)
		}
	})

	t.Run("Reach_decides_which_children_see_the_attribute", func(t *testing.T) {
		f := setUpSchemaSharingFixture(t)
		policyID := f.share(t, traitPath(f.city), selected(f.a, "org"))

		assert.Empty(t, f.childSchema(t, f.a1).Traits, "reach org leaves out the grandchild")
		assert.Empty(t, f.childSchema(t, f.b).Traits, "the policy does not select the sibling")

		code, body := f.callPrimary(t, f.primaryToken, http.MethodPut,
			traitPath(f.city)+"/sharing-policies/"+policyID, `{"child_orgs":`+selected(f.a, "subtree")+`}`)
		require.Equal(t, http.StatusOK, code, string(body))
		assert.Equal(t, map[string]string{"traits.city": originShared}, origins(f.childSchema(t, f.a1).Traits))
		assert.Empty(t, f.childSchema(t, f.b).Traits)

		code, body = f.callPrimary(t, f.primaryToken, http.MethodDelete,
			traitPath(f.city)+"/sharing-policies/"+policyID, "")
		require.Equal(t, http.StatusNoContent, code, string(body))
		assert.Empty(t, f.childSchema(t, f.a).Traits, "the attribute goes with its policy")
		assert.Empty(t, f.childSchema(t, f.a1).Traits)
	})

	t.Run("Mode_all_shares_with_every_child", func(t *testing.T) {
		f := setUpSchemaSharingFixture(t)
		f.share(t, traitPath(f.city), `{"mode":"all"}`)

		for _, org := range []b2bOrg{f.a, f.a1, f.b} {
			assert.Equal(t, map[string]string{"traits.city": originShared}, origins(f.childSchema(t, org).Traits),
				org.Handle)
		}
	})

	t.Run("Complex_attribute_is_shared_with_its_sub_attributes", func(t *testing.T) {
		f := setUpSchemaSharingFixture(t)
		f.share(t, traitPath(f.address), `{"mode":"all"}`)

		assert.Equal(t, map[string]string{"traits.address": originShared, "traits.address.city": originShared},
			origins(f.childSchema(t, f.a).Traits))
	})

	t.Run("Application_data_attribute_is_shared_under_its_application", func(t *testing.T) {
		f := setUpSchemaSharingFixture(t)
		f.share(t, "/profile-schema/application_data/"+f.appData, `{"mode":"all"}`)

		schema := f.childSchema(t, f.a)
		require.Contains(t, schema.ApplicationData, schemaSharingApp, "application data: %+v", schema.ApplicationData)
		assert.Equal(t, map[string]string{"application_data.plan": originShared},
			origins(schema.ApplicationData[schemaSharingApp]))
	})

	t.Run("Attributes_that_cannot_be_shared", func(t *testing.T) {
		f := setUpSchemaSharingFixture(t)
		for name, call := range map[string]struct {
			path   string
			status int
			code   string
		}{
			"identity_attribute": {"/profile-schema/identity_attributes/" + f.email, http.StatusBadRequest,
				codeShareBadRequest},
			"sub_attribute":     {traitPath(f.addressCity), http.StatusBadRequest, codeShareBadRequest},
			"unknown_attribute": {traitPath(uuid.New().String()), http.StatusNotFound, ""},
			"wrong_scope":       {"/profile-schema/application_data/" + f.city, http.StatusNotFound, ""},
		} {
			code, body := f.callPrimary(t, f.primaryToken, http.MethodPost, call.path+"/sharing-policies",
				`{"child_orgs":{"mode":"all"}}`)
			assert.Equal(t, call.status, code, "%s: %s", name, body)
			if call.code != "" {
				assert.Equal(t, call.code, errorCode(t, body), name)
			}
		}

		code, body := f.callPrimary(t, f.primaryToken, http.MethodPost, traitPath(f.city)+"/sharing-policies",
			`{"child_orgs":`+selected(f.a1, "org")+`}`)
		assert.Equal(t, http.StatusBadRequest, code, "not a direct child: %s", body)
		assert.Equal(t, codeShareBadRequest, errorCode(t, body))
	})

	t.Run("Owner_deletes_a_shared_attribute", func(t *testing.T) {
		// A delete of a whole scope or of the whole schema is covered by the fix of its cleanup, on
		// its own branch.
		f := setUpSchemaSharingFixture(t)
		policyID := f.share(t, traitPath(f.city), `{"mode":"all"}`)
		require.Equal(t, map[string]string{"traits.city": originShared}, origins(f.childSchema(t, f.a).Traits))

		code, body := f.callPrimary(t, f.primaryToken, http.MethodDelete, traitPath(f.city), "")
		require.Equal(t, http.StatusNoContent, code, string(body))

		assert.False(t, policyStored(t, policyID), "the sharing policy of the deleted attribute is stored")
		assert.Empty(t, f.childSchema(t, f.a).Traits)
		code, body = f.callChild(t, f.a, f.childToken(t, f.a), http.MethodGet, traitPath(f.city), "")
		assert.Equal(t, http.StatusNotFound, code, string(body))
	})

	t.Run("Child_cannot_write_the_schema", func(t *testing.T) {
		f := setUpSchemaSharingFixture(t)
		f.share(t, traitPath(f.city), `{"mode":"all"}`)
		// guardCode is the code of the service when the authorization lets the write through.
		calls := []struct{ method, path, body, guardCode string }{
			{http.MethodPost, "/profile-schema/traits",
				`[{"attribute_name":"traits.mine","value_type":"string","merge_strategy":"combine"}]`,
				codeSubOrgWriteNotAllowed},
			{http.MethodPut, traitPath(f.city), `{"display_name":"Town"}`, codeSubOrgWriteNotAllowed},
			{http.MethodDelete, traitPath(f.city), "", codeSubOrgWriteNotAllowed},
			{http.MethodDelete, "/profile-schema/traits", "", codeSubOrgWriteNotAllowed},
			{http.MethodDelete, "/profile-schema", "", codeSubOrgWriteNotAllowed},
			{http.MethodPost, traitPath(f.city) + "/sharing-policies", `{"child_orgs":{"mode":"all"}}`,
				codeSharedResourceReadOnly},
		}

		// The shipped configuration has no org: scope for a schema write, so the authorization
		// refuses every write.
		for _, call := range calls {
			code, body := f.callChild(t, f.a, f.childToken(t, f.a), call.method, call.path, call.body)
			assert.Equal(t, http.StatusForbidden, code, "%s %s: %s", call.method, call.path, body)
			assert.Equal(t, codeForbidden, errorCode(t, body), "%s %s", call.method, call.path)
		}

		// With org: scopes for the writes, the service refuses them.
		f.grantOrgWriteScopes(t, "profile_schema:create", "profile_schema:update", "profile_schema:delete",
			"profile_schema:share_update")
		for _, call := range calls {
			code, body := f.callChild(t, f.a, f.childToken(t, f.a), call.method, call.path, call.body)
			assert.Equal(t, http.StatusForbidden, code, "%s %s: %s", call.method, call.path, body)
			assert.Equal(t, call.guardCode, errorCode(t, body), "%s %s", call.method, call.path)
		}

		schema := f.childSchema(t, f.a)
		assert.Equal(t, map[string]string{"traits.city": originShared}, origins(schema.Traits))
	})
}
