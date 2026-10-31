# Phase 1 Task 14 acceptance report (partial, 2026-10-31)

## Environment

- Development VM, no VPS access.
- No nftables rules loaded, no systemd/polkit changes, no production service
  touched.
- Pinned Xray binary supplied via `NETDOCK_XRAY_BINARY`:
  `/tmp/netdock-task6-xray.YqIof1/extracted/xray`
  (v26.10.21, binary SHA-256 `a27e3f95ab6ce270956d0cecd32eda4686a811afc71c64a6a734a3dede14883e`).
- The harness creates a 0700 temporary work directory, snapshots listeners,
  and removes the directory on exit. It starts no Xray service and opens no
  listener.

## Executed

```sh
go test ./... -count=1
go test -race ./internal/... -count=2
go test -race ./tests/integration -count=2
go vet ./... && gofmt -l . && go mod verify
bash deploy/scripts/security-test.sh --static
NETDOCK_E2E=1 NETDOCK_XRAY_BINARY=<pinned> bash tests/e2e/run.sh
```

Results:

- All Go unit/integration/race checks pass.
- Static deployment checks pass (fixed endpoint/unit names, no wildcard
  grants, read-only scripts, nft syntax via `nft -c` without loading rules,
  systemd unit syntax with `ExecStart` substituted because the dev VM lacks
  the installed binary).
- Real-binary case `TestPinnedXrayAcceptsTheRenderedConfiguration` passes:
  the pinned v26.10.21 binary reports the expected version and accepts the
  actual renderer output (generated throwaway certificate, Trojan+TLS,
  loopback listener; validation only).

## Not executed / mandatory before release

These require a dedicated, explicitly authorized isolated acceptance host;
they must not run against this development VM or the production VPS:

1. Real UID allow-list behavior (NetDock succeeds; `nobody`/other UID
   rejected), network-namespace/remote probe rejection, empty-set rejection,
   missing-nft-table startup refusal and recovery after restoring rules.
2. Polkit runtime authorization: restart succeeds; start/stop/kill and other
   units denied; ordinary users denied. The verb-detail restriction is
   unverified; if not enforceable, the root-owned zero-argument helper must
   replace the rule before acceptance.
3. User lifecycle with a real Xray service (stream preservation, REJECT_NEW,
   forced drop-all, recovery-config restore), traffic accuracy (64 MiB,
   restarts, logical reset), deployment failure/rollback matrix, crash
   recovery at every persisted boundary, and the five required regressions.
4. Unit hardening output and ACL cleanup proof on the deployment host.

## Known limitations

- ShellCheck is not installed on the development VM.
- The ACL preflight is a point-in-time startup gate; a later nftables flush
  or reload can remove it. Continuous enforcement/tamper detection is an
  open deployment acceptance item.
- Root/`CAP_NET_ADMIN` are outside the UID ACL threat model.
- Docker uses separate tables; a host-wide `nft flush ruleset` is the
  dangerous operation.

## Task 14A E2E-1 execution (2026-10-31)

Command (exit 0):

```sh
NETDOCK_E2E=1 NETDOCK_XRAY_BINARY=/tmp/netdock-task6-xray.YqIof1/extracted/xray \
  go test -tags e2e ./tests/e2e/cases -run TestStage1 -count=1 -v -timeout 5m
```

Evidence from the passing run:

- xray pid=1459022, exe `/tmp/netdock-task6-xray.YqIof1/extracted/xray` (SHA-256 `a27e3f95…4883e`), configured with `<workdir>/data/config/runtime/current.json` (cmdline verified).
- netdock pid=1459015, exe `<workdir>/netdock-e2e`, HTTP port 41575, business port 45699; workdir 0700, `t.TempDir` cleanup.
- Listener ownership proven with `ss -ltnp`: `:10085` owned by the Xray pid, `:41575` by the NetDock pid.
- `live=200 {"status":"live"}`; `ready=200 {"ready":true}`.
- Login 200 with `HttpOnly; Secure; SameSite=Strict` session cookie; authenticated `me=200`, `inbounds=200`; `logout=204`; `me after logout=401`.
- Xray stopped: `ready=503`; login while Xray down 200; `inbounds while Xray down=200` (authenticated read-only management remains available).
- SIGTERM: NetDock pid gone; ports 10085 and 41575 released; cleanup passed.
- Runtime consistency unit tests: runtime hash equals published content; injected runtime-write failure does not activate and a retry converges; tampering changes the observed hash and deployment recovery refuses to trust it; a revoked user is absent from the runtime file.
- Deployment recovery now compares the runtime hash (tampered runtime → DEGRADED without overwriting the archive).

