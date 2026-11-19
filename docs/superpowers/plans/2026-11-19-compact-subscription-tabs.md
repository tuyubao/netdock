# Compact Subscription Tabs Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Render subscription client selectors as compact, equal-width, left-aligned tabs.

**Architecture:** Change only the CSS layout contract for the existing selector markup. A wrapping flex container owns spacing; fixed-width buttons preserve equality without filling the row.

**Tech Stack:** React CSS, Vitest, Vite

**Spec:** `docs/superpowers/specs/2026-11-19-compact-subscription-tabs-design.md`

## Global Constraints

- Each selector is `150px` wide and `40px` high.
- Selectors remain left aligned and wrap on narrow screens.
- Existing behavior and the editor below remain unchanged.

## Review Focus

- Long labels must remain inside the fixed-width selector.
- Narrow viewports must wrap rather than overflow.
- The selected blue outline must remain visible.
- Selectors must not stretch into unused space.
- Existing card selection tests must remain green.

---

### Task 1: Compact selector layout

**Files:**
- Modify: `web/src/styles.css`
- Test: `web/src/ResponsiveLayout.test.ts`
- Test: `web/src/SubscriptionConfigPage.test.tsx`

**Interfaces:**
- Consumes: existing `.subscription-client-cards`, `.subscription-client-card`, and `.client-card-select` markup.
- Produces: fixed-width wrapping selector layout with unchanged interaction.

- [ ] **Step 1: Update the CSS layout**

Change the container to left-aligned wrapping flex and set cards to `150px` wide and selector height to `40px`.

- [ ] **Step 2: Run focused tests**

Run: `npm --prefix web test -- --run src/ResponsiveLayout.test.ts src/SubscriptionConfigPage.test.tsx`

Expected: all focused tests pass.

- [ ] **Step 3: Build production assets**

Run: `npm --prefix web run build`

Expected: TypeScript and Vite build pass.

- [ ] **Step 4: Commit and deploy frontend assets**

Commit the scoped CSS/spec/plan changes, back up `/var/www/netdock`, install `web/dist`, and verify public CSS returns HTTP 200.
