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

// Package handler serves the profile schema REST API endpoints.
package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"

	adminConfigService "github.com/wso2/identity-customer-data-service/internal/admin_config/service"
	"github.com/wso2/identity-customer-data-service/internal/system/security"
	"github.com/wso2/identity-customer-data-service/internal/system/workers"

	"github.com/google/uuid"

	orgService "github.com/wso2/identity-customer-data-service/internal/organization/service"
	"github.com/wso2/identity-customer-data-service/internal/profile_schema/identitysource"
	"github.com/wso2/identity-customer-data-service/internal/profile_schema/model"
	"github.com/wso2/identity-customer-data-service/internal/profile_schema/provider"
	shareHandler "github.com/wso2/identity-customer-data-service/internal/sharing/handler"
	"github.com/wso2/identity-customer-data-service/internal/system/audit"
	"github.com/wso2/identity-customer-data-service/internal/system/constants"
	errors2 "github.com/wso2/identity-customer-data-service/internal/system/errors"
	"github.com/wso2/identity-customer-data-service/internal/system/log"
	"github.com/wso2/identity-customer-data-service/internal/system/utils"
)

// ProfileSchemaHandler handles HTTP requests for the profile schema.
type ProfileSchemaHandler struct {
	store map[string]model.ProfileSchemaAttribute
	mu    *sync.RWMutex
}

// NewProfileSchemaHandler creates a ProfileSchemaHandler.
func NewProfileSchemaHandler() *ProfileSchemaHandler {
	return &ProfileSchemaHandler{
		store: make(map[string]model.ProfileSchemaAttribute),
		mu:    &sync.RWMutex{},
	}
}

// AddProfileSchemaAttributesForScope handles adding a new profile schema attribute.
func (psh *ProfileSchemaHandler) AddProfileSchemaAttributesForScope(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	scope := r.PathValue("scope")
	err := security.AuthnAndAuthz(r, "profile_schema:create")
	if err != nil {
		utils.HandleError(w, err)
		return
	}
	org, err := orgService.ResolveOrganization(r.Context(), utils.ExtractOrgHandleFromPath(r))
	if err != nil {
		utils.HandleError(w, err)
		return
	}
	if !isCDSEnabled(ctx, org.ID) {
		clientError := errors2.NewClientError(errors2.ErrorMessage{
			Code:        errors2.CDSNotEnabled.Code,
			Message:     errors2.CDSNotEnabled.Message,
			Description: errors2.CDSNotEnabled.Description,
		}, http.StatusBadRequest)
		utils.HandleError(w, clientError)
		return
	}

	var schemaAttributes []model.ProfileSchemaAttribute
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&schemaAttributes); err != nil {
		clientError := errors2.NewClientError(errors2.ErrorMessage{
			Code:        errors2.ProfileSchemaAddBadRequest.Code,
			Message:     errors2.ProfileSchemaAddBadRequest.Message,
			Description: utils.HandleDecodeError(err, "profile schema attributes"),
		}, http.StatusBadRequest)
		utils.WriteErrorResponse(w, clientError)
		return
	}
	// Validate the scope
	if scope == constants.IdentityAttributes {
		clientError := errors2.NewClientError(errors2.ErrorMessage{
			Code:    errors2.AttributeUpdateNotSupported.Code,
			Message: errors2.AttributeUpdateNotSupported.Message,
			Description: "Identity attributes cannot be created. " +
				"Use Identity Provider to define and manage identity attributes.",
		}, http.StatusBadRequest)
		utils.WriteErrorResponse(w, clientError)
		return
	}
	if !constants.AllowedAttributesScope[scope] {
		clientError := errors2.NewClientError(errors2.ErrorMessage{
			Code:        errors2.ProfileSchemaAddBadRequest.Code,
			Message:     errors2.ProfileSchemaAddBadRequest.Message,
			Description: "Invalid scope for profile schema attribute: " + scope,
		}, http.StatusBadRequest)
		utils.WriteErrorResponse(w, clientError)
		return
	}
	if scope != constants.ApplicationData {
		for _, attr := range schemaAttributes {
			if attr.ApplicationIdentifier != "" {
				clientError := errors2.NewClientError(errors2.ErrorMessage{
					Code:        errors2.ProfileSchemaAddBadRequest.Code,
					Message:     errors2.ProfileSchemaAddBadRequest.Message,
					Description: "Application identifier is allowed for application data attributes only.",
				}, http.StatusBadRequest)
				utils.WriteErrorResponse(w, clientError)
				return
			}
		}
	}
	if len(schemaAttributes) == 0 {
		clientError := errors2.NewClientError(errors2.ErrorMessage{
			Code:        errors2.ProfileSchemaAddBadRequest.Code,
			Message:     errors2.ProfileSchemaAddBadRequest.Message,
			Description: "No attributes provided in the request body.",
		}, http.StatusBadRequest)
		utils.WriteErrorResponse(w, clientError)
		return
	}
	// Generate a new UUID for each attribute if not provided
	for i := range schemaAttributes {
		if schemaAttributes[i].AttributeID == "" {
			schemaAttributes[i].AttributeID = uuid.New().String()
		}
		if schemaAttributes[i].Mutability == "" {
			schemaAttributes[i].Mutability = constants.MutabilityReadWrite
		}
		schemaAttributes[i].OrgID = org.ID
	}

	schemaProvider := provider.NewProfileSchemaProvider()
	schemaService := schemaProvider.GetProfileSchemaService()
	addedAttributes, err := schemaService.AddProfileSchemaAttributesForScope(ctx, schemaAttributes, scope, org.ID)
	if err != nil {
		utils.HandleError(w, err)
		return
	}
	schemaAttributesNew := addedAttributes
	for i := range schemaAttributesNew {
		schemaAttributesNew[i].OrgID = ""
	}
	utils.RespondJSON(w, http.StatusCreated, schemaAttributesNew, constants.SchemaAttribute)
}

