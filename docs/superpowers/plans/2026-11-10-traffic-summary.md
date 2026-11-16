# Traffic Summary Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Replace the traffic chart with useful bandwidth and usage metrics while retaining the user ranking table.

**Architecture:** Keep range reports and live bandwidth polling separate so table data does not auto-refresh. Reuse the traffic series endpoint with a 60-second bucket for the live metric.

**Tech Stack:** React, TypeScript, Vitest, Testing Library

**Spec:** `docs/superpowers/specs/2026-11-10-traffic-summary-design.md`

## Global Constraints

- Do not auto-refresh the ranking table.
- Poll only the one-minute bandwidth series every 10 seconds.
- Do not display a chart.

## Review Focus

- Empty live samples show zero bandwidth.
- Range totals sum both directions across every point.
- Node metadata-only rerenders do not reload either query.
- Manual refresh reloads both metrics and ranking.
- Poll cleanup prevents requests after unmount.

---

### Task 1: Traffic summary and live bandwidth

**Files:**
- Modify: `web/src/api.ts`
- Modify: `web/src/PhasePages.tsx`
- Modify: `web/src/styles.css`
- Test: `web/src/TrafficPage.test.tsx`

**Interfaces:**
- Consumes: `api.trafficSeries(node, since, until, bucketMs?)`.
- Produces: summary metrics and the unchanged ranking table.

- [ ] Add failing tests for the two-section layout and separate 60-second query.
- [ ] Run focused tests and verify expected failure.
- [ ] Add the optional bucket argument and implement summary/polling.
- [ ] Run focused and full tests, then build and deploy.
