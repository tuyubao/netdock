# Effective Full Configuration Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Replace revision/history configuration UX with one effective Xray configuration editor, keep managed inbounds/users protected and synchronized, and automatically apply every accepted change with visible progress.

**Architecture:** Store an encrypted operator-editable base document, compose it with protected NetDock management, inbound, and user sections, and route complete-page and structured mutations through one apply service. The apply service uses existing HandlerService operations for user-only changes and validated restart deployment for structural/unknown changes, without automatic rollback.

**Tech Stack:** Go 1.x, Gin, SQLite migrations, Xray gRPC/systemd adapters, React/TypeScript/Vite, Vitest/Testing Library.

**Spec:** `docs/superpowers/specs/2026-11-16-canonical-full-config-design.md`

## Global Constraints

- Complete-page edits apply only after explicit **保存并应用**.
- Managed management API, inbounds, and clients are grey/read-only in the effective JSON view.
- User and inbound structured mutations automatically apply and do not report success before terminal verification.
- User-only changes use the existing hot HandlerService path; structural and unknown changes restart Xray.
- Validation happens before runtime replacement; post-activation failures do not roll back.
- Configuration plaintext, proxy secrets, private keys, and fingerprints never enter logs/audits/errors.
- Node metadata remains outside Xray JSON.

## Review Focus

- Stale editors after a failed activation must conflict on desired and applied digests, covered in Task 2 API tests.
- Protected-region tampering must be rejected server-side even if UI guards are bypassed, covered in Task 1 composer tests.
- A browser refresh during a long remote apply must resume phase display, covered in Task 6 UI tests.
- Agent capability/version skew must only strengthen hot-to-restart planning, covered in Task 4 remote tests.
- Invalid raw JSON and Xray validation stderr must be useful but redacted, covered in Tasks 2 and 3 tests.

---

### Task 1: Effective configuration composer and storage

**Files:**
- Create: `migrations/0017_effective_config.sql`
- Create: `internal/config/effective.go`
- Create: `internal/config/effective_test.go`
- Modify: `internal/config/draft.go`
- Modify: `internal/core/xray/render.go`

**Interfaces:**
- Produces: `config.EffectiveService.Get(ctx, nodeID) (*EffectiveDocument, error)`
- Produces: `config.EffectiveService.Prepare(ctx, ApplyInput) (*PreparedDocument, error)`
- Produces: `EffectiveDocument{Content, EditableContent []byte; DesiredSHA256, AppliedSHA256 string; Protected []ProtectedRange}`
- Produces: `PreparedDocument{Effective []byte; Editable []byte; SHA256 string; Generation int64}`

- [ ] Write failing tests proving composition injects protected API, structured inbounds, and clients; round-trips editable routing/outbounds/DNS; rejects protected-region mutation; keeps node metadata out; and encrypts editable content at rest.
- [ ] Run `go test ./internal/config -run 'Effective|Protected' -count=1` and confirm failure.
- [ ] Add the migration for encrypted editable base content, desired/applied digests, and one active apply reference per node.
- [ ] Implement the composer/storage interfaces using strict JSON decoding and the existing renderer/secret keyring patterns.
- [ ] Run `go test ./internal/config ./internal/core/xray -count=1` and confirm pass.
- [ ] Commit `feat: add effective xray configuration composer`.

### Task 2: Apply operation contract and local execution

**Files:**
- Create: `internal/configapply/model.go`
- Create: `internal/configapply/service.go`
- Create: `internal/configapply/service_test.go`
- Create: `migrations/0018_config_apply_operations.sql`
- Modify: `internal/deployment/service.go`
- Modify: `internal/deployment/recovery.go`
- Modify: `internal/config/store.go`

**Interfaces:**
- Consumes: `config.EffectiveService.Prepare`
- Produces: `configapply.Service.Apply(ctx, Request) (*Operation, error)`
- Produces: `configapply.Service.Get(ctx, operationID string) (*Operation, error)`
- Produces: phases `VALIDATING/PLANNING/APPLYING_HOT/WRITING_CONFIG/RESTARTING/HEALTH_CHECKING/VERIFYING/SUCCEEDED/FAILED`
- `Request` includes node ID, editable content, desired-digest and applied-digest preconditions, actor ID, and source.

- [ ] Write failing tests for successful structural restart, validation rejection leaving runtime untouched, restart/health failure without rollback, phase persistence, single-active-operation conflict, stale dual-digest conflict, and sanitized errors.
- [ ] Run `go test ./internal/configapply -count=1` and confirm failure.
- [ ] Implement the operation repository/state machine and reuse deployment validation, atomic runtime-file replacement, restart, and health primitives while disabling rollback for this path.
- [ ] Make successful verification advance both desired/applied digests; make post-activation failure retain desired digest and old applied digest.
- [ ] Run `go test ./internal/configapply ./internal/deployment ./internal/config -count=1` and confirm pass.
- [ ] Commit `feat: add observable configuration apply workflow`.

### Task 3: HTTP API for effective configuration and progress

**Files:**
- Create: `internal/api/effective_config.go`
- Create: `internal/api/effective_config_test.go`
- Modify: `internal/api/router.go`
- Modify: `internal/api/errors.go`
- Modify: `internal/bootstrap/app.go`
- Modify: `openapi/phase1.yaml`

**Interfaces:**
- Produces: `GET /api/v2/nodes/:node_id/config/effective`
- Produces: `POST /api/v2/nodes/:node_id/config/apply`
- Produces: `GET /api/v2/nodes/:node_id/config/applies/:operation_id`