## Task 14A E2E-2 execution (2026-10-31)

Command (exit 0):

```sh
NETDOCK_E2E=1 NETDOCK_XRAY_BINARY=/tmp/netdock-task6-xray.YqIof1/extracted/xray \
  go test -tags e2e ./tests/e2e/cases -run '^TestStage2TrojanUserLifecycle$' \
  -count=1 -v -timeout 5m
```

Result: **PASS** (24.03s). Evidence from the passing run:

- Real NetDock pid=1526516 and Xray pid=1526523/1527142 (pinned v26.10.21);
  ephemeral HTTP/business ports, fixed loopback API port 10085.
- Trojan TLS authentication and echo succeeded for alice; `REJECT_NEW`
  preserved the existing connection's data path and rejected a new
  connection with the revoked credential.
- `RESTART_CORE_DROP_ALL` changed the Xray process identity
  (1526523 → 1527142), broke the pre-restart connection, rejected the
  revoked credential on a new connection, and `runtime/current.json`
  excluded the revoked bob credential.
- SIGTERM graceful exit; ports 10085 and both ephemeral ports released.

**Root cause found and fixed during this run.** After a controlled restart,
the worker observed the runtime immediately through the gRPC channel that had
been created for the previous Xray process. The restarted process was already
listening, but the channel was still reconnecting, so the observation failed
with `core: unavailable` and the user stayed `REVOKING`/`DRIFTED`. Every retry
then restarted Xray again (5s backoff), so the API was torn down before it
could be observed. `OperationWorker` now waits up to 10s for
`ListRuntimeUsers` to answer after a drop-all restart before the authoritative
observation; a timeout remains retryable. Regression test
`TestDropAllWaitsForTheRestartedCoreAPI` fails without the fix and passes with
exactly one restart.

A second defect surfaced while validating the real-binary path: the candidate
file passed to `xray run -test -c <path>` had no extension, and Xray infers
the format from the extension. Candidates now keep a `.json` suffix
(`TestPrepareNamesTheCandidateWithAJSONExtension`).

## Task 14A E2E-2 security cleanup remediation (2026-10-31)

The functional PASS was not accepted for commit while the E2E harness still
signalled PIDs outside the verified-identity boundary. Remediation:

- The old `stopOwned` cleanup in Stage 1 and the direct SIGTERM/SIGKILL
  cleanup in Stage 2 are removed. Every test-cleanup and test-initiated
  signal now goes through `Registry`.
- `ProcessIdentity` stores PID, executable, boot id, start-time ticks and the
  test work directory. `Signal(SIGTERM|SIGKILL)` re-reads and compares every
  field and re-proves ownership immediately before sending the signal. The
  work-directory proof parses NUL-separated argv and requires an argument
  equal to the work directory or inside its subpath; a prefix-only sibling
  such as `/tmp/x/work-sibling` cannot satisfy `/tmp/x/work`. A pidfd opened
  before the re-check pins the process instance, so a PID reused after
  verification cannot receive the signal. Unreadable, incomplete or changed
  identities fail closed; a zombie or reaped process is never signalled.
- `Registry.Terminate` sends SIGTERM through the registered identity, waits
  for the timeout, then re-verifies the same identity and sends SIGKILL. The
  E2E grace path asserts the termination signal was SIGTERM.
- The injected `netdock-e2e` supervisor is now on the same model. `Start`
  registers the full identity immediately and proves the config argument;
  `Stop` sends SIGTERM and timeout SIGKILL only through the registered
  identity and pidfd, failing closed when it is missing or changed; `Adopt`
  establishes the full identity and proves the config/work-directory ownership
  instead of checking only the executable; `Restart` starts only after the old
  identity is confirmed terminated and registers a new full identity.
- The DROP_ALL test keeps the full old and new `ProcessIdentity` values and
  asserts the PID and start ticks changed while the executable, boot id and
  work directory stayed equal; PID equality alone is not accepted.
- The pre-restart connection assertion now fails on a nil read or a timeout.
  Only an explicit termination error (EOF, reset, broken pipe or an
  equivalent) proves the connection was dropped.
- Registry unit tests cover matching identity, changed start ticks, executable,
  boot id and work directory, unregistered PIDs, zombie and reaped processes,
  cleanup refusal, boundary-safe workdir matching, and SIGTERM → timeout →
  SIGKILL. Supervisor unit tests cover Start/Stop identity changes,
  SIGTERM-timeout SIGKILL, Restart producing a different full identity, and
  Adopt rejecting a process outside the test workdir.

