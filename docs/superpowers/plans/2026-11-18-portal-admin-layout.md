# Portal and Admin Layout Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Standardize the subscription table and move client and announcement creation into modal workflows.

**Architecture:** Keep the existing API methods and page ownership. Add local modal-open and submitting state to the two admin pages, render their existing forms inside standard modal markup, and apply standard table classes to the fixed subscription table.

**Tech Stack:** React, TypeScript, Testing Library, Vitest, CSS

**Spec:** `docs/superpowers/specs/2026-11-18-portal-admin-layout-design.md`

## Global Constraints

- No API or database changes.
- Success closes and refreshes; failure preserves the modal and draft.
- Preserve bilingual labels and existing deletion behavior.

## Review Focus

- Failed create requests must not close either modal or clear its inputs.
- Repeated clicks while submitting must not create duplicate records.
- Close and cancel must not submit.
- Existing subscription copy and regeneration behavior must remain intact.
- Empty lists must continue to render without runtime errors.

---

### Task 1: Modal creation workflows

**Files:**
- Modify: `web/src/PortalPages.tsx`
- Test: `web/src/PortalPages.test.tsx`

**Interfaces:**
- Consumes: existing `api.createAnnouncement`, `api.createClientDownload`, and list APIs.
- Produces: header buttons and standard modal forms with success/failure semantics from the spec.

- [ ] Add failing tests that the forms are initially absent, open from the header button, submit the existing payload, close after success, and remain populated after failure.
- [ ] Run `npm test -- --run src/PortalPages.test.tsx` and confirm the new tests fail because the inline forms are present and no modal workflow exists.
- [ ] Implement modal open/submitting state and move both forms into standard modal markup.
- [ ] Run `npm test -- --run src/PortalPages.test.tsx` and confirm all tests pass.

### Task 2: Standard subscription table

**Files:**
- Modify: `web/src/PortalPages.tsx`
- Modify: `web/src/styles.css`
- Test: `web/src/PortalPages.test.tsx`
- Test: `web/src/ResponsiveLayout.test.ts`

**Interfaces:**
- Consumes: existing `CurrentSubscription` and copy/regeneration functions.
- Produces: standard `data-table-shell` and `data-table` markup for the two fixed formats.

- [ ] Add failing structure/style tests requiring standard table classes and compact action buttons.
- [ ] Run the targeted tests and confirm failure on the legacy grid.
- [ ] Replace the custom grid with semantic table markup and remove obsolete subscription grid CSS.
- [ ] Run both targeted test files and confirm they pass.

### Task 3: Verification and release

**Files:**
- Verify all modified files and production assets.

**Interfaces:**
- Consumes: Tasks 1 and 2.
- Produces: tested production build ready for the existing deployment process.

- [ ] Run `npm test -- --run` and `npm run build` in `web/`.
- [ ] Run `git diff --check`, review the final diff, and commit.
- [ ] Back up deployed assets, install `web/dist`, verify public assets and health endpoints.
