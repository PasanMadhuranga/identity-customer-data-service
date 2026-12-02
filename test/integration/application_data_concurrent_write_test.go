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
	"fmt"
	"sync"
	"testing"

	"github.com/google/uuid"

	profileModel "github.com/wso2/identity-customer-data-service/internal/profile/model"
	profileService "github.com/wso2/identity-customer-data-service/internal/profile/service"
	profileSchema "github.com/wso2/identity-customer-data-service/internal/profile_schema/model"
	schemaService "github.com/wso2/identity-customer-data-service/internal/profile_schema/service"
	"github.com/wso2/identity-customer-data-service/internal/system/constants"
	"github.com/wso2/identity-customer-data-service/test/setup"
)

const (
	concurrentAppDataRounds   = 3
	concurrentAppDataProfiles = 200
	concurrentAppDataWriters  = 16
)

// Test_ConcurrentAppDataWrites_OfDifferentProfiles_AllSucceed guards against SQL Server deadlocks between
// app data writes of different profiles.
func Test_ConcurrentAppDataWrites_OfDifferentProfiles_AllSucceed(t *testing.T) {
	restore := schemaService.OverrideValidateApplicationIdentifierForTest(
		func(context.Context, string, string) (error, bool) { return nil, true })
	defer restore()

	ctx := context.Background()
	org := newOrg("concurrent-app-data")
	ref := setup.TestOrg(t, org)

	for round := range concurrentAppDataRounds {
		apps := []string{"app-a-" + uuid.NewString(), "app-b-" + uuid.NewString()}
		addAppDataAttribute(t, ref.ID, "points", apps...)

		profiles := make([]profileModel.Profile, concurrentAppDataProfiles)
		for i := range profiles {
			profiles[i] = insertBareProfile(t, org, "", map[string]interface{}{})
		}

		errs := make(chan error, len(profiles))
		work := make(chan profileModel.Profile)
		var wg sync.WaitGroup
		for range concurrentAppDataWriters {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for profile := range work {
					_, err := profileService.GetProfilesService().PatchProfile(ctx, profile.ProfileID, ref.ID,
						profileModel.ProfilePatchRequest{ApplicationData: map[string]interface{}{
							apps[0]: map[string]interface{}{"points": "a-" + profile.ProfileID},
							apps[1]: map[string]interface{}{"points": "b-" + profile.ProfileID},
						}})
					if err != nil {
						errs <- fmt.Errorf("profile %s: %w", profile.ProfileID, err)
					}
				}
			}()
		}
		for _, profile := range profiles {
			work <- profile
		}
		close(work)
		wg.Wait()
		close(errs)

		failed := 0
		for err := range errs {
			if failed < 5 {
				t.Errorf("round %d: %v", round, err)
			}
			failed++
		}
		if failed > 0 {
			t.Fatalf("round %d: %d of %d concurrent writes failed", round, failed, len(profiles))
		}

		for _, profile := range profiles {
			stored := storedProfile(t, ref.ID, profile.ProfileID)
			for i, app := range apps {
				want := fmt.Sprintf("%c-%s", 'a'+i, profile.ProfileID)
				if got := appDataValue(stored, app, "points"); got != want {
					t.Fatalf("round %d: profile %s has %v for %s, want %s", round, profile.ProfileID, got, app, want)
				}
			}
		}
	}
}

func addAppDataAttribute(t *testing.T, orgID, name string, apps ...string) {
	t.Helper()
	attrs := make([]profileSchema.ProfileSchemaAttribute, 0, len(apps))
	for _, app := range apps {
		attrs = append(attrs, profileSchema.ProfileSchemaAttribute{
			OrgID:                 orgID,
			AttributeID:           uuid.NewString(),
			AttributeName:         "application_data." + name,
			ValueType:             constants.StringDataType,
			MergeStrategy:         "overwrite",
			Mutability:            constants.MutabilityReadWrite,
			ApplicationIdentifier: app,
		})
	}
	if _, err := schemaService.GetProfileSchemaService().AddProfileSchemaAttributesForScope(context.Background(),
		attrs, constants.ApplicationData, orgID); err != nil {
		t.Fatalf("add application data to the schema: %v", err)
	}
}

func appDataValue(profile *profileModel.Profile, app, name string) interface{} {
	for _, data := range profile.ApplicationData {
		if data.AppID == app {
			return data.AppSpecificData[name]
		}
	}
	return nil
}