Verification (all commands exit 0; logs and the command/exit-code summary are
in `/tmp/netdock-e2e-supervisor-identity-verify/`):

| Gate | Command | Result |
|---|---|---|
| Unit/integration | `go test ./... -count=1` | PASS |
| Race (internal) | `go test -race ./internal/... -count=2` | PASS |
| Race (integration) | `go test -race ./tests/integration -count=2` | PASS |
| Race (supervisor/registry) | `go test -race ./tests/e2e/supervisor -count=2` | PASS |
| Vet | `go vet ./...` and `go vet -tags e2e ./tests/e2e/...` | PASS |
| Formatting | `gofmt -l .` | PASS (no files) |
| Modules | `go mod verify` | PASS |
| Registry/supervisor unit tests | `go test -tags e2e ./tests/e2e/supervisor -count=1 -v` | PASS (26 tests) |
| E2E-1 | Stage 1 real process lifecycle | PASS 17.64s, termination=SIGTERM |
| E2E-2 | Stage 2 Trojan user lifecycle | PASS 22.58s, termination=SIGTERM |

Stage 2 evidence from the final run: the Xray identity changed from
pid=1659703 / start ticks 544752272 to pid=1660256 / start ticks 544753727,
while the executable, boot id and work directory stayed equal; the old
connection ended with an explicit `EOF`; the revoked credential was rejected
on a new connection; NetDock (pid=1659696) exited with termination=SIGTERM;
ports 10085 and the ephemeral ports were released; no test processes remained.
**Task 14A E2E-2 功能与 E2E harness 进程安全均已通过 Codex 只读复核。**

Boundaries preserved: no production VPS was contacted and no systemd,
nftables, polkit or firewall change was made.

| Item | Status |
|---|---|
| E2E-1 real NetDock/Xray, bootstrap, login/logout, readiness, graceful shutdown, cleanup | **PASS** |
| Runtime consistency (hash, failure, crash convergence, tamper, revoked user) | **PASS** (unit tests) |
| Real-binary renderer `run -test` | **PASS** |
| E2E-2 user lifecycle/Trojan (REJECT_NEW, RESTART_CORE_DROP_ALL, runtime exclusion) | **PASS — Task 14A E2E-2 功能与 E2E harness 进程安全均已通过 Codex 只读复核** |
| E2E-2 64 MiB traffic accuracy | **PASS** (E2E-3 A) |
| E2E-3 traffic/epoch restart | **PASS** (A–D; commit `99db971`) |
| E2E-4 deployment/rollback/DEGRADED | **PASS (Phase 1.1)** — deployment matrix and seeded crash recovery PASS; true SIGKILL immediate lease recovery PASS (`TestStage4TrueCrashLeaseRecovery`, 29.58s, 2026-10-31); malformed/mismatched PEM is rejected by the TLS preflight (see Phase 1.1 section) |
| DEGRADED blocks later mutations | **PASS** (E2E-4) |
| Logical reset / usage cycle public entry | **LIMITATION — internal CycleService only, no HTTP/CLI entry; unit-tested, not counted as E2E** |
| Task 14B host permissions | **BLOCKED — host is not a proven disposable VM and has no snapshot/console evidence** |

ShellCheck remains unavailable. No host nftables/systemd/polkit changes were made.


## E2E-3 execution (2026-10-31, isolated development VM)

Command: `NETDOCK_E2E=1 NETDOCK_XRAY_BINARY=/tmp/netdock-task6-xray.YqIof1/extracted/xray go test -tags e2e ./tests/e2e/cases -run '^TestStage3TrafficLedgerAndEpochLifecycle$' -count=1 -v -timeout 15m` — **PASS** (68.6s).

- A: exactly 67,108,864 bytes sent/received each direction; StatsService and
  `usage_ledger` 67,108,864 each; `KNOWN_ZERO_NEW_USER`; no gap.
- B: graceful NetDock-only restart kept the Xray identity; downtime traffic
  2,097,152/方向 was ledgered once; the same epoch was reopened; cursor
  69,206,016/方向; no gap.
- C: Xray restart while NetDock was down produced a new identity and a new
  `DISCOVERED` epoch; the new process's 3,145,728/方向 first counter became an
  `UNKNOWN_TAKEOVER` baseline with no ledger delta; a `COLLECTOR_PAUSED` gap
  ran from the old last sample to the new epoch open; subsequent 2,097,152/方向
  was ledgered once; `StatsService = new-epoch ledger + unledgered baseline`.
