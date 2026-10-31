# NetDock Phase 1 Backend Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Build the reviewed NetDock V1 single-host backend that manages Xray-core 26.10.21 users, persistent traffic accounting, and recoverable configuration deployment without a Web UI.

**Architecture:** A Go/Gin monolith stores desired state in SQLite, serializes all node mutations with a fenced lease, checkpoints deterministic Xray recovery configuration before HandlerService mutations, and proves observed state before reporting `IN_SYNC`. StatsService counters are accumulated into an epoch-aware append-only ledger; full configuration releases use atomic files, controlled systemd restart, health checks, and rollback.

**Tech Stack:** Go, Gin, SQLite (WAL/FULL), official `github.com/xtls/xray-core` v26.10.21 protobuf packages, gRPC-Go, systemd 255, nftables 1.0.9, Ubuntu 24.04.

**Spec:** `docs/phase1/ARCHITECTURE_DESIGN.md`

**Execution prerequisite:** `/root/netdock` is not currently a Git repository. Before Task 1, the user must identify the intended repository/worktree or explicitly authorize repository initialization. All commit steps below remain mandatory once that prerequisite is resolved; do not initialize Git as part of plan generation.

**Development environment:** All Phase 1 tasks execute on the user's development VM (Ubuntu 24.04, x86_64; verified 2026-10-28: Go 1.22.10 with `GOTOOLCHAIN=auto`, git 2.43.0, gcc, systemd 255, module proxy reachable). Integration and e2e tests must use isolated processes, loopback/ephemeral ports, and temporary directories on the VM. The deployment VPS is out of scope until Phase 1 core work passes local tests and a separate deployment plan with its own checklist is approved; do not connect to it.

## Global Constraints

- Xray-core is strictly pinned to `v26.10.21`; changing it requires compatibility and Phase 0.5 regression tests.
- Use only official HandlerService and StatsService protobuf APIs; do not modify Xray-core source.
- SQLite is the desired-state source of truth; gRPC state and recovery config are observed/derived state.
- No credential may become `IN_SYNC` unless desired generation, recovery revision, and a fresh successful Xray observation agree.
- All node mutations use one persisted lease and monotonic fencing token; traffic reads may run concurrently.
- Recovery checkpoint precedes HandlerService ADD, REMOVE, and REPLACE operations.
- Routine traffic collection never resets Xray counters.
- Xray gRPC listens only on fixed loopback `127.0.0.1:10085` and is protected by the reviewed nftables service-UID allow-list.
- The NetDock unit registers `NFTSet=user:inet:netdock_acl:api_clients`; installation fails closed if that table/set/rule is absent.
- NetDock and Xray run as separate non-root users; NetDock may restart only `xray.service`.
- No Web UI, client, multi-node Agent, SingBoxAdapter, subscription service, or Xray fork in Phase 1.
- Every external call has a context deadline, normalized error class, secret redaction, and an auditable result.

## Review Focus

- A stale worker resumes after lease takeover: its file rename, runtime mutation finalization, and status CAS must all fail on the old fencing token (Task 5).
- Xray API returns an error or incomplete user list: reconciliation must not compute destructive differences or report `IN_SYNC` (Task 7).
- A newly added user transfers data before the first periodic poll: the known-zero cursor must account for the whole first counter (Task 8).
- Collector is paused and Xray crashes: the gap begins at persisted `last_sampled_at_ms`, and the epoch must be incomplete without a fabricated five-second bound (Task 8).
- Dynamic AddUser races a full release: the single lease gives a deterministic order and final DB/recovery/runtime generations agree (Task 12).

---

## File Map

| Path | Responsibility |
|---|---|
| `cmd/netdock/main.go` | Process composition and lifecycle only |
| `internal/bootstrap/` | Immutable settings, dependency wiring, startup/readiness |
| `internal/database/` and `migrations/` | SQLite connection, transactions, schema migrations |
| `internal/core/` | Kernel-neutral types and interfaces |
| `internal/core/xray/` | Xray gRPC translation, deterministic renderer, version gate |
| `internal/coordination/` | Node mutation lease and fencing |
| `internal/user/` | Desired users, operations, state machine, reconciliation |
| `internal/config/` | Revisions, recovery checkpoint, atomic file store |
| `internal/traffic/` | Epoch detection, cursor, gaps, immutable ledger |
| `internal/deployment/` | Full release state machine, health verification, rollback |
| `internal/process/` | Fixed systemd operations and process identity |
| `internal/api/` and `internal/auth/` | Gin REST boundary and administrator sessions |
| `internal/audit/` and `internal/secret/` | Audit persistence, redaction, credential encryption |
| `deploy/` | systemd, polkit, nftables, installation checks |
| `tests/integration/` | Real SQLite/fake gRPC fault and concurrency tests |
| `tests/e2e/` | Isolated real-Xray acceptance tests |

### Task 1: Go Process Skeleton and Reproducible Toolchain

**Files:**
- Create: `go.mod`, `go.sum`, `cmd/netdock/main.go`
- Create: `internal/bootstrap/config.go`, `internal/bootstrap/app.go`, `internal/bootstrap/lifecycle.go`
- Create: `internal/bootstrap/config_test.go`, `internal/bootstrap/lifecycle_test.go`
- Create: `Makefile`, `.golangci.yml`

**Interfaces:**
- Produces: `bootstrap.LoadConfig() (Config, error)`, `bootstrap.NewApp(Config) (*App, error)`, `(*App).Run(context.Context) error`.
- Consumes: no project interfaces.

- [x] **Step 1: Write failing configuration and shutdown tests**

Cover missing secrets, non-loopback gRPC endpoint rejection, immutable `127.0.0.1:10085`, explicit data paths, and SIGTERM cancellation without invoking Xray.

- [x] **Step 2: Run the focused tests and verify failure**

Run: `go test ./internal/bootstrap -run 'TestLoadConfig|TestLifecycle' -count=1`

Expected: FAIL because the package and functions do not exist.

- [x] **Step 3: Create the minimal module and process composition**

Pin Gin, gRPC-Go, SQLite driver, password hashing, UUID/ULID, and Xray-core v26.10.21 in `go.mod`; keep `main.go` free of business rules.

> **Implementation note (2026-10-28):** Xray-core `v26.10.21` cannot be required as a standard Go module: at that tag the declared module path violates the Go module system's major-version rule (the proxy rejects both path forms, and no module-safe `v1.261021.0` equivalent tag exists). Task 1 pins the other six dependencies, all compatible with Go 1.22.10 (no toolchain change): gin v1.10.0, grpc v1.69.0, mattn/go-sqlite3 v1.14.52, x/crypto v0.33.0, google/uuid v1.6.0, oklog/ulid/v2 v2.1.2. They are pinned as `// indirect` until imported; do not run `go mod tidy` before they are actually imported. The Xray protobuf dependency strategy (vendored stubs, local replace, or other) must be decided before Task 4 starts.

- [x] **Step 4: Run formatting, unit tests, vet, and dependency verification**

Run: `gofmt -w cmd internal && go test ./internal/bootstrap -count=1 && go vet ./... && go mod verify`

Expected: all commands exit 0.

- [x] **Step 5: Commit**

Run: `git add go.mod go.sum Makefile .golangci.yml cmd internal/bootstrap && git commit -m "chore: bootstrap netdock backend"`

### Task 2: SQLite Migrations and Transaction Boundary

**Files:**
- Create: `migrations/0001_phase1.sql`
- Create: `internal/database/open.go`, `internal/database/migrate.go`, `internal/database/tx.go`
- Create: `internal/database/migrate_test.go`, `internal/database/pragma_test.go`

**Interfaces:**
- Produces: `database.Open(Config) (*sql.DB, error)`, `database.Migrate(context.Context, *sql.DB) error`, `database.WithImmediateTx(context.Context, *sql.DB, func(*sql.Tx) error) error`.
- Consumes: `bootstrap.Config` from Task 1.

- [x] **Step 1: Write failing schema and PRAGMA tests**

Assert all 18 reviewed tables exist, every CHECK/foreign key is enforced, migration replay is safe, a newer unknown schema version refuses startup, and WAL/foreign_keys/FULL/busy_timeout are effective on each configured connection.

- [x] **Step 2: Verify tests fail**

Run: `go test ./internal/database -count=1`

Expected: FAIL with missing migration/open functions.

- [x] **Step 3: Implement the reviewed logical DDL as migration 0001**

Copy the schema from the spec, including `node_mutation_leases`, epoch integrity fields, cursor baseline kind, `traffic_gaps`, partial deployment index, and immutable ledger constraints.

