# Subscription Client Configuration Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Add an administrator-managed subscription configuration whose current rules render complete Clash/Mihomo and Surge subscriptions, plus a public per-user landing page with copyable client URLs.

**Architecture:** Persist one revisioned, normalized subscription configuration in SQLite. The subscription service loads one consistent configuration snapshot per request, combines it with the existing credential-bearing user profile, and passes both to pure Clash/Surge renderers. Authenticated configuration APIs and a new React page manage the structure; a server-rendered, no-store public landing page exposes only enabled client links.

**Tech Stack:** Go 1.22+, Gin, SQLite, `gopkg.in/yaml.v3`, React 18, TypeScript, Vite, Vitest.

**Spec:** `docs/superpowers/specs/2026-11-02-subscription-client-config-design.md`

## Global Constraints

- Preserve existing uncommitted work; never reset or replace unrelated hunks.
- Follow TDD: every production behavior starts with a test that is observed failing for the intended reason.
- The normalized model is instance-global; credentials and plaintext subscription tokens never enter it.
- Initial shared rule types are exactly `domain`, `domain_suffix`, `domain_keyword`, `ip_cidr`, `ip_cidr6`, and `geoip`.
- Target Mihomo/Clash Meta current configuration syntax and Surge 5 syntax; Surge initially emits verified Trojan entries, omits VLESS with a warning, and errors when no usable Surge proxy remains.
- Public output stays dynamic and no-store; refreshing the same URL after a revision update returns the new rules.
- Existing `links`, `netdock`, and `singbox` formats and old public format URLs remain compatible.
- UI follows the existing compact, light, desktop-first, bilingual design and existing table/modal primitives.
- Do not add third-party conversion services, remote rule downloads, arbitrary templates, scripts, or client-specific raw fragments.

## Review Focus

- A policy group graph with a self-cycle or indirect cycle must fail validation and leave the previous revision untouched; pin in Task 2 tests.
- Names and rule values containing newlines, commas, YAML metacharacters, or Surge separators must be rejected or safely escaped; pin in Task 3 golden tests.
- Concurrent administrators updating the same revision must receive 409 for the loser without partial child-row replacement; pin in Tasks 1 and 4 tests.
- A valid token whose user becomes inactive, expires, or is revoked must yield the same public 404 for both landing and format routes; pin in Task 5 API tests.
- Updating only the rules must change format content and `X-NetDock-Config-Revision` at the same token URL while returning no-store/no-cache; pin in Task 5 API tests.

---

### Task 1: Revisioned subscription configuration persistence

**Files:**
- Create: `migrations/0015_subscription_config.sql`
- Modify: `migrations/embed.go`
- Create: `internal/subscription/config_model.go`
- Create: `internal/subscription/config_store.go`
- Create: `internal/subscription/config_store_test.go`
- Modify: `internal/database/migrate_test.go`

**Interfaces:**
- Produces: `type Config`, `type ClientCard`, `type PolicyGroup`, `type GroupMember`, `type RoutingRule`.
- Produces: `NewConfigStore(db *sql.DB) (*ConfigStore, error)`, `(*ConfigStore).Get(ctx context.Context) (*Config, error)`, `(*ConfigStore).Replace(ctx context.Context, expectedRevision int64, next Config, adminID string) (*Config, error)`.
- `Replace` owns a single SQLite transaction and returns `core.ErrConflict` on stale revision.

- [ ] **Step 1: Write failing migration and store tests**

  Assert that migration 0015 installs the singleton default (`revision=1`, `AUTO`, enabled Clash/Surge/links cards), returns children in stable position order, replaces every child collection atomically, and rejects a stale `expectedRevision` without changing stored rows.

- [ ] **Step 2: Run the focused tests and verify RED**

  Run: `go test ./internal/database ./internal/subscription -run 'Test.*SubscriptionConfig|TestMigrations' -count=1`

  Expected: FAIL because migration 0015 and `ConfigStore` do not exist.

- [ ] **Step 3: Implement the migration, model, and transactional store**

  Use normalized tables from the spec, foreign keys with cascade, unique positions and names, bounded scalar checks, and one singleton row. Store client cards in their own ordered table rather than opaque JSON so ordering and supported IDs remain queryable.

- [ ] **Step 4: Run focused tests and verify GREEN**

  Run: `go test ./internal/database ./internal/subscription -run 'Test.*SubscriptionConfig|TestMigrations' -count=1`

  Expected: PASS.

