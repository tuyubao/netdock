# Hide Subscription Source IDs Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Remove internal IDs from Clash and Surge source editors while preserving stable IDs during round trips.

**Architecture:** Change only the credential-free source codec. Render clean client-native source, then reconcile parsed groups with the canonical configuration by name and position and reconcile read-only rules by position.

**Tech Stack:** Go, yaml.v3, existing subscription source codec tests

**Spec:** `docs/superpowers/specs/2026-11-23-hide-subscription-source-ids-design.md`

## Global Constraints

- No database migration.
- Legacy source containing IDs remains accepted.
- Shared rules cannot be changed through client source editors.

## Review Focus

- Group rename in place preserves its prior ID.
- Group reorder preserves IDs by name.
- New group receives a unique generated ID.
- Rule round trips preserve IDs without rendering metadata.
- Legacy sources with metadata remain parseable.

---

### Task 1: Clean source rendering and stable reconciliation

**Files:**
- Modify: `internal/subscription/source_codec.go`
- Test: `internal/subscription/source_codec_test.go`

**Interfaces:**
- Consumes: `RenderEditableSource`, `ParseEditableSource`, canonical `Config`
- Produces: source without visible IDs and parsed configurations with stable internal IDs

- [ ] Add failing Clash and Surge tests asserting rendered source has no ID metadata and round trips preserve IDs.
- [ ] Add failing group rename, reorder, new-row, and legacy-source compatibility coverage.
- [ ] Run `go test ./internal/subscription -run EditableSource -count=1` and confirm the expected metadata assertions fail.
- [ ] Remove rendered metadata and implement name-first, position-fallback group reconciliation plus positional rule reconciliation.
- [ ] Run focused tests, then `go test ./...`, `npm test`, and `npm run build`.
- [ ] Commit and deploy the verified backend.