> **Implementation note (2026-10-29):** `migrations/0001_phase1.sql` reproduces the reviewed DDL of architecture section 4.2 verbatim — all 18 tables and the 3 explicit indexes — with two documented additions: (1) `schema_migrations` is created with `IF NOT EXISTS` because the migrator bootstraps it before applying migrations; (2) two triggers (`usage_ledger_reject_update`, `usage_ledger_reject_delete`) implement the append-only ledger rule that section 4.3 states in prose only, as required by Step 3's "immutable ledger constraints". The architecture schema and this plan were otherwise consistent; no design change was made.

- [x] **Step 4: Implement connection and transaction helpers**

Do not hold a SQL transaction across gRPC, filesystem validation, systemd, or health-check calls.

> **Implementation note (2026-10-29):** The driver DSN sets `_foreign_keys=on`, `_journal_mode=WAL`, `_synchronous=FULL`, `_busy_timeout=5000` and `_txlock=immediate`, so every pooled connection carries the required pragmas and every transaction takes the write lock at BEGIN time. `Open` verifies the pragmas and fails closed if any is not in effect. Tests for `tx.go` live in an additional file `internal/database/tx_test.go` (the plan lists only `migrate_test.go` and `pragma_test.go`); no plan requirement is dropped.
>
> **Defect fix (2026-10-29, found while verifying Task 3):** the applied-version scan happened outside the migration transaction, so two concurrent starters could both apply the same migration and the loser failed with "table admins already exists". `applyMigration` now re-checks the version inside the `BEGIN IMMEDIATE` transaction and skips a migration that another starter already applied. No schema or migration file was changed.

- [x] **Step 5: Run database tests and the full package suite**

Run: `go test ./internal/database -count=1 && go test ./... -count=1`

Expected: PASS.

- [x] **Step 6: Commit**

Run: `git add migrations internal/database && git commit -m "feat: add phase1 sqlite schema"`

### Task 3: Secrets, Redaction, and Audit Foundation

**Files:**
- Create: `internal/secret/cipher.go`, `internal/secret/redactor.go`
- Create: `internal/secret/cipher_test.go`, `internal/secret/redactor_test.go`
- Create: `internal/audit/model.go`, `internal/audit/repository.go`, `internal/audit/repository_test.go`

**Interfaces:**
- Produces: `secret.Cipher.Seal/Open`, `secret.Redactor.Redact(any)`, `audit.Repository.Append(context.Context, Event) error`.
- Consumes: database transaction helpers from Task 2.

- [x] **Step 1: Write failing round-trip, key-version, and nested-redaction tests**

Test password, Trojan secret, VLESS UUID, protobuf-like maps, JSON arrays, error strings, and audit details; plaintext must never remain in serialized output.

- [x] **Step 2: Verify failure**

Run: `go test ./internal/secret ./internal/audit -count=1`

Expected: FAIL because implementations are absent.

- [x] **Step 3: Implement AEAD envelope and structured redaction**

Load the master key only from a permission-checked file/systemd credential; store nonce and key version separately as defined by schema.

> **Implementation note (2026-10-29):** Credential encryption uses AES-256-GCM (`internal/secret/cipher.go`). The key version is bound into the AEAD associated data (4-byte big-endian version || caller AAD), so a ciphertext sealed under one version can never be opened under another version. The master key is never stored in SQLite: `LoadMasterKey` accepts only a regular, non-symlink file that is not group writable and not accessible by other users, is owned by the running user or by root, and is exactly 32 bytes; `GenerateMasterKey` creates a file with mode 0600 and refuses to overwrite an existing one. `Keyring` keeps the keys of every version still in use and seals new material with the active version. The plan lists `cipher.go` only; password hashing was added as `internal/secret/password.go` because administrator password storage is part of the same foundation (Argon2id with explicit parameters, PHC encoding, and bounded verification parameters). No schema change was made.

- [x] **Step 4: Implement append-only audit repository and tests**

Reject update/delete operations at the repository boundary and redact before persistence.

> **Implementation note (2026-10-29):** `audit.Event` uses an explicit field structure (actor, action, resource, outcome, request id, timestamp) and stores metadata only in `Details`. `audit.AllowedDetailKeys` lists the metadata keys that may be persisted and only scalar values are accepted, so an audit record can never become a dump of a request object or a protobuf payload; every stored value passes through the redactor first. `Repository.Update` and `Repository.Delete` always fail with `audit.ErrAppendOnly`, and the append runs inside the Task 2 `database.WithImmediateTx` boundary. The `audit_logs` table was used as reviewed; no table was added or changed.

- [x] **Step 5: Verify and commit**

Run: `go test ./internal/secret ./internal/audit -count=1`

Expected: PASS.

Run: `git add internal/secret internal/audit && git commit -m "feat: add secret and audit foundations"`

### Task 4: Core Contracts and Xray gRPC Adapter

**Files:**
- Create: `internal/core/adapter.go`, `internal/core/types.go`, `internal/core/errors.go`
- Create: `internal/core/xray/client.go`, `internal/core/xray/users.go`, `internal/core/xray/stats.go`, `internal/core/xray/version.go`
- Create: `internal/core/xray/client_test.go`, `internal/core/xray/users_test.go`, `internal/core/xray/stats_test.go`
- Create: `internal/core/xray/testserver_test.go`

**Interfaces:**
- Produces: the reviewed `CoreAdapter`, `RuntimeUserManager`, `TrafficCounterReader`, `ConfigActivator`, and `ProcessController` interfaces; `xray.New(Config) (*Adapter, error)`.
- Consumes: the NetDock-owned protobuf stubs in `internal/xraypb` (generated from the official Xray-core v26.10.21 `.proto` sources) only inside `internal/core/xray`.

- [x] **Step 1: Write compile-time contract and fake-gRPC failure tests**

Cover list/add/remove users, counter name parsing, deadline, Unavailable, InvalidArgument, partial QueryStats results, non-loopback address, and version mismatch.

- [x] **Step 2: Verify failure**

Run: `go test ./internal/core/... -count=1`

Expected: FAIL with missing contracts/adapter.

Observed: `undefined: Config`, `undefined: Adapter`, `undefined: New` for the adapter package and `no non-test Go files` for the contracts.

- [x] **Step 3: Implement domain types and normalized error classes**

No application package may import Xray protobuf packages; use explicit converters at the adapter boundary.

- [x] **Step 4: Implement fixed-endpoint HandlerService and StatsService clients**

Use connection reuse and per-call deadlines. `ListRuntimeUsers` must return an explicit completeness flag or error; incomplete results are never treated as an empty authoritative set.

- [x] **Step 5: Verify adapter tests and dependency boundary**

Run: `go test ./internal/core/... -count=1 && ! rg 'xtls/xray-core' internal --glob '*.go' --glob '!core/xray/**'`

Expected: tests pass and the search command exits 0.

The boundary is also enforced by a test (`internal/core/boundary_test.go`), so a future import of `netdock/internal/xraypb` outside the adapter fails the build instead of only failing a manual search.

- [x] **Step 6: Commit**

Run: `git add internal/core && git commit -m "feat: add xray core adapter"`

> **Implementation note (2026-10-30):** The protobuf types are NetDock's own stubs, generated from the official Xray-core v26.10.21 `.proto` sources at commit `1b1647cd9ddf0abc34b981d4611fc03bcac1ca74` into `internal/xraypb/`; the upstream module is not a dependency (see `internal/xraypb/MANIFEST.md`). The generator lives in the separate `tools/` module and is driven by `tools/scripts/generate.sh`, which verifies the signed `h1:` hash of the module archive, the SHA-256 of every `.proto`, the normalized `FileDescriptorProto` digest, and the SHA-256 of every generated file before anything is written into the tree. `CoreAdapter` embeds a `RuntimeObserver` so that the observing half can be satisfied separately; `ConfigActivator` and `ProcessController` are declared but not implemented in this task, and `FullConfigApply` is deliberately reported as unsupported until the renderer exists. Two conflicts with `ARCHITECTURE_DESIGN.md` were found and are reported to the reviewer rather than resolved silently: §5.3 and §8.3 both assume the core version can be read "through the gRPC API", but the v26.10.21 API has no version RPC, so the version gate is fed by an injectable `VersionProbe`; and `ListRuntimeUsers` returns redacted credentials, so credential drift cannot be compared until the reconcile task defines a fingerprint.

### Task 5: Persisted Node Mutation Lease and Fencing

**Files:**
- Create: `internal/coordination/lease.go`, `internal/coordination/repository.go`
- Create: `internal/coordination/lease_test.go`, `tests/integration/lease_test.go`

**Interfaces:**
- Produces: `Coordinator.Acquire(ctx, nodeID, ownerKind, ownerID, ttl) (Lease, error)`, `Lease.Renew`, `Lease.Release`, `Lease.AssertCurrent(tx, generation) error`.
- Consumes: Task 2 transaction helpers.

- [x] **Step 1: Write failing acquisition, expiry, takeover, and stale-token tests**

