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
	stderrors "errors"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/wso2/identity-customer-data-service/internal/system/constants"
	"github.com/wso2/identity-customer-data-service/internal/system/errors"
)

func TestStoredListLengthIsTheLengthOfTheJSONArray(t *testing.T) {
	// ["a","é"] is 9 characters.
	if got := storedListLength([]string{"a", "é"}); got != 9 {
		t.Errorf("storedListLength() = %d, want 9", got)
	}
}

func TestValidateSystemApplicationsRejectsAListTooLongToStore(t *testing.T) {
	var appIDs []string
	for storedListLength(appIDs) <= constants.MaxConfigValueLength {
		appIDs = append(appIDs, uuid.New().String())
	}

	err := validateSystemApplications(appIDs)
	clientError := new(errors.ClientError)
	if !stderrors.As(err, &clientError) || clientError.StatusCode != http.StatusBadRequest {
		t.Fatalf("validateSystemApplications() = %v, want a bad request client error", err)
	}

	if err := validateSystemApplications(appIDs[:len(appIDs)-1]); err != nil {
		t.Errorf("unexpected error for a list that fits: %v", err)
	}
}
