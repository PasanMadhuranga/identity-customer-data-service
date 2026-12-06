# IS Sync — Identity Server Event Integration

CDD receives lifecycle events from Identity Server (IS) via a webhook-style HTTP endpoint. These events keep CDD profiles and schema in sync with identity data as users are created, updated, authenticated, and deleted.

---

## Endpoint

```
POST /t/{org-handle}/cds/api/v1/profiles/sync
Authorization: Basic <admin credentials>
```

All events use the same endpoint. The `event` field in the request body determines how CDD handles the payload.

---

## Events

### `POST_ADD_USER`

Fired when a new user is registered in IS.

**With cookie (anonymous → registered):**
1. Resolves the anonymous profile from the cookie
2. Attaches the `userId` and merges incoming claims into `identity_attributes`
3. Saves the updated profile — the unification worker promotes it to permanent

**Without cookie:**
1. Checks if a profile already exists for the `userId`
2. If not, creates a new permanent profile with the claims as `identity_attributes`

---

### `AUTHENTICATION_SUCCESS`

Fired on every successful login.

| Scenario | Action |
|---|---|
| Cookie present + anonymous profile + existing permanent profile (different) | Attaches `userId` to the anonymous profile, drops the identity attributes the permanent profile has a value for, and enqueues for unification. Worker merges anonymous into permanent via `system:user_id_match`. |
| Cookie present + anonymous profile + no permanent profile | Fetches the attributes of the user from IS, and makes the anonymous profile the permanent profile of the user with them (see below) |
| Cookie present + already the user's profile | No-op |
| No cookie | No-op (logged) |

---

### `POST_SET_USER_CLAIM_VALUE_WITH_ID` / `POST_SET_USER_CLAIM_VALUES_WITH_ID`

Fired when one or more claims are updated for a user in IS.

1. Looks up the permanent profile by `userId`
2. Translates IS claim URIs to CDD attribute key paths
3. Merges the new values into `identity_attributes`
4. Saves the updated profile

When the user has no permanent profile, the event carries only the changed claims. CDD fetches the
attributes of the user from IS (see below), sets the changed claims over them, and creates the
permanent profile of the user with them. If IS cannot return the user, CDD creates nothing and
answers 404.

In every event, CDD leaves out the claims that are not identity attributes: the user ID and meta
claims, and the identity claims unless `idp.include_identity_claims` is `true` (see
[Schema Sync](schema-sync.md#claims-that-are-not-identity-attributes)). An update that changes only
such claims, such as `lastLoginTime` on a sign-in, leaves the profile as it is, and creates none.

---

### Users without a permanent profile

A user who existed before CDD was enabled never had a `POST_ADD_USER` event, so CDD has no
permanent profile for them and none of their attributes. A sign-in with a cookie and a claim update
are the events that reach CDD for such a user, and neither carries all the attributes. An application
can also link an anonymous profile to such a user with `POST /profiles/link`. To create a complete
permanent profile, CDD reads the user from IS:

1. Gets a token of the organization with the scopes `internal_claim_meta_view` and
   `internal_user_mgt_view`. The CDD client in IS must be authorized for both. Without
   `internal_user_mgt_view`, IS returns 403, and CDD creates no permanent profile.
2. Reads the user: `GET /t/{org}/scim2/Users/{userId}`.
3. Maps the SCIM attributes to IS claims with the SCIM claim mappings of the organization, which it
   caches for five minutes. Group and role memberships are not mapped. The claims that are not
   identity attributes are left out as in the events: the user ID and meta claims, and the identity
   claims (`http://wso2.org/claims/identity/*`) unless `idp.include_identity_claims` is `true`. SCIM
   has no way to leave the identity claims out of the user, as they share the
   `urn:scim:wso2:schema` extension with user attributes such as `country`.

If IS cannot return the user, or the user belongs to a sub organization (CDD cannot read users there
yet), CDD logs a warning and creates no permanent profile, so it never holds a profile with part of
the attributes of a user. The next sign-in or claim update tries again. A link gets `CDS-11019` (404)
when IS has no such user, and a 500 (`CDS-15117` in the log) when CDD cannot read the user. Each fetch adds IS
calls before IS gets the reply of CDD, or the application gets the reply of the link.

---

### Value types of claims

IS sends every claim value as text, both in the events and in the attributes CDD maps from a SCIM
user. Before CDD sets the claims on a profile, it puts each value in the value type of its identity
attribute:

| Value type | Text from IS | Stored as |
|---|---|---|
| `integer` | `"42"` | the number `42`, within ±(2^53 − 1) |
| `decimal` | `"3.14"`, `"1000.0"`, `"1.0E7"` | the number |
| `boolean` | `"true"`, `"false"` (in any case) | the boolean |
| `integer`, `decimal`, `boolean` | `""` | nothing: IS sends an empty value when the claim is cleared, and CDD removes the attribute |
| any other type | text | the text as it is |

A value that does not parse, such as `"yes"` for a boolean, is kept as text, and the profile write
refuses it with `CDS-11011` (400) "type mismatch", as for any request. Multi-valued attributes are
not converted.

---

### `SESSION_TERMINATE`

Fired when a user logs out, or when a session of the user is terminated.

1. Looks up the permanent profile by `userId`
2. Resolves the cookie record by `profileCookie`
3. Verifies the cookie belongs to the profile (or one of its merged children)
4. Deactivates the cookie (`is_active = false`)

The cookie cleanup worker removes deactivated cookie records in batches after 24 hours.

---

### `SESSION_EXPIRE`

Fired when a browser comes back to IS with a session that has timed out (idle timeout or
remember-me timeout). IS does not send it at the moment the session times out: it detects the
expired session on the next authentication request from that browser, before the user signs in
again. The `profileCookie` is the `cds_profile` cookie that the browser sends with that request.

CDD handles it the same way as `SESSION_TERMINATE`: it deactivates the cookie when the cookie
belongs to the profile of `userId`. If the user then signs in, `AUTHENTICATION_SUCCESS` does not
link the deactivated cookie, and the browser gets a new anonymous profile. That profile is
linked to the user at the user's next sign-in from that browser.

---

### `POST_DELETE_USER_WITH_ID`

Fired when a user is deleted from IS.

1. Looks up the profile by `userId`
2. Soft-deletes the profile (`delete_profile = true`, `list_profile = false`)

---

## Schema sync events

Schema changes in IS (claim additions, updates, deletions) are delivered to a separate endpoint and handled by the schema sync worker. See [schema-sync.md](schema-sync.md).
