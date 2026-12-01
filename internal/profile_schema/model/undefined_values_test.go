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

package model

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// traitSchema defines traits.city, and traits.address with only its city sub-attribute.
func traitSchema() []ProfileSchemaAttribute {
	return []ProfileSchemaAttribute{
		{AttributeName: "traits.city", ValueType: "string"},
		{AttributeName: "traits.address", ValueType: "complex", SubAttributes: []SubAttribute{
			{AttributeName: "traits.address.city"},
		}},
		{AttributeName: "traits.address.city", ValueType: "string"},
		{AttributeName: "traits.contacts", ValueType: "complex", MultiValued: true, SubAttributes: []SubAttribute{
			{AttributeName: "traits.contacts.email"},
		}},
		{AttributeName: "traits.contacts.email", ValueType: "string"},
	}
}

func TestWithoutUndefinedValuesDoesNotChangeItsInput(t *testing.T) {
	address := map[string]interface{}{"city": "Kandy", "zip": "20000"}
	values := map[string]interface{}{"address": address}

	WithoutUndefinedValues(values, "traits", traitSchema())

	require.Equal(t, map[string]interface{}{"city": "Kandy", "zip": "20000"}, address)
}

func TestWithoutUndefinedValuesLeavesOutUndefinedKeysOfEachObjectOfAnArray(t *testing.T) {
	values := map[string]interface{}{
		"contacts": []interface{}{map[string]interface{}{"email": "a@b.c", "phone": "111"}, "x"},
	}

	got := WithoutUndefinedValues(values, "traits", traitSchema())

	require.Equal(t, map[string]interface{}{
		"contacts": []interface{}{map[string]interface{}{"email": "a@b.c"}, "x"},
	}, got)
}

func TestWithoutUndefinedAppValuesUsesOnlyTheAttributesOfTheApplication(t *testing.T) {
	attrs := []ProfileSchemaAttribute{
		{AttributeName: "application_data.theme", ValueType: "string", ApplicationIdentifier: "app-1"},
		{AttributeName: "application_data.lang", ValueType: "string", ApplicationIdentifier: "app-2"},
	}

	got := WithoutUndefinedAppValues(map[string]interface{}{"theme": "dark", "lang": "en"}, "app-1", attrs)

	require.Equal(t, map[string]interface{}{"theme": "dark"}, got)
}

func TestWithoutUndefinedValuesLeavesOutEveryUndefinedValue(t *testing.T) {
	values := map[string]interface{}{
		"city":    "Kandy",
		"tier":    "gold",
		"address": map[string]interface{}{"city": "Kandy", "zip": "20000"},
	}

	got := WithoutUndefinedValues(values, "traits", traitSchema())

	require.Equal(t, map[string]interface{}{
		"city":    "Kandy",
		"address": map[string]interface{}{"city": "Kandy"},
	}, got)
	require.Nil(t, WithoutUndefinedValues(nil, "traits", traitSchema()))
}