// GetProfileSchema handles fetching the entire profile schema.
func (psh *ProfileSchemaHandler) GetProfileSchema(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	err := security.AuthnAndAuthz(r, "profile_schema:view")
	if err != nil {
		utils.HandleError(w, err)
		return
	}
	org, err := orgService.ResolveOrganization(r.Context(), utils.ExtractOrgHandleFromPath(r))
	if err != nil {
		utils.HandleError(w, err)
		return
	}
	if !isCDSEnabled(ctx, org.ID) {
		clientError := errors2.NewClientError(errors2.ErrorMessage{
			Code:        errors2.CDSNotEnabled.Code,
			Message:     errors2.CDSNotEnabled.Message,
			Description: errors2.CDSNotEnabled.Description,
		}, http.StatusBadRequest)
		utils.HandleError(w, clientError)
		return
	}
	schemaProvider := provider.NewProfileSchemaProvider()
	schemaService := schemaProvider.GetProfileSchemaService()
	profileSchema, err := schemaService.GetProfileSchema(ctx, org.ID)

	if err != nil {
		utils.HandleError(w, err)
		return
	}
	utils.RespondJSON(w, http.StatusOK, profileSchema, constants.SchemaAttribute)
}

// GetProfileSchemaAttributeByID handles fetching the entire profile schema.
func (psh *ProfileSchemaHandler) GetProfileSchemaAttributeByID(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	scope := r.PathValue("scope")
	attributeID := r.PathValue("attrID")
	err := security.AuthnAndAuthz(r, "profile_schema:view")
	if err != nil {
		utils.HandleError(w, err)
		return
	}
	org, err := orgService.ResolveOrganization(r.Context(), utils.ExtractOrgHandleFromPath(r))
	if err != nil {
		utils.HandleError(w, err)
		return
	}
	if !isCDSEnabled(ctx, org.ID) {
		clientError := errors2.NewClientError(errors2.ErrorMessage{
			Code:        errors2.CDSNotEnabled.Code,
			Message:     errors2.CDSNotEnabled.Message,
			Description: errors2.CDSNotEnabled.Description,
		}, http.StatusBadRequest)
		utils.HandleError(w, clientError)
		return
	}
	schemaProvider := provider.NewProfileSchemaProvider()
	schemaService := schemaProvider.GetProfileSchemaService()

	if !constants.AllowedAttributesScope[scope] {
		clientError := errors2.NewClientError(errors2.ErrorMessage{
			Code:        errors2.ProfileSchemaAddBadRequest.Code,
			Message:     errors2.ProfileSchemaAddBadRequest.Message,
			Description: "Invalid scope for profile schema attribute: " + scope,
		}, http.StatusBadRequest)
		utils.WriteErrorResponse(w, clientError)
		return
	}

	attribute, err := schemaService.GetProfileSchemaAttributeByID(ctx, org.ID, attributeID)

	if err != nil {
		utils.HandleError(w, err)
		return
	}
	utils.RespondJSON(w, http.StatusOK, attribute, constants.SchemaAttribute)
}

