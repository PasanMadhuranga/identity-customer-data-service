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
	"context"
	stderrors "errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/wso2/identity-customer-data-service/internal/profile_schema/model"
	shareModel "github.com/wso2/identity-customer-data-service/internal/sharing/model"
	"github.com/wso2/identity-customer-data-service/internal/system/constants"
	errors2 "github.com/wso2/identity-customer-data-service/internal/system/errors"
)

func sharedAttribute(id, owner, name, appID string) model.ProfileSchemaAttribute {
	return model.ProfileSchemaAttribute{AttributeID: id, AttributeName: name, ApplicationIdentifier: appID,
		OwnerOrgID: owner}
}

func attributeIDs(attrs []model.ProfileSchemaAttribute) []string {
	ids := make([]string, 0, len(attrs))
	for _, attr := range attrs {
		ids = append(ids, attr.AttributeID)
	}
	return ids
}

// An owned attribute with the same name wins. Among shared attributes, the attribute of the
// nearest owner wins.
func TestSelectActiveSharedAttributesConflicts(t *testing.T) {
	attrs := []model.ProfileSchemaAttribute{
		sharedAttribute("primary-tier", "r", "traits.tier", ""),
		sharedAttribute("a-tier", "a", "traits.tier", ""),
		sharedAttribute("primary-plan", "r", "traits.plan", ""),
		sharedAttribute("primary-age", "r", "traits.age", ""),
	}
	shared := []shareModel.SharedResource{
		{ResourceID: "a-tier", OwnerOrgID: "a", OwnerDepth: 1},
		{ResourceID: "primary-tier", OwnerOrgID: "r", OwnerDepth: 2},
		{ResourceID: "primary-plan", OwnerOrgID: "r", OwnerDepth: 2},
		{ResourceID: "primary-age", OwnerOrgID: "r", OwnerDepth: 2},
		// A resource that does not exist, and a resource of another owner, are skipped.
		{ResourceID: "deleted", OwnerOrgID: "r", OwnerDepth: 2},
		{ResourceID: "primary-age", OwnerOrgID: "a", OwnerDepth: 1},
	}
	owned := []model.ProfileSchemaAttribute{{AttributeID: "a1-plan", AttributeName: "traits.plan"}}

	got := attributeIDs(selectActiveSharedAttributes(shared, attrs, owned))
	if expected := []string{"a-tier", "primary-age"}; !reflect.DeepEqual(got, expected) {
		t.Fatalf("expected %v, got %v", expected, got)
	}
}

// Two applications can use the same application data attribute name. A name conflicts only in one
// application.
func TestSelectActiveSharedAttributesScopesAppDataNamesToTheApp(t *testing.T) {
	attrs := []model.ProfileSchemaAttribute{sharedAttribute("shop-cart", "r", "application_data.cart", "shop")}
	shared := []shareModel.SharedResource{{ResourceID: "shop-cart", OwnerOrgID: "r", OwnerDepth: 1}}

	otherApp := []model.ProfileSchemaAttribute{{AttributeID: "other-cart", AttributeName: "application_data.cart",
		ApplicationIdentifier: "other"}}
	if got := attributeIDs(selectActiveSharedAttributes(shared, attrs, otherApp)); len(got) != 1 {
		t.Errorf("expected the attribute to be active next to the attribute of another app, got %v", got)
	}
	sameApp := []model.ProfileSchemaAttribute{{AttributeID: "local-cart", AttributeName: "application_data.cart",
		ApplicationIdentifier: "shop"}}
	if got := attributeIDs(selectActiveSharedAttributes(shared, attrs, sameApp)); len(got) != 0 {
		t.Errorf("expected a conflict with the attribute of the same app, got %v", got)
	}
}

func complexAttribute(id, owner, name string, subs ...model.ProfileSchemaAttribute) model.ProfileSchemaAttribute {
	attr := sharedAttribute(id, owner, name, "")
	attr.ValueType = constants.ComplexDataType
	for _, sub := range subs {
		attr.SubAttributes = append(attr.SubAttributes,
			model.SubAttribute{AttributeID: sub.AttributeID, AttributeName: sub.AttributeName})
	}
	return attr
}

