# Read-only Full Configuration Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Replace the two configuration panels with one always-read-only full JSON view and hide scrollbar chrome application-wide.

**Architecture:** Keep loading the existing effective document, render only its canonical `content`, and remove all editing/apply state from the page. Apply global cross-browser scrollbar-hiding CSS while retaining overflow behavior.

**Tech Stack:** React, TypeScript, CSS, Vitest, Testing Library

**Spec:** `docs/superpowers/specs/2026-11-17-readonly-full-config-design.md`

## Global Constraints

- The complete JSON remains scrollable and selectable.
- Inbound and user structured workflows remain unchanged.
- No new frontend dependency.

## Review Focus

- OWNER sees no edit/save/apply action.
- USER sees the same canonical JSON without an obsolete role warning.
- Loading state remains visible before the request completes.
- Refresh reloads the document.
- Hidden scrollbar styling does not set `overflow: hidden`.

---

### Task 1: Read-only complete configuration page

**Files:**
- Modify: `web/src/EffectiveConfigEditor.test.tsx`
- Modify: `web/src/App.tsx`
- Modify: `web/src/styles.css`

**Interfaces:**
- Consumes: `api.effectiveConfig(node): Promise<EffectiveConfig>`
- Produces: one read-only canonical JSON panel

- [ ] **Step 1: Write the failing test**

Assert that the canonical content is shown in one read-only preview, no editable textarea or save/apply button exists, and refresh calls the GET endpoint again.

- [ ] **Step 2: Run test to verify it fails**

Run: `npm test -- --run src/EffectiveConfigEditor.test.tsx`
Expected: FAIL because the editable textarea and save/apply action still exist.

- [ ] **Step 3: Implement the minimal UI and CSS change**

Remove editable/apply state and the second panel; render one `pre` from `document.content`. Add global Firefox/WebKit/MS scrollbar-hiding declarations without disabling overflow.

- [ ] **Step 4: Verify frontend**

Run: `npm test -- --run && npm run build`
Expected: all tests pass and Vite production build succeeds.

- [ ] **Step 5: Commit and publish**

Commit the spec, plan, test, component, and CSS; install `web/dist` to `/var/www/netdock`; verify public HTML and asset return HTTP 200.
