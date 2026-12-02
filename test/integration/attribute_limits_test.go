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

package integration

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	profileModel "github.com/wso2/identity-customer-data-service/internal/profile/model"
	profileService "github.com/wso2/identity-customer-data-service/internal/profile/service"
	schemaModel "github.com/wso2/identity-customer-data-service/internal/profile_schema/model"
	schemaService "github.com/wso2/identity-customer-data-service/internal/profile_schema/service"
	"github.com/wso2/identity-customer-data-service/internal/system/constants"
	errors2 "github.com/wso2/identity-customer-data-service/internal/system/errors"
	"github.com/wso2/identity-customer-data-service/test/setup"
)

func requireBadRequest(t *testing.T, err error) {
	t.Helper()
	var clientErr *errors2.ClientError
	require.True(t, errors.As(err, &clientErr), "expected a client error, got %v", err)
	require.Equal(t, http.StatusBadRequest, clientErr.StatusCode)
}

func Test_AttributeNameLengthLimit(t *testing.T) {
	ctx := context.Background()
	org := setup.TestOrg(t, fmt.Sprintf("name-limit-%d", time.Now().UnixNano()))
	schemaSvc := schemaService.GetProfileSchemaService()
	trait := func(id, name string) schemaModel.ProfileSchemaAttribute {
		return schemaModel.ProfileSchemaAttribute{AttributeName: "traits." + name, AttributeID: id + "-" + org.ID,
			ValueType: constants.StringDataType, MergeStrategy: "overwrite", Mutability: constants.MutabilityReadWrite}
	}
	prefix := len("traits.")

	_, err := schemaSvc.AddProfileSchemaAttributesForScope(ctx, []schemaModel.ProfileSchemaAttribute{
		trait("ascii-max", strings.Repeat("a", constants.MaxAttributeNameLength-prefix)),
		trait("multibyte-max", strings.Repeat("é", constants.MaxAttributeNameLength-prefix)),
	}, constants.Traits, org.ID)
	require.NoError(t, err, "names of exactly the column size are stored")

	_, err = schemaSvc.AddProfileSchemaAttributesForScope(ctx, []schemaModel.ProfileSchemaAttribute{
		trait("too-long", strings.Repeat("b", constants.MaxAttributeNameLength-prefix+1)),
	}, constants.Traits, org.ID)
	requireBadRequest(t, err)

	_, err = schemaSvc.AddProfileSchemaAttributesForScope(ctx, []schemaModel.ProfileSchemaAttribute{
		trait("very-long", strings.Repeat("c", 1000)),
	}, constants.Traits, org.ID)
	requireBadRequest(t, err)
}

func Test_IntegerTraitRange(t *testing.T) {
	ctx := context.Background()
	org := setup.TestOrg(t, fmt.Sprintf("int-range-%d", time.Now().UnixNano()))
	_, err := schemaService.GetProfileSchemaService().AddProfileSchemaAttributesForScope(ctx,
		[]schemaModel.ProfileSchemaAttribute{{AttributeName: "traits.count", AttributeID: "count-" + org.ID,
			ValueType: constants.IntegerDataType, MergeStrategy: "overwrite",
			Mutability: constants.MutabilityReadWrite}}, constants.Traits, org.ID)
	require.NoError(t, err)
	profileSvc := profileService.GetProfilesService()

	for _, v := range []float64{42, -7, constants.MaxSafeInteger, -constants.MaxSafeInteger} {
		created, err := profileSvc.CreateProfile(ctx, profileModel.ProfileRequest{
			Traits: map[string]interface{}{"count": v}}, org.ID)
		require.NoError(t, err, "value %v", v)
		got, err := profileSvc.GetProfile(ctx, created.ProfileID, org.ID)
		require.NoError(t, err)
		require.EqualValues(t, v, got.Traits["count"], "value %v round-trips exactly", v)
	}

	for _, v := range []float64{constants.MaxSafeInteger * 2, 1e19, -1e19, 1e30, 1.5} {
		_, err := profileSvc.CreateProfile(ctx, profileModel.ProfileRequest{
			Traits: map[string]interface{}{"count": v}}, org.ID)
		requireBadRequest(t, err)
	}
}
