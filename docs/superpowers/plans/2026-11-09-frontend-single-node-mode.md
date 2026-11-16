# Frontend Single-Node Mode Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Remove global multi-node switching from the frontend while retaining node management and presenting every node's inbounds in one node-labelled table.

**Architecture:** `App` derives one default node from the control node order and passes it to pages that require a node. `Inbounds` is the exception: it receives all nodes, fans out reads with partial-failure handling, attaches node identity to each row, and routes create/update/delete mutations to the row or form's selected node.

**Tech Stack:** React 18, TypeScript, Vitest, Testing Library, existing NetDock API client and DataTable.

**Spec:** `docs/superpowers/specs/2026-11-09-frontend-single-node-mode-design.md`

## Global Constraints

- Do not modify backend APIs, database structures, or Agent protocols.
- Preserve the Nodes management page and diagnostic node selection.
- Remove only the global node scope control; default-node pages do not expose switching.
- Inbound mutations must use the inbound row's node, never an unrelated default node.

## Review Focus

- Empty node list: node-bound pages show the actionable node-management empty state.
- Partial inbound failure: successful nodes remain visible and the UI reports the failed-node count.
- Duplicate inbound IDs across nodes: table row identity remains unique by node plus inbound ID.
- Node removal/reordering: the default node follows the latest first returned node without stale selection.
- Editing an inbound: its node is fixed; creating an inbound allows selecting any current node.

---

### Task 1: Default-node application shell

**Files:**
- Modify: `web/src/App.tsx`
- Test: `web/src/App.test.tsx`

**Interfaces:**
- Produces: `node: string` derived from `nodes[0]?.id ?? ''`; `Inbounds` receives `nodes: Node[]`.

- [ ] **Step 1: Write failing shell tests**

Assert that the global `节点范围` combobox is absent, Overview traffic requests only `node-1`, node management remains in navigation, and a node-bound page loads with `node-1` without a manual selection.

- [ ] **Step 2: Run the focused test and verify RED**

Run: `cd web && npm test -- --run src/App.test.tsx`
Expected: FAIL because the scope picker exists and Overview fans out to both nodes.

- [ ] **Step 3: Implement default-node behavior**

Remove `selectedNode` and the topbar scope picker. Derive the default from the first control node, keep NodesPage's own selection local to that page, pass the default node to Overview/Users/Traffic/Config/Health/Events, and pass all nodes to `Inbounds`.

- [ ] **Step 4: Run the focused test and verify GREEN**

Run: `cd web && npm test -- --run src/App.test.tsx`
Expected: all App tests pass.

### Task 2: All-node inbound table and node-aware mutations

**Files:**
- Modify: `web/src/App.tsx`
- Test: `web/src/App.test.tsx`

**Interfaces:**
- Consumes: `nodes: Node[]` from Task 1.
- Produces: inbound view rows keyed by `${node_id}:${id}` and `InboundForm({ nodes, node, value, ... })` where create node is selectable and edit node is fixed.

- [ ] **Step 1: Write failing inbound tests**

Mock distinct inbound rows for `node-1` and `node-2`; assert both calls occur, both rows render with `vultr-test-01` / `vultr-test-02`, search includes node name, create offers both nodes, and delete/update uses the row's `node_id`. Add a partial-failure test that preserves the successful row and reports one unavailable node.

- [ ] **Step 2: Run the focused test and verify RED**

Run: `cd web && npm test -- --run src/App.test.tsx`
Expected: FAIL because current Inbounds fetches and mutates only one node.

- [ ] **Step 3: Implement all-node inbound loading**

Use `Promise.allSettled(nodes.map(...))`, merge fulfilled inbound arrays, show a failed-node warning, add a non-hideable node-name column, include node names in search, and use composite row keys.

- [ ] **Step 4: Implement node-aware create/edit/delete**

Resolve edit/delete node from `item.node_id`; pass all nodes into the form; add a required node select for create only and keep the node fixed/read-only for edit.

- [ ] **Step 5: Run focused tests and verify GREEN**

Run: `cd web && npm test -- --run src/App.test.tsx`
Expected: all App tests pass.

### Task 3: Cleanup and full verification

**Files:**
- Modify: `web/src/styles.css`
- Test: all frontend tests

**Interfaces:**
- Consumes: final App and Inbounds behavior from Tasks 1-2.

- [ ] **Step 1: Remove obsolete global scope styles and references**

Delete `.scope-picker` CSS and confirm no user-facing “全部节点” scope remains outside intentional data copy.

- [ ] **Step 2: Run complete frontend verification**

Run: `cd web && npm test && npm run build`
Expected: all test files pass and Vite production build exits 0.

- [ ] **Step 3: Verify repository hygiene**

Run: `git diff --check`
Expected: exit 0 with no output.