// GetProfileSchemaAttributeForScope handles fetching the entire profile schema for the scope.
func (psh *ProfileSchemaHandler) GetProfileSchemaAttributeForScope(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	scope := r.PathValue("scope")
	err := security.AuthnAndAuthz(r, "profile_schema:view")
	if err != nil {
		utils.HandleError(w, err)
		return
	}
	org, err := orgService.ResolveOrganization(r.Context(), utils.ExtractOrgHandleFromPath(r))
	if err != nil {
		utils.HandleError(w, err)
		return
	}
	if !isCDSEnabled(ctx, org.ID) {
		clientError := errors2.NewClientError(errors2.ErrorMessage{
			Code:        errors2.CDSNotEnabled.Code,
			Message:     errors2.CDSNotEnabled.Message,
			Description: errors2.CDSNotEnabled.Description,
		}, http.StatusBadRequest)
		utils.HandleError(w, clientError)
		return
	}

	if !constants.AllowedAttributesScope[scope] {
		clientError := errors2.NewClientError(errors2.ErrorMessage{
			Code:        errors2.ProfileSchemaAddBadRequest.Code,
			Message:     errors2.ProfileSchemaAddBadRequest.Message,
			Description: "Invalid scope for profile schema attribute: " + scope,
		}, http.StatusBadRequest)
		utils.WriteErrorResponse(w, clientError)
		return
	}

	schemaProvider := provider.NewProfileSchemaProvider()
	schemaService := schemaProvider.GetProfileSchemaService()
	var attributes interface{}

	// Build the filter from query params
	queryFilters := r.URL.Query()[constants.Filter] // Slice of filter params

	var filters []string
	for _, f := range queryFilters {
		// Split by " and " to support multiple conditions in a single filter param
		splitFilters := strings.Split(f, " and ")
		for _, sf := range splitFilters {
			sf = strings.TrimSpace(sf)
			if sf != "" {
				filters = append(filters, sf)
			}
		}
	}
	if len(queryFilters) > 0 {
		attributes, err = schemaService.GetProfileSchemaAttributesByScopeAndFilter(ctx, org.ID, scope, filters)
	} else {
		if constants.AllowedAttributesScope[scope] {
			attributes, err = schemaService.GetProfileSchemaAttributesByScope(ctx, org.ID, scope)
		}
	}

	if err != nil {
		utils.HandleError(w, err)
		return
	}
	utils.RespondJSON(w, http.StatusOK, attributes, constants.SchemaAttribute)
}