- D: repeated samples with unchanged counters appended nothing; idempotency
  keys were unique; NetDock/Xray restart replay did not duplicate.
- `usage_cycles` had 0 rows because no production logical-reset entry exists;
  no direct SQL was used to fake the reset acceptance.
- Safety: no direct cursor/ledger/epoch/gap writes; all signals through the
  verified Registry/supervisor and pidfd; 10085 serialized; cleanup released
  all ports and left no processes.

## E2E-4 execution (2026-10-31, isolated development VM)

Command: `go test -tags e2e ./tests/e2e/cases -run '^TestStage4' -count=1 -v -timeout 15m` — **PASS** (80.3s for the three Stage4 tests).

PASS coverage: baseline ACTIVE publish; 401/403/400 contracts; invalid
`tls_json`; unreadable certificate path → REJECTED/VALIDATION_FAILED without
restart; bind failure → ROLLED_BACK/HEALTH_FAILED with previous runtime
restored; untrusted canary certificate → ROLLED_BACK with the canary layer
failing; corrupted previous revision → DEGRADED/ROLLBACK_REVISION_UNVERIFIED
without overwriting unknown content; DEGRADED blocks publish and all five user
mutations while read-only APIs remain available; persistence consistency and
no double ACTIVE. Seeded persisted-state recovery covers VALIDATING, READY,
APPLYING-before-activation, activation-interior, VERIFYING and ROLLING_BACK,
with audit/revision immutability checks.

Previously reported blockers, resolved in Phase 1.1 (2026-10-31):

1. True SIGKILL after a real controlled restart: deployment leases now carry
   the owning process identity (boot id, pid, start ticks). A successor may
   replace a live-TTL lease only after proving that exact process is gone;
   legacy/unverifiable owners remain protected until TTL expiry.
   `TestStage4TrueCrashLeaseRecovery` PASS (29.58s): the dead owner is fenced,
   the new owner takes over and the deployment converges immediately; it does
   not misreport ACTIVE. Commit `bc4b489`.
2. Malformed PEM: the command validator now reads the candidate's TLS
   certificate/key files and requires `tls.X509KeyPair` to succeed before the
   pinned binary runs. Invalid PEM and mismatched pairs are rejected with a
   generic report (no contents/paths). Unit tests
   `TestCommandValidatorRejectsInvalidAndMismatchedTLSMaterialBeforeXray`
   and the real-binary `TestCommandValidatorDoesNotLeakTLSPaths` PASS; Stage 4
   still covers the unreadable-path rejection. Commit `bc4b489`.

Seeded-state recovery remains reported separately and is not misrepresented
as true crash convergence.


## Phase 1.1 management API acceptance (2026-10-31, isolated development VM)

Scope: the six Phase 1.1 tasks in
`docs/superpowers/plans/2026-10-31-phase1.1-management-api.md`. Xray remains
pinned to `v26.10.21` (SHA-256
`a27e3f95ab6ce270956d0cecd32eda4686a811afc71c64a6a734a3dede14883e`).

### Delivered

1. **Inbound management** (`internal/inbound`, `/api/v1/inbounds`):
   create/update/delete with the node DESIRED_WRITE lease, fencing token and
   exact desired-generation increments; optimistic `revision`; tag/listener
   uniqueness; reference protection (an inbound with user credentials returns
   `INBOUND_IN_USE`); TLS is a controlled reference resolved inside `tls_dir`
   with path traversal, symlink escape and certificate/key pairing rejection.
   No request can supply a file path, command, unit or gRPC endpoint.
2. **Draft, validation, revision detail, rollback**
   (`/api/v1/config/draft`, `/validate`, `/revisions/{id}`, `/rollback`):
   262144-byte, UTF-8, unique-key, single-object, depth-bounded draft; NetDock
   semantic checks plus pinned `xray run -test`; revision detail has no
   `content_path`; a selected historical RELEASE revision is re-verified and
   re-validated and deployed as a new controlled deployment through the normal
   restart/health/fencing/rollback/audit path. Missing desired users/inbounds
   yield `ACTIVE_WITH_DESIRED_DRIFT` rather than a false in-sync claim.
3. **Operator recovery and system state**
   (`/api/v1/runtime/restart`, `/runtime/reconcile`,
   `/operations/{id}/retry`, `/system/status`, `/workers`): fixed injected
   controller only; DEGRADED/open-deployment conflicts; UNKNOWN restart
   outcomes return HTTP 503 with the observed result; retry only for
   RETRYABLE/FAILED operations at the current generation; status separates
   readiness, SQLite, core process/identity/version/StatsService, deployment,
   traffic epoch/gaps and workers; version verification is fail-closed.