- [ ] **Step 5: Commit only scoped files/hunks**

  Commit message: `feat: persist subscription client configuration`

---

### Task 2: Normalization and cross-client validation

**Files:**
- Create: `internal/subscription/config_validate.go`
- Create: `internal/subscription/config_validate_test.go`

**Interfaces:**
- Consumes: Task 1 `Config` types.
- Produces: `NormalizeAndValidateConfig(input Config) (Config, []FieldError)` and `type FieldError struct { Path string; Code string; Message string }`.
- Produces stable policy resolution helpers used by both renderers; built-ins are `DIRECT`, `REJECT`, and `ALL_PROXIES` only where the member grammar permits them.

- [ ] **Step 1: Write table-driven failing validation tests**

  Cover valid defaults; duplicate IDs/names; dangling rule/member/default references; direct and indirect group cycles; empty groups; invalid probe URL/interval; zero or duplicate positions; unsupported client/rule/group types; malformed domain/CIDR/GeoIP; wrong `no_resolve`; no enabled client; control characters and delimiter injection. Assert normalization lowercases domains, canonicalizes CIDRs, and compacts positions without changing logical order.

- [ ] **Step 2: Run the focused tests and verify RED**

  Run: `go test ./internal/subscription -run 'TestNormalize|TestValidate' -count=1`

  Expected: FAIL because normalization/validation is missing.

- [ ] **Step 3: Implement deterministic normalization and validation**

  Bound title/description/name/value/member counts and lengths. Detect graph cycles by stable group IDs. Return all bounded field errors in deterministic path order; never mutate the caller's slices.

- [ ] **Step 4: Run focused tests and verify GREEN**

  Run: `go test ./internal/subscription -run 'TestNormalize|TestValidate' -count=1`

  Expected: PASS.

- [ ] **Step 5: Commit only scoped files/hunks**

  Commit message: `feat: validate subscription routing model`

---

### Task 3: Complete Clash and Surge pure renderers

**Files:**
- Modify: `internal/subscription/model.go`
- Modify: `internal/subscription/format.go`
- Create: `internal/subscription/format_clash.go`
- Create: `internal/subscription/format_surge.go`
- Create: `internal/subscription/testdata/clash_complete.golden.yaml`
- Create: `internal/subscription/testdata/surge_complete.golden.conf`
- Modify: `internal/subscription/subscription_test.go`

**Interfaces:**
- Consumes: validated Task 1 `Config` and existing credential-bearing `Profile`.
- Produces: `FormatSurge Format = "surge"` and `RenderClient(profile *Profile, cfg *Config, format Format) ([]byte, []string, error)`.
- Existing `Render(profile, format)` remains compatible for links/netdock/singbox callers until Task 4 switches managed formats.

- [ ] **Step 1: Write failing golden and injection tests**

  Assert complete Mihomo YAML includes `mixed-port`, `mode: rule`, proxies, groups, ordered rules and `MATCH`; complete Surge text includes `[General]`, `[Proxy]`, `[Proxy Group]`, `[Rule]` and `FINAL`. Cover Trojan/VLESS capability decisions, empty user proxies, group references, every shared rule type, `no-resolve`, stable escaping, duplicate proxy names, unsupported protocol warnings, and newline/delimiter attacks.

- [ ] **Step 2: Run renderer tests and verify RED**

  Run: `go test ./internal/subscription -run 'TestRender.*(Clash|Surge)|TestParseFormat' -count=1`

  Expected: FAIL because Surge and complete managed renderers are missing.

- [ ] **Step 3: Implement and split the pure renderers**

  Keep database access out of format files. Resolve group IDs to display names once, expand `ALL_PROXIES` using the request profile, preserve configured order, and return warnings for accurately identified unsupported proxy capabilities rather than emitting invalid entries.

- [ ] **Step 4: Run renderer tests and verify GREEN**

  Run: `go test ./internal/subscription -run 'TestRender.*(Clash|Surge)|TestParseFormat' -count=1`

  Expected: PASS with golden files matching byte-for-byte.

- [ ] **Step 5: Commit only scoped files/hunks**

  Commit message: `feat: render complete Clash and Surge subscriptions`

---

### Task 4: Configuration service and authenticated management API

