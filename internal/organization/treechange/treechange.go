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

// Package treechange reports that the unification rules that run in the sub organizations of an
// organization tree may have changed.
//
// The rules that run in a sub organization depend on the sharing policies of rules and schema
// attributes, the organization access, the schema of the primary organization, and the status of
// the sub organization. The services that change these call Changed after the change is stored, or
// SubOrgStatusChanged for the status. A change to a shared rule itself calls RuleChanged, because
// it can change the shape of the keys of the rule while the rule keeps running. The reconcile of
// the blocking index listens. This package imports nothing of the service, so every service can
// call it without an import cycle.
package treechange

import "sync"

// Change is a change in the tree of an organization.
type Change struct {
	// OrgID names the primary organization or any organization of its tree.
	OrgID string
	// RuleID names a unification rule of OrgID whose keys must be rebuilt where it runs. It is
	// read from OrgID when Property is empty.
	RuleID string
	// Property names the attribute of the rule. It is set when the rule can no longer be read,
	// as after its delete.
	Property string
	// SubOrgOnly says that only the sub organization OrgID changed, and not the rest of its tree.
	SubOrgOnly bool
}

var listener struct {
	mu sync.RWMutex
	fn func(Change)
}

// SetListener sets the function that Changed and RuleChanged call. A nil function removes the
// listener.
func SetListener(fn func(Change)) {
	listener.mu.Lock()
	defer listener.mu.Unlock()
	listener.fn = fn
}

// Changed reports a change in the tree of the organization. orgID can name the primary
// organization or any organization of its tree. Changed does not block on the work it starts.
func Changed(orgID string) {
	notify(Change{OrgID: orgID})
}

// RuleChanged reports a change to a shared unification rule of the organization that can change
// the shape of its keys: a change of its attribute type or method, its delete, or a change of its
// sharing policies. property can be empty when the rule can still be read.
func RuleChanged(orgID, ruleID, property string) {
	notify(Change{OrgID: orgID, RuleID: ruleID, Property: property})
}

// SubOrgStatusChanged reports that a sub organization became active or stopped being active. Only
// that sub organization is reconciled. Other changes of an organization, as its create or delete,
// change no index: a new organization has no profiles, and a deleted one is not read.
func SubOrgStatusChanged(orgID string) {
	notify(Change{OrgID: orgID, SubOrgOnly: true})
}

func notify(change Change) {
	if change.OrgID == "" {
		return
	}
	listener.mu.RLock()
	fn := listener.fn
	listener.mu.RUnlock()
	if fn != nil {
		fn(change)
	}
}
