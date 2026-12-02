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
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	consentModel "github.com/wso2/identity-customer-data-service/internal/consent/model"
	consentStore "github.com/wso2/identity-customer-data-service/internal/consent/store"
	"github.com/wso2/identity-customer-data-service/internal/profile/model"
	schemaModel "github.com/wso2/identity-customer-data-service/internal/profile_schema/model"
	schemaStore "github.com/wso2/identity-customer-data-service/internal/profile_schema/store"
	"github.com/wso2/identity-customer-data-service/internal/system/constants"
)

// listPages walks a filtered listing one profile per page and returns the profiles it lists and
// the profiles its cursors point at.
func (e *profileHandlerEnv) listPages(t *testing.T, query string) (listed, pointedAt map[string]bool) {
	t.Helper()
	listed, pointedAt = map[string]bool{}, map[string]bool{}
	cursor := ""
	for pages := 0; pages < 10; pages++ {
		q := "?page_size=1&" + query
		if cursor != "" {
			q += "&cursor=" + url.QueryEscape(cursor)
		}
		recorder := e.call(t, e.h.GetAllProfiles, http.MethodGet, e.auth.ValidToken, q, "", nil)
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		var page model.ProfileListAPIResponse
		require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &page))
		for _, item := range page.Items {
			listed[item.ProfileID] = true
		}
		for _, c := range []string{page.Pagination.NextCursor, page.Pagination.PreviousCursor} {
			if c == "" {
				continue
			}
			decoded, err := model.DecodeProfileCursor(c)
			require.NoError(t, err)
			pointedAt[decoded.ProfileID] = true
		}
		cursor = page.Pagination.NextCursor
		if cursor == "" {
			break
		}
	}
	return listed, pointedAt
}

// A caller that is not a system application pages only through the profiles it may see: the
// pages and their cursors are the same as if the other profiles did not exist.
func TestGetAllProfilesPagesOnlyThroughTheProfilesTheCallerMaySee(t *testing.T) {
	env := newProfileHandlerEnv(t)
	category := "paging-city"
	require.NoError(t, consentStore.AddConsentCategory(env.ctx, env.orgID, consentModel.ConsentCategory{
		CategoryName:       "Analytics",
		CategoryIdentifier: category,
		OrgID:              env.orgID,
		Purpose:            "profiling",
		Attributes: []consentModel.ConsentAttribute{{
			Scope:         constants.Traits,
			AttributeName: constants.Traits + ".city",
			AttributeID:   "attr-" + constants.Traits + ".city",
		}},
	}))
	consented := env.createProfile(t, "Colombo")
	require.NoError(t, env.svc.UpdateProfileConsents(env.ctx, consented.ProfileID, env.orgID,
		[]model.ConsentRecord{{CategoryIdentifier: category, IsConsented: true}}))
	env.createProfile(t, "Colombo")
	env.createProfile(t, "Colombo")

	listed, pointedAt := env.listPages(t, "filter=traits.city+eq+Colombo&consentCategoryId="+category)
	assert.Equal(t, map[string]bool{consented.ProfileID: true}, listed)
	for id := range pointedAt {
		assert.Equal(t, consented.ProfileID, id, "a cursor points only at a profile the caller may see")
	}

	listed, pointedAt = env.listPages(t, "filter=traits.city+eq+Colombo")
	assert.Empty(t, listed, "no category requested shares no trait")
	assert.Empty(t, pointedAt)

	// The data of another application is never the caller's to filter on.
	require.NoError(t, schemaStore.AddProfileSchemaAttributesForScope(env.ctx, []schemaModel.ProfileSchemaAttribute{{
		AttributeID: "attr-other-theme", AttributeName: constants.ApplicationData + ".theme",
		Scope: constants.ApplicationData, ApplicationIdentifier: "other-app", ValueType: constants.StringDataType,
		MergeStrategy: "overwrite", Mutability: constants.MutabilityReadWrite,
	}}, constants.ApplicationData, env.orgID))
	for i := 0; i < 2; i++ {
		_, err := env.svc.CreateProfile(env.ctx, model.ProfileRequest{
			ApplicationData: map[string]interface{}{"other-app": map[string]interface{}{"theme": "dark"}},
		}, env.orgID)
		require.NoError(t, err)
	}
	listed, pointedAt = env.listPages(t, "filter=application_data.other-app.theme+eq+dark")
	assert.Empty(t, listed)
	assert.Empty(t, pointedAt, "a cursor points at no profile selected by another application's data")
}
