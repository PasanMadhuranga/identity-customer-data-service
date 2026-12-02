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
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	adminModel "github.com/wso2/identity-customer-data-service/internal/admin_config/model"
	adminService "github.com/wso2/identity-customer-data-service/internal/admin_config/service"
	adminStore "github.com/wso2/identity-customer-data-service/internal/admin_config/store"
	consentModel "github.com/wso2/identity-customer-data-service/internal/consent/model"
	consentService "github.com/wso2/identity-customer-data-service/internal/consent/service"
	"github.com/wso2/identity-customer-data-service/internal/identity_resolution/engine"
	irStore "github.com/wso2/identity-customer-data-service/internal/identity_resolution/store"
	profileModel "github.com/wso2/identity-customer-data-service/internal/profile/model"
	profileService "github.com/wso2/identity-customer-data-service/internal/profile/service"
	schemaModel "github.com/wso2/identity-customer-data-service/internal/profile_schema/model"
	schemaService "github.com/wso2/identity-customer-data-service/internal/profile_schema/service"
	"github.com/wso2/identity-customer-data-service/internal/system/constants"
	errors2 "github.com/wso2/identity-customer-data-service/internal/system/errors"
	urModel "github.com/wso2/identity-customer-data-service/internal/unification_rules/model"
	urService "github.com/wso2/identity-customer-data-service/internal/unification_rules/service"
	"github.com/wso2/identity-customer-data-service/test/setup"
)

func requireBadRequest(t *testing.T, err error) {
	t.Helper()
	var clientErr *errors2.ClientError
	require.True(t, errors.As(err, &clientErr), "expected a client error, got %v", err)
	require.Equal(t, http.StatusBadRequest, clientErr.StatusCode)
}

func Test_AttributeNameLengthLimit(t *testing.T) {
	ctx := context.Background()
	org := setup.TestOrg(t, fmt.Sprintf("name-limit-%d", time.Now().UnixNano()))
	schemaSvc := schemaService.GetProfileSchemaService()
	trait := func(id, name string) schemaModel.ProfileSchemaAttribute {
		return schemaModel.ProfileSchemaAttribute{AttributeName: "traits." + name, AttributeID: id + "-" + org.ID,
			ValueType: constants.StringDataType, MergeStrategy: "overwrite", Mutability: constants.MutabilityReadWrite}
	}
	prefix := len("traits.")

	_, err := schemaSvc.AddProfileSchemaAttributesForScope(ctx, []schemaModel.ProfileSchemaAttribute{
		trait("ascii-max", strings.Repeat("a", constants.MaxAttributeNameLength-prefix)),
		trait("multibyte-max", strings.Repeat("é", constants.MaxAttributeNameLength-prefix)),
	}, constants.Traits, org.ID)
	require.NoError(t, err, "names of exactly the column size are stored")

	_, err = schemaSvc.AddProfileSchemaAttributesForScope(ctx, []schemaModel.ProfileSchemaAttribute{
		trait("too-long", strings.Repeat("b", constants.MaxAttributeNameLength-prefix+1)),
	}, constants.Traits, org.ID)
	requireBadRequest(t, err)

	_, err = schemaSvc.AddProfileSchemaAttributesForScope(ctx, []schemaModel.ProfileSchemaAttribute{
		trait("very-long", strings.Repeat("c", 1000)),
	}, constants.Traits, org.ID)
	requireBadRequest(t, err)
}

func Test_IntegerTraitRange(t *testing.T) {
	ctx := context.Background()
	org := setup.TestOrg(t, fmt.Sprintf("int-range-%d", time.Now().UnixNano()))
	_, err := schemaService.GetProfileSchemaService().AddProfileSchemaAttributesForScope(ctx,
		[]schemaModel.ProfileSchemaAttribute{{AttributeName: "traits.count", AttributeID: "count-" + org.ID,
			ValueType: constants.IntegerDataType, MergeStrategy: "overwrite",
			Mutability: constants.MutabilityReadWrite}}, constants.Traits, org.ID)
	require.NoError(t, err)
	profileSvc := profileService.GetProfilesService()

	for _, v := range []float64{42, -7, constants.MaxSafeInteger, -constants.MaxSafeInteger} {
		created, err := profileSvc.CreateProfile(ctx, profileModel.ProfileRequest{
			Traits: map[string]interface{}{"count": v}}, org.ID)
		require.NoError(t, err, "value %v", v)
		got, err := profileSvc.GetProfile(ctx, created.ProfileID, org.ID)
		require.NoError(t, err)
		require.EqualValues(t, v, got.Traits["count"], "value %v round-trips exactly", v)
	}

	for _, v := range []float64{constants.MaxSafeInteger + 1, 1e19, -1e19, 1e30, 1.5} {
		_, err := profileSvc.CreateProfile(ctx, profileModel.ProfileRequest{
			Traits: map[string]interface{}{"count": v}}, org.ID)
		requireBadRequest(t, err)
	}
}

