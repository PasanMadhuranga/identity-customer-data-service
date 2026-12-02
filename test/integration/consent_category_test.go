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
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	consentModel "github.com/wso2/identity-customer-data-service/internal/consent/model"
	consentService "github.com/wso2/identity-customer-data-service/internal/consent/service"
	consentStore "github.com/wso2/identity-customer-data-service/internal/consent/store"
	orgModel "github.com/wso2/identity-customer-data-service/internal/organization/model"
	profileSchemaModel "github.com/wso2/identity-customer-data-service/internal/profile_schema/model"
	schemaService "github.com/wso2/identity-customer-data-service/internal/profile_schema/service"
	"github.com/wso2/identity-customer-data-service/internal/system/constants"
	errors2 "github.com/wso2/identity-customer-data-service/internal/system/errors"
	"github.com/wso2/identity-customer-data-service/test/setup"
)

func Test_Consent(t *testing.T) {
	org := setup.TestOrg(t, fmt.Sprintf("consent-org-%d", time.Now().UnixNano()))
	svc := consentService.GetConsentCategoryService()
	schemaSvc := schemaService.GetProfileSchemaService()

	restore := schemaService.OverrideValidateApplicationIdentifierForTest(
		func(context.Context, string, string) (error, bool) { return nil, true })
	defer restore()

	const testAppID = "app-client-001"

	// Seed schema attributes so resolveAttributeScopes can look them up.
	t.Run("PreRequisite_SeedSchema", func(t *testing.T) {
		identityAttrs := []profileSchemaModel.ProfileSchemaAttribute{
			{
				OrgID:         org.ID,
				AttributeID:   uuid.New().String(),
				AttributeName: "identity_attributes.email",
				DisplayName:   "Email",
				ValueType:     constants.StringDataType,
				MergeStrategy: "combine",
				Mutability:    constants.MutabilityReadWrite,
			},
		}
		_, err := schemaSvc.AddProfileSchemaAttributesForScope(
			context.Background(),
			identityAttrs,
			constants.IdentityAttributes,
			org.ID,
		)
		require.NoError(t, err)

		traitAttrs := []profileSchemaModel.ProfileSchemaAttribute{
			{
				OrgID:         org.ID,
				AttributeID:   uuid.New().String(),
				AttributeName: "traits.age",
				DisplayName:   "Age",
				ValueType:     constants.StringDataType,
				MergeStrategy: "combine",
				Mutability:    constants.MutabilityReadWrite,
			},
		}
		_, err = schemaSvc.AddProfileSchemaAttributesForScope(
			context.Background(),
			traitAttrs,
			constants.Traits,
			org.ID,
		)
		require.NoError(t, err)

		appAttrs := []profileSchemaModel.ProfileSchemaAttribute{
			{
				OrgID:                 org.ID,
				AttributeID:           uuid.New().String(),
				AttributeName:         "application_data.events.event_name",
				DisplayName:           "Event Name",
				ValueType:             constants.StringDataType,
				MergeStrategy:         "combine",
				Mutability:            constants.MutabilityReadWrite,
				ApplicationIdentifier: testAppID,
			},
		}
		_, err = schemaSvc.AddProfileSchemaAttributesForScope(
			context.Background(),
			appAttrs,
			constants.ApplicationData,
			org.ID,
		)
		require.NoError(t, err)
	})

	// Seed mandatory "Identity Data" category for the org.
	t.Run("PreRequisite_SeedMandatoryCategory", func(t *testing.T) {
		err := svc.SeedDefaultConsentCategory(context.Background(), org.ID)
		require.NoError(t, err)

		mandatoryIDs, err := consentStore.GetMandatoryConsentCategoryIDs(context.Background(), org.ID)
		require.NoError(t, err)
		assert.NotEmpty(t, mandatoryIDs, "mandatory Identity Data category should be seeded")
	})

	var categoryID string

	t.Run("Add_consent_category", func(t *testing.T) {
		category := consentModel.ConsentCategory{
			CategoryName: "Marketing",
			OrgID:        org.ID,
			Purpose:      "personalization",
			Destinations: []string{"crm"},
			Attributes: []consentModel.ConsentAttribute{
				{AttributeName: "identity_attributes.email"},
				{AttributeName: "traits.age"},
			},
		}
		created, err := svc.AddConsentCategory(context.Background(), org.ID, category)
		require.NoError(t, err)
		assert.Equal(t, "Marketing", created.CategoryName)
		assert.NotEmpty(t, created.CategoryIdentifier)
		assert.Len(t, created.Attributes, 2)
		// Scope must be derived automatically — never blank.
		for _, attr := range created.Attributes {
			assert.NotEmpty(t, attr.Scope, "scope should be derived for %s", attr.AttributeName)
		}
		categoryID = created.CategoryIdentifier
	})

	t.Run("CategoryIdentifier_is_UUID", func(t *testing.T) {
		_, err := uuid.Parse(categoryID)
		assert.NoError(t, err, "category_identifier should be a valid UUID")
	})

	t.Run("Get_all_consent_categories", func(t *testing.T) {
		cats, err := svc.GetAllConsentCategories(context.Background(), org.ID)
		require.NoError(t, err)
		assert.NotEmpty(t, cats)
	})

	t.Run("Get_single_category", func(t *testing.T) {
		fetched, err := svc.GetConsentCategory(context.Background(), categoryID, org.ID)
		require.NoError(t, err)
		require.NotNil(t, fetched)
		assert.Equal(t, "Marketing", fetched.CategoryName)
		assert.Len(t, fetched.Attributes, 2)
	})

	t.Run("Reject_duplicate_category_name", func(t *testing.T) {
		dup := consentModel.ConsentCategory{
			CategoryName: "Marketing",
			OrgID:        org.ID,
			Purpose:      "profiling",
		}
		_, err := svc.AddConsentCategory(context.Background(), org.ID, dup)
		assert.Error(t, err, "should reject a category with an already-used name")
	})

	t.Run("Reject_invalid_purpose", func(t *testing.T) {
		bad := consentModel.ConsentCategory{
			CategoryName: "Bad Purpose",
			OrgID:        org.ID,
			Purpose:      "unknown",
		}
		_, err := svc.AddConsentCategory(context.Background(), org.ID, bad)
		assert.Error(t, err)
	})

	t.Run("Reject_unknown_attribute_name", func(t *testing.T) {
		bad := consentModel.ConsentCategory{
			CategoryName: "Bad Attr",
			OrgID:        org.ID,
			Purpose:      "profiling",
			Attributes:   []consentModel.ConsentAttribute{{AttributeName: "identity_attributes.nonexistent"}},
		}
		_, err := svc.AddConsentCategory(context.Background(), org.ID, bad)
		assert.Error(t, err)
	})

	t.Run("Update_consent_category", func(t *testing.T) {
		updated := consentModel.ConsentCategory{
			CategoryIdentifier: categoryID,
			CategoryName:       "Marketing Updated",
			OrgID:              org.ID,
			Purpose:            "personalization",
			Attributes:         []consentModel.ConsentAttribute{{AttributeName: "traits.age"}},
		}
		err := svc.UpdateConsentCategory(context.Background(), org.ID, updated)
		require.NoError(t, err)

		fetched, err := svc.GetConsentCategory(context.Background(), categoryID, org.ID)
		require.NoError(t, err)
		assert.Equal(t, "Marketing Updated", fetched.CategoryName)
		assert.Len(t, fetched.Attributes, 1)
	})

	t.Run("Reject_update_mandatory_category", func(t *testing.T) {
		mandatoryIDs, err := consentStore.GetMandatoryConsentCategoryIDs(context.Background(), org.ID)
		require.NoError(t, err)
		require.NotEmpty(t, mandatoryIDs)

		err = svc.UpdateConsentCategory(context.Background(), org.ID, consentModel.ConsentCategory{
			CategoryIdentifier: mandatoryIDs[0],
			CategoryName:       "Tampered",
			OrgID:              org.ID,
			Purpose:            "profiling",
		})
		assert.Error(t, err, "should reject update on mandatory category")
	})

	t.Run("Reject_delete_mandatory_category", func(t *testing.T) {
		mandatoryIDs, err := consentStore.GetMandatoryConsentCategoryIDs(context.Background(), org.ID)
		require.NoError(t, err)
		require.NotEmpty(t, mandatoryIDs)

		err = svc.DeleteConsentCategory(context.Background(), mandatoryIDs[0], org.ID)
		assert.Error(t, err, "should reject deletion of mandatory category")
	})

	t.Run("Add_applicationData_attribute_with_valid_application_identifier", func(t *testing.T) {
		cat := consentModel.ConsentCategory{
			CategoryName: "App Events",
			OrgID:        org.ID,
			Purpose:      "profiling",
			Attributes: []consentModel.ConsentAttribute{
				{AttributeName: "application_data.events.event_name", ApplicationIdentifier: testAppID},
			},
		}
		created, err := svc.AddConsentCategory(context.Background(), org.ID, cat)
		require.NoError(t, err)
		require.NotNil(t, created)
		assert.Len(t, created.Attributes, 1)
		assert.Equal(t, testAppID, created.Attributes[0].ApplicationIdentifier)
		// Cleanup
		_ = svc.DeleteConsentCategory(context.Background(), created.CategoryIdentifier, org.ID)
	})

	t.Run("Add_applicationData_attribute_whose_name_another_application_also_uses", func(t *testing.T) {
		const otherAppID = "app-client-002"
		_, err := schemaSvc.AddProfileSchemaAttributesForScope(context.Background(),
			[]profileSchemaModel.ProfileSchemaAttribute{{
				OrgID:                 org.ID,
				AttributeID:           uuid.New().String(),
				AttributeName:         "application_data.events.event_name",
				DisplayName:           "Event Name",
				ValueType:             constants.StringDataType,
				MergeStrategy:         "combine",
				Mutability:            constants.MutabilityReadWrite,
				ApplicationIdentifier: otherAppID,
			}}, constants.ApplicationData, org.ID)
		require.NoError(t, err)

		for _, appID := range []string{testAppID, otherAppID} {
			created, err := svc.AddConsentCategory(context.Background(), org.ID, consentModel.ConsentCategory{
				CategoryName: "Events of " + appID,
				OrgID:        org.ID,
				Purpose:      "profiling",
				Attributes: []consentModel.ConsentAttribute{
					{AttributeName: "application_data.events.event_name", ApplicationIdentifier: appID},
				},
			})
			require.NoError(t, err, "each application gets a category over its own attribute")
			assert.Equal(t, appID, created.Attributes[0].ApplicationIdentifier)
			_ = svc.DeleteConsentCategory(context.Background(), created.CategoryIdentifier, org.ID)
		}
	})

	t.Run("Reject_applicationData_attribute_with_missing_application_identifier", func(t *testing.T) {
		cat := consentModel.ConsentCategory{
			CategoryName: "Missing ApplicationIdentifier",
			OrgID:        org.ID,
			Purpose:      "profiling",
			Attributes: []consentModel.ConsentAttribute{
				{AttributeName: "application_data.events.event_name"}, // ApplicationIdentifier deliberately empty
			},
		}
		_, err := svc.AddConsentCategory(context.Background(), org.ID, cat)
		assert.Error(t, err, "should reject applicationData attribute with no application_identifier")
	})

	t.Run("Reject_applicationData_attribute_with_mismatched_application_identifier", func(t *testing.T) {
		cat := consentModel.ConsentCategory{
			CategoryName: "Wrong ApplicationIdentifier",
			OrgID:        org.ID,
			Purpose:      "profiling",
			Attributes: []consentModel.ConsentAttribute{
				{AttributeName: "application_data.events.event_name", ApplicationIdentifier: "wrong-app-id"},
			},
		}
		_, err := svc.AddConsentCategory(context.Background(), org.ID, cat)
		assert.Error(t, err, "should reject application_identifier that does not match schema application_identifier")
	})

	t.Run("Delete_consent_category", func(t *testing.T) {
		err := svc.DeleteConsentCategory(context.Background(), categoryID, org.ID)
		require.NoError(t, err)

		deleted, _ := svc.GetConsentCategory(context.Background(), categoryID, org.ID)
		assert.Nil(t, deleted, "category should be gone after deletion")
	})
}

