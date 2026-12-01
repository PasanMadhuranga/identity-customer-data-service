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
	"strings"

	"github.com/wso2/identity-customer-data-service/internal/system/constants"
)

// Deleting an attribute from the schema, or a sub-attribute from an object attribute, leaves its values on the
// profiles until the purge worker removes them. A merge carries the values of both profiles, so it leaves out
// those of attributes the schema no longer defines, or it would copy them into the merged profile.

// WithoutUndefinedValues returns the values without those of attributes the schema does not define, nested
// sub-attributes included. scope is the prefix of the attribute names, such as "traits", and attrs are the
// attributes of the scope.
func WithoutUndefinedValues(values map[string]interface{}, scope string,
	attrs []ProfileSchemaAttribute) map[string]interface{} {
	return withoutUndefinedValues(values, scope, nil, indexByName(attrs))
}

// WithoutUndefinedAppValues returns the application data of an application without the values of attributes the
// schema does not define for it, nested sub-attributes included. attrs can hold the attributes of every scope and
// application.
func WithoutUndefinedAppValues(values map[string]interface{}, appID string,
	attrs []ProfileSchemaAttribute) map[string]interface{} {
	appAttrs := make([]ProfileSchemaAttribute, 0, len(attrs))
	for _, attr := range attrs {
		if attr.ApplicationIdentifier == appID && strings.HasPrefix(attr.AttributeName, constants.ApplicationData+".") {
			appAttrs = append(appAttrs, attr)
		}
	}
	return WithoutUndefinedValues(values, constants.ApplicationData, appAttrs)
}

func indexByName(attrs []ProfileSchemaAttribute) map[string]ProfileSchemaAttribute {
	byName := make(map[string]ProfileSchemaAttribute, len(attrs))
	for _, attr := range attrs {
		byName[attr.AttributeName] = attr
	}
	return byName
}

// withoutUndefinedValues leaves out the undefined values of an object. At the top of a scope, children is nil
// and a key names the attribute prefix + "." + key. In an object attribute, children maps the keys of its
// sub-attributes to their names, and any other key is not defined.
func withoutUndefinedValues(values map[string]interface{}, prefix string, children map[string]string,
	byName map[string]ProfileSchemaAttribute) map[string]interface{} {
	if values == nil {
		return nil
	}
	result := make(map[string]interface{}, len(values))
	for key, val := range values {
		name, defined := prefix+"."+key, true
		if children != nil {
			name, defined = children[key]
		}
		attr, found := byName[name]
		if !defined || !found {
			continue
		}
		if attr.ValueType == constants.ComplexDataType {
			val = withoutUndefinedSubValues(val, attr, byName)
		}
		result[key] = val
	}
	return result
}

// withoutUndefinedSubValues leaves out the undefined values of an object attribute, or of each object of a
// multi-valued one.
func withoutUndefinedSubValues(val interface{}, attr ProfileSchemaAttribute,
	byName map[string]ProfileSchemaAttribute) interface{} {
	children := make(map[string]string, len(attr.SubAttributes))
	for _, sub := range attr.SubAttributes {
		children[strings.TrimPrefix(sub.AttributeName, attr.AttributeName+".")] = sub.AttributeName
	}
	switch v := val.(type) {
	case map[string]interface{}:
		return withoutUndefinedValues(v, attr.AttributeName, children, byName)
	case []interface{}:
		result := make([]interface{}, len(v))
		for i, item := range v {
			if itemMap, ok := item.(map[string]interface{}); ok {
				result[i] = withoutUndefinedValues(itemMap, attr.AttributeName, children, byName)
			} else {
				result[i] = item
			}
		}
		return result
	}
	return val
}
