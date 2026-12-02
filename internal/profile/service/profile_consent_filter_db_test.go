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
package service

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	consentModel "github.com/wso2/identity-customer-data-service/internal/consent/model"
	consentService "github.com/wso2/identity-customer-data-service/internal/consent/service"
	consentStore "github.com/wso2/identity-customer-data-service/internal/consent/store"
	profileModel "github.com/wso2/identity-customer-data-service/internal/profile/model"
	"github.com/wso2/identity-customer-data-service/internal/system/constants"
)

// addCategoryWith stores a consent category over attributes of the schema.
func (e *profileEnv) addCategoryWith(t *testing.T, name string, attributes ...consentModel.ConsentAttribute) string {
	t.Helper()
	id := uuid.New().String()
	require.NoError(t, consentStore.AddConsentCategory(e.ctx, e.orgID, consentModel.ConsentCategory{
		CategoryName:       name,
		CategoryIdentifier: id,
		OrgID:              e.orgID,
		Purpose:            "profiling",
		Attributes:         attributes,
	}))
	return id
}

func traitAttribute(name string) consentModel.ConsentAttribute {
	return consentModel.ConsentAttribute{
		Scope:         constants.Traits,
		AttributeName: constants.Traits + "." + name,
		AttributeID:   "attr-" + constants.Traits + "." + name,
	}
}

func (e *profileEnv) consentTo(t *testing.T, profileID string, categories ...string) {
	t.Helper()
	records := make([]profileModel.ConsentRecord, 0, len(categories))
	for _, category := range categories {
		records = append(records, profileModel.ConsentRecord{CategoryIdentifier: category, IsConsented: true})
	}
	require.NoError(t, e.svc.UpdateProfileConsents(e.ctx, profileID, e.orgID, records))
}

func fullProfile(profileID string) profileModel.ProfileResponse {
	return profileModel.ProfileResponse{
		ProfileID:          profileID,
		UserID:             "u-1",
		IdentityAttributes: map[string]interface{}{"email": "a@b.c"},
		Traits:             map[string]interface{}{"city": "Colombo", "age": 30, "tier": "gold"},
		ApplicationData: map[string]map[string]interface{}{
			"app-1": {"theme": "dark", "other": "hidden"},
		},
	}
}

func TestConsentFilterKeepsOnlyWhatTheProfileConsentedTo(t *testing.T) {
	env := newProfileEnv(t)
	profile := env.createWithCity(t, "Colombo")
	analytics := env.addCategoryWith(t, "Analytics", traitAttribute("city"))
	offers := env.addCategoryWith(t, "Offers", traitAttribute("tier"))
	env.consentTo(t, profile.ProfileID, analytics)

	got, err := FilterProfileByConsent(env.ctx, fullProfile(profile.ProfileID), profile.ProfileID, env.orgID,
		[]string{analytics, offers})

	require.NoError(t, err)
	assert.Equal(t, map[string]interface{}{"city": "Colombo"}, got.Traits,
		"the category it did not consent to adds nothing")
	assert.Nil(t, got.IdentityAttributes)
	assert.Nil(t, got.ApplicationData)
	assert.Equal(t, profile.ProfileID, got.ProfileID, "the identifiers are always kept")
	assert.Equal(t, "u-1", got.UserID)
}

func TestConsentFilterUnitesTheConsentedCategories(t *testing.T) {
	env := newProfileEnv(t)
	profile := env.createWithCity(t, "Colombo")
	analytics := env.addCategoryWith(t, "Analytics", traitAttribute("city"))
	offers := env.addCategoryWith(t, "Offers", traitAttribute("tier"), traitAttribute("age"))
	env.consentTo(t, profile.ProfileID, analytics, offers)

	got, err := FilterProfileByConsent(env.ctx, fullProfile(profile.ProfileID), profile.ProfileID, env.orgID,
		[]string{analytics, offers, analytics})

	require.NoError(t, err)
	assert.Equal(t, map[string]interface{}{"city": "Colombo", "age": 30, "tier": "gold"}, got.Traits)
}

