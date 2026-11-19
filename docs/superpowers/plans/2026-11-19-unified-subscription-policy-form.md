# Unified Subscription Policy Form Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Show only policy groups and routing rules in the Clash/Surge form editor while preserving the complete configuration in source mode.

**Architecture:** Keep the existing `SubscriptionConfig` state and all source/API behavior intact. Change only the form-mode JSX hierarchy so groups and rules share one panel and basic fields are not rendered.

**Tech Stack:** React, TypeScript, Vitest, Testing Library, CSS

**Spec:** `docs/superpowers/specs/2026-11-19-unified-subscription-policy-form-design.md`

## Global Constraints

- Configuration fields removed from form mode must remain in source mode and API payloads.
- Existing policy group and routing rule operations must remain functional.
- No backend or schema changes.

## Review Focus

- Clash form hides the basic controls without removing their values from a saved payload.
- Surge form follows the same policy-only layout.
- Source mode still displays complete server-rendered configuration.
- Viewer read-only behavior remains intact.
- Empty rules still render the established empty state inside the shared panel.

---

### Task 1: Unify the policy form

**Files:**
- Modify: `web/src/SubscriptionConfigPage.tsx`
- Modify: `web/src/styles.css`
- Test: `web/src/SubscriptionConfigPage.test.tsx`

**Interfaces:**
- Consumes: existing `SubscriptionConfig`, `patch`, source render/parse APIs
- Produces: form-mode DOM with one shared panel containing policy groups and routing rules

- [ ] **Step 1: Write failing UI tests**

Assert the basic controls are absent in form mode, groups and rules share one labelled outer region, source mode still shows the complete rendered source, and saved payloads retain hidden configuration fields.

- [ ] **Step 2: Run the focused test and verify RED**

Run: `npm --prefix web test -- --run src/SubscriptionConfigPage.test.tsx`

- [ ] **Step 3: Implement the unified form layout**

Remove only the basic form controls. Wrap the existing group and rule sections in one panel with internal section headings, preserving all handlers and state.

- [ ] **Step 4: Run focused tests and full verification**

Run the focused test, full frontend suite, and production build.

- [ ] **Step 5: Commit and publish the frontend**

Commit the tested change, merge it into `main`, deploy the built static assets with a backup, and verify the public asset hash and service health.