**Files:**
- Modify: `internal/subscription/service.go`
- Create: `internal/api/subscription_config.go`
- Create: `internal/api/subscription_config_test.go`
- Modify: `internal/api/router.go`
- Modify: `internal/api/api_test.go`
- Modify: `internal/bootstrap/app.go`
- Modify: `openapi/phase1.yaml`

**Interfaces:**
- Consumes: Tasks 1–3 store, validation, and renderers.
- Produces service methods `Config(ctx)`, `UpdateConfig(ctx, expectedRevision, Config, adminID)`, `ValidateConfig(Config)`, and `PreviewConfig(Config, Format)`.
- Produces authenticated routes `GET/PUT /api/v1/subscription-config`, `POST /api/v1/subscription-config/validate`, and `POST /api/v1/subscription-config/preview?format=clash|surge`.

- [ ] **Step 1: Write failing service/API tests**

  Assert VIEWER reads but cannot validate/preview/update; OWNER/ADMIN can; CSRF is required; unknown JSON fields are rejected; update emits only bounded redacted audit metadata; preview uses fixed fake proxies and contains no real database credential; stale revision is 409; invalid input returns field paths and does not modify stored rows; OpenAPI paths and enums match the router.

- [ ] **Step 2: Run focused tests and verify RED**

  Run: `go test ./internal/api ./internal/subscription -run 'TestSubscriptionConfig|TestOpenAPI' -count=1`

  Expected: FAIL because management composition and routes are missing.

- [ ] **Step 3: Implement service composition, handlers, routes, DTOs, audit, and OpenAPI**

  Decode strict JSON DTOs, map stable IDs rather than display names, and pass one normalized `Config` between API and domain. Preview must never call `SubscriptionMaterial` for a real user.

- [ ] **Step 4: Run focused tests and verify GREEN**

  Run: `go test ./internal/api ./internal/subscription -run 'TestSubscriptionConfig|TestOpenAPI' -count=1`

  Expected: PASS.

- [ ] **Step 5: Commit only scoped files/hunks**

  Commit message: `feat: expose subscription configuration API`

---

### Task 5: Dynamic public formats and subscription landing page

**Files:**
- Modify: `internal/subscription/service.go`
- Create: `internal/subscription/landing.go`
- Create: `internal/subscription/landing_test.go`
- Modify: `internal/api/subscriptions.go`
- Modify: `internal/api/subscriptions_test.go`
- Modify: `internal/api/router.go`
- Modify: `openapi/phase1.yaml`

**Interfaces:**
- Consumes: Tasks 1–4 current configuration snapshot and managed renderers.
- Produces: `(*Service).Landing(ctx, plaintext, publicBaseURL) (*LandingPage, error)` and public `GET /s/:token`.
- `Created.URL` and rotated URL point to `/s/:token`; direct format URL shape remains `/api/v1/subscriptions/public/:token?format=...`.

- [ ] **Step 1: Write failing public behavior tests**

  Assert landing returns enabled cards in configured order with correctly escaped absolute URLs; contains no third-party resources; has copy behavior plus manual fallback; sets CSP/no-store/no-cache/noindex/no-referrer headers; revoked/expired/inactive/unknown tokens share the same 404; landing and formats share rate limits; format responses include `X-NetDock-Config-Revision`; the same token URL renders changed rules after config revision update; links/netdock/singbox remain byte-compatible.

- [ ] **Step 2: Run focused tests and verify RED**

  Run: `go test ./internal/subscription ./internal/api -run 'Test.*(Landing|Public|LifecycleAndPublicFormats|Refresh)' -count=1`

  Expected: FAIL because `/s/:token`, Surge public rendering, revision headers, and landing URLs do not exist.

- [ ] **Step 3: Implement landing rendering and dynamic snapshot use**

  Generate minimal self-contained HTML with standard-library escaping and an inline script permitted only by a response-specific nonce (or no inline script if clipboard behavior is externalized safely). Resolve the token once per request, load one config snapshot, and never log or audit the token/HTML/generated config.

- [ ] **Step 4: Run focused tests and verify GREEN**

  Run: `go test ./internal/subscription ./internal/api -run 'Test.*(Landing|Public|LifecycleAndPublicFormats|Refresh)' -count=1`

  Expected: PASS.

- [ ] **Step 5: Commit only scoped files/hunks**

  Commit message: `feat: add client subscription landing page`

---

### Task 6: Subscription configuration Web Console

