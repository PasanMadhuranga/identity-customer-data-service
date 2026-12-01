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

package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wso2/identity-customer-data-service/internal/system/httpmw"
	"github.com/wso2/identity-customer-data-service/internal/system/reqctx"
)

// captureOutput sends the audit records to out and returns a function that restores the earlier
// state.
func captureOutput(out io.Writer) (restore func()) {
	current.mu.Lock()
	defer current.mu.Unlock()
	prevOut, prevCloser, prevEnabled := current.out, current.closer, current.enabled
	current.out, current.closer, current.enabled = out, nil, true
	return func() {
		current.mu.Lock()
		defer current.mu.Unlock()
		current.out, current.closer, current.enabled = prevOut, prevCloser, prevEnabled
	}
}

// serve sends one request through the request context middleware and a route that Wrap audits.
// It returns the audit records that the request wrote.
func serve(t *testing.T, method, pattern, target string, event Event,
	handler http.HandlerFunc) []map[string]any {
	t.Helper()
	var out bytes.Buffer
	defer captureOutput(&out)()

	mux := http.NewServeMux()
	mux.HandleFunc(method+" "+pattern, Wrap(event, handler))
	request := httptest.NewRequest(method, target, nil)
	request.Header.Set(httpmw.CorrelationIDHeader, "corr-1")
	request.Header.Set("User-Agent", "test-agent")
	request.RemoteAddr = publicPeer
	httpmw.RequestContext(mux).ServeHTTP(httptest.NewRecorder(), request)

	var records []map[string]any
	decoder := json.NewDecoder(&out)
	for decoder.More() {
		var record map[string]any
		require.NoError(t, decoder.Decode(&record))
		records = append(records, record)
	}
	return records
}

func authenticated(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		info := reqctx.From(r.Context())
		info.SetOrg("carbon.super", "")
		info.SetActor(reqctx.Actor{Type: reqctx.ActorUser, ID: "user-1"})
		next(w, r)
	}
}

func TestWrapRecordsSucceededWrite(t *testing.T) {
	records := serve(t, "DELETE", "/profiles/{profileId}", "/profiles/p-1?token=secret", ProfileDelete,
		authenticated(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))

	require.Len(t, records, 1)
	record := records[0]
	assert.Equal(t, "audit", record["log_type"])
	assert.EqualValues(t, SchemaVersion, record["schema_version"])
	assert.NotEmpty(t, record["id"])
	assert.Regexp(t, `^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z$`, record["time"])
	assert.Equal(t, "profile.delete", record["event"])
	assert.Equal(t, "delete", record["action"])
	assert.Equal(t, "corr-1", record["correlation_id"])
	assert.Equal(t, map[string]any{"handle": "carbon.super"}, record["org"])
	assert.Equal(t, map[string]any{"type": "user", "id": "user-1"}, record["actor"])
	assert.Equal(t, map[string]any{"type": "profile", "id": "p-1"}, record["target"])
	assert.Equal(t, map[string]any{"result": "succeeded", "status": float64(204)}, record["outcome"])
	assert.Equal(t, map[string]any{"ip": "8.8.4.4", "user_agent": "test-agent"}, record["client"])
	assert.NotContains(t, record, "details")
}

func TestWrapRecordsHandlerDetails(t *testing.T) {
	records := serve(t, "POST", "/profile-schema/{scope}", "/profile-schema/traits",
		ProfileSchemaAttributeCreate,
		authenticated(func(w http.ResponseWriter, r *http.Request) {
			SetTargetID(r.Context(), "attr-9")
			AddDetail(r.Context(), "attribute_count", 3)
			w.WriteHeader(http.StatusCreated)
		}))

	require.Len(t, records, 1)
	assert.Equal(t, map[string]any{"type": "profile_schema_attribute", "id": "attr-9"}, records[0]["target"])
	assert.Equal(t, map[string]any{"scope": "traits", "attribute_count": float64(3)}, records[0]["details"])
}

func TestWrapRecordsDeniedAndFailedAttempts(t *testing.T) {
	tests := []struct {
		name      string
		status    int
		errorCode string
		outcome   map[string]any
	}{
		{"unauthenticated", http.StatusUnauthorized, "CDS-11001",
			map[string]any{"result": "denied", "reason": "unauthenticated", "status": float64(401)}},
		{"forbidden", http.StatusForbidden, "CDS-11002",
			map[string]any{"result": "denied", "reason": "forbidden", "status": float64(403)}},
		{"client error with a code", http.StatusNotFound, "CDS-14004",
			map[string]any{"result": "failed", "reason": "CDS-14004", "status": float64(404)}},
		{"client error without a code", http.StatusBadRequest, "",
			map[string]any{"result": "failed", "reason": "client_error", "status": float64(400)}},
		{"server error without a code", http.StatusInternalServerError, "",
			map[string]any{"result": "failed", "reason": "server_error", "status": float64(500)}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			records := serve(t, "PATCH", "/profiles/{profileId}", "/profiles/p-1", ProfileUpdate,
				func(w http.ResponseWriter, _ *http.Request) {
					if test.errorCode != "" {
						w.(interface{ RecordErrorCode(string) }).RecordErrorCode(test.errorCode)
					}
					w.WriteHeader(test.status)
				})

			require.Len(t, records, 1)
			assert.Equal(t, test.outcome, records[0]["outcome"])
			assert.Equal(t, map[string]any{"type": "anonymous"}, records[0]["actor"])
		})
	}
}

