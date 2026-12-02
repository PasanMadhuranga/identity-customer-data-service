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
	"errors"
	"net/http"
	"strings"
	"testing"

	schemaModel "github.com/wso2/identity-customer-data-service/internal/profile_schema/model"
	shareModel "github.com/wso2/identity-customer-data-service/internal/sharing/model"
	"github.com/wso2/identity-customer-data-service/internal/system/constants"
	errors2 "github.com/wso2/identity-customer-data-service/internal/system/errors"
	"github.com/wso2/identity-customer-data-service/internal/unification_rules/model"
)

func attribute(id, name, valueType string) schemaModel.ProfileSchemaAttribute {
	return schemaModel.ProfileSchemaAttribute{AttributeID: id, AttributeName: name, ValueType: valueType}
}

func rule(id, owner, propertyName, propertyID string) model.UnificationRule {
	return model.UnificationRule{RuleID: id, OrgID: owner, PropertyName: propertyName, PropertyID: propertyID}
}

func shared(id, owner string, depth int) shareModel.SharedResource {
	return shareModel.SharedResource{ResourceID: id, OwnerOrgID: owner, OwnerDepth: depth}
}

func statesOf(rules []sharedRule) map[string]string {
	states := map[string]string{}
	for _, r := range rules {
		states[r.Rule.RuleID] = r.State
	}
	return states
}

func TestResolveSharedRuleStates(t *testing.T) {
	properties := []schemaModel.ProfileSchemaAttribute{
		attribute("primary-email", "identity_attributes.email", "string"),
		attribute("primary-loyalty", "traits.loyalty_id", "string"),
		attribute("primary-phone", "traits.phone", "string"),
		attribute("primary-tier", "traits.tier", "string"),
	}
	rules := []model.UnificationRule{
		rule("email-rule", "r", "identity_attributes.email", "primary-email"),
		rule("loyalty-rule", "r", "traits.loyalty_id", "primary-loyalty"),
		rule("phone-rule", "r", "traits.phone", "primary-phone"),
		rule("tier-rule", "r", "traits.tier", "primary-tier"),
	}
	refs := []shareModel.SharedResource{shared("email-rule", "r", 2), shared("loyalty-rule", "r", 2),
		shared("phone-rule", "r", 2), shared("tier-rule", "r", 2)}
	owned := []model.UnificationRule{rule("local-loyalty", "a1", "traits.loyalty_id", "a1-loyalty")}
	// The organization sees an email attribute and a loyalty attribute. Its phone attribute has another
	// value type, and it does not see a tier attribute.
	visible := []schemaModel.ProfileSchemaAttribute{
		attribute("primary-email", "identity_attributes.email", "string"),
		attribute("a1-loyalty", "traits.loyalty_id", "string"),
		attribute("a1-phone", "traits.phone", "integer"),
	}

	got := statesOf(resolveSharedRuleStates(refs, rules, owned, visible, properties))
	expected := map[string]string{
		"email-rule":   shareModel.StateActive,
		"loyalty-rule": shareModel.StateConflicted,
		"phone-rule":   model.StateInactiveMissingAttribute,
		"tier-rule":    model.StateInactiveMissingAttribute,
	}
	for id, want := range expected {
		if got[id] != want {
			t.Errorf("rule %s: expected %s, got %s", id, want, got[id])
		}
	}
}

// Two shared rules on one property: the rule of the farthest owner wins, as in the run order.
func TestResolveSharedRuleStatesFarthestOwnerWins(t *testing.T) {
	properties := []schemaModel.ProfileSchemaAttribute{attribute("primary-email", "identity_attributes.email",
		"string")}
	rules := []model.UnificationRule{
		rule("primary-rule", "r", "identity_attributes.email", "primary-email"),
		rule("a-rule", "a", "identity_attributes.email", "primary-email"),
	}
	refs := []shareModel.SharedResource{shared("a-rule", "a", 1), shared("primary-rule", "r", 2)}

	got := statesOf(resolveSharedRuleStates(refs, rules, nil, properties, properties))
	if got["primary-rule"] != shareModel.StateActive || got["a-rule"] != shareModel.StateConflicted {
		t.Fatalf("expected the rule of the primary organization to win, got %v", got)
	}
}

func TestValidateNewRule(t *testing.T) {
	validRule := model.UnificationRule{RuleName: "email based", PropertyName: "traits.email", Priority: 1}
	tests := []struct {
		name    string
		change  func(*model.UnificationRule)
		wantErr bool
	}{
		{"a valid rule", func(*model.UnificationRule) {}, false},
		{"the longest rule name", func(r *model.UnificationRule) {
			r.RuleName = strings.Repeat("r", constants.MaxRuleNameLength)
		}, false},
		{"a rule name that is too long", func(r *model.UnificationRule) {
			r.RuleName = strings.Repeat("r", constants.MaxRuleNameLength+1)
		}, true},
		{"the longest property name", func(r *model.UnificationRule) {
			r.PropertyName = "traits." + strings.Repeat("p", constants.MaxBlockingKeyAttributeNameLength-len("traits."))
		}, false},
		{"a property name too long for the blocking keys", func(r *model.UnificationRule) {
			r.PropertyName = "traits." + strings.Repeat("p", constants.MaxBlockingKeyAttributeNameLength)
		}, true},
		{"the lowest priority", func(r *model.UnificationRule) { r.Priority = constants.MinRulePriority }, false},
		{"the highest priority", func(r *model.UnificationRule) { r.Priority = constants.MaxRulePriority }, false},
		{"a priority above the column", func(r *model.UnificationRule) {
			r.Priority = constants.MaxRulePriority + 1
		}, true},
		{"a priority below the column", func(r *model.UnificationRule) {
			r.Priority = constants.MinRulePriority - 1
		}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rule := validRule
			tt.change(&rule)
			err := validateNewRule(rule)
			if !tt.wantErr {
				if err != nil {
					t.Fatalf("validateNewRule() = %v, want no error", err)
				}
				return
			}
			var clientErr *errors2.ClientError
			if !errors.As(err, &clientErr) || clientErr.StatusCode != http.StatusBadRequest ||
				clientErr.Code != errors2.AddUnificationRule.Code {
				t.Fatalf("validateNewRule() = %v, want a 400 %s error", err, errors2.AddUnificationRule.Code)
			}
		})
	}
}

func TestValidatePriorityUsesTheGivenErrorCode(t *testing.T) {
	var clientErr *errors2.ClientError
	err := validatePriority(constants.MaxRulePriority+1, errors2.UpdateUnificationRule)
	if !errors.As(err, &clientErr) || clientErr.Code != errors2.UpdateUnificationRule.Code {
		t.Fatalf("validatePriority() = %v, want a %s error", err, errors2.UpdateUnificationRule.Code)
	}
}
