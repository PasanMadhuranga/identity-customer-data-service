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
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/wso2/identity-customer-data-service/internal/profile_schema/model"
	schemaService "github.com/wso2/identity-customer-data-service/internal/profile_schema/service"
	"github.com/wso2/identity-customer-data-service/internal/system/constants"
	errors2 "github.com/wso2/identity-customer-data-service/internal/system/errors"
	"github.com/wso2/identity-customer-data-service/internal/system/log"
)

// TypedIdentityClaims parses the text values the identity server sends for integer, decimal and boolean
// identity attributes. An empty value becomes nil, as the identity server sends one for a cleared claim.
// Any other value is returned unchanged, for schema validation to accept or refuse.
func TypedIdentityClaims(ctx context.Context, orgID string,
	claims map[string]interface{}) (map[string]interface{}, error) {
	if len(claims) == 0 {
		return claims, nil
	}
	rawSchema, err := schemaService.GetProfileSchemaService().GetProfileSchema(ctx, orgID)
	if err != nil {
		return nil, err
	}
	schema, err := decodeProfileSchema(rawSchema)
	if err != nil {
		errMsg := fmt.Sprintf("Invalid schema format for organization: %s while reading identity claims.", orgID)
		log.GetLogger().Debug(errMsg, log.Error(err))
		return nil, errors2.NewServerError(errors2.ErrorMessage{
			Code:        errors2.UpdateProfile.Code,
			Message:     errors2.UpdateProfile.Message,
			Description: errMsg,
		}, err)
	}

	typed := make(map[string]interface{}, len(claims))
	for key, value := range claims {
		attr, found := findAttributeInSchema(schema.IdentityAttributes, constants.IdentityAttributes+"."+key)
		if !found {
			typed[key] = value
			continue
		}
		typed[key] = typedClaimValue(attr, value)
	}
	return typed, nil
}

func typedClaimValue(attr model.ProfileSchemaAttribute, value interface{}) interface{} {
	text, isText := value.(string)
	if !isText || attr.MultiValued || !isParsedValueType(attr.ValueType) {
		return value
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	if parsed, ok := parseClaimText(attr.ValueType, text); ok {
		return parsed
	}
	return value
}

func isParsedValueType(valueType string) bool {
	switch valueType {
	case constants.IntegerDataType, constants.DecimalDataType, constants.BooleanDataType:
		return true
	default:
		return false
	}
}

// parseClaimText returns integers as float64, the type a JSON number decodes to, so only safe integers parse.
func parseClaimText(valueType, text string) (interface{}, bool) {
	switch valueType {
	case constants.IntegerDataType:
		number, err := strconv.ParseInt(text, 10, 64)
		if err != nil || number > constants.MaxSafeInteger || number < -constants.MaxSafeInteger {
			return nil, false
		}
		return float64(number), true
	case constants.DecimalDataType:
		number, err := strconv.ParseFloat(text, 64)
		if err != nil || math.IsNaN(number) || math.IsInf(number, 0) {
			return nil, false
		}
		return number, true
	case constants.BooleanDataType:
		switch strings.ToLower(text) {
		case "true":
			return true, true
		case "false":
			return false, true
		}
	}
	return nil, false
}
