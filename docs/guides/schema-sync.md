# Schema Sync — Keeping CDD Schema Aligned with IS

When claim definitions change in Identity Server, CDD must update its local profile schema to stay aligned. Schema sync is driven by IS events and processed asynchronously via the schema sync worker queue.

---

## Endpoint

```
POST /t/{org-handle}/cds/api/v1/profile-schema/sync
Authorization: Basic <admin credentials>
```

---

## Request payload

```json
{
  "event": "POST_ADD_EXTERNAL_CLAIM",
  "orgHandle": "carbon.super"
}
```

| Field | Description |
|---|---|
| `event` | The IS event type (see below) |
| `orgHandle` | The handle of the organisation whose schema should be re-synced. The organisation comes from this field, not from the path |

---

## Events

| Event constant | IS trigger |
|---|---|
| `POST_ADD_EXTERNAL_CLAIM` | A new SCIM claim was added in IS |
| `POST_UPDATE_EXTERNAL_CLAIM` | An existing SCIM claim was updated |
| `POST_DELETE_EXTERNAL_CLAIM` | A SCIM claim was deleted |
| `POST_UPDATE_LOCAL_CLAIM` | A local claim was updated |
| `POST_DELETE_LOCAL_CLAIM` | A local claim was deleted |

All events result in the same action: a full re-sync of the org's schema from IS.

---

## How schema sync works

1. IS fires a schema event to the CDD sync endpoint
2. CDD enqueues a `ProfileSchemaSync` job (containing `orgId` and `event`) onto the `SchemaSyncQueue`
3. The schema sync worker picks up the job and calls `SyncProfileSchema(orgId)`
4. `SyncProfileSchema` fetches the current claim dialects from IS via the Identity Client and reconciles them with the locally stored schema attributes for the org
5. New attributes are added, changed attributes are updated, removed attributes are deleted

### Claims that are not identity attributes

The identity provider adapter decides which claims become identity attributes. For WSO2 IS:

- The user ID and SCIM meta claims (`userid`, `created`, `modified`, `location`, `resourceType`, `metadata.version`) are always left out. A profile holds them in `user_id` and `meta`.
- The identity claims (`http://wso2.org/claims/identity/*`, such as `accountLocked` or `lastLoginTime`) hold the state of the account rather than data about the customer. They are left out unless `idp.include_identity_claims` is `true`.

A claim that is left out is deleted from the schema on the next sync, as a claim that IS no longer reports is (see below). The same claims are left out of the profiles in [IS sync](is-sync.md).

The sync is **best-effort** — if it fails, an error is logged but the HTTP response to IS is not affected. IS will retry on the next relevant claim change.

---

## Initial sync

When CDD is first enabled for an organisation (`cds_enabled` config flag), an initial schema sync is triggered automatically to bootstrap the local schema from the current IS claim state. The `initial_schema_sync_done` config flag is set once this completes successfully.

---

## Relationship to profile data

Schema attributes define the allowed shape of `identity_attributes`, `traits`, and `application_data` on profiles. Schema sync changes the schema definition; after sync the updated merge strategies and mutability rules apply to all subsequent profile writes and unification runs.

An identity attribute that IS no longer reports is deleted from the schema, and an attribute purge, a [background job](../concepts/background-jobs.md), removes its values from the profiles. If IS reports the attribute again before the purge is done, the purge is cancelled and the values stay. See [Deleting an attribute](../concepts/profile-schema.md#deleting-an-attribute).