func Test_UnificationRuleLimits(t *testing.T) {
	ctx := context.Background()
	org := setup.TestOrg(t, fmt.Sprintf("rule-limits-%d", time.Now().UnixNano()))
	longTraitName := strings.Repeat("n", constants.MaxBlockingKeyAttributeNameLength)
	addStringTraits(t, org.ID, "email", "phone", longTraitName)
	ruleSvc := urService.GetUnificationRuleService()
	rule := func(name, property string, priority int) urModel.UnificationRule {
		return urModel.UnificationRule{RuleID: uuid.New().String(), OrgID: org.ID, RuleName: name,
			PropertyName: property, Priority: priority, IsActive: true, CreatedAt: time.Now().UTC(),
			UpdatedAt: time.Now().UTC()}
	}

	requireBadRequest(t, ruleSvc.AddUnificationRule(ctx,
		rule(strings.Repeat("r", constants.MaxRuleNameLength+1), "traits.email", 1), org.ID))
	requireBadRequest(t, ruleSvc.AddUnificationRule(ctx, rule("big", "traits.email", 1<<40), org.ID))
	requireBadRequest(t, ruleSvc.AddUnificationRule(ctx, rule("long attribute", "traits."+longTraitName, 1), org.ID))

	storedRule := rule(strings.Repeat("r", constants.MaxRuleNameLength), "traits.email", constants.MaxRulePriority)
	require.NoError(t, ruleSvc.AddUnificationRule(ctx, storedRule, org.ID))

	storedRule.Priority = constants.MaxRulePriority + 1
	requireBadRequest(t, ruleSvc.PatchUnificationRule(ctx, storedRule.RuleID, org.ID, storedRule))
}

func Test_ConsentCategoryNameLimit(t *testing.T) {
	ctx := context.Background()
	org := setup.TestOrg(t, fmt.Sprintf("consent-limit-%d", time.Now().UnixNano()))
	svc := consentService.GetConsentCategoryService()
	category := func(name string) consentModel.ConsentCategory {
		return consentModel.ConsentCategory{CategoryName: name, OrgID: org.ID, Purpose: "profiling"}
	}

	maxLength := constants.MaxConsentCategoryNameLength
	_, err := svc.AddConsentCategory(ctx, org.ID, category(strings.Repeat("c", maxLength+1)))
	requireBadRequest(t, err)
	_, err = svc.AddConsentCategory(ctx, org.ID, category(strings.Repeat("é", maxLength)))
	require.NoError(t, err)
}

func Test_SystemApplicationsLimit(t *testing.T) {
	ctx := context.Background()
	org := setup.TestOrg(t, fmt.Sprintf("system-apps-limit-%d", time.Now().UnixNano()))
	require.NoError(t, adminStore.UpdateAdminConfig(ctx, adminModel.AdminConfig{OrgID: org.ID, CDSEnabled: true,
		InitialSchemaSyncDone: true, SystemApplications: []string{}, CORSAllowedOrigins: []string{},
		AutoMergeThreshold: 0.9, ManualReviewThreshold: 0.7}, org.ID))
	update := func(appIDs []string) error {
		return adminService.GetAdminConfigService().UpdateAdminConfig(ctx, &adminModel.AdminConfig{OrgID: org.ID,
			CDSEnabled: true, SystemApplications: appIDs, AutoMergeThreshold: 0.9, ManualReviewThreshold: 0.7}, org)
	}

	appIDs := make([]string, 20)
	for i := range appIDs {
		appIDs[i] = uuid.New().String()
	}
	requireBadRequest(t, update(appIDs))
	require.NoError(t, update(appIDs[:5]))
}

func Test_UserIDLimit(t *testing.T) {
	ctx := context.Background()
	org := setup.TestOrg(t, fmt.Sprintf("user-id-limit-%d", time.Now().UnixNano()))
	profileSvc := profileService.GetProfilesService()
	tooLong := strings.Repeat("u", constants.MaxUserIDLength+1)

	_, err := profileSvc.CreateProfile(ctx, profileModel.ProfileRequest{UserID: tooLong}, org.ID)
	requireBadRequest(t, err)

	anonymous, err := profileSvc.CreateProfile(ctx, profileModel.ProfileRequest{}, org.ID)
	require.NoError(t, err)
	_, err = profileSvc.LinkProfile(ctx, anonymous.ProfileID, org.ID, profileModel.ProfileRequest{UserID: tooLong})
	requireBadRequest(t, err)
	_, err = profileSvc.LinkProfile(ctx, anonymous.ProfileID, org.ID,
		profileModel.ProfileRequest{UserID: strings.Repeat("u", constants.MaxUserIDLength)})
	require.NoError(t, err)
}

func Test_LongValuesAreIndexed(t *testing.T) {
	ctx := context.Background()
	org := setup.TestOrg(t, fmt.Sprintf("long-values-%d", time.Now().UnixNano()))
	addStringTraits(t, org.ID, "email")
	rules := []urModel.UnificationRule{{PropertyName: "traits.email", AttributeType: constants.AttributeTypeEmail,
		UnificationMethod: constants.UnificationMethodFuzzy, IsActive: true}}
	email := strings.Repeat("a", 600) + "@acme-corp.io"

	profileIDs := make([]string, 2)
	for i := range profileIDs {
		created, err := profileService.GetProfilesService().CreateProfile(ctx, profileModel.ProfileRequest{
			Traits: map[string]interface{}{"email": email}}, org.ID)
		require.NoError(t, err)
		profileIDs[i] = created.ProfileID
		keys := engine.GenerateBlockingKeysFromRules(map[string]interface{}{"traits.email": email}, rules)
		require.NoError(t, irStore.UpsertBlockingKeys(ctx, created.ProfileID, org.ID, keys))
	}

	exactKey := engine.ExactBlockingKey(constants.AttributeTypeEmail, email)
	candidates, err := irStore.FindCandidateIDsByKeys(ctx, org.ID, "traits.email", []string{exactKey},
		profileIDs[0], constants.MaxCandidatesPerRule)
	require.NoError(t, err)
	require.Equal(t, []string{profileIDs[1]}, candidates)
}
