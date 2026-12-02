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
	"testing"

	"github.com/wso2/identity-customer-data-service/internal/system/constants"
)

func TestIsValidTypeIntegerRange(t *testing.T) {
	tests := []struct {
		name  string
		value interface{}
		multi bool
		want  bool
	}{
		{"small integer", float64(42), false, true},
		{"max safe integer", float64(1 << 53), false, true},
		{"above safe range", float64(1 << 54), false, false},
		{"above int64", 1e30, false, false},
		{"negative above int64", -1e30, false, false},
		{"fractional", 1.5, false, false},
		{"multi-valued above int64", []interface{}{float64(1), 1e30}, true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isValidType(tt.value, constants.IntegerDataType, tt.multi); got != tt.want {
				t.Fatalf("isValidType(%v) = %v, want %v", tt.value, got, tt.want)
			}
		})
	}
}