func TestConsentFilterReturnsNothingWithoutConsentOrCategories(t *testing.T) {
	env := newProfileEnv(t)
	profile := env.createWithCity(t, "Colombo")
	analytics := env.addCategoryWith(t, "Analytics", traitAttribute("city"))

	notConsented, err := FilterProfileByConsent(env.ctx, fullProfile(profile.ProfileID), profile.ProfileID, env.orgID,
		[]string{analytics})
	require.NoError(t, err)
	assert.Nil(t, notConsented.Traits)
	assert.Nil(t, notConsented.IdentityAttributes)

	none, err := FilterProfileByConsent(env.ctx, fullProfile(profile.ProfileID), profile.ProfileID, env.orgID, nil)
	require.NoError(t, err)
	assert.Nil(t, none.Traits)

	env.consentTo(t, profile.ProfileID, analytics)
	unknown, err := FilterProfileByConsent(env.ctx, fullProfile(profile.ProfileID), profile.ProfileID, env.orgID,
		[]string{"not-a-category"})
	require.NoError(t, err)
	assert.Nil(t, unknown.Traits, "a category the organization does not have is ignored")
}

func TestConsentFilterAlwaysKeepsTheMandatoryIdentityData(t *testing.T) {
	env := newProfileEnv(t)
	profile := env.createWithCity(t, "Colombo")
	require.NoError(t, consentStore.SeedDefaultIdentityDataCategory(env.ctx, env.orgID))

	got, err := FilterProfileByConsent(env.ctx, fullProfile(profile.ProfileID), profile.ProfileID, env.orgID, nil)

	require.NoError(t, err)
	assert.Equal(t, map[string]interface{}{"email": "a@b.c"}, got.IdentityAttributes,
		"identity attributes need no consent")
	assert.Nil(t, got.Traits)
}

func themeAttribute(appID string) consentModel.ConsentAttribute {
	return consentModel.ConsentAttribute{
		Scope:                 constants.ApplicationData,
		AttributeName:         constants.ApplicationData + ".theme",
		AttributeID:           "attr-" + appID + "-theme",
		ApplicationIdentifier: appID,
	}
}

func TestConsentFilterKeepsTheApplicationDataOfAConsentedGroup(t *testing.T) {
	env := newProfileEnv(t)
	env.seedSchemaForApp(t, "app-1")
	profile := env.createWithCity(t, "Colombo")
	category := env.addCategoryWith(t, "Apps", themeAttribute("app-1"))
	env.consentTo(t, profile.ProfileID, category)

	full := fullProfile(profile.ProfileID)
	full.ApplicationData["app-2"] = map[string]interface{}{"theme": "light"}
	got, err := FilterProfileByConsent(env.ctx, full, profile.ProfileID, env.orgID, []string{category})

	require.NoError(t, err)
	assert.Equal(t, map[string]map[string]interface{}{"app-1": {"theme": "dark"}}, got.ApplicationData,
		"only the data group that the category names is kept, and only for its application")
}

// The category is made as the API makes it, over the attribute as the schema names it, and the
// data is written and read as an application writes and reads its own.
func TestApplicationReadsItsConsentedApplicationData(t *testing.T) {
	env := newProfileEnv(t)
	env.seedSchemaForApp(t, "app-1")
	category, err := consentService.GetConsentCategoryService().AddConsentCategory(env.ctx, env.orgID,
		consentModel.ConsentCategory{
			CategoryName: "Personalised experience",
			Purpose:      "personalization",
			Attributes: []consentModel.ConsentAttribute{
				{AttributeName: "application_data.theme", ApplicationIdentifier: "app-1"},
				{AttributeName: "traits.city"},
			},
		})
	require.NoError(t, err)
	created := env.create(t, profileModel.ProfileRequest{
		Traits:          map[string]interface{}{"city": "Colombo"},
		ApplicationData: map[string]interface{}{"app-1": map[string]interface{}{"theme": "dark"}},
	})
	env.consentTo(t, created.ProfileID, category.CategoryIdentifier)

	stored, err := env.svc.GetProfile(env.ctx, created.ProfileID, env.orgID)
	require.NoError(t, err)
	stored.ApplicationData = FilterApplicationData(stored.ApplicationData, "app-1", false,
		ApplicationDataFilterParams{IncludeAppData: true})
	got, err := FilterProfileByConsent(env.ctx, *stored, stored.ProfileID, env.orgID,
		[]string{category.CategoryIdentifier})

	require.NoError(t, err)
	assert.Equal(t, map[string]interface{}{"city": "Colombo"}, got.Traits)
	assert.Equal(t, map[string]map[string]interface{}{"app-1": {"theme": "dark"}}, got.ApplicationData)
}

