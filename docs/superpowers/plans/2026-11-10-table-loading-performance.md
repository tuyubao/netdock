# Table Loading Performance Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Make table navigation feel immediate without adding automatic table refresh.

**Architecture:** Add a session-scoped GET cache with explicit invalidation at the API boundary. Prefetch common node-scoped lists after boot and let the users page render its primary response before auxiliary metadata completes.

**Tech Stack:** React 18, TypeScript, Vitest, Testing Library

**Spec:** `docs/superpowers/specs/2026-11-10-table-loading-performance-design.md`

## Global Constraints

- No periodic refresh for business tables.
- No backend or protocol changes.
- Mutations must invalidate affected cached reads.
- Logout must clear session cache.

## Review Focus

- Rejected GET promises must not remain cached.
- Concurrent identical GETs must share one request.
- Mutations must not leave stale inbound/user/policy data.
- Auxiliary user-page failures must not hide successfully loaded users.
- Cached rows must remain visible during explicit reload.

---

### Task 1: Session read cache

**Files:**
- Modify: `web/src/api.ts`
- Test: `web/src/apiCache.test.ts`

**Interfaces:**
- Produces: `cachedRequest<T>(path)`, `invalidateReadCache(prefixes?)`, `api.prefetchNodeTables(node)`.

- [ ] Write tests for request coalescing, successful reuse, rejected-entry eviction and mutation invalidation.
- [ ] Run the focused tests and observe the expected failures.
- [ ] Implement the cache and wire common table reads and mutations.
- [ ] Run focused tests until green.

### Task 2: Progressive and retained table rendering

**Files:**
- Modify: `web/src/App.tsx`
- Modify: `web/src/PhasePages.tsx`
- Modify: `web/src/DataTable.tsx`
- Test: `web/src/App.test.tsx`
- Test: `web/src/DataTable.test.tsx`

**Interfaces:**
- Consumes: `api.prefetchNodeTables(node)` from Task 1.

- [ ] Write tests proving cached prefetch is triggered, users render before auxiliary responses, and existing rows remain visible while refreshing.
- [ ] Run focused tests and observe the expected failures.
- [ ] Add idle prefetch, split the users-page load, and make DataTable hide rows only for an empty initial load.
- [ ] Run focused and full frontend tests.
- [ ] Build, deploy the frontend, and verify public asset responses.
