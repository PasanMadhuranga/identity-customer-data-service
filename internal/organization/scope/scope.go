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

// Package scope describes the organizations that a change reaches, relative to the organization that
// made it, in the child_orgs shape of the sharing APIs. It holds types only, so that the job runner,
// which stores scopes, and the organization service, which resolves them in a tree, can share them
// without depending on each other.
package scope

import (
	sharingModel "github.com/wso2/identity-customer-data-service/internal/sharing/model"
)

// Scope is the organizations that a change reaches, relative to the organization that made it, the
// initiator. ChildOrgs has the shape of the sharing APIs, but it can name an organization at any
// depth below the initiator.
type Scope struct {
	// Self includes the initiator.
	Self bool `json:"self,omitempty"`
	// ChildOrgs reaches the organizations below the initiator.
	ChildOrgs *sharingModel.ChildOrgs `json:"child_orgs,omitempty"`
}

// The scopes that most changes use.
var (
	// Self is the initiator only.
	Self = Scope{Self: true}
	// Below is every organization below the initiator.
	Below = Scope{ChildOrgs: &sharingModel.ChildOrgs{Mode: sharingModel.ChildOrgsModeAll}}
	// Subtree is the initiator and every organization below it.
	Subtree = Scope{Self: true, ChildOrgs: &sharingModel.ChildOrgs{Mode: sharingModel.ChildOrgsModeAll}}
)

// IsEmpty reports whether the scope reaches no organization.
func (s Scope) IsEmpty() bool {
	return !s.Self && s.ChildOrgs == nil
}

// Request is a scope to resolve, with the organization that it is relative to.
type Request struct {
	InitiatorOrgID string
	Scope          Scope
}
