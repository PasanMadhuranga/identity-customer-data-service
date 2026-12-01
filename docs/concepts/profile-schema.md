# Profile Schema

The **profile schema** defines the shape of data that can be stored on a profile for a given organisation. It controls attribute names, types, mutability, and how values are resolved when two profiles are merged.

---

## Schema scopes

Profile attributes are organised into three scopes:

| Scope | Description |
|---|---|
| `identity_attributes` | Attributes sourced from the identity system (e.g. email, phone, name from IS claims) |
| `traits` | Behavioural or preference data managed by the application (e.g. language, segments) |
| `application_data` | Per-application attributes, namespaced by application identifier |

Attribute names must be prefixed with their scope, e.g. `identity_attributes.email`, `traits.preferred_language`, `application_data.score`.

---

## Attribute fields

| Field | Required | Description |
|---|---|---|
| `attribute_id` | auto | System-generated UUID |
| `attribute_name` | yes | Dot-notation path including scope prefix |
| `display_name` | no | Human-readable label |
| `value_type` | yes | One of the supported data types (see below) |
| `merge_strategy` | yes | How to resolve the value when two profiles are merged |
| `mutability` | yes | Read/write behaviour (see below) |
| `multi_valued` | no | If `true`, the attribute holds an array of the declared type |
| `canonical_values` | no | Enumerated allowed values (for string attributes) |
| `sub_attributes` | no | Child attributes when `value_type` is `complex` |
| `application_identifier` | no | Scopes the attribute to a specific application (for `application_data`) |

---

## Supported value types

| Type | Description |
|---|---|
| `string` | Plain text |
| `integer` | Whole number |
| `decimal` | Floating-point number |
| `boolean` | `true` / `false` |
| `date` | Calendar date |
| `date_time` | Date and time |
| `epoch` | Unix timestamp (milliseconds) |
| `complex` | Nested object — define child fields in `sub_attributes` |

---

## Mutability

Mutability controls whether an attribute value can be changed after it is set.

| Value | Meaning |
|---|---|
| `readWrite` | Can be freely read and updated |
| `readOnly` | System-managed — cannot be updated via the API (e.g. `meta.created_at`) |
| `writeOnly` | Can be written but not read back |
| `immutable` | Must be set at creation — cannot be changed (e.g. `profile_id`) |
| `writeOnce` | Can be empty initially; once set, cannot be updated (e.g. `user_id`) |

---

## Merge strategies

When two profiles are unified, the merge strategy for each attribute determines which value wins.

| Strategy | Behaviour |
|---|---|
| `overwrite` | The incoming profile's value replaces the existing one |
| `combine` | Both values are combined into an array (requires `multi_valued: true`) |

---

## Core schema

The following attributes are built into every profile regardless of the org schema and cannot be modified:

| Attribute | Type | Mutability |
|---|---|---|
| `profile_id` | `string` | `immutable` |
| `user_id` | `string` | `writeOnce` |
| `meta.created_at` | `date_time` | `readOnly` |
| `meta.updated_at` | `date_time` | `readOnly` |
| `meta.location` | `string` | `readOnly` |

---

## Deleting an attribute

Deleting an attribute removes it from the schema at once. Its values on the profiles are removed in the background by the attribute purge worker:

- The delete records a purge task in the same transaction (`attribute_purge_tasks`). A whole-scope or whole-schema delete records one task per scope, and per application for `application_data`.
- The purge covers every organization under the primary organization, because a shared or inherited attribute leaves values in sub organizations too. An organization that defines its own attribute of the same name keeps its values.
- It reads the profiles in batches in profile ID order, merged profiles included, and rewrites only the rows that hold a value, under the same lock a profile write takes. It keeps the profile's update time. It stores its position after each batch, so a restart resumes where it stopped.
- Every node runs the worker. A lease lets one node at a time work on a task, and another node takes over when the lease ends. While no purge is pending, a node only reads the small task table every 30 seconds.
- If a node stops or is killed during a purge, nothing is lost. The delete and its task were stored in one transaction, each profile is rewritten in a transaction of its own, and the position is stored after each batch. Once the lease of the stopped node ends (2 minutes), any node, the restarted one included, resumes from the stored position. Profiles purged again after the position hold no value and are skipped.
- Until the purge is done, reads leave the values out, and a profile filter on the attribute matches no profile. Each node keeps the pending purges in memory, so this needs no extra query on a read. Another node learns of a delete within 30 seconds.
- Until the purge is done, an attribute of the same name cannot be created, or another attribute renamed to it: the request fails with `409 CDS-13007`. The new attribute would otherwise take up the old values.

A database created before the `attribute_purge_tasks` table was added keeps working without it: deleting, creating and renaming attributes and the schema sync work as before, the values of a deleted attribute stay on the profiles, and the server logs a warning. Once the table is created from `dbscripts/`, the purge works within 30 seconds, without a restart.

An identity attribute that the identity server stops reporting is deleted and purged the same way. If the identity server reports it again before the purge is done, the purge is cancelled and the values stay, since the identity server owns them.

---

## Schema synchronisation with IS

When a claim is added, updated, or deleted in Identity Server, CDD receives a schema sync event and reconciles its local schema accordingly. This keeps `identity_attributes` in CDD aligned with IS claim dialects.

See [guides/schema-sync.md](../guides/schema-sync.md) for the full sync flow.