func TestListingFiltersEachProfileByItsOwnConsent(t *testing.T) {
	env := newProfileEnv(t)
	consented := env.createWithCity(t, "Colombo")
	notConsented := env.createWithCity(t, "Kandy")
	analytics := env.addCategoryWith(t, "Analytics", traitAttribute("city"))
	env.consentTo(t, consented.ProfileID, analytics)

	profiles, _, err := env.svc.GetAllProfilesCursor(env.ctx, env.orgID, 10, nil)
	require.NoError(t, err)
	require.Len(t, profiles, 2)

	got, err := FilterProfilesForCaller(env.ctx, profiles, env.orgID, "", []string{analytics}, nil)

	require.NoError(t, err)
	byID := profilesByID(got)
	require.Len(t, byID, 2, "filtering by consent leaves no profile out when nothing is filtered on")
	assert.Equal(t, map[string]interface{}{"city": "Colombo"}, byID[consented.ProfileID].Traits)
	assert.Nil(t, byID[notConsented.ProfileID].Traits, "a profile that did not consent shares nothing")
}

func TestListingDoesNotSelectAProfileByAValueItDidNotConsentToShare(t *testing.T) {
	env := newProfileEnv(t)
	consented := env.createWithCity(t, "Colombo")
	notConsented := env.createWithCity(t, "Colombo")
	analytics := env.addCategoryWith(t, "Analytics", traitAttribute("city"))
	env.consentTo(t, consented.ProfileID, analytics)

	filters := []string{"traits.city eq Colombo"}
	profiles, _, err := env.svc.GetAllProfilesWithFilterCursor(env.ctx, env.orgID, filters, nil, 10, nil)
	require.NoError(t, err)
	require.Len(t, profiles, 2, "both profiles hold the value")

	got, err := FilterProfilesForCaller(env.ctx, profiles, env.orgID, "", []string{analytics}, filters)

	require.NoError(t, err)
	byID := profilesByID(got)
	assert.Contains(t, byID, consented.ProfileID)
	assert.NotContains(t, byID, notConsented.ProfileID,
		"the listing would otherwise tell the caller a value the profile does not share")
}

