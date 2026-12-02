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

package store

import (
	"context"
	"fmt"

	"github.com/wso2/identity-customer-data-service/internal/system/database/provider"
	"github.com/wso2/identity-customer-data-service/internal/system/database/rows"
	"github.com/wso2/identity-customer-data-service/internal/system/database/scripts"
	errors2 "github.com/wso2/identity-customer-data-service/internal/system/errors"
)

// GetBlockingKeyAttributes returns the names of the attributes that have blocking keys in the
// organization.
func GetBlockingKeyAttributes(ctx context.Context, orgID string) ([]string, error) {
	fail := func(description string, err error) error {
		return errors2.NewServerError(errors2.ErrorMessage{
			Code:        errors2.IRBlockingKeysFailed.Code,
			Message:     errors2.IRBlockingKeysFailed.Message,
			Description: description,
		}, err)
	}
	dbClient, err := provider.NewDBProvider().GetDBClient()
	if err != nil {
		return nil, fail("Failed to connect to the database to read the indexed attributes.", err)
	}
	defer func() { _ = dbClient.Close() }()

	results, err := dbClient.ExecuteQueryContext(ctx, scripts.IRGetBlockingKeyAttributes, orgID)
	if err != nil {
		return nil, fail(fmt.Sprintf("Failed to read the indexed attributes of org '%s'.", orgID), err)
	}
	names := make([]string, 0, len(results))
	for _, row := range results {
		names = append(names, rows.String(row, "attribute_name"))
	}
	return names, nil
}
