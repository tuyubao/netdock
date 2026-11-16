# Overview Telemetry Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Build a truthful, fast multi-node overview backed by one aggregate API and Agent resource telemetry.

**Architecture:** Extend the backward-compatible Agent poll with an optional host snapshot, persist the latest snapshot in Control, and aggregate overview data server-side. Replace the browser's node fan-out with one overview request.

**Tech Stack:** Go, SQLite, Gin, React, TypeScript, Vitest.

**Spec:** `docs/superpowers/specs/2026-11-12-overview-telemetry-design.md`

## Global Constraints

- Existing Agents without host telemetry remain compatible.
- Management resources describe the Control host; node/user bandwidth describes proxy traffic.
- Missing telemetry is unavailable, never fabricated.
- No automatic table refresh.

## Review Focus

- Counter resets must never produce negative bandwidth.
- A stale or missing Agent snapshot must not make the overview endpoint fail.
- Users assigned to multiple nodes must be deduplicated while retaining node count and protocol types.
- Empty installations must return valid empty arrays and zero totals.
- Range parameters must be bounded and validated.

---

### Task 1: Heartbeat host telemetry

**Files:**
- Modify: `internal/agentproto/protocol.go`
- Modify: `internal/operations/host.go`
- Modify: `internal/agent/runner.go`
- Modify: `internal/control/nodes.go`
- Modify: `internal/control/server.go`
- Create: `migrations/0016_node_telemetry.sql`
- Test: related package tests

- [ ] Add failing tests for optional poll telemetry, network counter sampling, persistence, and counter reset.
- [ ] Run focused tests and verify the expected failures.
- [ ] Add the snapshot contract, Agent sampling, migration, and Control persistence.
- [ ] Run focused tests and the Go suite.

### Task 2: Aggregate overview API

**Files:**
- Create: `internal/api/overview.go`
- Modify: `internal/api/router.go`
- Test: `internal/api/overview_test.go`

- [ ] Add failing endpoint tests for global totals, node rows, user rows, empty data, and invalid ranges.
- [ ] Run focused tests and verify the expected failures.
- [ ] Implement `GET /api/v2/overview` using a consistent server-side aggregate.
- [ ] Run focused tests and the Go suite.

### Task 3: Overview page

**Files:**
- Modify: `web/src/types.ts`
- Modify: `web/src/api.ts`
- Modify: `web/src/PhasePages.tsx`
- Modify: `web/src/App.tsx`
- Modify: `web/src/styles.css`
- Test: `web/src/OverviewPage.test.tsx`

- [ ] Add a failing UI test proving one overview request renders global cards and both tables.
- [ ] Run the focused test and verify the expected failure.
- [ ] Replace fan-out loading and first-node scope with the aggregate response.
- [ ] Run focused and full frontend tests.

### Task 4: Verification and deployment

- [ ] Run `go test ./...`, frontend tests, frontend build, and `git diff --check`.
- [ ] Build and install the backend and Agent binaries using the repository deployment process.
- [ ] Restart services in dependency-safe order and confirm health/readiness.
- [ ] Publish frontend assets and verify the public overview endpoint and page.
