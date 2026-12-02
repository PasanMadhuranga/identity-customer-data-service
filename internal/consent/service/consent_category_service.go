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

// Package service manages the consent categories of an organization.
package service

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/wso2/identity-customer-data-service/internal/consent/model"
	"github.com/wso2/identity-customer-data-service/internal/consent/store"
	"github.com/wso2/identity-customer-data-service/internal/organization/suborg"
	schemaModel "github.com/wso2/identity-customer-data-service/internal/profile_schema/model"
	schemaService "github.com/wso2/identity-customer-data-service/internal/profile_schema/service"
	"github.com/wso2/identity-customer-data-service/internal/system/constants"
	errors2 "github.com/wso2/identity-customer-data-service/internal/system/errors"
	"github.com/wso2/identity-customer-data-service/internal/system/utils"
)

// ConsentCategoryServiceInterface defines the service interface.
type ConsentCategoryServiceInterface interface {
	GetAllConsentCategories(ctx context.Context, orgID string) ([]model.ConsentCategory, error)
	GetConsentCategory(ctx context.Context, id string, orgID string) (*model.ConsentCategory, error)
	AddConsentCategory(
		ctx context.Context,
		orgID string,
		category model.ConsentCategory,
	) (*model.ConsentCategory, error)
	UpdateConsentCategory(ctx context.Context, orgID string, category model.ConsentCategory) error
	DeleteConsentCategory(ctx context.Context, id string, orgID string) error
	SeedDefaultConsentCategory(ctx context.Context, orgID string) error
}

// ConsentCategoryService is the default implementation.
type ConsentCategoryService struct{}

// GetConsentCategoryService returns a new instance.
func GetConsentCategoryService() ConsentCategoryServiceInterface {
	return &ConsentCategoryService{}
}

// GetAllConsentCategories retrieves all categories of the org.
func (cs *ConsentCategoryService) GetAllConsentCategories(ctx context.Context,
	orgID string) ([]model.ConsentCategory, error) {
	consentCat, err := store.GetAllConsentCategories(ctx, orgID)

	if err != nil {
		return nil, err
	}
	if len(consentCat) == 0 {
		return []model.ConsentCategory{}, nil
	}
	return consentCat, nil
}

// GetConsentCategory retrieves a category by ID.
func (cs *ConsentCategoryService) GetConsentCategory(
	ctx context.Context,
	id string,
	orgID string,
) (*model.ConsentCategory, error) {
	consentCat, err := store.GetConsentCategoryByID(ctx, id, orgID)
	if err != nil {
		return nil, err
	}
	if consentCat == nil {
		return nil, consentCategoryNotFoundError(id)
	}
	return consentCat, nil
}

func consentCategoryNotFoundError(id string) error {
	return errors2.NewClientError(errors2.ErrorMessage{
		Code:        errors2.ConsentCatNotFound.Code,
		Message:     errors2.ConsentCatNotFound.Message,
		Description: fmt.Sprintf("Consent category not found for the provided categoryId: %s", id),
	}, http.StatusNotFound)
}

// AddConsentCategory adds a new category.
func (cs *ConsentCategoryService) AddConsentCategory(ctx context.Context, orgID string,
	category model.ConsentCategory) (*model.ConsentCategory, error) {
	if err := suborg.RejectWrite(ctx, orgID); err != nil {
		return nil, err
	}
	err, isValid := cs.validateConsentCat(category)

	if !isValid || err != nil {
		return nil, err
	}

	existingCat, err := store.GetConsentCategoryByName(ctx, category.CategoryName, orgID)

	if err != nil {
		return nil, err
	}

	if existingCat != nil && existingCat.CategoryName == category.CategoryName {
		return nil, errors2.NewClientError(errors2.ErrorMessage{
			Code:        errors2.ConsentCatAlreadyExists.Code,
			Message:     errors2.ConsentCatAlreadyExists.Message,
			Description: fmt.Sprintf("Category with the same name :%s already exists.", category.CategoryName),
		}, http.StatusConflict)
	}

	// category_identifier is always server-generated; ignore any caller-supplied value.
	category.CategoryIdentifier = uuid.New().String()

	resolved, err := resolveAttributeScopes(ctx, orgID, category.Attributes)
	if err != nil {
		return nil, err
	}
	category.Attributes = resolved

	err = store.AddConsentCategory(ctx, orgID, category)
	if err != nil {
		return nil, err
	}
	return &category, nil
}