Two contenders must never hold the same node lease. Takeover increments `fencing_token`; every old-token CAS fails even if the original goroutine resumes.

- [x] **Step 2: Verify failure**

Run: `go test ./internal/coordination ./tests/integration -run Lease -count=1`

Expected: FAIL with missing coordinator.

- [x] **Step 3: Implement SQLite lease acquisition with monotonic fencing**

Keep the row after release so the token never resets. Use database time consistently and bounded renewal.

- [x] **Step 4: Add side-effect gate tests**

Assert stale tokens cannot authorize revision activation, operation completion, or deployment completion through the shared `AssertCurrent` contract.

- [x] **Step 5: Verify and commit**

Run: `go test ./internal/coordination ./tests/integration -run Lease -count=1`

Expected: PASS under `-race` as well.

Run: `go test -race ./internal/coordination ./tests/integration -run Lease -count=1`

Run: `git add internal/coordination tests/integration/lease_test.go && git commit -m "feat: serialize node mutations with fencing"`

**Acceptance note (2026-10-30, approved):** `ec9b0f0` accepted as-is, no rework. The database clock remains the only time source for leases. `AssertCurrent` uses `context.Background()` internally; the blocking risk is recorded in ARCHITECTURE_DESIGN §6.3 and adding context support must be evaluated before integration.

**Implementation note (2026-10-30):** Acquire is a conditional UPDATE inside `database.WithImmediateTx`; the fencing token increments on every acquisition including takeover and re-acquire after release (the row is kept, tokens never reset). All expiry decisions use the database clock (`unixepoch('subsec')*1000`), renewal is bounded (expired leases cannot renew, only re-acquire), and `AssertCurrent(tx, generation)` re-checks token/owner/expiry/desired generation inside the caller's transaction. SQLite busy/locked is mapped to `ErrBusy`; the database fencing contract only guards NetDock's own derived state and cannot revoke already-dispatched Xray/systemd side effects.

### Task 6: Deterministic Xray Renderer and Recovery Revision Store

**Files:**
- Create: `internal/core/xray/render.go`, `internal/core/xray/render_test.go`
- Create: `internal/config/model.go`, `internal/config/store.go`, `internal/config/checkpoint.go`
- Create: `internal/config/store_test.go`, `internal/config/checkpoint_test.go`
- Create: `internal/core/xray/testdata/*.golden.json`

**Interfaces:**
- Produces: `Renderer.Render(DesiredConfig) (RenderedConfig, error)`, `RevisionStore.Prepare/Activate/Inspect`, `Checkpointer.Checkpoint(ctx, Lease, DesiredSnapshot) (Revision, error)`.
- Consumes: core types from Task 4 and fencing from Task 5.

- [x] **Step 1: Write failing deterministic-render and semantic-validation tests**

Cover Trojan/VLESS TLS, two inbounds, disabled users, stable ordering, special characters, duplicate runtime keys/tags/ports, fixed API listener, required stats/policy, and redacted diffs.

- [x] **Step 2: Verify failure**

Run: `go test ./internal/core/xray ./internal/config -run 'Render|Checkpoint|Revision' -count=1`

Expected: FAIL.

Observed: `undefined: core.TLSConfig`, `undefined: DesiredSnapshot`, `undefined: Store`, `undefined: Checkpointer`, `undefined: xray.NewRenderer`.

- [x] **Step 3: Implement typed JSON rendering and fixed argv validation**

Invoke `xray run -test -c <candidate>` without a shell. Record binary identity and validation output after redaction.

- [x] **Step 4: Implement mode-preserving atomic file activation**

Write temp file, chmod 0600, fsync file, assert fencing/generation, rename, fsync directory, and persist content hash plus generation manifest.

- [x] **Step 5: Add crash-boundary recovery tests**

Cover temp write, post-fsync, post-rename/pre-DB-commit, stale generation, and unknown active hash. A valid file hash+manifest may be adopted; an unknown hash enters a conflict/degraded result.

- [x] **Step 6: Verify real Xray config validation and commit**

Run: `go test ./internal/core/xray ./internal/config -count=1`

Expected: PASS; integration-tagged golden files also pass `xray run -test` when the pinned binary is present.

Run: `git add internal/core/xray internal/config && git commit -m "feat: render and checkpoint xray recovery config"`

**Implementation note (2026-10-30):** The renderer builds only typed structs (no arbitrary JSON from desired state), orders inbounds by tag, users by runtime key and ALPN values, and always emits the fixed API inbound (`127.0.0.1:10085`), `services: [HandlerService, StatsService]`, `stats: {}`, per-level user counters, and the `api` routing rule; the digest is the SHA-256 of the exact bytes. Rendering and activation are deliberately separate: `Prepare` writes+fsyncs a `.tmp-*` file, `Activate` re-verifies the candidate digest, runs `Lease.AssertCurrent` and the rename + directory fsync inside one IMMEDIATE transaction (a commit failure leaves a self-verifying `recovery.g<gen>.<sha>.json` that `Inspect` reports `ADOPTABLE` and `Adopt` can record), and a failed `AssertCurrent` never touches the previous recovery file. The validator pins the binary by SHA-256 and redacts every credential passed by the checkpoint (`[REDACTED]`, 4096-byte truncation); `Checkpoint` logs only node/generation/revision identifiers. The real-binary golden test is guarded by `NETDOCK_XRAY_BINARY` and skipped on the development VM, which does not carry the pinned binary; all validator wiring is covered by an injected `CommandRunner`.

**Real-binary verification note (2026-10-31):** Task 6 conditionally accepted; the condition — validating against the real pinned binary — is now satisfied. The official Xray-core v26.10.21 Linux x86_64 release (`Xray-linux-64.zip`, SHA-256 `0eec3ed4163c273d8c8bf821f7d219e257921cf584aa3fb970715e458e631978`, matching both the GitHub release asset digest and the official `Xray-linux-64.zip.dgst`) was downloaded over HTTPS into an isolated temp directory; the extracted binary has SHA-256 `a27e3f95ab6ce270956d0cecd32eda4686a811afc71c64a6a734a3dede14883e` and reports `Xray 26.10.21 (Xray, Penetrates Everything.) 1b1647c (go1.27.3 linux/amd64)` — commit `1b1647c` matches the protobuf pin in `internal/xraypb/MANIFEST.md`. Verification command: `NETDOCK_XRAY_BINARY=<extracted>/xray go test ./internal/core/xray -count=1 -run 'PinnedXrayValidation|RedactsSecretsFromTheRealXrayOutput'` — PASS. Findings: `xray run -test` parses the certificate files, so the real-binary tests substitute throwaway self-signed certificates for the placeholder paths (the canonical golden bytes are unchanged; no renderer change was needed); a negative-control test makes the real binary echo a marker string and proves the validator replaces it with `[REDACTED]`; no failure output contained a plaintext credential. No Xray service was started at any point.

### Task 7: Desired Users, Runtime Operations, and Reconciliation

**Files:**
- Create: `internal/user/model.go`, `internal/user/repository.go`, `internal/user/service.go`
- Create: `internal/user/operation.go`, `internal/user/reconciler.go`, `internal/user/recovery.go`
- Create: `internal/user/service_test.go`, `internal/user/reconciler_test.go`
- Create: `tests/integration/user_recovery_test.go`

**Interfaces:**
- Produces: `Service.Create/Suspend/Resume/Revoke/Rotate`, `OperationWorker.RunOnce`, `Reconciler.ReconcileNode`.
- Consumes: Task 4 RuntimeUserManager, Task 5 Coordinator, Task 6 Checkpointer, Task 3 audit/cipher.

- [x] **Step 1: Write failing desired-state and idempotency tests**

Assert desired commit increments generation exactly once, duplicate idempotency keys return the original operation, runtime keys are never reused, and protobuf credentials never reach repository types.

- [x] **Step 2: Write failing checkpoint-before-runtime state-machine tests**

For ADD, REMOVE, and REPLACE assert the call order: acquire lease → snapshot generation → checkpoint → HandlerService mutation → fresh observation → fenced terminal CAS.

- [x] **Step 3: Verify failure**

Run: `go test ./internal/user ./tests/integration -run 'User|Operation|Reconcile' -count=1`

Expected: FAIL.

Observed: `no non-test Go files in /root/netdock/internal/user` and `undefined: Repository / Service / OperationWorker / CreateRequest / Reconciler` in both packages.

- [x] **Step 4: Implement repositories and state transitions**

Implement `PENDING`, `CHECKPOINTING`, `APPLYING_RUNTIME`, `VERIFYING`, `IN_SYNC`, `DRIFTED`, and `ERROR`; business user status remains separate.

- [x] **Step 5: Implement idempotent HandlerService operations and observed verification**

`already exists`/`not found` requires a fresh authoritative read. API timeout, Unavailable, or incomplete list leaves the operation retryable/DRIFTED and can never write `IN_SYNC`.

