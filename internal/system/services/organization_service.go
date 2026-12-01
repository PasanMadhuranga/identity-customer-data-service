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

package services

import (
	"context"
	"net/http"

	orgHandler "github.com/wso2/identity-customer-data-service/internal/organization/handler"
	orgService "github.com/wso2/identity-customer-data-service/internal/organization/service"
	"github.com/wso2/identity-customer-data-service/internal/system/audit"
	"github.com/wso2/identity-customer-data-service/internal/system/constants"
	"github.com/wso2/identity-customer-data-service/internal/system/utils"
)

// OrganizationService registers the organization endpoints.
type OrganizationService struct {
	organizations *orgHandler.OrganizationHandler
	mux           *http.ServeMux
}

// NewOrganizationService registers the organization routes on mux, sets the sub-organization path resolvers
// in utils, and returns the service.
func NewOrganizationService(mux *http.ServeMux) *OrganizationService {
	s := &OrganizationService{
		organizations: orgHandler.NewOrganizationHandler(),
		mux:           mux,
	}

	// Sub organization paths are /t/{primary_handle}/o/{org_id}/...
	utils.SubOrgResolver = orgService.SubOrgHandleOf
	// An audit record names the organization by its ID.
	audit.OrgIDOf = func(ctx context.Context, handle string) (string, bool) {
		ref, found, err := orgService.LookupOrganization(ctx, handle)
		if err != nil || !found {
			return "", false
		}
		return ref.ID, true
	}
	utils.IsSubOrgHandle = orgService.IsSubOrgHandle

	const base = constants.APIBasePath + "/v1"
	s.mux.HandleFunc("POST "+base+"/organizations/event-sync",
		audit.Wrap(audit.OrganizationSync, s.organizations.SyncOrganization))
	s.mux.HandleFunc("POST "+base+"/organizations/sync",
		audit.Wrap(audit.OrganizationTreeSync, s.organizations.StartTreeSync))
	s.mux.HandleFunc("GET "+base+"/organizations/sync-status", s.organizations.GetTreeSync)

	const orgAccess = base + "/organizations/access-policies"
	s.mux.HandleFunc("POST "+orgAccess,
		audit.Wrap(audit.OrganizationAccessPolicyCreate, s.organizations.CreateOrgAccess))
	s.mux.HandleFunc("GET "+orgAccess, s.organizations.ListOrgAccess)
	s.mux.HandleFunc("GET "+orgAccess+"/{orgPolicyId}", s.organizations.GetOrgAccess)
	s.mux.HandleFunc("PUT "+orgAccess+"/{orgPolicyId}",
		audit.Wrap(audit.OrganizationAccessPolicyUpdate, s.organizations.UpdateOrgAccess))
	s.mux.HandleFunc("DELETE "+orgAccess+"/{orgPolicyId}",
		audit.Wrap(audit.OrganizationAccessPolicyDelete, s.organizations.DeleteOrgAccess))

	return s
}