func TestLogRecordsSystemOperation(t *testing.T) {
	var out bytes.Buffer
	defer captureOutput(&out)()

	Log(context.Background(), Entry{
		Event:    ProfileMerge,
		TargetID: "p-master",
		Outcome:  Succeeded(),
		OrgID:    "org-1",
		Details:  map[string]any{"merged_profile_ids": []string{"p-1", "p-2"}, "reason": "email"},
	})

	var record map[string]any
	require.NoError(t, json.Unmarshal(out.Bytes(), &record))
	assert.Equal(t, "profile.merge", record["event"])
	assert.Equal(t, map[string]any{"type": "system", "id": SystemActorID}, record["actor"])
	assert.Equal(t, map[string]any{"id": "org-1"}, record["org"])
	assert.Equal(t, map[string]any{"result": "succeeded"}, record["outcome"])
	assert.NotContains(t, record, "client")
	assert.NotContains(t, record, "correlation_id")
}

func TestDisabledAuditWritesNothing(t *testing.T) {
	var out bytes.Buffer
	defer captureOutput(&out)()
	current.mu.Lock()
	current.enabled = false
	current.mu.Unlock()

	Log(context.Background(), Entry{Event: ProfileMerge, Outcome: Succeeded()})

	assert.Empty(t, out.String())
}

func TestEventNamesFollowTheNamingRule(t *testing.T) {
	assert.Equal(t, "profile_consent.update", ProfileConsentUpdate.Name())
	assert.Equal(t, "profile.sync", ProfileSync.Name())
}

func TestWrapRecordsFailureWhenHandlerPanics(t *testing.T) {
	var out bytes.Buffer
	defer captureOutput(&out)()

	handler := Wrap(ProfileDelete, func(http.ResponseWriter, *http.Request) { panic("boom") })
	request := httptest.NewRequest(http.MethodDelete, "/profiles/p-1", nil)

	assert.PanicsWithValue(t, "boom", func() { handler(httptest.NewRecorder(), request) },
		"Wrap continues the panic")
	var record map[string]any
	require.NoError(t, json.Unmarshal(out.Bytes(), &record))
	assert.Equal(t, "profile.delete", record["event"])
	outcome := record["outcome"].(map[string]any)
	assert.Equal(t, "failed", outcome["result"])
}

// publicPeer is a public TCP peer address for the test requests.
const publicPeer = "8.8.4.4:4711"

func TestClientIsRecordedOnlyForPublicPeer(t *testing.T) {
	for peer, recorded := range map[string]bool{
		"8.8.4.4:4711":           true,
		"10.0.0.7:4711":          false,
		"127.0.0.1:4711":         false,
		"100.64.1.2:4711":        false,
		"[::1]:4711":             false,
		"[fd00::1]:4711":         false,
		"[2606:4700::1111]:4711": true,
	} {
		t.Run(peer, func(t *testing.T) {
			var out bytes.Buffer
			defer captureOutput(&out)()
			mux := http.NewServeMux()
			mux.HandleFunc("DELETE /profiles/{profileId}", Wrap(ProfileDelete, authenticated(
				func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })))
			request := httptest.NewRequest(http.MethodDelete, "/profiles/p-1", nil)
			request.RemoteAddr = peer
			httpmw.RequestContext(mux).ServeHTTP(httptest.NewRecorder(), request)

			var record map[string]any
			require.NoError(t, json.Unmarshal(out.Bytes(), &record))
			if recorded {
				assert.Contains(t, record, "client")
			} else {
				assert.NotContains(t, record, "client", "a private peer is a proxy, not the client")
			}
		})
	}
}

func TestRecordNamesTheOrganizationByID(t *testing.T) {
	previous := OrgIDOf
	OrgIDOf = func(_ context.Context, handle string) (string, bool) {
		if handle == "carbon.super" {
			return "7d2c1b0a-4e5f-4a3b-9c8d-6e1f0a2b3c4d", true
		}
		return "", false
	}
	defer func() { OrgIDOf = previous }()

	ok := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }
	records := serve(t, "DELETE", "/profiles/{profileId}", "/profiles/p-1", ProfileDelete, authenticated(ok))
	require.Len(t, records, 1)
	assert.Equal(t, map[string]any{"id": "7d2c1b0a-4e5f-4a3b-9c8d-6e1f0a2b3c4d"}, records[0]["org"],
		"a known organization is named by its ID only")

	OrgIDOf = func(context.Context, string) (string, bool) { return "", false }
	records = serve(t, "DELETE", "/profiles/{profileId}", "/profiles/p-1", ProfileDelete, authenticated(ok))
	require.Len(t, records, 1)
	assert.Equal(t, map[string]any{"handle": "carbon.super"}, records[0]["org"],
		"an organization with no known ID keeps the handle")
}

func TestDisabledAuditSkipsTheOrganizationLookup(t *testing.T) {
	var out bytes.Buffer
	defer captureOutput(&out)()
	current.mu.Lock()
	current.enabled = false
	current.mu.Unlock()
	lookups := 0
	previous := OrgIDOf
	OrgIDOf = func(context.Context, string) (string, bool) {
		lookups++
		return "7d2c1b0a-4e5f-4a3b-9c8d-6e1f0a2b3c4d", true
	}
	defer func() { OrgIDOf = previous }()

	Log(context.Background(), Entry{Event: ProfileMerge, Outcome: Succeeded(), OrgHandle: "carbon.super"})
	ok := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }
	handler := Wrap(ProfileDelete, authenticated(ok))
	handler(httptest.NewRecorder(), httptest.NewRequest(http.MethodDelete, "/profiles/p-1", nil))

	assert.Zero(t, lookups)
	assert.Empty(t, out.String())
}