// PatchProfileSchemaAttributeByID updates a profile schema attribute.
func (psh *ProfileSchemaHandler) PatchProfileSchemaAttributeByID(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	attributeID := r.PathValue("attrID")
	err := security.AuthnAndAuthz(r, "profile_schema:update")
	if err != nil {
		utils.HandleError(w, err)
		return
	}
	org, err := orgService.ResolveOrganization(r.Context(), utils.ExtractOrgHandleFromPath(r))
	if err != nil {
		utils.HandleError(w, err)
		return
	}
	if !isCDSEnabled(ctx, org.ID) {
		clientError := errors2.NewClientError(errors2.ErrorMessage{
			Code:        errors2.CDSNotEnabled.Code,
			Message:     errors2.CDSNotEnabled.Message,
			Description: errors2.CDSNotEnabled.Description,
		}, http.StatusBadRequest)
		utils.HandleError(w, clientError)
		return
	}
	scope := r.PathValue("scope")
	if !constants.AllowedAttributesScope[scope] {
		clientError := errors2.NewClientError(errors2.ErrorMessage{
			Code:        errors2.ProfileSchemaAddBadRequest.Code,
			Message:     errors2.ProfileSchemaAddBadRequest.Message,
			Description: "Invalid scope for profile schema attribute: " + scope,
		}, http.StatusBadRequest)
		utils.WriteErrorResponse(w, clientError)
		return
	}
	if scope == constants.IdentityAttributes {
		clientError := errors2.NewClientError(errors2.ErrorMessage{
			Code:    errors2.AttributeUpdateNotSupported.Code,
			Message: errors2.AttributeUpdateNotSupported.Message,
			Description: "Identity attributes cannot be created or modified. " +
				"Please update through the Identity Provider.",
		}, http.StatusBadRequest)
		utils.WriteErrorResponse(w, clientError)
		return
	}
	schemaProvider := provider.NewProfileSchemaProvider()
	schemaService := schemaProvider.GetProfileSchemaService()
	var update model.ProfileSchemaAttributeUpdate
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&update); err != nil {
		clientError := errors2.NewClientError(errors2.ErrorMessage{
			Code:        errors2.InvalidAttribute.Code,
			Message:     errors2.InvalidAttribute.Message,
			Description: utils.HandleDecodeError(err, "profile schema attribute"),
		}, http.StatusBadRequest)
		utils.WriteErrorResponse(w, clientError)
		return
	}
	err = schemaService.UpdateProfileSchemaAttributeByID(ctx, org.ID, attributeID, update, scope)
	if err != nil {
		utils.HandleError(w, err)
		return
	}

	attribute, err := schemaService.GetProfileSchemaAttributeByID(ctx, org.ID, attributeID)
	if err != nil {
		utils.HandleError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(attribute)
}

// DeleteProfileSchema removes the entire profile schema.
func (psh *ProfileSchemaHandler) DeleteProfileSchema(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	err := security.AuthnAndAuthz(r, "profile_schema:delete")
	if err != nil {
		utils.HandleError(w, err)
		return
	}
	org, err := orgService.ResolveOrganization(r.Context(), utils.ExtractOrgHandleFromPath(r))
	if err != nil {
		utils.HandleError(w, err)
		return
	}
	if !isCDSEnabled(ctx, org.ID) {
		clientError := errors2.NewClientError(errors2.ErrorMessage{
			Code:        errors2.CDSNotEnabled.Code,
			Message:     errors2.CDSNotEnabled.Message,
			Description: errors2.CDSNotEnabled.Description,
		}, http.StatusBadRequest)
		utils.HandleError(w, clientError)
		return
	}
	schemaProvider := provider.NewProfileSchemaProvider()
	schemaService := schemaProvider.GetProfileSchemaService()
	err = schemaService.DeleteProfileSchema(ctx, org.ID)

	if err != nil {
		utils.HandleError(w, err)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNoContent)
}