// A shared complex attribute comes with its sub-attributes at all levels, parent first.
func TestSelectActiveSharedAttributesAddsSubAttributesOfComplexAttribute(t *testing.T) {
	city := sharedAttribute("city", "r", "traits.address.city", "")
	lat := sharedAttribute("lat", "r", "traits.address.geo.lat", "")
	geo := complexAttribute("geo", "r", "traits.address.geo", lat)
	address := complexAttribute("address", "r", "traits.address", city, geo)
	// A sub-attribute of another owner is not in the group.
	address.SubAttributes = append(address.SubAttributes,
		model.SubAttribute{AttributeID: "foreign", AttributeName: "traits.address.zip"})
	foreign := sharedAttribute("foreign", "a", "traits.address.zip", "")

	attrs := []model.ProfileSchemaAttribute{address, city, geo, lat, foreign}
	shared := []shareModel.SharedResource{{ResourceID: "address", OwnerOrgID: "r", OwnerDepth: 1}}

	got := attributeIDs(selectActiveSharedAttributes(shared, attrs, nil))
	if expected := []string{"address", "city", "geo", "lat"}; !reflect.DeepEqual(got, expected) {
		t.Fatalf("expected %v, got %v", expected, got)
	}
}

// The parent and its sub-attributes are active or not active together. A conflict on a
// sub-attribute name makes the whole complex attribute not active.
func TestSelectActiveSharedAttributesComplexAttributeConflicts(t *testing.T) {
	city := sharedAttribute("r-city", "r", "traits.address.city", "")
	address := complexAttribute("r-address", "r", "traits.address", city)
	plan := sharedAttribute("r-plan", "r", "traits.plan", "")
	attrs := []model.ProfileSchemaAttribute{address, city, plan}
	shared := []shareModel.SharedResource{
		{ResourceID: "r-address", OwnerOrgID: "r", OwnerDepth: 1},
		{ResourceID: "r-plan", OwnerOrgID: "r", OwnerDepth: 1},
	}

	owned := []model.ProfileSchemaAttribute{{AttributeID: "local-city", AttributeName: "traits.address.city"}}
	got := attributeIDs(selectActiveSharedAttributes(shared, attrs, owned))
	if expected := []string{"r-plan"}; !reflect.DeepEqual(got, expected) {
		t.Fatalf("expected %v, got %v", expected, got)
	}

	// The complex attribute of a nearer owner wins as one unit.
	aCity := sharedAttribute("a-city", "a", "traits.address.city", "")
	aAddress := complexAttribute("a-address", "a", "traits.address", aCity)
	attrs = []model.ProfileSchemaAttribute{address, city, plan, aAddress, aCity}
	shared = append([]shareModel.SharedResource{{ResourceID: "a-address", OwnerOrgID: "a", OwnerDepth: 1}},
		shareModel.SharedResource{ResourceID: "r-address", OwnerOrgID: "r", OwnerDepth: 2})
	got = attributeIDs(selectActiveSharedAttributes(shared, attrs, nil))
	if expected := []string{"a-address", "a-city"}; !reflect.DeepEqual(got, expected) {
		t.Fatalf("expected %v, got %v", expected, got)
	}
}

// A complex attribute can be shared. A sub-attribute cannot be shared alone.
func TestIsShareableAttributeComplexAndSubAttribute(t *testing.T) {
	ctx := context.Background()
	address := complexAttribute("address", "r", "traits.address",
		sharedAttribute("city", "r", "traits.address.city", ""))
	if err := isShareableAttribute(ctx, "r", address); err != nil {
		t.Errorf("expected the complex attribute to be shareable, got %v", err)
	}
	city := sharedAttribute("city", "r", "traits.address.city", "")
	if err := isShareableAttribute(ctx, "r", city); err == nil {
		t.Error("expected an error for a sub-attribute")
	}
}

func TestValidateSchemaAttributeRejectsNameLongerThan255Characters(t *testing.T) {
	svc := &ProfileSchemaService{}
	attr := model.ProfileSchemaAttribute{
		AttributeName: constants.Traits + "." + strings.Repeat("a", 255),
		ValueType:     constants.StringDataType,
	}

	err, valid := svc.validateSchemaAttribute(context.Background(), "org", attr)
	if valid || err == nil {
		t.Fatalf("expected an over-long attribute name to be rejected, got valid=%v err=%v", valid, err)
	}
	var clientErr *errors2.ClientError
	if !stderrors.As(err, &clientErr) || clientErr.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected a 400 client error, got %v", err)
	}
}

func TestAttributeNameLengthCountsCharactersNotBytes(t *testing.T) {
	if got := attributeNameLength(strings.Repeat("é", 255)); got != 255 {
		t.Fatalf("expected 255 two-byte characters to count as 255, got %d", got)
	}
	if got := attributeNameLength(strings.Repeat("😀", 2)); got != 4 {
		t.Fatalf("expected 2 emoji to count as 4 UTF-16 units, got %d", got)
	}
}