func Test_Consent_OrgIsolation(t *testing.T) {
	ctx := context.Background()
	suffix := time.Now().UnixNano()
	ownerOrg := setup.TestOrg(t, fmt.Sprintf("consent-owner-org-%d", suffix))
	otherOrg := setup.TestOrg(t, fmt.Sprintf("consent-other-org-%d", suffix))
	svc := consentService.GetConsentCategoryService()

	for _, org := range []orgModel.Ref{ownerOrg, otherOrg} {
		require.NoError(t, svc.SeedDefaultConsentCategory(ctx, org.ID))
	}

	ownerCat, err := svc.AddConsentCategory(ctx, ownerOrg.ID, consentModel.ConsentCategory{
		CategoryName: "Owner Marketing",
		OrgID:        ownerOrg.ID,
		Purpose:      "personalization",
	})
	require.NoError(t, err)
	ownerID := ownerCat.CategoryIdentifier

	t.Run("List_returns_only_own_org_categories", func(t *testing.T) {
		cats, err := svc.GetAllConsentCategories(ctx, otherOrg.ID)
		require.NoError(t, err)
		for _, c := range cats {
			assert.Equal(t, otherOrg.ID, c.OrgID)
			assert.NotEqual(t, ownerID, c.CategoryIdentifier)
		}
	})

	t.Run("Get_other_org_category_returns_not_found", func(t *testing.T) {
		cat, err := svc.GetConsentCategory(ctx, ownerID, otherOrg.ID)
		assert.Nil(t, cat)
		assertConsentCategoryNotFound(t, err)
	})

	t.Run("Update_other_org_category_returns_not_found", func(t *testing.T) {
		err := svc.UpdateConsentCategory(ctx, otherOrg.ID, consentModel.ConsentCategory{
			CategoryIdentifier: ownerID,
			CategoryName:       "Renamed By Other Org",
			OrgID:              otherOrg.ID,
			Purpose:            "profiling",
		})
		assertConsentCategoryNotFound(t, err)
	})

	t.Run("Delete_other_org_category_deletes_nothing", func(t *testing.T) {
		require.NoError(t, svc.DeleteConsentCategory(ctx, ownerID, otherOrg.ID))

		cat, err := svc.GetConsentCategory(ctx, ownerID, ownerOrg.ID)
		require.NoError(t, err)
		assert.NotNil(t, cat, "owner category must survive a delete by another org")
	})

	t.Run("Other_org_mandatory_category_is_not_reachable", func(t *testing.T) {
		mandatoryIDs, err := consentStore.GetMandatoryConsentCategoryIDs(ctx, ownerOrg.ID)
		require.NoError(t, err)
		require.NotEmpty(t, mandatoryIDs)

		cat, err := svc.GetConsentCategory(ctx, mandatoryIDs[0], otherOrg.ID)
		assert.Nil(t, cat)
		assertConsentCategoryNotFound(t, err)
	})

	t.Run("Owner_category_is_unchanged", func(t *testing.T) {
		cat, err := svc.GetConsentCategory(ctx, ownerID, ownerOrg.ID)
		require.NoError(t, err)
		require.NotNil(t, cat)
		assert.Equal(t, "Owner Marketing", cat.CategoryName)
		assert.Equal(t, "personalization", cat.Purpose)
	})

	t.Run("Update_unknown_category_returns_not_found", func(t *testing.T) {
		unknownID := uuid.New().String()
		err := svc.UpdateConsentCategory(ctx, ownerOrg.ID, consentModel.ConsentCategory{
			CategoryIdentifier: unknownID,
			CategoryName:       "Ghost",
			OrgID:              ownerOrg.ID,
			Purpose:            "profiling",
		})
		assertConsentCategoryNotFound(t, err)
	})

	t.Run("Delete_unknown_category_succeeds", func(t *testing.T) {
		require.NoError(t, svc.DeleteConsentCategory(ctx, uuid.New().String(), ownerOrg.ID))
	})

	t.Run("Store_delete_with_wrong_org_deletes_nothing", func(t *testing.T) {
		require.NoError(t, consentStore.DeleteConsentCategory(ctx, ownerID, otherOrg.ID))

		cat, err := consentStore.GetConsentCategoryByID(ctx, ownerID, ownerOrg.ID)
		require.NoError(t, err)
		assert.NotNil(t, cat, "owner category must survive a delete scoped to another org")
	})

	_ = svc.DeleteConsentCategory(ctx, ownerID, ownerOrg.ID)
}

func assertConsentCategoryNotFound(t *testing.T, err error) {
	t.Helper()
	require.Error(t, err)
	var clientErr *errors2.ClientError
	require.ErrorAs(t, err, &clientErr)
	assert.Equal(t, http.StatusNotFound, clientErr.StatusCode)
	assert.Equal(t, errors2.ConsentCatNotFound.Code, clientErr.ErrorMessage.Code)
}