// DeleteProfileSchemaAttributeByID removes a profile schema attribute.
func (psh *ProfileSchemaHandler) DeleteProfileSchemaAttributeByID(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	attributeID := r.PathValue("attrID")
	err := security.AuthnAndAuthz(r, "profile_schema:delete")
	if err != nil {
		utils.HandleError(w, err)
		return
	}
	org, err := orgService.ResolveOrganization(r.Context(), utils.ExtractOrgHandleFromPath(r))
	if err != nil {
		utils.HandleError(w, err)
		return
	}
	if !isCDSEnabled(ctx, org.ID) {
		clientError := errors2.NewClientError(errors2.ErrorMessage{
			Code:        errors2.CDSNotEnabled.Code,
			Message:     errors2.CDSNotEnabled.Message,
			Description: errors2.CDSNotEnabled.Description,
		}, http.StatusBadRequest)
		utils.HandleError(w, clientError)
		return
	}
	scope := r.PathValue("scope")
	if !constants.AllowedAttributesScope[scope] {
		clientError := errors2.NewClientError(errors2.ErrorMessage{
			Code:        errors2.ProfileSchemaAddBadRequest.Code,
			Message:     errors2.ProfileSchemaAddBadRequest.Message,
			Description: "Invalid scope for profile schema attribute: " + scope,
		}, http.StatusBadRequest)
		utils.WriteErrorResponse(w, clientError)
		return
	}
	schemaProvider := provider.NewProfileSchemaProvider()
	schemaService := schemaProvider.GetProfileSchemaService()

	err = schemaService.DeleteProfileSchemaAttributeByID(ctx, org.ID, attributeID)

	if err != nil {
		utils.HandleError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNoContent)
}

// DeleteProfileSchemaAttributeForScope deletes all schema attributes in the scope given in the path. Identity
// attributes cannot be deleted through it.
func (psh *ProfileSchemaHandler) DeleteProfileSchemaAttributeForScope(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	err := security.AuthnAndAuthz(r, "profile_schema:delete")
	if err != nil {
		utils.HandleError(w, err)
		return
	}
	org, err := orgService.ResolveOrganization(r.Context(), utils.ExtractOrgHandleFromPath(r))
	if err != nil {
		utils.HandleError(w, err)
		return
	}

	if !isCDSEnabled(ctx, org.ID) {
		clientError := errors2.NewClientError(errors2.ErrorMessage{
			Code:        errors2.CDSNotEnabled.Code,
			Message:     errors2.CDSNotEnabled.Message,
			Description: errors2.CDSNotEnabled.Description,
		}, http.StatusBadRequest)
		utils.HandleError(w, clientError)
		return
	}
	scope := r.PathValue("scope")
	if !constants.AllowedAttributesScope[scope] {
		clientError := errors2.NewClientError(errors2.ErrorMessage{
			Code:        errors2.ProfileSchemaAddBadRequest.Code,
			Message:     errors2.ProfileSchemaAddBadRequest.Message,
			Description: "Invalid scope for profile schema attribute: " + scope,
		}, http.StatusBadRequest)
		utils.WriteErrorResponse(w, clientError)
		return
	}
	if scope == constants.IdentityAttributes {
		clientError := errors2.NewClientError(errors2.ErrorMessage{
			Code:        errors2.InvalidAttribute.Code,
			Message:     errors2.InvalidAttribute.Message,
			Description: "Identity attributes cannot be created or modified via this endpoint.",
		}, http.StatusMethodNotAllowed)
		utils.WriteErrorResponse(w, clientError)
		return
	}
	schemaProvider := provider.NewProfileSchemaProvider()
	schemaService := schemaProvider.GetProfileSchemaService()

	err = schemaService.DeleteProfileSchemaAttributesByScope(ctx, org.ID, scope)

	if err != nil {
		utils.HandleError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNoContent)
}

