---
title: Integration Testing Guide
date: 2025-05-21
---

# 🧪 Testing Guide — Identity Customer Data Service

This guide explains how to run, manage, and report integration tests in the `identity-customer-data-service` project using Go, Testcontainers, and standard tooling.

---

##  Prerequisites

1. **Install Go** (v1.25.0 recommended)  
2. **Install Docker** (with CLI access)  

---

##  Test Directory Structure

```
/test
  └── integration
      ├── profile_schema_test.go
      ├── profile_test.go
      ├── unification_rules_test.go
      ├── setup/
      │    └── schema.sql
      └── utils/
           └── ...
```

---

##  Test Setup Overview

Tests use **Testcontainers-Go** to spin up a Postgres container and initialize the schema from `test/setup/schema.sql`.

- Containers are terminated explicitly at the end.
- `TESTCONTAINERS_RYUK_DISABLED=true` is used to avoid lifecycle issues.

---

## 🧪 Running Tests

### Run All Tests

```bash
make integration-test
```

Logs are stored in:

```
target/integration-test.log
```

### Run a Specific Test

```bash
make integration-test test=Test_ProfilesService
```

---

## ✅ Test Suite Summary

| Test Suite             | Sub-Test Name             | Description                            | Status  |
|------------------------|---------------------------|----------------------------------------|---------|
| `Test_Profiles`        | Create_profile_via_event  | Creates profile from event ingestion   | ✅ Pass |
|                        | Fetch_created_profile     | Retrieves created profile              | ✅ Pass |
|                        | Get_all_profiles          | Lists all profiles                     | ✅ Pass |
|                        | Filter_profiles           | Filters by enriched email              | ✅ Pass |
|                        | Delete_profile            | Deletes profile and hierarchy          | ✅ Pass |
| `Test_UnificationRule` | Pre-requisite: Add_schema_attribute | Sets up enrichment rule for validation | ✅ Pass |
|                        | Add_unification_rule      | Adds a unification rule                | ✅ Pass |
|                        | Get_all_unification_rules | Lists rules                            | ✅ Pass |
|                        | Update_unification_rule   | Updates a rule                         | ✅ Pass |
|                        | Delete_unification_rule   | Removes rule                           | ✅ Pass |
| `Test_Consent` | Add_consent_category | Add consent category                   | ✅ Pass |
|                        | Get_all_consent_categories      | List consent categories                | ✅ Pass |
|                        | Get_single_category | Fetch single consent category          | ✅ Pass |
|                        | Update_consent_category   | Updates a consent category             | ✅ Pass |
|                        | Delete_consent_category   | Removes consent category                           
---

## 🛠️ Tooling Reference

| Tool                | Purpose                                  |
|---------------------|-------------------------------------------|
| `gotestsum`         | Structured test runner with rich output   |
| `testcontainers-go` | Spin up ephemeral Postgres test DB        |
| `stretchr/testify`  | Assertions and suite support              |

---

## Organization (B2B) tests

The `organization_*_test.go` files test child organizations through the router of the server, with organization management on and the scopes of the shipped `deployment.yaml`.

- `test/setup/org_tree.go` holds `TreeIdentityProvider`, an identity provider adapter with a primary organization and its descendants. A test changes the tree with `Put` and `Remove` before it sends an organization event. `Block` makes a tree sync wait.
- `test/integration/b2b_fixture_test.go` holds `b2bFixture`. `setUpB2BFixture` builds this tree, enables CDS for `R` through the API, and syncs the tree. `setUpUnsyncedB2BFixture` stops before the sync.

  ```
  R
  ├── A
  │   └── A1
  ├── B
  └── C (DISABLED)
  ```

- No access policy exists at the start. Call `grantAccess` before a child organization uses CDS.
- `callPrimary` and `callChild` call `/t/{R}/...` and `/t/{R}/o/{org_id}/...`. `childToken` returns a token with the `org_id` claim.
- `grantOrgWriteScopes` maps `org:` write operations to a scope of the test. Use it to reach the service check behind the authorization.
- The fixture changes global state (the runtime configuration, the identity provider adapter, and the dispatcher resolvers) and puts it back when the test ends. Do not use `t.Parallel()` in these tests.

Run only these tests on the inbuilt database:

```bash
CDS_TEST_DB=sqlite go test ./test/integration -run 'Test_Organization_'
```

---

## 🧹 Cleanup

To clean all build/test artifacts:

```bash
make clean
```

---

## ⚠️ Notes

- Docker **must be running**.
- Tests modify DB state — run in isolation.
- Profile enrichment and unification happen **asynchronously** via queue workers — some tests include `sleep` or retry logic.

---
