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
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	consentModel "github.com/wso2/identity-customer-data-service/internal/consent/model"
	"github.com/wso2/identity-customer-data-service/internal/system/constants"
	errors2 "github.com/wso2/identity-customer-data-service/internal/system/errors"
)

func TestValidateConsentCatLimitsTheCategoryName(t *testing.T) {
	cs := &ConsentCategoryService{}
	category := func(name string) consentModel.ConsentCategory {
		return consentModel.ConsentCategory{CategoryName: name, Purpose: "profiling"}
	}

	err, valid := cs.validateConsentCat(category(strings.Repeat("c", constants.MaxConsentCategoryNameLength)))
	assert.NoError(t, err)
	assert.True(t, valid)

	err, valid = cs.validateConsentCat(category(strings.Repeat("c", constants.MaxConsentCategoryNameLength+1)))
	assert.False(t, valid)
	var clientError *errors2.ClientError
	require.ErrorAs(t, err, &clientError)
	assert.Equal(t, http.StatusBadRequest, clientError.StatusCode)
	assert.Equal(t, errors2.ConsentCatValidation.Code, clientError.Code)
}