// SyncProfileSchema accepts an attribute change event from the identity server, authenticated with admin
// credentials, and queues a sync of the organization's identity attributes.
func (psh *ProfileSchemaHandler) SyncProfileSchema(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	err := security.AuthnWithAdminCredentials(r)
	if err != nil {
		utils.HandleError(w, err)
		return
	}
	var schemaSync model.ProfileSchemaSync
	if err := json.NewDecoder(r.Body).Decode(&schemaSync); err != nil {
		http.Error(w, "Invalid request.", http.StatusBadRequest)
		return
	}
	orgHandle := schemaSync.OrgHandle
	// The body names the organization to sync, which can differ from the organization of the path.
	audit.AddDetail(ctx, "sync_event", schemaSync.Event)
	if orgHandle != "" {
		audit.AddDetail(ctx, "synced_org", map[string]string{"handle": orgHandle})
	}
	if orgHandle == "" {
		errMsg := fmt.Sprintf("Organization handle cannot be empty in sync event: %s", schemaSync.Event)
		clientError := errors2.NewClientError(errors2.ErrorMessage{
			Code:        errors2.UpdateProfile.Code,
			Message:     errors2.UpdateProfile.Message,
			Description: errMsg,
		}, http.StatusBadRequest)
		utils.HandleError(w, clientError)
		return
	}
	logger := log.GetLogger()
	// An identity server event must not store an organization that CDS does not know.
	org, known, err := orgService.LookupOrganization(ctx, orgHandle)
	if err != nil {
		utils.HandleError(w, err)
		return
	}
	if known {
		audit.AddDetail(ctx, "synced_org", map[string]string{"id": org.ID})
	}
	if !known || !isCDSEnabled(ctx, org.ID) {
		// An organization that CDS does not know has no org ID.
		orgLabel := orgHandle
		if known {
			orgLabel = org.ID
		}
		errMsg := "Unable to process profile sync event as CDD is not enabled for organization: " + orgLabel
		logger.Info(errMsg)
		clientError := errors2.NewClientError(errors2.ErrorMessage{
			Code:        errors2.CDSNotEnabled.Code,
			Message:     errors2.CDSNotEnabled.Message,
			Description: errMsg,
		}, http.StatusBadRequest)
		utils.HandleError(w, clientError)
		return
	}

	if source, inherits := identitysource.IsInherited(ctx, org.ID); inherits {
		clientError := errors2.NewClientError(errors2.ErrorMessage{
			Code:    errors2.InheritedAttributeReadOnly.Code,
			Message: errors2.InheritedAttributeReadOnly.Message,
			Description: fmt.Sprintf("The organization '%s' inherits the identity attributes from '%s'. "+
				"Sync the identity attributes of '%s'.", org.ID, source, source),
		}, http.StatusBadRequest)
		utils.HandleError(w, clientError)
		return
	}

	logger.Info(fmt.Sprintf("Received schema sync request: %s for organization: %s ", schemaSync.Event, org.ID))

	if schemaSync.Event == constants.AddScimAttributeEvent || schemaSync.Event == constants.UpdateScimAttributeEvent ||
		schemaSync.Event == constants.DeleteScimAttributeEvent ||
		schemaSync.Event == constants.UpdateLocalAttributeEvent || schemaSync.Event == constants.DeleteLocalClaimEvent {
		// Enqueue the schema sync job for asynchronous processing
		err := workers.EnqueueSchemaSyncJob(schemaSync)
		if err != nil {
			errMsg := fmt.Sprintf(
				"Unable to process schema sync request for organization: %s. The system is currently at capacity. "+
					"Please try again in a few moments.",
				org.ID,
			)
			logger.Error(errMsg)
			serverError := errors2.NewServerError(errors2.ErrorMessage{
				Code:        errors2.SyncProfileSchema.Code,
				Message:     errors2.SyncProfileSchema.Message,
				Description: errMsg,
			}, fmt.Errorf("error enqueuing schema sync job"))
			utils.HandleError(w, serverError)
			return
		}

		logger.Debug("Schema sync request enqueued successfully for organization: " + org.ID)

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).
			Encode(map[string]string{"message": "Profile schema sync request accepted for processing."})
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNotFound)
	_ = json.NewEncoder(w).Encode(map[string]string{"message": "Unknown sync event."})
}

// isCDSEnabled checks if CDS is enabled for the given organization
func isCDSEnabled(ctx context.Context, orgID string) bool {
	return adminConfigService.GetAdminConfigService().IsCDSEnabled(ctx, orgID)
}