func (cs *ConsentCategoryService) validateConsentCat(category model.ConsentCategory) (error, bool) {
	if category.CategoryName == "" || category.Purpose == "" {
		return errors2.NewClientError(errors2.ErrorMessage{
			Code:        errors2.ConsentCatValidation.Code,
			Message:     errors2.ConsentCatValidation.Message,
			Description: "category_name and purpose are required.",
		}, http.StatusBadRequest), false
	}

	if utils.StoredLength(category.CategoryName) > constants.MaxConsentCategoryNameLength {
		return errors2.NewClientError(errors2.ErrorMessage{
			Code:    errors2.ConsentCatValidation.Code,
			Message: errors2.ConsentCatValidation.Message,
			Description: fmt.Sprintf("category_name must not exceed %d characters.",
				constants.MaxConsentCategoryNameLength),
		}, http.StatusBadRequest), false
	}

	if !constants.AllowedConsentPurposes[category.Purpose] {
		return errors2.NewClientError(errors2.ErrorMessage{
			Code:        errors2.ConsentCatValidation.Code,
			Message:     errors2.ConsentCatValidation.Message,
			Description: "Invalid purpose. Allowed values are profiling, personalization, destination.",
		}, http.StatusBadRequest), false
	}

	for _, attr := range category.Attributes {
		if attr.AttributeName == "" {
			return errors2.NewClientError(errors2.ErrorMessage{
				Code:        errors2.ConsentCatValidation.Code,
				Message:     errors2.ConsentCatValidation.Message,
				Description: "attribute_name is required for each attribute.",
			}, http.StatusBadRequest), false
		}
	}
	return nil, true
}

// resolveAttributeScopes looks up each attribute in the profile schema and populates Scope
// (converted to API scope) and AttributeID. Returns an error if any attribute is not found in the
// org's schema. An applicationData attribute is looked up by its name and its
// application_identifier, which is required, since applications name their attributes
// independently.
func resolveAttributeScopes(ctx context.Context,
	orgID string, attrs []model.ConsentAttribute) ([]model.ConsentAttribute, error) {
	resolved := make([]model.ConsentAttribute, 0, len(attrs))
	for _, attr := range attrs {
		// Infer scope directly from the attribute_name prefix — more reliable than reading
		// the scope column from profile_schema (avoids any query/mapping inconsistency).
		attr.Scope = inferScope(attr.AttributeName)
		schemaAttr, err := schemaAttributeOf(ctx, orgID, attr)
		if err != nil {
			return nil, err
		}
		attr.AttributeID = schemaAttr.AttributeID
		resolved = append(resolved, attr)
	}
	return resolved, nil
}

// schemaAttributeOf returns the schema attribute a consent attribute names, or a client error when
// the org's schema has none.
func schemaAttributeOf(ctx context.Context, orgID string,
	attr model.ConsentAttribute) (*schemaModel.ProfileSchemaAttribute, error) {
	svc := schemaService.GetProfileSchemaService()
	if attr.Scope != constants.ApplicationData {
		schemaAttr, err := svc.GetProfileSchemaAttributeByName(ctx, attr.AttributeName, orgID)
		if err != nil {
			return nil, err
		}
		if schemaAttr == nil {
			return nil, consentAttributeError(fmt.Sprintf("attribute_name '%s' not found in org schema.",
				attr.AttributeName))
		}
		return schemaAttr, nil
	}

	if attr.ApplicationIdentifier == "" {
		return nil, consentAttributeError(fmt.Sprintf(
			"application_identifier is required for applicationData attribute '%s'.", attr.AttributeName))
	}
	schemaAttr, err := svc.GetApplicationDataAttribute(ctx, attr.AttributeName, attr.ApplicationIdentifier, orgID)
	if err != nil {
		return nil, err
	}
	if schemaAttr == nil {
		return nil, consentAttributeError(fmt.Sprintf(
			"attribute_name '%s' not found in org schema for application_identifier '%s'.",
			attr.AttributeName, attr.ApplicationIdentifier))
	}
	return schemaAttr, nil
}

