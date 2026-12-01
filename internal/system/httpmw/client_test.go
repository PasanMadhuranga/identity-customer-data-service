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

package httpmw

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestPublicAddress(t *testing.T) {
	for host, want := range map[string]string{
		"8.8.4.4":         "8.8.4.4",
		"::ffff:8.8.4.4":  "8.8.4.4",
		"2606:4700::1111": "2606:4700::1111",
		"10.1.2.3":        "",
		"172.16.0.1":      "",
		"192.168.1.1":     "",
		"127.0.0.1":       "",
		"169.254.1.1":     "",
		"100.64.0.1":      "",
		"203.0.113.24":    "",
		"::1":             "",
		"fd12::1":         "",
		"fe80::1":         "",
		"2001:db8::1":     "",
		"2001:2::1":       "",
		"64:ff9b:1::1":    "",
		"5f00::1":         "",
		"not-an-address":  "",
		"@unix-socket":    "",
	} {
		got, ok := PublicAddress(host)
		assert.Equal(t, want, got, host)
		assert.Equal(t, want != "", ok, host)
	}
}