**Files:**
- Create: `web/src/SubscriptionConfigPage.tsx`
- Create: `web/src/SubscriptionConfigPage.test.tsx`
- Modify: `web/src/App.tsx`
- Modify: `web/src/api.ts`
- Modify: `web/src/types.ts`
- Modify: `web/src/i18n.ts`
- Modify: `web/src/styles.css`

**Interfaces:**
- Consumes: Task 4 JSON DTOs and current role from `App`.
- Produces: `SubscriptionConfigPage({ locale, role, fail })` with basic settings, ordered client cards, policy groups, routing rule table, validation, Clash/Surge preview, revision-aware save and conflict recovery.

- [ ] **Step 1: Write failing component tests**

  Assert initial load; compact sections matching existing page shell; bilingual labels; add/edit/delete/enable/reorder rules; group member references by ID; client enable/reorder with at least one remaining; validation errors attached to paths; Clash/Surge preview tabs; OWNER/ADMIN save; VIEWER read-only; stale revision notice and reload action; keyboard-accessible ordering controls and modal focus behavior.

- [ ] **Step 2: Run the component tests and verify RED**

  Run: `cd web && PATH=/root/.vscode-server/cli/servers/Stable-2c33b50b16c472efe58357d1d2a8a5414bc23fbf/server:$PATH ./node_modules/.bin/vitest run src/SubscriptionConfigPage.test.tsx`

  Expected: FAIL because the page and API methods do not exist.

- [ ] **Step 3: Implement typed API methods and the page**

  Reuse `Header`, `DataTable`, existing buttons, form controls, modal language, spacing, colors and responsive breakpoints. Prefer explicit up/down controls over adding a drag-and-drop dependency. Do not expose raw JSON/YAML editing.

- [ ] **Step 4: Integrate navigation and styles**

  Add a `subscription-config` page ID and bilingual navigation label. Keep node-independent placement near Users/Config and preserve existing OWNER-only Admin navigation behavior.

- [ ] **Step 5: Run frontend tests and production build**

  Run: `cd web && PATH=/root/.vscode-server/cli/servers/Stable-2c33b50b16c472efe58357d1d2a8a5414bc23fbf/server:$PATH ./node_modules/.bin/vitest run && PATH=/root/.vscode-server/cli/servers/Stable-2c33b50b16c472efe58357d1d2a8a5414bc23fbf/server:$PATH ./node_modules/.bin/tsc -b --pretty false && PATH=/root/.vscode-server/cli/servers/Stable-2c33b50b16c472efe58357d1d2a8a5414bc23fbf/server:$PATH ./node_modules/.bin/vite build`

  Expected: all tests PASS and Vite emits `web/dist`.

- [ ] **Step 6: Commit only scoped files/hunks**

  Commit message: `feat: add subscription configuration console`

---

### Task 7: Full verification, security review, and deployment

**Files:**
- Modify only if verification reveals a scoped defect.

**Interfaces:**
- Consumes the complete feature.
- Produces verified repository artifacts and an updated deployed service using existing `/etc/netdock/control.json`, `/usr/local/bin/netdock`, `/var/www/netdock`, and `netdock-control.service`.

- [ ] **Step 1: Run formatting and static checks**

  Run: `gofmt -w` on changed Go files, `go vet ./...`, `go mod verify`, and the frontend TypeScript build.

- [ ] **Step 2: Run the complete backend and frontend suites**

  Run: `go test ./... -count=1` and `cd web && vitest run`.

  Expected: all feature tests pass; any pre-existing date-sensitive certificate failure is reported by exact test name and is not hidden.

- [ ] **Step 3: Review the diff for secret leakage and unintended changes**

  Check `git diff --check`, migration sequence, OpenAPI/router parity, token handling, public headers, renderer escaping, and that no unrelated dirty-worktree changes are discarded or accidentally staged.

- [ ] **Step 4: Back up and deploy current artifacts**

  Build `bin/netdock` and `web/dist`, back up the installed binary and `/var/www/netdock`, gracefully restart only `netdock-control.service`, and leave Xray and other services untouched.

- [ ] **Step 5: Verify the deployed result with fresh evidence**

  Check systemd active state/new PID, binary hash equality, `GET /health/live`, authenticated configuration API, public landing page security headers, Clash YAML, Surge config, revision header change after a safe test update/restore, and the public HTTPS homepage. Restore the original test configuration after refresh verification.

- [ ] **Step 6: Commit final scoped documentation or fixes if authorized**

  Commit message: `docs: record subscription configuration verification`
