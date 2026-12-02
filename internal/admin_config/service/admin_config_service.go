/*
 * Copyright (c) (2025-2026), Choreo Labs LLC. (https://choreolabs.com).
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

// Package service reads and updates the admin configuration of an organization, including the CORS
// origins it allows.
package service

import (
	"context"
	"fmt"
	"math"
	"net/http"

	"github.com/wso2/identity-customer-data-service/internal/admin_config/model"
	"github.com/wso2/identity-customer-data-service/internal/admin_config/store"
	appProvider "github.com/wso2/identity-customer-data-service/internal/application/provider"
	consentService "github.com/wso2/identity-customer-data-service/internal/consent/service"
	orgModel "github.com/wso2/identity-customer-data-service/internal/organization/model"
	orgService "github.com/wso2/identity-customer-data-service/internal/organization/service"
	"github.com/wso2/identity-customer-data-service/internal/organization/suborg"
	"github.com/wso2/identity-customer-data-service/internal/profile_schema/service"
	sharingService "github.com/wso2/identity-customer-data-service/internal/sharing/service"
	sysconfig "github.com/wso2/identity-customer-data-service/internal/system/config"
	"github.com/wso2/identity-customer-data-service/internal/system/constants"
	"github.com/wso2/identity-customer-data-service/internal/system/errors"
	"github.com/wso2/identity-customer-data-service/internal/system/log"
)

// AdminConfigServiceInterface defines the service interface.
type AdminConfigServiceInterface interface {
	GetAdminConfig(ctx context.Context, orgID string) (model.AdminConfig, error)
	IsCDSEnabled(ctx context.Context, orgID string) bool
	IsInitialSchemaSyncDone(ctx context.Context, orgID string) bool
	IsSystemApplication(ctx context.Context, orgID string, appID string) (bool, error)
	LookupCORSOrgID(ctx context.Context, orgHandle string) (orgID string, found bool, err error)
	GetCORSAllowedOrigins(ctx context.Context, orgID, subOrgID string) ([]string, error)
	UpdateAdminConfig(ctx context.Context, updatedConfig *model.AdminConfig, org orgModel.Ref) error
	UpdateInitialSchemaSync(ctx context.Context, state bool, orgID string) error
}

// AdminConfigService is the default implementation.
type AdminConfigService struct{}

// IsCDSEnabled reports whether CDS is enabled for the organization. A sub organization is enabled
// when its primary organization is enabled and the organization access includes it.
func (a AdminConfigService) IsCDSEnabled(ctx context.Context, orgID string) bool {
	config, err := store.GetAdminConfig(ctx, orgID)
	if err == nil && config != nil && config.CDSEnabled {
		return true
	}
	primary, known := orgService.PrimaryOf(ctx, orgID)
	if !known || primary.ID == orgID {
		return false
	}
	primaryConfig, err := store.GetAdminConfig(ctx, primary.ID)
	if err != nil || primaryConfig == nil || !primaryConfig.CDSEnabled {
		return false
	}
	return sharingService.IsSubOrgEnabled(ctx, orgID)
}

// IsInitialSchemaSyncDone reports whether the initial schema sync of the organization has completed. It
// returns false when the configuration cannot be read.
func (a AdminConfigService) IsInitialSchemaSyncDone(ctx context.Context, orgID string) bool {
	config, err := store.GetAdminConfig(ctx, orgID)
	if err != nil || config == nil {
		return false
	}
	return config.InitialSchemaSyncDone
}

// IsSystemApplication reports whether appID is one of the applications listed in the configuration of
// the organization.
func (a AdminConfigService) IsSystemApplication(ctx context.Context, orgID string, appID string) (bool, error) {
	config, err := store.GetAdminConfig(ctx, orgID)
	if err != nil {
		return false, err
	}
	if config == nil {
		return false, nil
	}
	for _, sysApp := range config.SystemApplications {
		if sysApp == appID {
			return true, nil
		}
	}
	return false, nil
}

// LookupCORSOrgID returns the org ID of the handle in the path of a request, for the CORS
// middleware. found is false when CDS has no organization for the handle. It runs before the
// request is authenticated, so it neither stores the organization nor asks the identity
// provider, and a handle found unknown is answered without a read for a while.
func (a AdminConfigService) LookupCORSOrgID(ctx context.Context, orgHandle string) (string, bool, error) {
	return corsOrgIDs.resolve(ctx, orgHandle)
}

// GetCORSAllowedOrigins returns the browser origins the organization has added to the
// deployment-wide list. The CORS middleware consults it on requests from an origin outside that
// list, preflight included, so the origins are cached per organization.
//
// subOrgId is the ID of the sub organization a /t/{primary_handle}/o/{org_id}/... path
// addresses, and empty otherwise. A sub organization cannot configure origins of its own yet,
// so it is answered with those of its primary organization, orgId.
func (a AdminConfigService) GetCORSAllowedOrigins(ctx context.Context, orgID, subOrgID string) ([]string, error) {
	return corsOrigins.get(ctx, orgID)
}

// GetAdminConfig returns the configuration of the organization, with defaults for the settings it has
// not stored. A sub organization takes the CDS enablement, the identity resolution settings and the CORS
// origins of its primary organization.
func (a AdminConfigService) GetAdminConfig(ctx context.Context, orgID string) (model.AdminConfig, error) {
	defaultConfig := model.AdminConfig{
		OrgID:                 orgID,
		CDSEnabled:            false,
		InitialSchemaSyncDone: false,
		SystemApplications:    []string{},
		CORSAllowedOrigins:    []string{},
	}
	config, err := store.GetAdminConfig(ctx, orgID)
	if err != nil {
		return defaultConfig, err
	}
	if config == nil {
		config = &defaultConfig
	}
	config.OrgID = orgID
	// A sub organization uses the enablement of its primary organization.
	if !config.CDSEnabled {
		config.CDSEnabled = a.IsCDSEnabled(ctx, orgID)
	}
	// A sub organization uses the identity resolution settings of its primary organization.
	if primary, known := orgService.PrimaryOf(ctx, orgID); known && primary.ID != orgID {
		primaryConfig, err := store.GetAdminConfig(ctx, primary.ID)
		if err != nil {
			return defaultConfig, err
		}
		if primaryConfig != nil {
			config.AutoMergeEnabled = primaryConfig.AutoMergeEnabled
			config.AutoMergeThreshold = primaryConfig.AutoMergeThreshold
			config.ManualReviewThreshold = primaryConfig.ManualReviewThreshold
			config.DeterministicMatchDecisive = primaryConfig.DeterministicMatchDecisive
			config.TemporaryProfileRetentionDays = primaryConfig.TemporaryProfileRetentionDays
			config.TemporaryProfileCleanupIntervalDays = primaryConfig.TemporaryProfileCleanupIntervalDays
			// Its requests arrive under the path of the primary organization, so the CORS
			// middleware answers them with the origins of the primary organization.
			config.CORSAllowedOrigins = primaryConfig.CORSAllowedOrigins
		}
	}
	return *config, nil
}

// validateThresholds checks the two score thresholds against each other rather than only in
// isolation, because each is individually reasonable at values that break the engine when
// combined.
//
// Both bounds protect an invariant the scorer relies on:
//
//   - A match that an objection downgrades is capped at auto_merge − ScorePenaltyOffset, and
//     that capped score has to stay at or above the review threshold. Otherwise capping
//     suppresses the match entirely instead of escalating it to a person — no merge, no
//     review task, and nothing in the logs to say a candidate was ever found.
//   - The review threshold is also the bar a rule must clear to count as agreeing. Set at or
//     below the contradiction bar, scores the engine treats as near-noise start counting as
//     agreements and can become the primary signal for a merge.
//
// Zero means the organization has never set that threshold, so the shipped default is what
// it is actually running and is what gets validated.
// thresholdPrecision is the number of decimal places a score is expressed in, and so the
// precision these comparisons are meaningful to.
const thresholdPrecision = 10000

func roundToThresholdPrecision(value float64) float64 {
	return math.Round(value*thresholdPrecision) / thresholdPrecision
}

func validateThresholds(autoMerge, manualReview float64) error {
	// A value outside the range a score is expressed in is not applied: the store reads it
	// back as unset and the organization keeps running on the shipped default. Accepting it
	// would report a setting that has no effect.
	if autoMerge < 0 || autoMerge > 1 {
		return errors.NewClientError(errors.ErrorMessage{
			Code:    errors.UpdateConfigBadRequest.Code,
			Message: errors.UpdateConfigBadRequest.Message,
			Description: fmt.Sprintf(
				"auto_merge_threshold (%g) must be between 0 and 1, the range a match score is "+
					"expressed in. To stop automatic merging, set auto_merge_enabled to false.",
				autoMerge),
		}, http.StatusBadRequest)
	}
	if manualReview < 0 || manualReview > 1 {
		return errors.NewClientError(errors.ErrorMessage{
			Code:    errors.UpdateConfigBadRequest.Code,
			Message: errors.UpdateConfigBadRequest.Message,
			Description: fmt.Sprintf(
				"manual_review_threshold (%g) must be between 0 and 1, the range a match score is "+
					"expressed in.", manualReview),
		}, http.StatusBadRequest)
	}

	if autoMerge == 0 {
		autoMerge = constants.DefaultAutoMergeThreshold
	}
	if manualReview == 0 {
		manualReview = constants.DefaultManualReviewThreshold
	}

	if manualReview <= constants.ScoreContradictionThreshold {
		return errors.NewClientError(errors.ErrorMessage{
			Code:    errors.UpdateConfigBadRequest.Code,
			Message: errors.UpdateConfigBadRequest.Message,
			Description: fmt.Sprintf(
				"manual_review_threshold must be greater than %g. It is also the score at which a rule "+
					"counts as agreeing, so a lower value lets near-unrelated values count as evidence.",
				constants.ScoreContradictionThreshold),
		}, http.StatusBadRequest)
	}

	// Rounded to the precision the thresholds are expressed in. Subtracting the offset in
	// binary floating point lands just under the decimal value — 0.82 - 0.01 is
	// 0.80999999999999994 — so an exactly representable pair like 0.82/0.81 would be refused
	// for being a ten-thousandth of a percent too high, which no caller can act on.
	if highest := roundToThresholdPrecision(autoMerge - constants.ScorePenaltyOffset); manualReview > highest {
		return errors.NewClientError(errors.ErrorMessage{
			Code:    errors.UpdateConfigBadRequest.Code,
			Message: errors.UpdateConfigBadRequest.Message,
			Description: fmt.Sprintf(
				"manual_review_threshold (%g) must be at most %g, which is auto_merge_threshold (%g) "+
					"less %g. A match held back from an automatic merge is scored just under "+
					"auto_merge_threshold, and it has to stay high enough to still raise a review task.",
				manualReview, highest, autoMerge, constants.ScorePenaltyOffset),
		}, http.StatusBadRequest)
	}

	return nil
}

// validateCleanupSetting accepts 0 (not set) or a value of the named setting within its range.
func validateCleanupSetting(name string, value, minimum, maximum int) error {
	if value == 0 {
		return nil
	}
	if value < minimum || value > maximum {
		return errors.NewClientError(errors.ErrorMessage{
			Code:        errors.UpdateConfigBadRequest.Code,
			Message:     errors.UpdateConfigBadRequest.Message,
			Description: fmt.Sprintf("%s (%d) must be between %d and %d.", name, value, minimum, maximum),
		}, http.StatusBadRequest)
	}
	return nil
}

// validateTemporaryProfileCleanup checks the cleanup settings of temporary profiles.
func validateTemporaryProfileCleanup(config *model.AdminConfig) error {
	if err := validateCleanupSetting("temporary_profile_retention_days", config.TemporaryProfileRetentionDays,
		constants.MinTemporaryProfileRetentionDays, constants.MaxTemporaryProfileRetentionDays); err != nil {
		return err
	}
	return validateCleanupSetting("temporary_profile_cleanup_interval_days",
		config.TemporaryProfileCleanupIntervalDays, constants.MinTemporaryProfileCleanupIntervalDays,
		constants.MaxTemporaryProfileCleanupIntervalDays)
}

// UpdateAdminConfig validates and stores the organisation's configuration. It normalizes
// updatedConfig in place, so the caller can report back exactly what was stored.
func (a AdminConfigService) UpdateAdminConfig(ctx context.Context,
	updatedConfig *model.AdminConfig, org orgModel.Ref) error {
	// A sub organization cannot change the configuration.
	if err := suborg.RejectWrite(ctx, org.ID); err != nil {
		return err
	}

	logger := log.GetLogger()

	if err := validateThresholds(updatedConfig.AutoMergeThreshold, updatedConfig.ManualReviewThreshold); err != nil {
		return err
	}
	if err := validateTemporaryProfileCleanup(updatedConfig); err != nil {
		return err
	}
	validatedOrigins, err := validateCORSOrigins(updatedConfig.CORSAllowedOrigins)
	if err != nil {
		return err
	}
	updatedConfig.CORSAllowedOrigins = validatedOrigins
	if err := validateSystemApplications(updatedConfig.SystemApplications); err != nil {
		return err
	}

	isCDSEnabledInitialState := a.IsCDSEnabled(ctx, org.ID)
	isInitialSchemaSyncDoneInitialState := a.IsInitialSchemaSyncDone(ctx, org.ID)

	// Schema sync status should not be changed via this method.
	updatedConfig.InitialSchemaSyncDone = isInitialSchemaSyncDoneInitialState

	// Enabling CDS stores the primary organization. It runs before any other change, so that a
	// failure leaves CDS disabled.
	if sysconfig.OrganizationManagementEnabled() && !isCDSEnabledInitialState && updatedConfig.CDSEnabled {
		if _, err := orgService.EnsurePrimary(ctx, org.Handle); err != nil {
			return err
		}
	}

	schemaService := service.GetProfileSchemaService()
	if !isCDSEnabledInitialState && !isInitialSchemaSyncDoneInitialState && updatedConfig.CDSEnabled {
		// CDS is being enabled for the first time. Trigger initial schema sync.
		err := schemaService.SyncProfileSchema(ctx, org.ID)
		if err != nil {
			logger.Error(fmt.Sprintf("UpdateAdminConfig: schema sync failed for org=%s", org.ID), log.Error(err))
			return err
		}
		// Seed the mandatory "Identity Data" consent category after schema is ready.
		if err := consentService.GetConsentCategoryService().SeedDefaultConsentCategory(ctx, org.ID); err != nil {
			return err
		}
		updatedConfig.InitialSchemaSyncDone = true
		logger.Debug(fmt.Sprintf("UpdateAdminConfig: CDD enabled for org=%s", org.ID))
	}

	// In app_id mode, register each system application so its clientId->app_id mapping exists for the GET path.
	if sysconfig.GetCDSRuntime().Config.UsesAppIDIdentifier() {
		appService := appProvider.NewApplicationProvider().GetApplicationService()
		for _, appID := range updatedConfig.SystemApplications {
			exists, err := appService.ResolveAndRegisterApplication(ctx, appID, org.ID)
			if err != nil {
				return err
			}
			if !exists {
				return errors.NewClientError(errors.ErrorMessage{
					Code:        errors.UpdateConfigBadRequest.Code,
					Message:     errors.UpdateConfigBadRequest.Message,
					Description: fmt.Sprintf("System application '%s' does not exist in the identity server.", appID),
				}, http.StatusBadRequest)
			}
		}
	}

	if err := store.UpdateAdminConfig(ctx, *updatedConfig, org.ID); err != nil {
		return err
	}

	// Drop the cached origins so this process serves the new list at once. Other replicas
	// pick it up once their cached entry expires.
	corsOrigins.invalidate(ctx, org.ID)
	corsOrgIDs.forget(ctx, org.Handle)

	if !sysconfig.OrganizationManagementEnabled() {
		return nil
	}

	// Disabling CDS resets the organization tree sync.
	if isCDSEnabledInitialState && !updatedConfig.CDSEnabled {
		if err := orgService.ResetTreeSync(ctx, org.ID); err != nil {
			return err
		}
	}
	return nil
}

// UpdateInitialSchemaSync records whether the initial schema sync of the organization has completed.
func (a AdminConfigService) UpdateInitialSchemaSync(ctx context.Context, state bool, orgID string) error {
	return store.UpdateInitialSchemaSyncConfig(ctx, state, orgID)
}

// GetAdminConfigService returns a new instance.
func GetAdminConfigService() AdminConfigServiceInterface {
	return &AdminConfigService{}
}
