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

package purge

import (
	"strings"
	"sync"

	"github.com/wso2/identity-customer-data-service/internal/system/constants"
)

// The pending purges each node keeps in memory, so that a read hides the values of a deleted attribute until the
// purge removes them, without a query. The worker loads them from the database on every node, so a delete on one
// node reaches the reads of the others within one refresh. It holds nothing when no purge is pending, and a read
// then only looks up an empty map.

// pendingAttribute is one attribute whose values are being removed.
type pendingAttribute struct {
	scope                 string
	applicationIdentifier string
	path                  []string
}

var pending struct {
	mu    sync.RWMutex
	byOrg map[string][]pendingAttribute
}

// SetPending replaces the pending purges, hiding every attribute of a task in each organization orgsOf returns.
func SetPending(tasks []Task, orgsOf func(Task) []string) {
	byOrg := map[string][]Task{}
	for _, task := range tasks {
		for _, orgID := range orgsOf(task) {
			byOrg[orgID] = append(byOrg[orgID], task)
		}
	}
	SetPendingByOrg(byOrg)
}

// SetPendingByOrg replaces the pending purges, by organization. The purges of an organization hold only the
// attributes it hides: an organization that defines its own attribute of the same name keeps its values, so it
// must not hide them.
func SetPendingByOrg(tasksByOrg map[string][]Task) {
	byOrg := make(map[string][]pendingAttribute, len(tasksByOrg))
	for orgID, tasks := range tasksByOrg {
		for _, task := range tasks {
			byOrg[orgID] = append(byOrg[orgID], pendingAttributesOf(task)...)
		}
	}
	pending.mu.Lock()
	pending.byOrg = byOrg
	pending.mu.Unlock()
}

func pendingAttributesOf(task Task) []pendingAttribute {
	paths := pathsOf(task.Scope, task.AttributeNames)
	attributes := make([]pendingAttribute, 0, len(paths))
	for _, path := range paths {
		attributes = append(attributes, pendingAttribute{scope: task.Scope,
			applicationIdentifier: task.ApplicationIdentifier, path: path})
	}
	return attributes
}

func pendingOf(orgID string) []pendingAttribute {
	pending.mu.RLock()
	defer pending.mu.RUnlock()
	return pending.byOrg[orgID]
}

// HidePending removes from the values of a profile of the organization those of attributes being purged. The
// values are copied before anything is removed, so the maps of the caller are not changed.
func HidePending(orgID string, identityAttributes, traits map[string]interface{},
	applicationData map[string]map[string]interface{}) (map[string]interface{}, map[string]interface{},
	map[string]map[string]interface{}) {
	attributes := pendingOf(orgID)
	if len(attributes) == 0 {
		return identityAttributes, traits, applicationData
	}
	identityAttributes = withoutPending(identityAttributes, attributes, constants.IdentityAttributes, "")
	traits = withoutPending(traits, attributes, constants.Traits, "")
	if applicationData != nil {
		hidden := make(map[string]map[string]interface{}, len(applicationData))
		for appID, data := range applicationData {
			if kept := withoutPending(data, attributes, constants.ApplicationData, appID); len(kept) > 0 {
				hidden[appID] = kept
			}
		}
		applicationData = hidden
	}
	return identityAttributes, traits, applicationData
}

func withoutPending(values map[string]interface{}, attributes []pendingAttribute, scope,
	applicationIdentifier string) map[string]interface{} {
	var paths [][]string
	for _, attribute := range attributes {
		if attribute.scope == scope && attribute.applicationIdentifier == applicationIdentifier {
			paths = append(paths, attribute.path)
		}
	}
	if len(paths) == 0 || !holdsAny(values, paths) {
		return values
	}
	copied := deepCopy(values).(map[string]interface{})
	removePaths(copied, paths)
	return copied
}

func deepCopy(value interface{}) interface{} {
	switch v := value.(type) {
	case map[string]interface{}:
		copied := make(map[string]interface{}, len(v))
		for key, child := range v {
			copied[key] = deepCopy(child)
		}
		return copied
	case []interface{}:
		copied := make([]interface{}, len(v))
		for i, child := range v {
			copied[i] = deepCopy(child)
		}
		return copied
	}
	return value
}

// FilterOnPending reports whether a profile filter field of the organization, such as "traits.tier" or
// "application_data.<app>.theme", tests an attribute being purged. Such a filter must match no profile, or it
// would select profiles by the values that reads hide. A field on the data of any application, or of no named
// application ("application_data.theme"), tests the attribute of every application.
func FilterOnPending(orgID, field string) bool {
	if key, ok := strings.CutPrefix(field, constants.ApplicationData+"."); ok && !strings.Contains(key, ".") {
		field = constants.AnyApplicationFilterPrefix + key
	}
	anyApplication := strings.HasPrefix(field, constants.AnyApplicationFilterPrefix)
	for _, attribute := range pendingOf(orgID) {
		prefix := attribute.scope + "."
		if attribute.scope == constants.ApplicationData {
			prefix += attribute.applicationIdentifier + "."
			if anyApplication {
				prefix = constants.AnyApplicationFilterPrefix
			}
		}
		name := prefix + strings.Join(attribute.path, ".")
		if field == name || strings.HasPrefix(field, name+".") {
			return true
		}
	}
	return false
}
