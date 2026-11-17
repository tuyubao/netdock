# Recoverable Subscription URL Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Persist subscription tokens encrypted for owner-only copying and show one current subscription with creation time.

**Architecture:** Add encrypted token columns and a separate encryption key derived from the master key, while retaining HMAC public resolution. Add an owner-current service/API view that lazily upgrades unrecoverable legacy active rows, then render masked Clash/Surge rows with clipboard actions.

**Tech Stack:** Go, SQLite, HKDF/AES-GCM keyring primitive, Gin, React, TypeScript, Vitest

**Spec:** `docs/superpowers/specs/2026-11-17-recoverable-subscription-url-design.md`

## Global Constraints

- Never return recoverable tokens from administrator list APIs.
- Owner lookup must be scoped by authenticated user ID.
- Rotation and legacy upgrade revoke old and create new in one transaction.
- Public token validation remains HMAC-only.

## Review Focus

- Cross-user token disclosure is impossible.
- Legacy upgrade is idempotent under concurrent reads.
- Decryption failure does not leak ciphertext or token details.
- Rotation response and subsequent GET return the same current URL.
- Clipboard buttons copy hidden URLs for both formats.

---

### Task 1: Encrypted token persistence and owner current view

**Files:**
- Create: `migrations/0023_subscription_token_ciphertext.sql`
- Modify: `internal/subscription/token.go`
- Modify: `internal/subscription/model.go`
- Modify: `internal/subscription/service.go`
- Test: `internal/subscription/subscription_test.go`

- [ ] Write failing tests for encrypted-at-rest creation, recoverable current lookup, rotation replacement, and legacy lazy upgrade.
- [ ] Run focused tests and verify RED.
- [ ] Add encryption columns, separate derived cipher, transactional rotation/upgrade, and owner current URL view.
- [ ] Run `go test ./internal/subscription -count=1` and verify GREEN.

### Task 2: Owner API and portal table

**Files:**
- Modify: `internal/api/portal.go`
- Modify: `internal/api/subscriptions_test.go`
- Modify: `web/src/types.ts`
- Modify: `web/src/api.ts`
- Modify: `web/src/PortalPages.tsx`
- Modify: `web/src/PortalPages.test.tsx`
- Modify: `web/src/styles.css`

- [ ] Write failing API and UI tests for owner-only current URLs, masked display, copy, creation time, and regenerate replacement.
- [ ] Run focused tests and verify RED.
- [ ] Implement the DTO and single-current-record UI.
- [ ] Run backend and frontend suites plus production build.
- [ ] Review, commit, back up database/static assets, deploy binary and frontend, restart Control/Agent, and verify current/public endpoints.