func consentAttributeError(description string) error {
	return errors2.NewClientError(errors2.ErrorMessage{
		Code:        errors2.ConsentCatValidation.Code,
		Message:     errors2.ConsentCatValidation.Message,
		Description: description,
	}, http.StatusBadRequest)
}

// inferScope derives the API-facing scope from the attribute_name prefix.
// "traits.*" → "traits", "identity_attributes.*" → "identityAttributes", "application_data.*" → "applicationData"
func inferScope(attributeName string) string {
	switch {
	case strings.HasPrefix(attributeName, constants.Traits+"."):
		return constants.Traits
	case strings.HasPrefix(attributeName, constants.IdentityAttributes+"."):
		return constants.IdentityAttributes
	case strings.HasPrefix(attributeName, constants.ApplicationData+"."):
		return constants.ApplicationData
	default:
		return attributeName
	}
}

// UpdateConsentCategory updates an existing category.
func (cs *ConsentCategoryService) UpdateConsentCategory(
	ctx context.Context,
	orgID string,
	category model.ConsentCategory,
) error {
	if err := suborg.RejectWrite(ctx, orgID); err != nil {
		return err
	}
	if category.CategoryIdentifier == "" {
		return errors2.NewClientError(errors2.ErrorMessage{
			Code:        errors2.BadRequest.Code,
			Message:     errors2.BadRequest.Message,
			Description: "Consent category ID is required for update.",
		}, http.StatusBadRequest)
	}

	if err, ok := cs.validateConsentCat(category); !ok {
		return err
	}

	if err := ensureCategoryModifiable(ctx, category.CategoryIdentifier, orgID); err != nil {
		return err
	}

	resolved, err := resolveAttributeScopes(ctx, orgID, category.Attributes)
	if err != nil {
		return err
	}
	category.Attributes = resolved

	return store.UpdateConsentCategory(ctx, orgID, category)
}

// DeleteConsentCategory deletes an existing category.
func (cs *ConsentCategoryService) DeleteConsentCategory(ctx context.Context, categoryID string, orgID string) error {
	if err := suborg.RejectWrite(ctx, orgID); err != nil {
		return err
	}
	if categoryID == "" {
		return errors2.NewClientError(errors2.ErrorMessage{
			Code:        errors2.BadRequest.Code,
			Message:     errors2.BadRequest.Message,
			Description: "Consent category Id is required for update.",
		}, http.StatusBadRequest)
	}
	cat, err := store.GetConsentCategoryByID(ctx, categoryID, orgID)
	if err != nil {
		return err
	}
	if cat == nil {
		return nil
	}
	if cat.IsMandatory {
		return mandatoryCategoryError(categoryID)
	}
	return store.DeleteConsentCategory(ctx, categoryID, orgID)
}

// ensureCategoryModifiable rejects mutations on a category that does not exist,
// or that is flagged is_mandatory in the DB.
func ensureCategoryModifiable(ctx context.Context, categoryID string, orgID string) error {
	cat, err := store.GetConsentCategoryByID(ctx, categoryID, orgID)
	if err != nil {
		return err
	}
	if cat == nil {
		return consentCategoryNotFoundError(categoryID)
	}
	if cat.IsMandatory {
		return mandatoryCategoryError(categoryID)
	}
	return nil
}

func mandatoryCategoryError(categoryID string) error {
	return errors2.NewClientError(errors2.ErrorMessage{
		Code:        errors2.ConsentCatMandatory.Code,
		Message:     errors2.ConsentCatMandatory.Message,
		Description: fmt.Sprintf("Consent category '%s' is mandatory and cannot be modified or deleted.", categoryID),
	}, http.StatusForbidden)
}

// SeedDefaultConsentCategory seeds the mandatory identity data consent category for the org.
func (cs *ConsentCategoryService) SeedDefaultConsentCategory(ctx context.Context, orgID string) error {
	return store.SeedDefaultIdentityDataCategory(ctx, orgID)
}
