# Dashboard Redesign Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Build a cluster-first dashboard with an all-nodes default, global node scope, multi-node traffic aggregation, and no persistent explanatory microcopy.

**Architecture:** Keep node scope in `App` and gate single-node pages before mounting. Extract pure traffic aggregation helpers used by Overview and Traffic. Reuse existing per-node APIs and SVG chart; no backend contract changes.

**Tech Stack:** React 18, TypeScript, Vitest, Testing Library, existing REST API and CSS.

**Spec:** `docs/superpowers/specs/2026-11-03-dashboard-redesign-design.md`

## Global Constraints

- Default scope is all nodes; scope remains in memory for the current session.
- Do not display Control host resources as Agent resources.
- No new dependency and no new backend aggregation endpoint.
- Remove persistent explanatory text but retain errors, safety warnings, empty/loading states, addresses, times, units and statuses.
- Preserve existing dirty worktree changes and deploy only after a green full suite.

## Review Focus

- A deleted selected node falls back to all nodes without issuing requests for the stale ID.
- Switching scope while requests are in flight cannot show stale data.
- One failed node produces partial totals marked incomplete, not a blank dashboard or false healthy state.
- All-node ranking merges duplicate users and traffic buckets correctly.
- Single-node-only pages never call legacy empty-node endpoints while scope is all.

---

### Task 1: Global node scope and page gates

**Files:**
- Modify: `web/src/App.tsx`
- Modify: `web/src/App.test.tsx`
- Modify: `web/src/styles.css`

**Interfaces:**
- Produces: `selectedNode === ''` means all nodes; `NodeScopeGate` selects a concrete node for single-node pages.
- Consumes: existing `nodes`, `setSelectedNode`, and node-scoped page props.

- [ ] Add failing component tests for all-nodes default, sorted scope picker, node switching, deleted selection fallback, and single-node page gate.
- [ ] Run `vitest run src/App.test.tsx`; expect new assertions to fail.
- [ ] Implement the global scope picker and gate Inbounds, Users, runtime Config and Health before component mount.
- [ ] Keep Nodes, Overview, Traffic and Events mounted with an empty scope meaning all nodes; leave global pages unaffected.
- [ ] Run `vitest run src/App.test.tsx`; expect PASS.

### Task 2: Cluster overview and traffic aggregation

**Files:**
- Create: `web/src/trafficAggregation.ts`
- Create: `web/src/trafficAggregation.test.ts`
- Modify: `web/src/PhasePages.tsx`
- Modify: `web/src/api.ts`
- Modify: `web/src/styles.css`
- Test: `web/src/App.test.tsx`

**Interfaces:**
- Produces: `aggregateTrafficSeries(reports, failedNodes)` and `aggregateTrafficRanking(reports)` pure helpers.
- Consumes: Task 1 empty-string all-node scope and current traffic/users/inbounds APIs.

- [ ] Add failing pure tests for bucket sums, duplicate-user sums, incomplete/failed-node state, and deterministic ordering.
- [ ] Add failing component tests that Overview defaults to cluster metrics and Traffic fans out in all-node scope, then switches to one node.
- [ ] Run focused Vitest files; expect FAIL.
- [ ] Implement pure aggregators and all-settled loaders with stale-request guards.
- [ ] Redesign Overview with four primary metrics, traffic trend, node status and ranking; omit unverifiable cluster host resources.
- [ ] Update Traffic for all-node aggregation, failed-node indication and single-node-only CSV export.
- [ ] Run focused tests; expect PASS.

### Task 3: Backend-wide explanatory microcopy cleanup

**Files:**
- Modify: `web/src/App.tsx`
- Modify: `web/src/PhasePages.tsx`
- Modify: `web/src/SubscriptionConfigPage.tsx`
- Modify: `web/src/DataTable.tsx`
- Modify: `web/src/styles.css`
- Test: `web/src/App.test.tsx`
- Test: `web/src/SubscriptionConfigPage.test.tsx`

**Interfaces:**
- Consumes: dashboard and scope UI from Tasks 1-2.
- Produces: headers and rows without explanatory subtitles or visible internal IDs/version strings.

- [ ] Add failing assertions that page subtitles, node IDs, Agent versions, user IDs and section explanatory paragraphs are absent while safety/error text remains.
- [ ] Run frontend tests; expect FAIL.
- [ ] Remove explanatory props/markup across all pages and remove redundant metric detail copy.
- [ ] Keep hidden IDs in search values and preserve actual operational/safety feedback.
- [ ] Run all Vitest tests, TypeScript checking, Vite build, Go tests/vet and `git diff --check`; expect all PASS.
- [ ] Request fresh whole-change code review, fix Critical/Important findings with RED→GREEN tests, rebuild and deploy with backup.