- [ ] Write failing API tests for effective content/protected ranges, owner/admin authorization, apply acceptance, polling, stale conflict, protected tampering, validation paths, cache prevention, and secret redaction.
- [ ] Run `go test ./internal/api -run 'EffectiveConfig|ConfigApply' -count=1` and confirm failure.
- [ ] Implement DTOs/routes and wire `EffectiveService`/`configapply.Service` in bootstrap.
- [ ] Update OpenAPI and route-contract tests; stop exposing revision, rollback, and deployment-history routes in the product API while retaining internal migration compatibility.
- [ ] Run `go test ./internal/api ./internal/bootstrap -count=1` and confirm pass.
- [ ] Commit `feat: expose effective configuration apply api`.

### Task 4: Remote Agent apply parity

**Files:**
- Modify: `internal/agentproto/protocol.go`
- Modify: `internal/control/remote.go`
- Modify: `internal/agent/executor.go`
- Modify: `internal/control/remote_test.go`
- Modify: `internal/agent/executor_test.go`

**Interfaces:**
- Consumes: Task 2 operation phases and prepared document.
- Produces: remote command payload containing candidate, digest, generation, and conservative proposed plan.
- Produces: Agent phase/result updates; Agent may promote hot to restart but never restart to hot.

- [ ] Write failing tests for phase propagation, local pinned validation, plan strengthening, capability skew, restart/health failure without rollback, and terminal digest convergence.
- [ ] Run `go test ./internal/control ./internal/agent -run 'ConfigApply|ApplyConfig' -count=1` and confirm failure.
- [ ] Extend command protocol and executor; converge phase/result records into the Control operation.
- [ ] Run `go test ./internal/control ./internal/agent ./internal/agentproto -count=1` and confirm pass.
- [ ] Commit `feat: apply effective configuration through agents`.

### Task 5: Route inbound and user mutations through composition/apply

**Files:**
- Modify: `internal/inbound/service.go`
- Modify: `internal/inbound/service_test.go`
- Modify: `internal/user/service.go`
- Modify: `internal/user/operation.go`
- Modify: `internal/user/service_test.go`
- Modify: `internal/api/inbounds.go`
- Modify: `internal/api/users.go`
- Modify: `internal/api/node_scope.go`

**Interfaces:**
- Consumes: Task 1 composer and Task 2 apply operation.
- Produces: inbound CRUD responses containing apply operation ID/state.
- User creation/editing preserves login account behavior and recomposes protected clients; user-only runtime work remains HandlerService-based.

- [ ] Write failing tests that every inbound CRUD mutation recomposes effective JSON and starts a structural apply; user create/rotate/suspend/resume/revoke recomposes clients and uses hot operations; failed apply is not reported as success; login remains usable when enabled.
- [ ] Run `go test ./internal/inbound ./internal/user ./internal/api -run 'Apply|Effective|Login' -count=1` and confirm failure.
- [ ] Inject composer/apply dependencies and make mutations return operation status while preserving lease, generation, idempotency, and credential encryption rules.
- [ ] Run `go test ./internal/inbound ./internal/user ./internal/api -count=1` and confirm pass.
- [ ] Commit `feat: auto apply inbound and user configuration changes`.

### Task 6: Replace revision UI with complete configuration editor

**Files:**
- Modify: `web/src/PhasePages.tsx`
- Modify: `web/src/api.ts`
- Modify: `web/src/types.ts`
- Modify: `web/src/App.tsx`
- Modify: `web/src/App.test.tsx`
- Create: `web/src/EffectiveConfigEditor.test.tsx`
- Modify: `web/src/index.css`
- Modify: `web/package.json` only if a range-capable editor dependency is required.

**Interfaces:**
- Consumes: Task 3 effective/apply endpoints and Task 5 mutation operation IDs.
- Produces: Complete Configuration page with protected grey ranges, **保存并应用**, phase/status panel, stale conflict handling, and unsaved-navigation warning.

- [ ] Write failing UI tests for removal of revision/history UI, protected ranges, explicit save/apply, unchanged/invalid disabled states, phase polling across rerender, refresh resume, error display, and inbound modal applying state.
- [ ] Run `npm test -- --run EffectiveConfigEditor App` from `web` and confirm failure.
- [ ] Implement the editor using the smallest range-capable component compatible with the current bundle; protected ranges must also be enforced by the server.
- [ ] Replace revision/history API calls and update prefetch/type definitions; show inbound/user operation phases until terminal.
- [ ] Run `npm test -- --run` and `npm run build` from `web` and confirm pass.
- [ ] Commit `feat: replace config history with effective editor`.

### Task 7: Migration, end-to-end verification, and cleanup

**Files:**
- Modify: `internal/database/migrate_test.go`
- Modify: `tests/integration/control_agent_e2e_test.go`
- Modify: `tests/e2e/cases/deployment_test.go`
- Modify: `PROJECT_CONTEXT.md`
- Modify: relevant operator documentation under `docs/`.

**Interfaces:**
- Consumes all previous tasks.
- Produces migration that seeds only from a proven running/stable-file match and blocks ambiguous nodes.

- [ ] Write migration tests for proven local seed, ambiguous local refusal, remote hash handshake, encrypted storage, and preservation of legacy forensic rows.
- [ ] Add E2E scenarios for local and Agent inbound auto-apply, complete-page apply, user hot update without restart, structural restart, visible failure without rollback, and repair apply.
- [ ] Run `go test ./... -count=1`, `go vet ./...`, frontend tests/build, and the targeted real-Xray integration suite.
- [ ] Update documentation to describe ownership, automatic apply, failure semantics, and the removal of user-facing version/history features.
- [ ] Commit `test: verify effective configuration workflow`.