- [x] **Step 6: Add fault-matrix recovery tests**

Inject crashes after desired commit, checkpoint rename, checkpoint DB commit, gRPC success, and observation. Include checkpoint failure followed by Xray restart; after retry, desired, recovery generation, and observed users must converge.

- [x] **Step 7: Add unmanaged-user safety tests**

Non-`nd:` users produce drift warnings only. Orphaned `nd:` users follow the explicit managed policy and are never removed from a partial API response.

- [x] **Step 8: Verify and commit**

Run: `go test -race ./internal/user ./tests/integration -run 'User|Operation|Reconcile' -count=1`

Expected: PASS.

Run: `git add internal/user tests/integration/user_recovery_test.go && git commit -m "feat: reconcile desired and xray users"`

**Schema amendment (2026-10-31, approved before implementation):** The architecture conflict reported at Task 7 start was resolved with migration `0002_user_credential_fingerprint.sql`, which adds `credential_fingerprint` (HMAC-SHA-256, key purpose-isolated from the encryption key through HKDF with info `netdock/user/credential-fingerprint/v1`) and `credential_verified` (`VERIFIED/UNKNOWN/UNVERIFIABLE`, default `UNKNOWN`) to `user_credentials` — the existing `sync_state` state machine and its CHECK constraint are untouched, and the migration is forward-only and compatible with pre-existing data (covered by migration and regression tests in `internal/database/migrate_test.go`). Reviewers' supplementary rules recorded: `UNVERIFIABLE` is written after a fresh runtime observation because the current Xray API redacts credentials; `VERIFIED` requires trustworthy actual comparison evidence and is never written by this task; fingerprints and keys never appear in logs, audit records, or error messages.

