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

package audit

// Action is what the actor tried to do. The set is small on purpose: a new operation uses one of
// these actions before it adds a new one.
type Action string

// The actions. An event name ends with one of these.
const (
	ActionCreate  Action = "create"
	ActionUpdate  Action = "update"
	ActionDelete  Action = "delete"
	ActionSync    Action = "sync"
	ActionLink    Action = "link"
	ActionMerge   Action = "merge"
	ActionResolve Action = "resolve"
)

// Target types. A target type names the kind of resource that an operation works on.
const (
	TargetProfile                      = "profile"
	TargetProfileConsent               = "profile_consent"
	TargetProfileSchema                = "profile_schema"
	TargetProfileSchemaAttribute       = "profile_schema_attribute"
	TargetProfileSchemaSharingPolicy   = "profile_schema_sharing_policy"
	TargetUnificationRule              = "unification_rule"
	TargetUnificationRuleSharingPolicy = "unification_rule_sharing_policy"
	TargetConsentCategory              = "consent_category"
	TargetAdminConfig                  = "admin_config"
	TargetReviewTask                   = "review_task"
	TargetOrganization                 = "organization"
	TargetOrganizationTree             = "organization_tree"
	TargetOrganizationAccessPolicy     = "organization_access_policy"
	TargetServiceCredentials           = "service_credentials"
)

// Event describes one audited operation. Its name is always "<target type>.<action>", so the name
// of an event follows from what it does.
type Event struct {
	// TargetType is the kind of resource.
	TargetType string
	// Action is what the actor tried to do.
	Action Action
	// IDParam is the path parameter that holds the ID of the target. It is empty when the path
	// has no ID, for example for a create operation.
	IDParam string
	// DetailParams are the path parameters that the record copies to its details.
	DetailParams []string
}

// Name returns the name of the event, for example profile.update.
func (e Event) Name() string {
	return e.TargetType + "." + string(e.Action)
}

// The event catalog. Each operation of CDS has one event. The routes and the workers use these
// variables, so the catalog is the one place that defines what CDS audits.
var (
	// Profiles.
	ProfileCreate = Event{TargetType: TargetProfile, Action: ActionCreate}
	ProfileUpdate = Event{TargetType: TargetProfile, Action: ActionUpdate, IDParam: "profileId"}
	ProfileDelete = Event{TargetType: TargetProfile, Action: ActionDelete, IDParam: "profileId"}
	ProfileSync   = Event{TargetType: TargetProfile, Action: ActionSync}
	ProfileLink   = Event{TargetType: TargetProfile, Action: ActionLink}
	ProfileMerge  = Event{TargetType: TargetProfile, Action: ActionMerge}

	ProfileConsentUpdate = Event{TargetType: TargetProfileConsent, Action: ActionUpdate, IDParam: "profileId"}

	// Profile schema.
	ProfileSchemaSync = Event{TargetType: TargetProfileSchema, Action: ActionSync}

	ProfileSchemaAttributeCreate = Event{TargetType: TargetProfileSchemaAttribute, Action: ActionCreate,
		DetailParams: []string{"scope"}}
	ProfileSchemaAttributeUpdate = Event{TargetType: TargetProfileSchemaAttribute, Action: ActionUpdate,
		IDParam: "attrID", DetailParams: []string{"scope"}}
	// ProfileSchemaAttributeDelete deletes one attribute, or all attributes of a scope when the
	// record has no target ID.
	ProfileSchemaAttributeDelete = Event{TargetType: TargetProfileSchemaAttribute, Action: ActionDelete,
		IDParam: "attrID", DetailParams: []string{"scope"}}

	ProfileSchemaSharingPolicyCreate = Event{TargetType: TargetProfileSchemaSharingPolicy, Action: ActionCreate,
		DetailParams: []string{"scope", "attrID"}}
	ProfileSchemaSharingPolicyUpdate = Event{TargetType: TargetProfileSchemaSharingPolicy, Action: ActionUpdate,
		IDParam: "policyId", DetailParams: []string{"scope", "attrID"}}
	ProfileSchemaSharingPolicyDelete = Event{TargetType: TargetProfileSchemaSharingPolicy, Action: ActionDelete,
		IDParam: "policyId", DetailParams: []string{"scope", "attrID"}}

	// Unification rules.
	UnificationRuleCreate = Event{TargetType: TargetUnificationRule, Action: ActionCreate}
	UnificationRuleUpdate = Event{TargetType: TargetUnificationRule, Action: ActionUpdate, IDParam: "ruleId"}
	UnificationRuleDelete = Event{TargetType: TargetUnificationRule, Action: ActionDelete, IDParam: "ruleId"}

	UnificationRuleSharingPolicyCreate = Event{TargetType: TargetUnificationRuleSharingPolicy,
		Action: ActionCreate, DetailParams: []string{"ruleId"}}
	UnificationRuleSharingPolicyUpdate = Event{TargetType: TargetUnificationRuleSharingPolicy,
		Action: ActionUpdate, IDParam: "policyId", DetailParams: []string{"ruleId"}}
	UnificationRuleSharingPolicyDelete = Event{TargetType: TargetUnificationRuleSharingPolicy,
		Action: ActionDelete, IDParam: "policyId", DetailParams: []string{"ruleId"}}

	// Consent categories.
	ConsentCategoryCreate = Event{TargetType: TargetConsentCategory, Action: ActionCreate}
	ConsentCategoryUpdate = Event{TargetType: TargetConsentCategory, Action: ActionUpdate, IDParam: "categoryId"}
	ConsentCategoryDelete = Event{TargetType: TargetConsentCategory, Action: ActionDelete, IDParam: "categoryId"}

	// Admin configuration.
	AdminConfigUpdate = Event{TargetType: TargetAdminConfig, Action: ActionUpdate}
	AdminConfigSync   = Event{TargetType: TargetAdminConfig, Action: ActionSync}

	// Identity resolution.
	ReviewTaskResolve = Event{TargetType: TargetReviewTask, Action: ActionResolve, IDParam: "taskId"}

	// Organizations.
	OrganizationSync     = Event{TargetType: TargetOrganization, Action: ActionSync}
	OrganizationTreeSync = Event{TargetType: TargetOrganizationTree, Action: ActionSync}

	OrganizationAccessPolicyCreate = Event{TargetType: TargetOrganizationAccessPolicy, Action: ActionCreate}
	OrganizationAccessPolicyUpdate = Event{TargetType: TargetOrganizationAccessPolicy, Action: ActionUpdate,
		IDParam: "orgPolicyId"}
	OrganizationAccessPolicyDelete = Event{TargetType: TargetOrganizationAccessPolicy, Action: ActionDelete,
		IDParam: "orgPolicyId"}

	// Service credentials.
	ServiceCredentialsSync = Event{TargetType: TargetServiceCredentials, Action: ActionSync}
)
