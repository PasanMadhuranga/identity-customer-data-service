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
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/wso2/identity-customer-data-service/internal/system/constants"
	"github.com/wso2/identity-customer-data-service/internal/system/errors"
	"github.com/wso2/identity-customer-data-service/internal/system/utils"
)

// storedListLength returns the length of a list as stored in cds_config.value, as one JSON array.
func storedListLength(values []string) int {
	stored, _ := json.Marshal(values) // A string slice always marshals.
	return utils.StoredLength(string(stored))
}

func validateSystemApplications(appIDs []string) error {
	if length := storedListLength(appIDs); length > constants.MaxConfigValueLength {
		return errors.NewClientError(errors.ErrorMessage{
			Code:    errors.UpdateConfigBadRequest.Code,
			Message: errors.UpdateConfigBadRequest.Message,
			Description: fmt.Sprintf("The system applications take %d characters once stored, over the limit "+
				"of %d. Remove some applications.", length, constants.MaxConfigValueLength),
		}, http.StatusBadRequest)
	}
	return nil
}