4. **Audit and traffic reporting** (`/audit-logs`, `/traffic/series`,
   `/traffic/ranking`, `/traffic/export.csv`): bounded filters/pagination/time
   range; ledger-only sums (no estimation or zero-filling); explicit epoch
   integrity/anomaly and gaps with truncation flags; CSV formula-injection
   neutralization and integrity/gap columns.
5. **RBAC** (`admins` plus login/me roles): OWNER/ADMIN/VIEWER via migration
   `0006_admin_roles.sql` (default OWNER, forward-compatible migration prefix
   test); role resolution from SQLite per request; VIEWER read-only; ADMIN
   cannot manage administrators; only OWNER can; the last active OWNER cannot
   be deleted or demoted (transactional, concurrent test); admin mutations are
   audited without passwords/hashes.
6. **Contract**: `openapi/phase1.yaml` documents all 38 registered routes and
   a route/OpenAPI consistency test fails on either a missing or a phantom
   route.

### Evidence

| Gate | Command | Result |
|---|---|---|
| Unit/integration | `go test ./... -count=1` | PASS |
| Race (internal) | `go test -race ./internal/... -count=2` | PASS |
| Race (integration) | `go test -race ./tests/integration -count=2` | PASS |
| Vet | `go vet ./...` and `go vet -tags e2e ./tests/e2e/...` | PASS |
| Formatting | `gofmt -l .` | PASS (empty) |
| Modules | `go mod verify` | PASS |
| Diff hygiene | `git diff --check` | PASS |
| Deployment static | `bash deploy/scripts/security-test.sh --static` | PASS (ShellCheck unavailable) |
| OpenAPI routes | `TestOpenAPIDocumentsEveryRouteAndNoPhantomRoute` | PASS (38 routes) |
| Pinned Xray validation | `NETDOCK_XRAY_BINARY=... go test ./internal/core/xray -run 'PinnedXray|DoesNotLeakTLSPaths|InvalidAndMismatched'` | PASS |
| E2E Stage 1 | real NetDock/Xray lifecycle, login/readiness/SIGTERM | PASS 17.71s |
| E2E Stage 2 | Trojan user lifecycle, REJECT_NEW, DROP_ALL | PASS 22.66s |
| E2E Stage 3 | 64 MiB ledger, restart, takeover/gaps | PASS 68.91s |
| E2E Stage 4 matrix | deployment/rollback/DEGRADED + seeded crash recovery | PASS 33.42s / 29.63s |
| E2E Stage 4 true SIGKILL | immediate dead-lease takeover | PASS 29.58s (final rerun) |
| E2E Stage 5 management API | inbound CRUD, draft pinned validation, deploy, rollback, restart, reconcile, retry, RBAC, audit/traffic | PASS 23.54s (final rerun) |

Stage 5 command:

```sh
NETDOCK_E2E=1 NETDOCK_XRAY_BINARY=/tmp/netdock-task6-xray.YqIof1/extracted/xray \
  go test -tags e2e ./tests/e2e/cases -run '^TestStage5ManagementAPI$' -count=1 -v -timeout 15m
```

Stage 5 evidence highlights: system status reported core `26.10.21`,
version-verified, StatsService available and six supervised workers; inbound
creation returned references only; deployment made the new listener live
(`xray pid` changed); revision detail had no path; rollback to rev1 closed the
new listener and returned `ACTIVE_WITH_DESIRED_DRIFT`; the referenced seed
inbound delete returned `INBOUND_IN_USE`; the retried operation converged to
`SUCCEEDED` at generation 4; the raw draft was accepted by pinned
`xray run -test`; viewer mutation returned 403.

### Remaining limitations / VPS release gates

- **Task 14B remains BLOCKED** and is now explicitly a VPS release gate:
  host systemd/nftables/polkit UID allow-list, non-root restart-only
  authorization, namespace/remote rejection, empty-set fail-closed, hardening
  and cleanup evidence on a dedicated authorized acceptance host. It does not
  block Phase 1.1 application development.
- Live VLESS E2E is still missing; REALITY is not implemented.
- ShellCheck is unavailable on the development VM.
- Logical traffic reset remains internal (`traffic.CycleService`), not a
  public API.
- The E2E harness identity registration now retries the /proc read briefly
  after process start; the verified-identity/pidfd safety checks are unchanged.
- No production VPS was contacted; no host systemd/nftables/polkit/firewall/
  Docker/nginx change was made; tests used temporary directories, ephemeral
  ports and the pinned Xray binary only.
