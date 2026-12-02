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
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	schemaModel "github.com/wso2/identity-customer-data-service/internal/profile_schema/model"
	schemaStore "github.com/wso2/identity-customer-data-service/internal/profile_schema/store"
	"github.com/wso2/identity-customer-data-service/internal/system/constants"
)

func attributeOfType(valueType string) schemaModel.ProfileSchemaAttribute {
	return schemaModel.ProfileSchemaAttribute{ValueType: valueType}
}

func TestTypedClaimValueParsesTheTextOfTheIdentityServer(t *testing.T) {
	cases := []struct {
		name      string
		valueType string
		text      string
		want      interface{}
	}{
		{"integer", constants.IntegerDataType, "42", float64(42)},
		{"negative integer", constants.IntegerDataType, "-7", float64(-7)},
		{"integer with spaces", constants.IntegerDataType, " 5 ", float64(5)},
		{"largest safe integer", constants.IntegerDataType, "9007199254740991", float64(constants.MaxSafeInteger)},
		{"decimal", constants.DecimalDataType, "3.14", 3.14},
		{"whole decimal", constants.DecimalDataType, "1000.0", float64(1000)},
		{"decimal in Java's exponent form", constants.DecimalDataType, "1.0E7", float64(10000000)},
		{"small decimal in Java's exponent form", constants.DecimalDataType, "1.0E-4", 0.0001},
		{"decimal without a fraction", constants.DecimalDataType, "5", float64(5)},
		{"true", constants.BooleanDataType, "true", true},
		{"false", constants.BooleanDataType, "false", false},
		{"true in capitals", constants.BooleanDataType, "TRUE", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, typedClaimValue(attributeOfType(tc.valueType), tc.text))
		})
	}
}

func TestTypedClaimValueTurnsAClearedClaimIntoNil(t *testing.T) {
	for _, valueType := range []string{constants.IntegerDataType, constants.DecimalDataType,
		constants.BooleanDataType} {
		t.Run(valueType, func(t *testing.T) {
			assert.Nil(t, typedClaimValue(attributeOfType(valueType), ""))
			assert.Nil(t, typedClaimValue(attributeOfType(valueType), "  "))
		})
	}
}

func TestTypedClaimValueKeepsTextThatDoesNotParse(t *testing.T) {
	cases := []struct {
		name      string
		valueType string
		text      string
	}{
		{"word as integer", constants.IntegerDataType, "abc"},
		{"fraction as integer", constants.IntegerDataType, "7.0"},
		{"integer beyond the safe range", constants.IntegerDataType, "9007199254740992"},
		{"negative integer beyond the safe range", constants.IntegerDataType, "-9007199254740992"},
		{"integer beyond int64", constants.IntegerDataType, "99999999999999999999"},
		{"word as decimal", constants.DecimalDataType, "abc"},
		{"NaN as decimal", constants.DecimalDataType, "NaN"},
		{"infinity as decimal", constants.DecimalDataType, "Infinity"},
		{"yes as boolean", constants.BooleanDataType, "yes"},
		{"one as boolean", constants.BooleanDataType, "1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.text, typedClaimValue(attributeOfType(tc.valueType), tc.text))
		})
	}
}

func TestTypedClaimValueKeepsTextOfTheTypesThatHoldText(t *testing.T) {
	for _, valueType := range []string{constants.StringDataType, constants.DateDataType,
		constants.DateTimeDataType, constants.EpochDataType} {
		t.Run(valueType, func(t *testing.T) {
			assert.Equal(t, "42", typedClaimValue(attributeOfType(valueType), "42"))
			assert.Equal(t, "", typedClaimValue(attributeOfType(valueType), ""), "an empty value is kept")
		})
	}
}

func TestTypedClaimValueKeepsValuesThatAreNotText(t *testing.T) {
	assert.Equal(t, float64(42), typedClaimValue(attributeOfType(constants.IntegerDataType), float64(42)))
	assert.Equal(t, true, typedClaimValue(attributeOfType(constants.BooleanDataType), true))
	assert.Nil(t, typedClaimValue(attributeOfType(constants.IntegerDataType), nil))
}

func TestTypedClaimValueLeavesMultiValuedAttributesAlone(t *testing.T) {
	attr := schemaModel.ProfileSchemaAttribute{ValueType: constants.IntegerDataType, MultiValued: true}

	assert.Equal(t, "1,2", typedClaimValue(attr, "1,2"))
	assert.Equal(t, "", typedClaimValue(attr, ""))
}

func TestTypedIdentityClaimsUsesTheSchemaOfTheOrganization(t *testing.T) {
	env := newProfileEnv(t)
	env.seedSchema(t, constants.IdentityAttributes, "age", constants.IntegerDataType, constants.MutabilityReadWrite)
	env.seedSchema(t, constants.IdentityAttributes, "score", constants.DecimalDataType,
		constants.MutabilityReadWrite)
	env.seedSchema(t, constants.IdentityAttributes, "verified", constants.BooleanDataType,
		constants.MutabilityReadWrite)
	require.NoError(t, schemaStore.AddProfileSchemaAttributesForScope(env.ctx, []schemaModel.ProfileSchemaAttribute{{
		AttributeID:   "attr-address-zip",
		AttributeName: constants.IdentityAttributes + ".address.zip",
		Scope:         constants.IdentityAttributes,
		ValueType:     constants.IntegerDataType,
		MergeStrategy: "overwrite",
		Mutability:    constants.MutabilityReadWrite,
	}}, constants.IdentityAttributes, env.orgID))

	typed, err := TypedIdentityClaims(env.ctx, env.orgID, map[string]interface{}{
		"age":         "42",
		"score":       "1.0E7",
		"verified":    "true",
		"email":       "42",
		"address.zip": "10115",
		"undefined":   "42",
	})

	require.NoError(t, err)
	assert.Equal(t, map[string]interface{}{
		"age":         float64(42),
		"score":       float64(10000000),
		"verified":    true,
		"email":       "42",
		"address.zip": float64(10115),
		"undefined":   "42",
	}, typed, "a string attribute and an attribute the schema lacks keep their text")
}

func TestTypedIdentityClaimsOfAnOrganizationWithoutThoseAttributesKeepsTheText(t *testing.T) {
	env := newProfileEnv(t)

	typed, err := TypedIdentityClaims(env.ctx, env.orgID, map[string]interface{}{"age": "42"})

	require.NoError(t, err)
	assert.Equal(t, map[string]interface{}{"age": "42"}, typed)
}

func TestTypedIdentityClaimsOfNoClaimsReadsNoSchema(t *testing.T) {
	typed, err := TypedIdentityClaims(context.Background(), "an organization that does not exist", nil)

	require.NoError(t, err)
	assert.Empty(t, typed)
}