// A listing requires, for each term the caller could read only with a profile's consent, that the
// profile consented to a requested category that grants the term.
func TestListingConsentRequiresACategoryThatGrantsEachTerm(t *testing.T) {
	env := newProfileEnv(t)
	analytics := env.addCategoryWith(t, "Analytics", traitAttribute("city"))
	require.NoError(t, consentStore.AddConsentCategory(env.ctx, env.orgID, consentModel.ConsentCategory{
		CategoryName:       "Identity Data",
		CategoryIdentifier: uuid.New().String(),
		OrgID:              env.orgID,
		Purpose:            "profiling",
		IsMandatory:        true,
	}))

	tests := []struct {
		name       string
		consentIDs []string
		filters    []string
		want       [][]string
	}{
		{"no filters", []string{analytics}, nil, nil},
		{"profile and user ids", []string{analytics}, []string{"user_id eq u", "profile_id sw p"}, nil},
		{"a trait a requested category grants", []string{analytics}, []string{"traits.city eq Colombo"},
			[][]string{{analytics}}},
		{"a field of that trait", []string{analytics}, []string{"traits.city.name eq Colombo"},
			[][]string{{analytics}}},
		{"an identity attribute, which the mandatory category grants", nil,
			[]string{"identity_attributes.email eq a@b.c"}, nil},
		{"a trait no category grants", []string{analytics}, []string{"traits.age eq 3"}, [][]string{{}}},
		{"a granted trait without its category requested", nil, []string{"traits.city eq Colombo"},
			[][]string{{}}},
		{"another application's data", []string{analytics}, []string{"application_data.other-app.theme eq dark"},
			[][]string{{}}},
		{"one group per term that needs consent", []string{analytics},
			[]string{"traits.city eq Colombo", "identity_attributes.email eq a@b.c", "user_id eq u",
				"traits.age eq 3"},
			[][]string{{analytics}, {}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ListingConsent(env.ctx, env.orgID, "client-x", tt.consentIDs, tt.filters)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestListingKeepsOnlyTheCallersApplicationData(t *testing.T) {
	env := newProfileEnv(t)
	env.seedSchemaForApp(t, "app-1")
	profile := env.createWithCity(t, "Colombo")
	category := env.addCategoryWith(t, "Apps", themeAttribute("app-1"))
	env.consentTo(t, profile.ProfileID, category)

	listed := fullProfile(profile.ProfileID)
	listed.ApplicationData["app-2"] = map[string]interface{}{"theme": "light"}

	got, err := FilterProfilesForCaller(env.ctx, []profileModel.ProfileResponse{listed}, env.orgID, "app-1",
		[]string{category}, nil)

	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, map[string]map[string]interface{}{"app-1": {"theme": "dark"}}, got[0].ApplicationData,
		"another application's data is not listed")
}

func TestListingSelectsByTheCallersConsentedApplicationData(t *testing.T) {
	env := newProfileEnv(t)
	env.seedSchemaForApp(t, "app-1")
	consented := env.createWithCity(t, "Colombo")
	notConsented := env.createWithCity(t, "Colombo")
	category := env.addCategoryWith(t, "Apps", themeAttribute("app-1"))
	env.consentTo(t, consented.ProfileID, category)

	filters := ScopeFiltersToCaller([]string{"application_data.theme eq dark"}, "app-1")
	listed := []profileModel.ProfileResponse{fullProfile(consented.ProfileID), fullProfile(notConsented.ProfileID)}
	got, err := FilterProfilesForCaller(env.ctx, listed, env.orgID, "app-1", []string{category}, filters)

	require.NoError(t, err)
	require.Len(t, got, 1, "only the profile that shares the data it is selected by is listed")
	assert.Equal(t, consented.ProfileID, got[0].ProfileID)

	otherApp, err := FilterProfilesForCaller(env.ctx, listed, env.orgID, "app-2", []string{category},
		ScopeFiltersToCaller([]string{"application_data.theme eq dark"}, "app-2"))
	require.NoError(t, err)
	assert.Empty(t, otherApp, "consent to one application's data group does not cover another's")
}

func TestFuzzyResultsAreFilteredForTheCaller(t *testing.T) {
	env := newProfileEnv(t)
	consented := env.createWithCity(t, "Colombo")
	notConsented := env.createWithCity(t, "Colombo")
	analytics := env.addCategoryWith(t, "Analytics", traitAttribute("city"))
	env.consentTo(t, consented.ProfileID, analytics)

	results := []profileModel.FuzzyMatchResult{
		{Profile: fullProfile(consented.ProfileID), MatchScore: 0.9},
		{Profile: fullProfile(notConsented.ProfileID), MatchScore: 0.9},
	}

	got, err := FilterFuzzyResultsForCaller(env.ctx, results, env.orgID, "", []string{analytics},
		[]string{"traits.city eq Colombo"})

	require.NoError(t, err)
	require.Len(t, got, 1, "a match on a value the profile does not share is not returned")
	assert.Equal(t, consented.ProfileID, got[0].Profile.ProfileID)
	assert.Equal(t, map[string]interface{}{"city": "Colombo"}, got[0].Profile.Traits)
	assert.Equal(t, 0.9, got[0].MatchScore)
}

func profilesByID(profiles []profileModel.ProfileResponse) map[string]profileModel.ProfileResponse {
	byID := make(map[string]profileModel.ProfileResponse, len(profiles))
	for _, profile := range profiles {
		byID[profile.ProfileID] = profile
	}
	return byID
}