// CreateSharingPolicy shares an attribute of the organization.
func (h *ProfileSchemaHandler) CreateSharingPolicy(w http.ResponseWriter, r *http.Request) {
	org, ok := shareHandler.InitiatorOf(w, r, "profile_schema:share_update")
	if !ok {
		return
	}
	req, ok := shareHandler.DecodePolicyRequest(w, r)
	if !ok {
		return
	}
	schemaProvider := provider.NewProfileSchemaProvider()
	schemaService := schemaProvider.GetProfileSchemaService()
	resp, err := schemaService.CreateSharingPolicy(r.Context(), *org,
		r.PathValue("scope"), r.PathValue("attrID"), req)
	if err != nil {
		utils.HandleError(w, err)
		return
	}
	audit.SetTargetID(r.Context(), resp.ID)
	utils.RespondJSON(w, http.StatusCreated, resp, shareHandler.PolicyResource)
}

// ListSharingPolicies returns the sharing policies of an attribute of the organization.
func (h *ProfileSchemaHandler) ListSharingPolicies(w http.ResponseWriter, r *http.Request) {
	org, ok := shareHandler.InitiatorOf(w, r, "profile_schema:share_view")
	if !ok {
		return
	}
	schemaProvider := provider.NewProfileSchemaProvider()
	schemaService := schemaProvider.GetProfileSchemaService()
	resp, err := schemaService.ListSharingPolicies(r.Context(), *org,
		r.PathValue("scope"), r.PathValue("attrID"))
	if err != nil {
		utils.HandleError(w, err)
		return
	}
	utils.RespondJSON(w, http.StatusOK, resp, shareHandler.PolicyResource)
}

// GetSharingPolicy returns a sharing policy of an attribute of the organization.
func (h *ProfileSchemaHandler) GetSharingPolicy(w http.ResponseWriter, r *http.Request) {
	org, ok := shareHandler.InitiatorOf(w, r, "profile_schema:share_view")
	if !ok {
		return
	}
	schemaProvider := provider.NewProfileSchemaProvider()
	schemaService := schemaProvider.GetProfileSchemaService()
	resp, err := schemaService.GetSharingPolicy(r.Context(), *org,
		r.PathValue("scope"), r.PathValue("attrID"), r.PathValue("policyId"))
	if err != nil {
		utils.HandleError(w, err)
		return
	}
	utils.RespondJSON(w, http.StatusOK, resp, shareHandler.PolicyResource)
}

// UpdateSharingPolicy replaces a sharing policy of an attribute of the organization.
func (h *ProfileSchemaHandler) UpdateSharingPolicy(w http.ResponseWriter, r *http.Request) {
	org, ok := shareHandler.InitiatorOf(w, r, "profile_schema:share_update")
	if !ok {
		return
	}
	req, ok := shareHandler.DecodePolicyRequest(w, r)
	if !ok {
		return
	}
	schemaProvider := provider.NewProfileSchemaProvider()
	schemaService := schemaProvider.GetProfileSchemaService()
	resp, err := schemaService.UpdateSharingPolicy(r.Context(), *org,
		r.PathValue("scope"), r.PathValue("attrID"), r.PathValue("policyId"), req)
	if err != nil {
		utils.HandleError(w, err)
		return
	}
	utils.RespondJSON(w, http.StatusOK, resp, shareHandler.PolicyResource)
}

// DeleteSharingPolicy removes a sharing policy of an attribute of the organization.
func (h *ProfileSchemaHandler) DeleteSharingPolicy(w http.ResponseWriter, r *http.Request) {
	org, ok := shareHandler.InitiatorOf(w, r, "profile_schema:share_update")
	if !ok {
		return
	}
	schemaProvider := provider.NewProfileSchemaProvider()
	schemaService := schemaProvider.GetProfileSchemaService()
	if err := schemaService.DeleteSharingPolicy(r.Context(), *org,
		r.PathValue("scope"), r.PathValue("attrID"), r.PathValue("policyId")); err != nil {
		utils.HandleError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
