# Subscription Client Editor Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Build a client-card subscription editor with synchronized credential-safe form and source modes for Clash and Surge.

**Architecture:** Keep `subscription.Config` as the only persisted model. Add a subscription source codec that renders/parses protected Clash YAML and Surge text, expose it through authenticated validation endpoints, then replace the flat React page with client cards and a focused form/source editor.

**Tech Stack:** Go, Gin, SQLite, gopkg.in/yaml.v3, React 18, TypeScript, Vitest.

**Spec:** `docs/superpowers/specs/2026-11-19-subscription-client-editor-design.md`

## Global Constraints

- Runtime proxy nodes and credentials are always system managed and cannot be accepted from editable source.
- Shared settings have one canonical value across all client formats.
- Invalid source cannot mutate form state.
- Preserve revision conflict handling and existing public subscription output compatibility.

## Review Focus

- YAML or Surge source attempting to define managed proxy entries must be rejected without leaking data.
- Duplicate group names and references must not silently change stable group IDs.
- Syntax errors must identify a useful line and preserve the operator's draft.
- Switching cards or modes with unsynchronized source must not silently discard the draft.
- Read-only users must not gain source parsing, mutation, or secret preview capabilities.

---

### Task 1: Credential-safe source codec

**Files:**
- Create: `internal/subscription/source_codec.go`
- Create: `internal/subscription/source_codec_test.go`

**Interfaces:**
- Produces: `RenderEditableSource(cfg Config, format Format) ([]byte, error)` and `ParseEditableSource(current Config, format Format, source []byte) (Config, []SourceError)`.
- `SourceError` contains `Line`, `Path`, `Code`, and `Message`.

- [ ] Write failing tests for Clash and Surge round trips, managed proxy rejection, stable group IDs, duplicate names, and line-oriented syntax errors.
- [ ] Run `go test ./internal/subscription -run EditableSource -count=1` and confirm failures are caused by the missing codec.
- [ ] Implement the smallest codec satisfying the tests, using YAML v3 node positions for Clash and a section/line parser for Surge.
- [ ] Run `go test ./internal/subscription -run EditableSource -count=1` and confirm success.
- [ ] Commit as `feat: add protected subscription source codec`.

### Task 2: Source render and parse API

**Files:**
- Modify: `internal/api/subscription_config.go`
- Modify: `internal/api/router.go`
- Modify: `internal/api/subscription_config_test.go`
- Modify: `web/src/api.ts`
- Modify: `web/src/types.ts`

**Interfaces:**
- Consumes: Task 1 codec.
- Produces: `POST /api/v1/subscription-config/source/render?format=clash|surge` and `POST /api/v1/subscription-config/source/parse?format=clash|surge`.

- [ ] Write failing API tests for owner/admin access, viewer rejection, render, parse, protected-section rejection, malformed source, and unknown format.
- [ ] Run `go test ./internal/api -run SubscriptionConfigSource -count=1` and confirm the routes are missing.
- [ ] Implement handlers and typed frontend API methods without persisting during render/parse.
- [ ] Run `go test ./internal/api -run SubscriptionConfigSource -count=1` and confirm success.
- [ ] Commit as `feat: expose subscription source editing api`.

### Task 3: Client-card form/source editor

**Files:**
- Modify: `web/src/SubscriptionConfigPage.tsx`
- Modify: `web/src/SubscriptionConfigPage.test.tsx`
- Modify: `web/src/styles.css`

**Interfaces:**
- Consumes: Task 2 frontend API methods and types.
- Produces: card selection, per-client form, protected source editor, read-only preview cards, and whole-config save.

- [ ] Write failing component tests for card selection, Clash/Surge-specific fields, source rendering, valid source application, invalid draft preservation, protected error display, card ordering, and viewer read-only behavior.
- [ ] Run `npm test -- --run src/SubscriptionConfigPage.test.tsx` in `web` and confirm failures describe the old flat page.
- [ ] Implement the card header and selected-client editor; retain shared group/rule editors within Clash and Surge and label them shared.
- [ ] Implement Form/Source switching with explicit `Apply source to form`; warn before switching away from an unapplied dirty source.
- [ ] Add responsive styles: five cards wrap, selected card is distinct, editor uses available width, and mobile becomes one column.
- [ ] Run `npm test -- --run src/SubscriptionConfigPage.test.tsx` and confirm success.
- [ ] Commit as `feat: redesign subscription client editor`.

### Task 4: End-to-end verification and release readiness

**Files:**
- Modify only files required by failures found in verification.

**Interfaces:**
- Consumes: Tasks 1-3.
- Produces: a reviewed, buildable branch ready to merge and deploy.

- [ ] Run `go test ./...`.
- [ ] Run `npm test -- --run` and `npm run build` in `web`.
- [ ] Run `git diff --check` and inspect the complete diff for credentials, compatibility regressions, and inaccessible controls.
- [ ] Package a whole-branch review and address Critical/Important findings with a new red-green test cycle.
- [ ] Commit any verified review fixes as `fix: harden subscription client editor`.

