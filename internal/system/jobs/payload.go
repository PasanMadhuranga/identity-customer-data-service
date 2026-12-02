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

	sharingModel "github.com/wso2/identity-customer-data-service/internal/sharing/model"
)

// Payload is the common shape of the payload of a job: what it does, to which organizations, and to what data.
type Payload struct {
	// Action names what the job does, as a verb and an object, unique across the job types, such as
	// "purge_attribute_values".
	Action string `json:"action"`
	// Scope is the organizations that the job changes, relative to the initiator of the job. Without one, the job
	// changes the initiator and every organization below it.
	Scope *Scope `json:"scope,omitempty"`
	// Resource is the data that the job changes, as JSON its action defines. A job on all data of its scope has
	// none.
	Resource json.RawMessage `json:"resource,omitempty"`
}

// Scope is the organizations that a job changes, relative to its initiator. ChildOrgs has the shape of the
// sharing APIs, but it can name an organization at any depth below the initiator, as a job is recorded by code.
type Scope struct {
	// Self includes the initiator.
	Self bool `json:"self,omitempty"`
	// ChildOrgs reaches the organizations below the initiator.
	ChildOrgs *sharingModel.ChildOrgs `json:"child_orgs,omitempty"`
}

// The scopes that most jobs use.
var (
	// ScopeSelf is the initiator only.
	ScopeSelf = Scope{Self: true}
	// ScopeBelow is every organization below the initiator.
	ScopeBelow = Scope{ChildOrgs: &sharingModel.ChildOrgs{Mode: sharingModel.ChildOrgsModeAll}}
	// ScopeSubtree is the initiator and every organization below it. It is the scope of a job without one.
	ScopeSubtree = Scope{Self: true, ChildOrgs: &sharingModel.ChildOrgs{Mode: sharingModel.ChildOrgsModeAll}}
)

// NewPayload writes the payload of a job. A nil resource is left out.
func NewPayload(action string, scope Scope, resource any) (string, error) {
	p := Payload{Action: action, Scope: &scope}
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

// ScopeOrDefault returns the scope of the payload, or ScopeSubtree when it has none.
func (p Payload) ScopeOrDefault() Scope {
	if p.Scope == nil {
		return ScopeSubtree
	}
	return *p.Scope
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
