# Edit User Inbounds Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Allow an operator to declaratively replace an existing user's inbound bindings and apply the resulting Xray configuration from the edit-user modal.

**Architecture:** Add one v2 command endpoint that diffs the requested inbound IDs against the user's current desired credentials on a node, creates secrets for additions, marks removals undesired, and uses the existing user/config-apply orchestration to publish once. Extend the existing account form with a checkbox list and wait for the returned apply operation before closing.

**Tech Stack:** Go, Gin, SQLite, React, TypeScript, Vitest

**Spec:** `docs/superpowers/specs/2026-11-17-edit-user-inbounds-design.md`

## Global Constraints

- The selected inbound list is the complete desired binding set for the user on the requested node.
- Proxy secrets are generated server-side and never returned or logged.
- One save produces at most one configuration apply operation.
- A failed apply is reported directly and is not rolled back.
- OWNER and ADMIN may mutate; USER remains read-only.

## Review Focus

- Duplicate inbound IDs must not create duplicate credentials.
- Inbound IDs from another node or missing IDs must reject the whole request before mutation.
- Repeating an unchanged request must be a no-op without publishing.
- Removing every inbound must produce a valid config and leave the account login intact.
- Concurrent user/inbound changes must fail through existing generation or coordination checks rather than overwrite newer state.

---

### Task 1: Declarative user inbound service

**Files:**
- Modify: `internal/user/service.go`
- Modify: `internal/user/repository.go`
- Test: `internal/user/service_test.go`

**Interfaces:**
- Produces: `Service.ReplaceInbounds(ctx context.Context, userID, nodeID string, inboundIDs []string, actorID string) (*Operation, error)`

- [ ] Write failing service tests for add, remove, unchanged, duplicate IDs, cross-node IDs, and empty selection.
- [ ] Run `go test ./internal/user -run ReplaceInbounds -count=1`; expect failures because the method is missing.
- [ ] Implement transactional diffing and reuse the existing operation/config publication path so one request schedules at most one apply.
- [ ] Run `go test ./internal/user -run ReplaceInbounds -count=1`; expect PASS.
- [ ] Commit backend service changes.

### Task 2: Protected v2 API

**Files:**
- Modify: `internal/api/users.go`
- Modify: `internal/api/router.go`
- Modify: `internal/api/users_credential_test.go`
- Modify: `openapi/phase1.yaml`

**Interfaces:**
- Consumes: `Service.ReplaceInbounds(...)`
- Produces: `PUT /api/v2/users/{id}/inbounds` with `{node_id,inbound_ids}` and `{operation}`.

- [ ] Write failing API tests for successful owner mutation, USER denial, unknown/cross-node inbound rejection, and strict JSON decoding.
- [ ] Run `go test ./internal/api -run ReplaceUserInbounds -count=1`; expect FAIL because the route is absent.
- [ ] Add handler, protected route, DTO, audit outcome, and OpenAPI route.
- [ ] Run `go test ./internal/api -run 'ReplaceUserInbounds|OpenAPI' -count=1`; expect PASS.
- [ ] Commit API changes.

### Task 3: Edit-user multi-select and apply wait

**Files:**
- Modify: `web/src/PhasePages.tsx`
- Modify: `web/src/api.ts`
- Modify: `web/src/types.ts`
- Modify: `web/src/UsersPage.test.tsx`
- Modify: `web/src/styles.css`

**Interfaces:**
- Consumes: `PUT /api/v2/users/{id}/inbounds` returning a config apply operation.
- Produces: edit modal checkbox list initialized from `ManagedUser.credentials` and save/apply loading state.

- [ ] Write failing UI tests proving current selections render, new/removed selections are submitted as the final list, copy-free secrets stay hidden, and the modal remains open until apply completion.
- [ ] Run `npm test -- --run src/UsersPage.test.tsx`; expect FAIL on the missing inbound controls.
- [ ] Add typed API call, pass node/inbounds into `UserAccountForm`, render checkboxes, submit bindings, and await the existing config-apply poller.
- [ ] Run `npm test -- --run src/UsersPage.test.tsx`; expect PASS.
- [ ] Commit frontend changes.

### Task 4: Integration, review, and release

**Files:**
- Modify only files required by review findings.

**Interfaces:**
- Consumes all prior task interfaces.
- Produces a tested deployable release.

- [ ] Run `go test ./... -count=1`, `go vet ./...`, `npm test -- --run`, and `npm run build`; expect all PASS.
- [ ] Request a fresh whole-change review focused on authorization, transactional safety, one-publication semantics, and stale UI state.
- [ ] Fix Critical/Important findings with regression tests and rerun full verification.
- [ ] Commit, back up the live database/binary/frontend, deploy, restart Control and Agent, and verify `/health/live`, `/health/ready`, and the published asset hashes.
