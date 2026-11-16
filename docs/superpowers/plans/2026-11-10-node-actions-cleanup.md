# Node Actions Cleanup Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Simplify the node action menu and make the remaining recovery actions understandable and safe.

**Architecture:** Change only the `NodesPage` action definitions and behavior. Existing APIs remain unchanged.

**Tech Stack:** React, TypeScript, Vitest, Testing Library

**Spec:** `docs/superpowers/specs/2026-11-10-node-actions-cleanup-design.md`

## Global Constraints

- Do not remove backend APIs; this is a frontend menu cleanup.
- Preserve role-based action visibility.
- Confirm disruptive commands before dispatch.

## Review Focus

- Viewer accounts must not receive operational actions.
- Owners must retain edit, enrollment, and deletion.
- Cancelling a confirmation must not dispatch a command.
- The menu must not show obsolete selection or observation actions.
- The Chinese label must say “同步用户”.

---

### Task 1: Simplify node row actions

**Files:**
- Modify: `web/src/PhasePages.tsx`
- Test: `web/src/NodesPage.test.tsx`

**Interfaces:**
- Consumes: existing node runtime API methods.
- Produces: a smaller `TableAction<Node>[]` menu with confirmation guards.

- [ ] Add failing tests for visible labels and cancellation behavior.
- [ ] Run the focused tests and verify the expected failure.
- [ ] Remove “选择” and “Observe”, rename reconciliation to “同步用户”, and add confirmations.
- [ ] Run focused and full frontend tests.
- [ ] Build the production frontend and deploy it.
