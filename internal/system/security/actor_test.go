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

package security

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wso2/identity-customer-data-service/internal/system/config"
	"github.com/wso2/identity-customer-data-service/internal/system/reqctx"
)

func TestActorOf(t *testing.T) {
	tests := []struct {
		name   string
		claims map[string]interface{}
		actor  reqctx.Actor
	}{
		{"user token",
			map[string]interface{}{"sub": "a91904ff-155a-4f34-ab93-99b6cf0c818a", "client_id": "console",
				"aut": "APPLICATION_USER"},
			reqctx.Actor{Type: reqctx.ActorUser, ID: "a91904ff-155a-4f34-ab93-99b6cf0c818a"}},
		{"user token with an email as the subject",
			map[string]interface{}{"sub": "alice@example.com", "client_id": "console", "aut": "APPLICATION_USER"},
			reqctx.Actor{Type: reqctx.ActorUser, ID: "a***************m"}},
		{"user token with a user name as the subject",
			map[string]interface{}{"sub": "admin", "client_id": "console", "aut": "APPLICATION_USER"},
			reqctx.Actor{Type: reqctx.ActorUser, ID: "a***n"}},
		{"application token",
			map[string]interface{}{"sub": "user-of-app", "client_id": "app-1", "aut": "APPLICATION"},
			reqctx.Actor{Type: reqctx.ActorApplication, ID: "app-1"}},
		{"subject is the client",
			map[string]interface{}{"sub": "app-1", "azp": "app-1"},
			reqctx.Actor{Type: reqctx.ActorApplication, ID: "app-1"}},
		{"introspection response with a username only",
			map[string]interface{}{"username": "alice@example.com", "client_id": "console"},
			reqctx.Actor{Type: reqctx.ActorUser}},
		{"introspection response with the client as the username",
			map[string]interface{}{"username": "app-1", "client_id": "app-1"},
			reqctx.Actor{Type: reqctx.ActorApplication, ID: "app-1"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.actor, actorOf(test.claims))
		})
	}
}

func TestAdminCredentialsActorHasNoID(t *testing.T) {
	config.OverrideCDSRuntime(config.Config{
		AuthServer: config.AuthServerConfig{AdminUsername: "sync", AdminPassword: "secret"},
	})
	request := httptest.NewRequest(http.MethodPost, "/t/acme/cds/api/v1/profiles/sync", nil)
	request.SetBasicAuth("sync", "secret")
	info := reqctx.New("corr-1", "", "")
	request = request.WithContext(reqctx.With(request.Context(), info))

	require.NoError(t, AuthnWithAdminCredentials(request))

	assert.Equal(t, reqctx.Actor{Type: reqctx.ActorAdmin}, info.Actor(), "the user name is not recorded")
}
