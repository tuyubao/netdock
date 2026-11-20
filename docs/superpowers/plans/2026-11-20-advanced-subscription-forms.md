# Advanced Subscription Forms and Shared Rules Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Add structured Clash/Surge settings and a single shared Rules editor that feeds all compatible subscription formats.

**Architecture:** Extend the canonical subscription configuration with JSON-backed client and policy-group options, then update validation and render/source codecs. The React editor gets a Rules pseudo-card and client-specific form sections; rules are removed from client forms and source parsing cannot mutate them.

**Tech Stack:** Go, SQLite migrations, React, TypeScript, Vitest, Go tests

**Spec:** `docs/superpowers/specs/2026-11-20-advanced-subscription-forms-design.md`

## Global Constraints

- Never persist or accept proxy credentials in subscription configuration.
- Shared rules have exactly one structured editor.
- Existing installations receive compatible defaults through migration/read normalization.
- Links remain node-link output and cannot carry rules.
- Save and validation remain atomic and revision-aware.

## Review Focus

- Upgrade rows with empty/new JSON columns load safe defaults.
- Unknown JSON/API fields remain rejected.
- Client source edits cannot silently overwrite shared rules.
- Invalid DNS URLs, ports, bind addresses, timeouts, and group options return field-level errors.
- Every compatible renderer consumes the same ordered enabled rule set and final policy.

---

### Task 1: Persist client and group options

**Files:**
- Create: `migrations/0025_subscription_client_options.sql`
- Modify: `internal/subscription/config_model.go`
- Modify: `internal/subscription/config_store.go`
- Test: `internal/subscription/config_store_test.go`

- [ ] Write failing store/migration tests for default and round-trip nested options.
- [ ] Run focused Go tests and verify RED.
- [ ] Add JSON columns, option structs, defaulting, marshal/unmarshal, and atomic replacement.
- [ ] Run focused Go tests and verify GREEN.
- [ ] Commit.

### Task 2: Validate and render advanced settings

**Files:**
- Modify: `internal/subscription/config_validate.go`
- Modify: `internal/subscription/source_codec.go`
- Modify: `internal/subscription/format_clash.go`
- Modify: `internal/subscription/format_surge.go`
- Modify: `internal/subscription/format_singbox.go`
- Modify: `internal/subscription/format_netdock.go`
- Test: corresponding `internal/subscription/*_test.go`

- [ ] Add failing validation/render/source ownership tests.
- [ ] Run focused Go tests and verify RED.
- [ ] Implement safe official settings and shared-rule rendering; reject rule mutation through client source.
- [ ] Run focused and package Go tests and verify GREEN.
- [ ] Commit.

### Task 3: Extend API and OpenAPI contracts

**Files:**
- Modify: `internal/api/subscription_config.go`
- Modify: `internal/api/subscription_config_test.go`
- Modify: `openapi/phase1.yaml`

- [ ] Add failing API round-trip and unknown-field tests.
- [ ] Run focused API tests and verify RED.
- [ ] Carry nested settings through request/config conversion and document schemas.
- [ ] Run focused API tests and verify GREEN.
- [ ] Commit.

### Task 4: Build client forms and shared Rules tab

**Files:**
- Modify: `web/src/types.ts`
- Modify: `web/src/SubscriptionConfigPage.tsx`
- Modify: `web/src/styles.css`
- Test: `web/src/SubscriptionConfigPage.test.tsx`

- [ ] Add failing tests for the Rules pseudo-card, absence of rules in client forms, client-specific fields, and preserved save payloads.
- [ ] Run focused frontend tests and verify RED.
- [ ] Implement compact sectioned forms and the single Rules editor.
- [ ] Run focused frontend tests and verify GREEN.
- [ ] Commit.

### Task 5: Verify and publish

- [ ] Run all Go tests.
- [ ] Run all frontend tests and production build.
- [ ] Review the complete diff for credential exposure, migration compatibility, and format divergence.
- [ ] Merge to main, back up the deployed frontend/service, deploy, and verify public assets and service health.
