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

package setup

import (
	"context"
	"sync"
	"testing"

	orgModel "github.com/wso2/identity-customer-data-service/internal/organization/model"
	"github.com/wso2/identity-customer-data-service/internal/system/idp"
)

// TreeIdentityProvider is an identity provider adapter that knows one primary organization and the
// organizations below it, so a tree sync and the organization events of a test run against a real
// tree. Any other handle is a primary organization with the ID TestOrgID(handle) and no
// descendants, as with the adapter of InstallTestIdentityProvider.
//
// A test changes the tree with Put and Remove, as the identity server would, before it sends the
// matching organization event.
type TreeIdentityProvider struct {
	mu          sync.Mutex
	primary     idp.Organization
	descendants map[string]idp.Organization
	order       []string
	gate        chan struct{}
}

// NewTreeIdentityProvider returns an adapter that knows the primary organization with the handle,
// with the ID TestOrgID(primaryHandle), and the descendants. Each descendant names its parent.
func NewTreeIdentityProvider(primaryHandle string, descendants ...idp.Organization) *TreeIdentityProvider {
	p := &TreeIdentityProvider{
		primary: idp.Organization{ID: TestOrgID(primaryHandle), Handle: primaryHandle, Name: primaryHandle,
			Status: orgModel.StatusActive},
		descendants: map[string]idp.Organization{},
	}
	for _, org := range descendants {
		p.Put(org)
	}
	return p
}

// InstallTreeIdentityProvider makes p the adapter of the identity provider, and puts the previous
// adapter back when the test ends.
func InstallTreeIdentityProvider(t testing.TB, p *TreeIdentityProvider) {
	t.Helper()
	previous := idp.GetAdapter()
	idp.SetAdapter(p)
	t.Cleanup(func() { idp.SetAdapter(previous) })
}

// Primary returns the primary organization.
func (p *TreeIdentityProvider) Primary() idp.Organization {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.primary
}

// Put adds the organization below the primary organization, or replaces it.
func (p *TreeIdentityProvider) Put(org idp.Organization) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if org.Status == "" {
		org.Status = orgModel.StatusActive
	}
	if _, known := p.descendants[org.ID]; !known {
		p.order = append(p.order, org.ID)
	}
	p.descendants[org.ID] = org
}

// Remove deletes the organization from the tree.
func (p *TreeIdentityProvider) Remove(orgID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.descendants, orgID)
	for i, id := range p.order {
		if id == orgID {
			p.order = append(p.order[:i], p.order[i+1:]...)
			break
		}
	}
}

// Block makes ListDescendants wait until the returned function is called, so a test can act while a
// tree sync runs. The returned function can be called more than once.
func (p *TreeIdentityProvider) Block() (release func()) {
	gate := make(chan struct{})
	p.mu.Lock()
	p.gate = gate
	p.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			p.mu.Lock()
			if p.gate == gate {
				p.gate = nil
			}
			p.mu.Unlock()
			close(gate)
		})
	}
}

// GetPrimaryOrganization implements idp.Adapter.
func (p *TreeIdentityProvider) GetPrimaryOrganization(_ context.Context, primaryHandle string) (
	idp.Organization, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if primaryHandle == p.primary.Handle {
		return p.primary, nil
	}
	return idp.Organization{ID: TestOrgID(primaryHandle), Handle: primaryHandle, Name: primaryHandle,
		Status: orgModel.StatusActive}, nil
}

// ListDescendants implements idp.Adapter.
func (p *TreeIdentityProvider) ListDescendants(ctx context.Context, primaryHandle string) (
	[]idp.Organization, error) {
	p.mu.Lock()
	gate := p.gate
	p.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if primaryHandle != p.primary.Handle {
		return nil, nil
	}
	orgs := make([]idp.Organization, 0, len(p.order))
	for _, id := range p.order {
		orgs = append(orgs, p.descendants[id])
	}
	return orgs, nil
}

// GetOrganization implements idp.Adapter.
func (p *TreeIdentityProvider) GetOrganization(_ context.Context, primaryHandle, orgID string) (
	*idp.Organization, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if primaryHandle != p.primary.Handle {
		return nil, nil
	}
	org, found := p.descendants[orgID]
	if !found {
		return nil, nil
	}
	return &org, nil
}

// IdentityAttributeSourceHandle implements idp.Adapter: the primary organization holds the
// identity attributes of every organization of the tree.
func (p *TreeIdentityProvider) IdentityAttributeSourceHandle(_ string, primaryHandle string) string {
	return primaryHandle
}
