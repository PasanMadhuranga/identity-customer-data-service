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

package service

import (
	profileModel "github.com/wso2/identity-customer-data-service/internal/profile/model"
	"github.com/wso2/identity-customer-data-service/internal/profile_schema/purge"
)

// HidePendingPurges removes from a profile of the organization the values of deleted attributes that the purge
// worker has not removed yet. It reads only the pending purges this node keeps in memory, so it costs a map
// lookup when none is pending.
func HidePendingPurges(orgID string, profile *profileModel.ProfileResponse) {
	if profile == nil {
		return
	}
	profile.IdentityAttributes, profile.Traits, profile.ApplicationData = purge.HidePending(orgID,
		profile.IdentityAttributes, profile.Traits, profile.ApplicationData)
}