**Implementation note (2026-10-31):** Every desired write takes a short `DESIRED_WRITE` lease and, in one IMMEDIATE transaction, bumps `desired_generation` exactly once and queues the operation (`runtime_key = nd:<ulid>`, never reused; revoked rows persist with `desired_present=0`). `OperationWorker.RunOnce` holds a `USER_OPERATION` lease and runs lease → supersede stale (target generation older than the current one, no side effect) → checkpoint (rendered from the full desired snapshot at the operation's generation) → mutation → fresh authoritative read → fenced terminal CAS; every phase is idempotent, so operations claimed by a crashed worker (CHECKPOINTING/APPLYING_RUNTIME/VERIFYING) are re-picked by the next worker, and a terminal CAS rejected by the fence requeues the operation instead of losing it. `already exists`/`not found` are candidate successes decided by the fresh read; timeouts, Unavailable and incomplete lists leave the operation RETRYABLE and the credential DRIFTED — `IN_SYNC` means desired generation + recovery revision generation + observed presence agree, and says nothing about credential content (`credential_verified=UNVERIFIABLE`). `Reconciler.ReconcileNode` checkpoints first, then diffs desired vs observed per inbound: missing desired users get ADD, managed orphans with a `desired_present=0` row get REMOVE, observable protocol mismatches get REPLACE, foreign keys and row-less `nd:` orphans produce drift warnings only; a partial runtime view produces no operations at all. `Revoke(RESTART_CORE_DROP_ALL)` fails fast with `ErrUnsupported` (global restart is out of Task 7 scope). `AssertCurrent` keeps its `context.Background()` internals (Task 5 decision): in Task 7 usage it is a single-row read inside an IMMEDIATE transaction bounded by the 5000 ms busy timeout, so the blocking risk stays bounded and no interface change is needed; context support is re-evaluated at integration. Task 8's zero-cursor seeding (`SeedKnownZeroUser` before AddUser, architecture §6.4 step 4) is deliberately left as the Task 8 integration point. The `tls_json`/`transport_json` column shapes are defined in `internal/user/recovery.go` (no earlier task wrote inbound rows); per-user policy level is rendered as 0 and VLESS flow/encryption are omitted until schema columns exist.

**Acceptance note (pending):** Task 7 awaits review; no acceptance decision has been recorded yet.

### Task 8: Epoch-Aware Traffic Ledger and Gap Recovery

**Files:**
- Create: `internal/traffic/model.go`, `internal/traffic/repository.go`, `internal/traffic/epoch.go`
- Create: `internal/traffic/collector.go`, `internal/traffic/cycle.go`, `internal/traffic/query.go`
- Create: `internal/traffic/epoch_test.go`, `internal/traffic/collector_test.go`, `internal/traffic/cycle_test.go`
- Create: `tests/integration/traffic_recovery_test.go`

**Interfaces:**
- Produces: `Collector.Sample(ctx, NodeID) error`, `EpochManager.Observe(ProcessIdentity)`, `LedgerQuery.UserUsage`, `CycleService.ResetLogical`.
- Consumes: Task 4 TrafficCounterReader and Task 2 transaction helpers; user creation calls `Repository.SeedKnownZeroUser` before AddUser.

- [x] **Step 1: Write failing first-sample classification tests**

Assert `KNOWN_ZERO_NEW_USER` and `KNOWN_ZERO_NEW_EPOCH` count current bytes from zero; `CONTINUOUS` uses persisted cursor; `UNKNOWN_TAKEOVER` writes delta zero plus a gap.

- [x] **Step 2: Add the immediate-traffic regression test**

Seed zero, simulate AddUser, return a nonzero first StatsService counter before any periodic sample, and assert the entire counter is one idempotent ledger delta.

- [x] **Step 3: Verify failure**

Run: `go test ./internal/traffic ./tests/integration -run 'Traffic|Epoch|Collector' -count=1`

Expected: FAIL.

Observed: `netdock/internal/traffic: no non-test Go files` plus `undefined: Collector / EpochManager / Repository / CycleService / LedgerQuery` and `e.worker.zeroSeeder undefined`.

- [x] **Step 4: Implement one-transaction cursor and append-only ledger update**

The transaction inserts the idempotency key, advances cursor, and updates `last_sampled_at_ms` together. Counter reset closes the old epoch incomplete and counts the new current value from zero in a new epoch.

- [x] **Step 5: Implement completeness and long-pause gap rules**

Orderly final sample closes `COMPLETE`. Unavailable API, ungraceful exit, ambiguous identity, or pause+crash closes `INCOMPLETE` with reason and gap beginning at persisted last sample—not the configured poll interval.

- [x] **Step 6: Add crash-window and logical-reset tests**

Inject failure before transaction, during transaction, and after commit; assert no loss/duplication while Xray lives. Logical reset creates a usage cycle without StatsService reset or ledger deletion.

- [x] **Step 7: Verify and commit**

Run: `go test -race ./internal/traffic ./tests/integration -run 'Traffic|Epoch|Collector' -count=1`

Expected: PASS.

Run: `git add internal/traffic tests/integration/traffic_recovery_test.go && git commit -m "feat: persist epoch aware traffic ledger"`

**Implementation note (2026-10-31):** `ApplySample` runs one IMMEDIATE transaction per sample: each counter is classified against its cursor (known-zero new user, known-zero new epoch via START/RESTART/COUNTER_RESET epochs, continuous delta, or takeover baseline with a gap), the ledger row carries `idempotency_key = sha256(node|epoch|direction|before|after)` so replays are silently dropped, and the cursor plus `last_sampled_at_ms` advance in the same transaction. Two deviations from the architecture's letter, both preserving its observable contract: zero cursors are seeded per key (lazily classified) instead of pre-seeding every desired credential, and the replacement epoch after a counter reset opens without a process identity because the rollback disproves the recorded one (the node/pid/start-time uniqueness constraint would otherwise reject it). Epoch continuity rules: a closed epoch of the same pid/start-time has its cursors copied forward as CONTINUOUS (NetDock restarted, the core did not — no loss, no duplication); an identity change closes INCOMPLETE/UNGRACEFUL_EXIT (or API_UNAVAILABLE when the last sample attempt failed) with the gap starting at the persisted last sample; an orderly final sample closes COMPLETE; an ambiguous identity closes INCOMPLETE/IDENTITY_AMBIGUOUS and opens an UNKNOWN epoch. Sampling failures record API_UNAVAILABLE gaps and never touch the ledger or the timestamp; counters without a credential row are recorded as gaps, never fabricated. `Collector.Sample` does not take the mutation lease (read-only, concurrent-safe); a `-race` run exposed the shared `lastSampleFailed` flag and it is now mutex-guarded. The Task 7 integration is the `user.ZeroCursorSeeder` seam: the worker seeds the zero cursor after the checkpoint and before the runtime ADD (REPLACE is idempotent), and a failed seed aborts the mutation into RETRYABLE/DRIFTED. A transient integration failure under `-race` traced to two concurrent desired writes racing the DESIRED_WRITE lease: `Service.acquire` now waits briefly on contention (10 x 100 ms) instead of failing, so concurrent creates serialize instead of erroring. `CycleService.ResetLogical` closes the open cycle and opens a new one with the cumulative usage as baseline — no StatsService reset, no ledger deletion.

**Acceptance note (pending):** Task 8 awaits review; no acceptance decision has been recorded yet.

### Task 9: Process Controller and Layered Health Checks

**Files:**
- Create: `internal/process/systemd.go`, `internal/process/identity.go`
- Create: `internal/process/systemd_test.go`, `internal/process/identity_test.go`
- Create: `internal/health/checker.go`, `internal/health/listener.go`, `internal/health/canary.go`
- Create: `internal/health/checker_test.go`

**Interfaces:**
- Produces: `SystemdController.Status/Restart`, `IdentityReader.Read`, `HealthChecker.Check(DeploymentContext) Report`.
- Consumes: core adapter from Task 4.

- [x] **Step 1: Write failing fixed-unit and D-Bus job-result tests**

Only `xray.service` is expressible. Wait for the matching `JobRemoved` result; timeout is unknown/retryable, not automatic failure.

- [x] **Step 2: Write failing layered-health tests**

Cover service/PID, API/version, StatsService, listener ownership, Trojan/VLESS canary, and authoritative user reconciliation. Preserve every check result and duration.

- [x] **Step 3: Verify failure**

Run: `go test ./internal/process ./internal/health -count=1`

Expected: FAIL.

Observed: `undefined: SystemdIdentityReader / NewSystemdController / ControllerConfig / Listener / CheckerConfig / DeploymentContext / NewScheduler` in the new packages; `TestVersionGateRejectsAMissingProbe` failed against the Task 4 permissive nil-probe path.

- [x] **Step 4: Implement the narrow process and health interfaces**

Do not accept a unit, command, address, or file path from an HTTP request.

- [x] **Step 5: Verify and commit**

Run: `go test ./internal/process ./internal/health -count=1`

Expected: PASS.

Run: `git add internal/process internal/health && git commit -m "feat: add controlled xray process health"`

**Implementation note (2026-10-31):** The process layer is fixed-argv only: `systemctl show xray.service --property=ActiveState,MainPID --no-pager` for status, `systemctl restart xray.service` for restart, `<binary> version` for the version probe, and `systemctl show ... --property=MainPID --value` plus `/proc/<pid>/stat` and `/proc/uptime` for the process identity (PID + start time; comm parsing uses the last `)`; USER_HZ=100). Every call has an explicit timeout, a timeout is reported as an unknown/retryable outcome (`ErrDeadlineExceeded`), never as a definitive restart failure, and the controller rejects any unit other than `xray.service`. Deviation from the plan's D-Bus wording: no new D-Bus dependency was introduced; the fixed-argv systemctl path is the reviewed V1 fallback and the D-Bus/polkit path remains the P1.8 hardening target (the lease/fencing invariant is unchanged: only the deployment service may call `Restart`, under the node lease). `SystemdIdentityReader` is the real Task 8 `ProcessIdentityProbe` (compile-time asserted); zero identity means an inactive unit, while a malformed PID, unreadable `/proc`, or inconsistent uptime fails closed. The version gate is now fail-closed at the adapter: no `VersionProbe` is an error, and the health layer additionally requires the observed version to be on the allow list. The health checker records one result per layer (process, version, api, stats, listeners, canary, runtime) with durations and exposes independent dimensions (`ProcessAlive`, `VersionVerified`, `APIAvailable`, `StatsAvailable`, `ListenersOwned`, `CanaryPassed`, `RuntimeComplete`); `Healthy` requires all of them, and a partial runtime view can never yield `RuntimeComplete`. The canary is a TLS handshake per expected listener (it proves TLS termination and reachability, not credential authentication — documented limitation). Listener inspection parses `/proc/net/tcp[6]` and resolves socket owners through `/proc/<pid>/fd`; unreadable ownership fails closed and depends on the P1.8 privilege setup. Task 8 integration: `traffic.Scheduler` runs the periodic sample loop (failures record gaps in the collector and never stop the loop; the epoch manager decides identity ambiguity and restarts), wired in the integration test with the real collector across a process restart.

**Acceptance note (pending):** Task 9 awaits review; no acceptance decision has been recorded yet.

### Task 10: Full Configuration Deployment and Automatic Rollback

**Files:**
- Create: `internal/deployment/model.go`, `internal/deployment/repository.go`
- Create: `internal/deployment/service.go`, `internal/deployment/recovery.go`
- Create: `internal/deployment/service_test.go`, `internal/deployment/recovery_test.go`
- Create: `tests/integration/deployment_race_test.go`

**Interfaces:**
- Produces: `DeploymentService.Publish`, `DeploymentService.Recover`, deployment state queries.
- Consumes: Task 5 lease, Task 6 revision store, Task 9 process/health, Task 7 reconciler, Task 8 epoch manager.

- [x] **Step 1: Write failing state-machine and rollback tests**

Assert VALIDATING→READY→APPLYING→VERIFYING→ACTIVE and every failure branch through ROLLING_BACK/ROLLED_BACK or DEGRADED.

- [x] **Step 2: Verify failure**

Run: `go test ./internal/deployment ./tests/integration -run Deployment -count=1`

Expected: FAIL.

Observed: `no non-test Go files` in `internal/deployment` plus `undefined: Service / StateActive / NewService` and the missing release primitives on `config.Store`.

- [x] **Step 3: Implement fenced publish with expected hash and generation checks**

Hold the common node lease through final health/reconcile. Reject stale active hash, stale desired generation, and old fencing token before rename and before terminal state.

- [x] **Step 4: Implement restart, health verification, rollback, and restart recovery**

Recover nonterminal deployments by inspecting active/candidate/previous hashes; unknown content enters DEGRADED without overwrite.

- [x] **Step 5: Add dynamic-user versus publish concurrency test**

Race AddUser with Publish using barriers. Assert one deterministic lease order and eventual equality of DB desired keys, active/recovery generation, and GetInboundUsers.

- [x] **Step 6: Add stale-worker takeover test**

Expire the first deployment lease, complete with a new token, resume the old worker, and assert its rename/finalization operations are rejected.

- [x] **Step 7: Verify and commit**

Run: `go test -race ./internal/deployment ./tests/integration -run 'Deployment|PublishRace' -count=1`

Expected: PASS.

Run: `git add internal/deployment tests/integration/deployment_race_test.go && git commit -m "feat: publish and rollback xray config"`

**Implementation note (2026-10-31):** The release path extends the revision store without changing its Task 6 semantics: a validated candidate is recorded as a RELEASE revision before publication, `ActivatePreparedRevision` renames the revision file, atomically replaces `<store>/active/<node>.json`, supersedes the previous ACTIVE release and records `nodes.active_revision_id` inside one fenced IMMEDIATE transaction, and `RestoreActive` re-verifies a historical revision's digest before writing it back. The deployment holds the node `DEPLOYMENT` lease for its whole lifetime; every transition is a fenced CAS on the expected state, stale active hash and stale lease/generation are rejected before the rename, and the terminal ACTIVE transition happens only after layered health plus user reconciliation pass. A restart timeout/unknown outcome is never judged directly: the flow proceeds to the real process/health observation, and a health failure rolls back. Rollback only ever uses the recorded previous revision, verified against its digest; a missing/tampered previous revision or an active file matching neither candidate nor previous ends in DEGRADED without overwrite. Recovery compares the active file hash with the candidate and previous revisions, re-dispatches one controlled restart (its outcome is unknown after a crash) and re-runs health; VALIDATING/READY crashes reject with no side effect. Publication is idempotent per desired generation: a replayed publish reuses the deterministic revision and returns the existing deployment. After each successful start or rollback restart the traffic epoch is observed with `orderlyPrevious=false`, so the old epoch closes INCOMPLETE with a gap and no traffic continuity is assumed; recovery revisions, dynamic-user records and the ledger are never deleted by a deployment. Health expectations are parsed from the actually published rendered bytes, so health never verifies a different desired state. The audit records only node/deployment identifiers and error codes.

**Post-review audit note (2026-10-31):** Four focused audit findings were fixed without changing the deployment or ledger semantics. (1) Ownership fencing: the publish path now proves ownership before and immediately after the systemd restart (`AssertOwnership`), and the terminal ACTIVE CAS additionally requires the node to still point at the candidate revision; a stale worker can no longer interpret a newer owner's state as its own, and recovery marks a stale deployment superseded by a newer release REJECTED instead of DEGRADED. A restart already dispatched cannot be revoked (Task 5 decision) — pre/post checks are point-in-time proofs, and convergence is the next reconcile/health pass. (2) Rollback honesty: after a successful rollback the desired runtime keys missing from the restored previous revision are marked `DRIFTED`/`observed_present=0`, a `desired_drift` check is recorded, and the deployment ends `ROLLED_BACK_WITH_DESIRED_DRIFT`; reconciliation converges them (tested). `ROLLED_BACK` never implies the current desired state is in sync. (3) Traffic epoch races: a sample whose epoch was replaced is rejected with `ErrStaleSample` and a gap instead of being attributed to the new epoch, and the collector re-observes the process identity after reading counters and discards the sample if it changed mid-read. (4) Legacy epoch identity: a migration-0003 row with NULL boot id/ticks is never compared by wall clock against a raw-ticks identity; it closes INCOMPLETE/IDENTITY_AMBIGUOUS, opens an UNKNOWN epoch, and counters are baselined with a gap instead of zero-counted.

**Acceptance note (pending):** Task 10 awaits review; no acceptance decision has been recorded yet.

### Task 11: Authentication, REST API, Readiness, and Audit

**Files:**
- Create: `internal/auth/password.go`, `internal/auth/session.go`, `internal/auth/middleware.go`
- Create: `internal/api/router.go`, `internal/api/errors.go`, `internal/api/health.go`
- Create: `internal/api/users.go`, `internal/api/inbounds.go`, `internal/api/config.go`, `internal/api/runtime.go`
- Create: `internal/api/*_test.go`, `openapi/phase1.yaml`

**Interfaces:**
- Produces: authenticated `/api/v1` endpoints and `/health/live`, `/health/ready`.
- Consumes: application services from Tasks 7, 8, and 10; audit from Task 3.

- [x] **Step 1: Write failing auth and mutation-boundary tests**

Cover Argon2id password checks, secure session cookies, CSRF, rate limit, idempotency key, and rejection of user-provided gRPC address, systemd unit, command, or filesystem path.

- [x] **Step 2: Write failing state-truthfulness tests**

Responses expose desired, observed, sync state, generation, epoch integrity, and gaps. If Xray is unavailable, readiness is false and users cannot be reported IN_SYNC.

- [x] **Step 3: Verify failure**

Run: `go test ./internal/auth ./internal/api -count=1`

Expected: FAIL.

Observed: the packages did not exist at the start of the task. **Process note:** unlike Tasks 1–10, the Task 11 auth/API tests were authored alongside the implementation in the same session; the RED phase was not separately observed for those two packages. The migration 0004 test was also added after the migration. The tests do exercise the security and truthfulness boundaries (login/CSRF/rate limit/smuggled fields/readiness/IN_SYNC suppression), but the reviewer should treat the TDD evidence gap as a process deviation.

- [x] **Step 4: Implement the minimal no-UI REST surface and OpenAPI contract**

Keep handlers thin; every mutation delegates to one application service and appends a redacted success/failure audit event.

- [x] **Step 5: Verify API and race tests**

Run: `go test -race ./internal/auth ./internal/api -count=1`

Expected: PASS.

- [x] **Step 6: Commit**

Run: `git add internal/auth internal/api openapi && git commit -m "feat: expose phase1 backend api"`

**Implementation note (2026-10-31):** Approved pre-implementation decisions: (1) administrator sessions are persisted by migration `0004_admin_sessions.sql` as SHA-256 token/CSRF hashes only (no plaintext, survives restart, revocable); (2) password hashing reuses the Task 3 `secret.Hasher` — no duplicate `auth/password.go`; (3) listing/detail reads were added as read-only queries in the owning packages (`user.ListUsers/ListInbounds`, `traffic.ListEpochs/ListGaps`, `config.ListRevisions`, `deployment.ListDeployments`), keeping SQL out of the API; (4) the first administrator is created by `netdock admin create --username <name>` reading the password from non-interactive stdin (an interactive TTY is refused, no flag or environment password). Security: session cookie HttpOnly/SameSite=Strict/Secure configurable (production must set Secure), CSRF header required on unsafe methods, login rate-limited by source address (X-Forwarded-For not trusted), strict JSON decoding rejects unknown fields so a request cannot smuggle a gRPC address, unit, command or path, audit records carry only reviewed metadata keys. Truthfulness: the user list suppresses `IN_SYNC` (reports `UNKNOWN` plus `stored_sync_state`) whenever readiness is false; `credential_verified` is passed through and never inferred; `/health/ready` uses the conservative ComponentReadiness (process + observed allowed version + StatsService); `/api/v1/runtime` returns epoch integrity and gaps without implying continuity. The API is not yet composed into the process; wiring belongs to Task 12.

**Post-review audit note (2026-10-31):** Three focused findings were fixed. (1) `netdock admin create` now supports hidden interactive input via termios (echo disabled, restored in a defer) while keeping the controlled non-interactive stdin path; it rejects passwords in flags or environment variables, empty/weak/oversized/NUL input, and its tests assert the password never appears in stdout/stderr and that `--password`/`NETDOCK_ADMIN_PASSWORD` are ignored. (2) Session cookies are now enforced Secure at router construction: production composition must not set `AllowInsecureCookies`, which exists only for local tests; logout revocation, per-session CSRF binding, token-free error responses, and X-Forwarded-For spoofing resistance (trusted proxies disabled, rate limiting by source address) are covered by tests; OpenAPI documents the proxy constraints. (3) Management endpoints remain usable while the core is down: `/health/live` is process-only, `/health/ready` is informational and must not gate the management listener, readiness=false only changes response reporting (stored sync state is untouched in SQLite), and OpenAPI now describes liveness/readiness and the truthful deployment failure body (state/error_code on 200 and 409).

**Acceptance note (pending):** Task 11 awaits review; no acceptance decision has been recorded yet.

### Task 12: Startup Recovery and Background Worker Supervision

**Files:**
- Create: `internal/bootstrap/startup.go`, `internal/bootstrap/workers.go`
- Create: `internal/bootstrap/startup_test.go`, `internal/bootstrap/workers_test.go`
- Create: `tests/integration/startup_recovery_test.go`

**Interfaces:**
- Produces: ordered startup/recovery and supervised operation/reconcile/collector loops.
- Consumes: all application services from prior tasks.

- [x] **Step 1: Write failing startup-order tests**

Require migrations → deployment recovery → Xray identity/epoch → recovery checkpoint → full user reconcile → workers → HTTP readiness.

- [x] **Step 2: Write failing collector-crash supervision tests**

A collector panic/error must not stop Xray or the HTTP liveness endpoint; readiness and alerts reflect the failure, and the worker restarts with persisted cursor state.

- [x] **Step 3: Verify failure**

Run: `go test ./internal/bootstrap ./tests/integration -run 'Startup|Worker' -count=1`

Expected: FAIL.

Observed: startup/worker contracts and the Task 12 configuration fields did not exist (`undefined: StartupSteps / RunStartup / Supervisor / NewStartupState / Config.KeysDir / XrayBinaryPath / HTTPListen`), and the Task 12 composition exposed an import cycle (`bootstrap → api → database → bootstrap`).

- [x] **Step 4: Implement bounded worker supervision and graceful shutdown**

Stop new mutations, drain to safe points, attempt a final traffic sample, release leases, and close gRPC/SQLite; never stop Xray as part of NetDock shutdown.

- [x] **Step 5: Verify and commit**

Run: `go test -race ./internal/bootstrap ./tests/integration -run 'Startup|Worker' -count=1`

Expected: PASS.

Run: `git add internal/bootstrap tests/integration/startup_recovery_test.go && git commit -m "feat: recover and supervise backend workers"`

**Implementation note (2026-10-31):** `bootstrap.App` now composes the database, keyring, audit, revision store, coordination, process controller/identity/version probe, Xray adapter, health checker, user service/worker/reconciler, traffic repository/epoch manager/collector, deployment service, authentication/sessions (always `Secure`, no `AllowInsecureCookies` in production composition), REST API and the supervisor. `RunStartup` executes the reviewed order (migrate → open store/compose → deployment recovery → core observation/epoch → recovery checkpoint → full user reconcile → workers → HTTP) with required steps (migrations, keyring/composition, worker start, listener) aborting before HTTP and core-dependent steps tolerated: on Xray failure they are logged, readiness stays false, and the authenticated read-only management API remains available. A core monitor and recovery/reconcile/collector/operation loops retry while supervised. The supervisor isolates panics, restarts with bounded backoff, lowers readiness until a worker is stable again, and never stops Xray or the liveness endpoint; the liveness/readiness split and the readiness gate (database writable, startup complete, workers healthy, core known plus component readiness) keep `/health/live` available. Shutdown stops HTTP first, then workers (cancelling their contexts so leases are released), attempts one final traffic sample, closes gRPC and SQLite, and never stops Xray. A session-cleanup worker deletes expired sessions and revoked sessions older than 24 hours. Configuration gained `http_listen` (loopback-only), `xray_binary_path` (optional, absolute) and `keys_dir` (default `data_dir/keys`). The composition exposed a real import cycle with `database.ConfigFromBootstrap`; it was removed in favour of `database.DefaultConfig(path)`, so the database package no longer depends on bootstrap. All subscription/credential semantics, fencing boundaries and epoch/gap rules are unchanged; readiness=false only affects response reporting and never mutates stored sync state.

**Post-review audit note (2026-10-31):** Three focused findings were addressed. (1) The final traffic sample now runs only after the supervisor confirms every worker stopped; otherwise it is skipped (never concurrent with the periodic collector). It uses an independent bounded background context, not the shutdown/worker context. The epoch is marked COMPLETE only when the final sample succeeded; failure, timeout, lost lease or an identity change leaves the epoch OPEN so the next observation records INCOMPLETE/anomaly and the gap. gRPC and SQLite close after the sample. (2) Worker health recovery now requires a real stable run: the stability timer is armed per worker attempt and fires only while that attempt is still executing; a continuously failing worker never becomes healthy, and the supervisor starts unhealthy until every worker has run stably. Worker status distinguishes PANIC/ERROR/STOPPED exits. (3) No product defect was found in worker concurrency: deployment recovery, reconciliation and operation workers all serialize on the node mutation lease (tests prove a deployment lease blocks reconciliation and user mutations without creating drift or runtime changes), stale deployment ownership is fenced by Task 10, and collector samples keep epoch identity checks and stale-sample rejection under concurrent observation. Tests cover bounded multi-worker stop.

**Epoch lifecycle audit note (2026-10-31):** Two shutdown/resume scenarios were verified and fixed. (A) An orderly NetDock shutdown followed by a resume while Xray kept running previously violated the `(node, pid, process_started_ms)` uniqueness constraint when opening the new epoch; the same-identity closed epoch is now reopened (integrity OPEN, `closed_at` cleared) so its cursors continue, the 200 bytes accumulated while NetDock was down are ledgered exactly once, and no gap is created. (B) If Xray restarted while NetDock was down, no cursors are copied, the new process is baselined at its first observation (UNKNOWN_TAKEOVER, zero delta and a gap), and a `COLLECTOR_PAUSED` gap is recorded on the old epoch from its last sample to the new epoch's open time; the new process bytes are never attributed to the old epoch. `WorkerHealthy` is documented as a stability signal only: it never asserts that the latest traffic sample, reconcile pass or deployment recovery succeeded; those outcomes remain in traffic gaps, deployment state and component readiness.

**Acceptance note (pending):** Task 12 awaits review; no acceptance decision has been recorded yet.

### Task 13: Ubuntu 24.04 Least-Privilege Deployment

**Files:**
- Create: `deploy/systemd/netdock.service`, `deploy/systemd/xray.service.d/10-netdock.conf`
- Create: `deploy/nftables/netdock-api.nft`
- Create: `deploy/polkit/50-netdock-xray.rules`
- Create: `deploy/scripts/install-check.sh`, `deploy/scripts/security-test.sh`
- Create: `docs/operations/ubuntu-24.04.md`

**Interfaces:**
- Produces: fail-closed local gRPC ACL and permission-checked Xray restart path.
- Consumes: fixed endpoint and process controller semantics from Tasks 1 and 9.

- [x] **Step 1: Write shell/static tests for fixed identities and paths**

Use ShellCheck plus assertions that files contain only `127.0.0.1:10085`, `xray.service`, the `netdock` user, and no wildcard sudo/systemd permission.

- [x] **Step 2: Verify test failure before fixtures exist**

Run: `shellcheck deploy/scripts/*.sh && bash deploy/scripts/security-test.sh --static`

Expected: FAIL because deployment artifacts are absent.

Observed: `FAIL: missing artifact: deploy/systemd/netdock.service`. ShellCheck is not installed on the development VM; the script warns and runs the remaining static checks. This is an environment limitation recorded for the deployment acceptance.

- [x] **Step 3: Implement nftables fail-closed allow-list**

Create `api_clients` as `typeof meta skuid`, output priority `-10`, allow the systemd-populated NetDock UID set, then reject all other traffic to the API tuple. Xray ExecStartPre must refuse startup if the rule/set is absent.

- [x] **Step 4: Implement narrow polkit rule and hardened units**

Allow only subject `netdock`, action `manage-units`, unit `xray.service`, verb `restart`. If runtime tests show Ubuntu's action details cannot enforce verb, replace it with a root-owned zero-argument restart helper; never widen authorization.

The verb-detail enforceability has not been verified on a live polkit host; the rule is narrow and the operations document requires the helper fallback if the detail is not enforced. The runtime authorization tests are deferred (see Steps 6/7).

- [x] **Step 5: Run syntax and unit verification on Ubuntu 24.04**

Run: `nft -c -f deploy/nftables/netdock-api.nft && systemd-analyze verify deploy/systemd/netdock.service`

Expected: exit 0 with no unknown directives or nft syntax errors.

`nft -c -f` passed without loading rules. `systemd-analyze verify` passed on a temporary copy with `ExecStart=/bin/true` substituted, because the development VM does not carry the installed binary; the unit text and paths are covered by the static checks.

- [ ] **Step 6: Run isolated functional access-control tests**

With Xray on the isolated port, assert NetDock UID succeeds, `nobody` and another UID receive reject, a network namespace/remote probe cannot reach the port, an empty set rejects everyone, missing nft table blocks Xray start, and restoring rules recovers service.

Deferred: this requires loading nftables rules and running an isolated Xray on an authorized test host; the current authorization forbids modifying the host firewall/systemd. It belongs to the isolated Task 14 / P1.8 acceptance.

- [ ] **Step 7: Run systemd authorization tests**

Assert NetDock may restart Xray but may not start/stop/kill it or operate another unit; ordinary users may perform none of these actions.

Deferred with Step 6; `security-test.sh --runtime` performs only read-only installation checks and explicitly refuses to run the functional tests.

- [x] **Step 8: Commit**

Run: `git add deploy docs/operations && git commit -m "feat: harden local xray management access"`

**Implementation note (2026-10-31):** Added `netdock.service` (non-root `netdock`, strict hardening, `NFTSet=user:inet:netdock_acl:api_clients`), the `xray.service` drop-in (`Requires/After=nftables.service`, root-executed fixed read-only preflight), the nftables `inet netdock_acl` table with a `typeof meta skuid` set, output priority `-10`, an allow rule for `127.0.0.1:10085` and a fail-closed reject rule, the polkit rule limited to `netdock` restarting `xray.service`, `install-check.sh` (read-only host verification), `security-test.sh` (static artifact checks plus nft syntax and systemd unit syntax; runtime mode is read-only and defers functional tests), and `docs/operations/ubuntu-24.04.md`. Static checks assert only the fixed endpoint and reviewed unit names, no wildcard sudo/polkit/systemctl paths, and read-only scripts. ShellCheck is unavailable on the development VM; runtime UID/namespace/polkit tests and polkit verb enforceability remain deployment acceptance items.

**Read-only audit note (2026-10-31):** The IPv6 loopback management tuple `::1:10085` is now explicitly rejected (Xray never binds it, but another process must not inherit an unfiltered port); the preflight additionally requires exactly the two reviewed IPv4 rules so a stale/rogue permissive rule cannot silently bypass the ACL; the operations guide now states that the preflight is a point-in-time startup gate, not continuous enforcement, that `nft flush ruleset`/reload can remove it, that Docker uses separate tables, and that root/`CAP_NET_ADMIN` are outside the UID ACL threat model. Polkit verb-detail enforcement remains unverified and is an open least-privilege acceptance item. Epoch reopening preserves historical `traffic_gaps` rows; the transient integrity/anomaly columns are cleared but provenance remains queryable by epoch id.

**Acceptance note (pending):** Task 13 awaits review; the static deliverable is complete, while Steps 6/7 remain deferred to the isolated acceptance environment.

### Task 14: Real Xray 26.10.21 End-to-End Acceptance

**Files:**
- Create: `tests/e2e/harness.sh`, `tests/e2e/run.sh`
- Create: `tests/e2e/cases/user_lifecycle_test.go`, `tests/e2e/cases/traffic_test.go`
- Create: `tests/e2e/cases/deployment_test.go`, `tests/e2e/cases/security_test.go`
- Create: `docs/phase1/ACCEPTANCE_REPORT.md`

**Interfaces:**
- Produces: executable acceptance evidence only.
- Consumes: the complete backend and Ubuntu deployment artifacts.

- [x] **Step 1: Build an isolated-port harness with cleanup traps**

Refuse to run if selected ports are occupied; snapshot existing listeners/services; use a dedicated data directory and never touch existing proxy configuration.

Implemented `tests/e2e/harness.sh` / `run.sh`: requires explicit `NETDOCK_E2E=1`, an absolute pinned binary, a 0700 temporary work directory, ephemeral ports, a listener snapshot, cleanup traps, and an explicit refusal of host-permission tests. The harness starts no service and changes no host state. Only the real-binary renderer/validation case was executed; the lifecycle/traffic/deployment cases are skipped until an isolated authorized host is available.

- [ ] **Step 2: Port Phase 0.5 user and connection regressions**

Verify Trojan/VLESS add preserves existing streams, REJECT_NEW preserves old/rejects new, forced mode drops all, and Xray restart restores dynamic users from recovery config.

- [ ] **Step 3: Execute the five newly required regressions**

Run immediate first-sample traffic, checkpoint-failure+restart recovery, AddUser+publish race, API-unreachable-not-IN_SYNC, and long collector pause+Xray crash incomplete-gap cases.

- [ ] **Step 4: Execute deployment failure and rollback matrix**

Cover invalid JSON, semantic invalidity, bind failure, API health failure, canary failure, rollback success, rollback failure/DEGRADED, and NetDock crash at every persisted state boundary.

- [ ] **Step 5: Execute traffic accuracy and persistence tests**

Transfer fixed 64 MiB up/down, verify Xray counters and ledger deltas, restart NetDock without loss/duplication, restart Xray into a new epoch, and verify logical reset retains history.

- [ ] **Step 6: Execute the Ubuntu ACL and process-permission tests**

Record `ss`, nft counter, UID probes, remote probe, polkit negative cases, unit hardening output, and cleanup proof.

- [ ] **Step 7: Run the complete quality gate**

Run: `go test -race ./... -count=1 && go vet ./... && go mod verify && shellcheck deploy/scripts/*.sh && tests/e2e/run.sh`

Expected: all unit/integration/e2e tests pass; the report contains timestamps, commands, hashes, logs, known limitations, and cleanup verification.

Partial: unit/integration/race/vet/gofmt/mod verify and the static deployment checks pass; the real-binary validation case passes. ShellCheck is unavailable, and Steps 2-6 (real services, UID/netns/polkit) remain deferred to an isolated authorized host.

- [x] **Step 8: Commit**

Run: `git add tests/e2e docs/phase1/ACCEPTANCE_REPORT.md && git commit -m "test: verify phase1 backend end to end"`

Partial acceptance evidence committed; full end-to-end and host-permission acceptance remains pending.

**Task 14A progress note (2026-10-31):** Environment check (read-only) found: pinned v26.10.21 binary present and hashed, port 10085 free, ports 8080/18080 owned by existing nginx/docker-proxy, no xray/netdock units, no `netdock` user, root shell, ShellCheck absent, nftables untouched. Approved decisions: inject a real child-process controller/identity through `bootstrap.NewAppWithDeps`, implement controlled `RESTART_CORE_DROP_ALL`, run NetDock as an independent test process, and run 14A as root in temporary directories. Implemented prerequisites: `RuntimeDeps` injection (production still defaults to systemd) and the drop-all revoke path (checkpoint excludes the user, the worker performs a controlled restart instead of `RemoveUser`, unknown restart results are resolved by the fresh observation). Unit tests cover the restart ordering and user state; the full real E2E matrix (login/logout, Trojan data transfer, 64 MiB ledger, epoch restart, deployment/rollback, crash/restart) has **not** been executed yet and is not counted as PASS. Task 14B remains plan-only; no host nftables/systemd/polkit changes were made.

**Runtime configuration decision (2026-10-31):** The missing Xray configuration-path mapping was resolved with a stable runtime file. `Store.RuntimePath(node)` and `Store.CurrentRuntimePath()` (`<store>/runtime/<node>.json` and `.../current.json`, mode 0600) are atomically written (temp, fsync, rename, directory fsync) by recovery checkpoints, release activations, rollback restores, and idempotent replays. The Xray unit must load `-c /var/lib/netdock/config/runtime/current.json`; `active/` and generation-manifest revision files remain immutable audit artifacts. The runtime model has tests; the E2E stages still have not been executed.

**Task 14A E2E-1 completion (2026-10-31):** Runtime consistency was hardened: `Store.RuntimeHash` exposes the digest Xray loads; an injected runtime-write failure rolls back the activation and a retry converges; external tampering changes the observed hash and deployment recovery refuses the unknown content without overwriting the archive; a revoked user is absent from the runtime file; deployment/recovery now compare the runtime hash. The isolated real-process stage E2E-1 passed with real NetDock and v26.10.21 Xray child processes (owner-verified PIDs, `ss`-proven listeners, admin CLI bootstrap, Secure-cookie login/CSRF/logout, live/ready 200, Xray-down readiness 503 with management login/read-only still available, SIGTERM graceful exit and port cleanup). E2E-2/3/4 remain unexecuted and are not counted as passing; Task 14B remains plan-only.

**Task 14A E2E-2 completion (2026-10-31):** The real Trojan/TLS user-lifecycle stage passed (24.03s) with NetDock and v26.10.21 Xray child processes: `REJECT_NEW` preserved the existing connection while rejecting the revoked credential on new connections; `RESTART_CORE_DROP_ALL` changed the Xray PID, broke the pre-restart connection, rejected the credential and removed it from `runtime/current.json`; SIGTERM released 10085 and both ephemeral ports. Two fixes were required and are covered by regressions: the operation worker waits up to 10s for the restarted API before its authoritative observation (an immediate read raced the reconnecting gRPC channel and every retry restarted the core again), and `xray run -test` candidates now keep a `.json` extension. After the functional PASS, the read-only review required E2E harness process-safety remediation: all test-cleanup and test-initiated signals now go through `Registry`, which re-verifies PID, exe, boot id, start ticks and boundary-safe work-directory argv ownership immediately before SIGTERM/SIGKILL, uses pidfd, and fails closed on any change or unreadable identity; the injected `netdock-e2e` supervisor now uses the same full identity/pidfd model for Start, Adopt, Stop and Restart (Adopt proves config/workdir ownership; Restart starts only after the old identity is terminated); graceful exit uses SIGTERM first and re-verified SIGKILL only after timeout; the DROP_ALL test compares full old/new identities; timeouts no longer count as connection termination. Registry/supervisor unit tests and the full gate were rerun successfully (26 tests, race included). The final blocking supervisor issue is fixed; Task 14A E2E-2 功能与 E2E harness 进程安全均已通过 Codex 只读复核。E2E-3/4 and Task 14B remain plan-only; no production VPS was contacted and no systemd, nftables, polkit or firewall change was made.

### Task 15: Documentation and Release Gate

**Files:**
- Modify: `PROJECT_CONTEXT.md`
- Modify: `docs/phase1/ARCHITECTURE_DESIGN.md`
- Create: `docs/operations/recovery.md`, `docs/operations/traffic-integrity.md`
- Create: `docs/phase1/RELEASE_CHECKLIST.md`

**Interfaces:**
- Produces: operator-facing recovery semantics and a binary release decision.
- Consumes: acceptance evidence from Task 14.

- [ ] **Step 1: Document actual state transitions and operator actions**

Explain DRIFTED versus IN_SYNC, checkpoint retry, DEGRADED recovery, complete/incomplete epoch, gap display, logical reset, and forced disconnect blast radius.

- [ ] **Step 2: Reconcile design claims with implemented evidence**

Every changed capability must link to its test/report; unresolved deviations remain explicit blockers rather than being silently edited away.

- [ ] **Step 3: Verify documentation and repository checks**

Run: `go test -race ./... -count=1 && go vet ./... && rg -n 'TODO|TBD|UNVERIFIED' docs/phase1 docs/operations PROJECT_CONTEXT.md`

Expected: tests/vet pass; each search hit is either removed or listed as a release blocker with an owner.

- [ ] **Step 4: Complete the release checklist and commit**

Run: `git add PROJECT_CONTEXT.md docs && git commit -m "docs: complete phase1 backend handoff"`

## Final Acceptance Gate

Phase 1 is complete only when all of the following are evidenced in `docs/phase1/ACCEPTANCE_REPORT.md`:

- Empty-database install and restart recovery pass on Ubuntu 24.04.
- Dynamic Trojan/VLESS user operations converge across DB, recovery config, and Xray runtime.
- No API-unreachable path can produce `IN_SYNC`.
- Immediate first traffic is counted; takeover and crash gaps are disclosed rather than guessed.
- Full publish and dynamic operations remain consistent under concurrency and stale-worker takeover.
- Invalid deployment rolls back; rollback failure enters DEGRADED and blocks mutations.
- Xray gRPC is reachable only by the NetDock service identity on loopback.
- NetDock is non-root and can restart only the fixed Xray unit.
- NetDock restart or crash does not stop existing Xray proxy connections.
- No Phase 2 UI, client, Agent, or SingBoxAdapter code has been introduced.
