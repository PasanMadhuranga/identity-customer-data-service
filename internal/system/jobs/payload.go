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

package jobs

import (
	"encoding/json"
	"fmt"

	"github.com/wso2/identity-customer-data-service/internal/organization/scope"
)

// Payload is the common shape of the payload of a job: what it does, to which organizations, and to what data.
type Payload struct {
	// Action names what the job does, as a verb and an object, unique across the job types, such as
	// "purge_attribute_values".
	Action string `json:"action"`
	// Scope is the organizations that the job changes, relative to the initiator of the job. Without one, the job
	// changes the initiator and every organization below it.
	Scope *scope.Scope `json:"scope,omitempty"`
	// Resource is the data that the job changes, as JSON its action defines. A job on all data of its scope has
	// none.
	Resource json.RawMessage `json:"resource,omitempty"`
}

// NewPayload writes the payload of a job. A nil resource is left out.
func NewPayload(action string, reach scope.Scope, resource any) (string, error) {
	p := Payload{Action: action, Scope: &reach}
	if resource != nil {
		encoded, err := json.Marshal(resource)
		if err != nil {
			return "", fmt.Errorf("write the resource of a %s job: %w", action, err)
		}
		p.Resource = encoded
	}
	encoded, err := json.Marshal(p)
	if err != nil {
		return "", fmt.Errorf("write the payload of a %s job: %w", action, err)
	}
	return string(encoded), nil
}

// PayloadOf reads the payload of a job.
func PayloadOf(job Job) (Payload, error) {
	var p Payload
	if job.Payload == "" {
		return p, nil
	}
	if err := json.Unmarshal([]byte(job.Payload), &p); err != nil {
		return p, fmt.Errorf("read the payload of job %s: %w", job.JobID, err)
	}
	return p, nil
}

// ScopeOrDefault returns the scope of the payload, or scope.Subtree when it has none.
func (p Payload) ScopeOrDefault() scope.Scope {
	if p.Scope == nil {
		return scope.Subtree
	}
	return *p.Scope
}

// ScopeRequests reads the scope of each job, relative to its initiator, for the organization
// service to resolve in the tree.
func ScopeRequests(batch []Job) ([]scope.Request, error) {
	requests := make([]scope.Request, 0, len(batch))
	for _, job := range batch {
		payload, err := PayloadOf(job)
		if err != nil {
			return nil, err
		}
		requests = append(requests, scope.Request{InitiatorOrgID: job.InitiatorOrgID, Scope: payload.ScopeOrDefault()})
	}
	return requests, nil
}

// ResourceAs reads the resource of the payload into v. A payload without one leaves v as it is.
func (p Payload) ResourceAs(v any) error {
	if len(p.Resource) == 0 {
		return nil
	}
	if err := json.Unmarshal(p.Resource, v); err != nil {
		return fmt.Errorf("read the resource of a %s job: %w", p.Action, err)
	}
	return nil
}
