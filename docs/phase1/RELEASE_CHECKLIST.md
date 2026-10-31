# Phase 1 Release Checklist (2026-10-31)

## Release decision

**NO-GO — PHASE 1 + PHASE 1.1 CODE COMPLETE; VPS RELEASE STILL BLOCKED.**

Phase 1 and the Phase 1.1 management API are implemented and verified on the
isolated development VM, including the real-pinned-Xray Stage 5 management API
E2E and true-SIGKILL lease takeover. This checklist does not claim production
readiness: the remaining blocker is Task 14B, now explicitly the **VPS
pre-release host-permission acceptance**, plus the residual items below.

Xray: `v26.10.21`, SHA-256
`a27e3f95ab6ce270956d0cecd32eda4686a811afc71c64a6a734a3dede14883e`.

## Final Acceptance Gate

| # | Gate item | Status | Evidence / blocker |
|---|---|---|---|
| 1 | Empty-database install and restart recovery on Ubuntu 24.04 | **BLOCKED** | Task 14B host acceptance not runnable on this development VM; no install/restart evidence |
| 2 | Dynamic Trojan/VLESS operations converge across DB, recovery config and runtime | **PARTIAL** | Trojan: E2E-2 PASS, E2E-3 restart/traffic PASS. VLESS: renderer/unit only, no live VLESS E2E; REALITY not implemented |
| 3 | No API-unreachable path can produce IN_SYNC | **NOT VERIFIED E2E** | Readiness masking and worker observation are unit-tested; real API-blocked user-list E2E missing |
| 4 | Immediate first traffic counted; takeover/crash gaps disclosed, not guessed | **PASS** | E2E-3 A–D; `UNKNOWN_TAKEOVER`, `COLLECTOR_PAUSED`, no fabricated delta |
| 5 | Publish and dynamic operations consistent under concurrency and stale-worker takeover | **PARTIAL** | Unit/integration fencing and race tests PASS; real two-process stale-worker E2E missing |
| 6 | Invalid deployment rolls back; rollback failure DEGRADED and blocks mutations | **PASS** | Stage4 matrix PASS including DEGRADED blocking; true SIGKILL immediate lease recovery PASS (`TestStage4TrueCrashLeaseRecovery`, 29.58s) |
| 7 | Xray gRPC reachable only by NetDock identity on loopback | **BLOCKED** | Task 14B UID/nft/polkit acceptance not executed |
| 8 | NetDock non-root, restart only fixed Xray unit | **BLOCKED** | Task 14B not executed |
| 9 | NetDock restart/crash does not stop existing Xray connections | **PASS (lease) / PARTIAL (live stream)** | Graceful NetDock-only restart E2E-3 PASS; true SIGKILL lease recovery PASS; a live proxy stream through a NetDock SIGKILL is not separately measured (Xray is independent and was observed alive) |
| 10 | No Phase 2 UI/client/Agent/SingBoxAdapter code | **PASS (committed tree)** | No Phase 2 implementation is committed. An untracked `web/` directory appeared in the working tree during the session and was deliberately not committed, modified or deleted by this work |

## Task 14 step matrix

| Step | Status | Notes |
|---|---|---|
| 1 harness / isolated ports | **PASS** | `tests/e2e/harness.sh`, Stage1–4 |
| 2 Trojan/VLESS stream preservation, REJECT_NEW, DROP_ALL, restart restore | **PARTIAL** | Trojan REJECT_NEW/DROP_ALL/restore PASS E2E-2/3; AddUser-while-open and blast-radius second user not E2E; VLESS live E2E missing; REALITY not implemented |
| 3 five regressions | **PARTIAL** | Immediate first sample and gaps PASS E2E-3; checkpoint-failure+restart, AddUser+publish race, API-unreachable IN_SYNC and collector-pause+Xray-crash are unit/integration only; counter reset unit-only; stale-worker integration-only; NetDock crash independence partial |
| 4 deployment failure/rollback/crash matrix | **PARTIAL** | Stage4 matrix and seeded recovery PASS; true SIGKILL immediate recovery BLOCKED; garbage PEM content validation BLOCKED; DEGRADED has no explicit operator recovery API |
| 5 64 MiB, restarts, logical reset | **PARTIAL** | 64 MiB/NetDock restart/Xray restart PASS E2E-3; logical reset internal CycleService only, no HTTP/CLI entry; not counted as E2E |
| 6 Task 14B host ACL/polkit | **BLOCKED** | See below |
| 7 complete quality gate | **PARTIAL** | Go/race/vet/gofmt/mod/deploy-static/Stage1–4 PASS; ShellCheck unavailable; Task 14B tests not run |

## Task 14B — VPS pre-release host-permission acceptance (not a Phase 1.1 development blocker)

Read-only evidence: KVM/QEMU Ubuntu 24.04.3 VM, 63 days uptime, 11 Docker
containers, active nginx/apache2/HAProxy/keepalived/MariaDB/PostgreSQL/Redis/
BIND/NetBird/NFS, 126 TCP listeners, SSH root/password login, no snapshot or
out-of-band console evidence, `/etc/nftables.conf` contains `flush ruleset`,
no `netdock`/`xray` units, no polkit NetDock rule. The harness explicitly
refuses host-permission tests.

Unblock conditions:

1. Explicit authorization for a different isolated, dedicated, disposable
   Ubuntu 24.04 acceptance host and maintenance window.
2. Hypervisor identity/attestation plus a tested snapshot restore procedure.
3. An out-of-band console path independent of guest networking/systemd.
4. Evidence that no unrelated/production services exist.
5. A complete cleanup/restore plan for units, netdock user, nft table,
   polkit rule, data, DB and rules.
6. An implemented 14B host-permission harness (current harness refuses it).

Required 14B matrix: loopback-only `ss`; nft counters/rule identity; NetDock UID
allowed; `nobody`/other UID denied; netns/remote denied; empty set fail-closed;
missing table refuses Xray start; restoring rules restores start; non-root
NetDock restart-only fixed unit; start/stop/kill/other units denied; ordinary
users denied; polkit detail behavior or zero-argument helper; hardening output;
cleanup proof.

Task 14B does not block Phase 1.1 application development or its acceptance on
the development VM. It must pass on a dedicated, explicitly authorized
disposable Ubuntu 24.04 VPS before any production deployment.

No host systemd/nftables/polkit/firewall/user changes were made.

## Other release blockers / limitations

- **True-crash immediate recovery — FIXED**: deployment leases now carry the
  process identity; a proven-dead owner can be replaced immediately while
  legacy/unverifiable owners stay protected. Stage 4 true-SIGKILL PASS.
- **Garbage/mismatched PEM — FIXED**: the TLS preflight validates the
  candidate certificate/key pair with `tls.X509KeyPair` before the pinned
  binary; invalid PEM and mismatched pairs are rejected. Unit and real-binary
  tests PASS.
- **Logical reset**: `traffic.CycleService` is implemented and unit-tested but
  has no HTTP/CLI production entry and is not a public Phase 1 interface.
- **VLESS/REALITY**: live VLESS E2E missing; REALITY is not implemented.
- **Step 2/3 E2E gaps** listed in the matrix above; unit/integration coverage is
  not counted as E2E.
- **DEGRADED operator recovery**: a verified manual rollback now exists and can
  resolve DEGRADED; restart/reconcile/retry remain blocked and return the
  truthful conflict until the node is resolved.
- **ShellCheck**: unavailable; deploy static check warns and skips shell
  static analysis. Install to an isolated location or record as a blocker.
- **OpenAPI**: `openapi/phase1.yaml` now documents all 38 registered routes
  (Phase 1 + 1.1) and a route-consistency test rejects a missing or phantom
  route.
- **Task 13 Steps 6/7**: live host permission/network-namespace checks remain
  blocked with Task 14B.

## Quality gates executed

Evidence: `/tmp/netdock-final-verify/` (`summary-unit.txt`, `summary-e2e.txt`,
`deploy-static.log`).

| Command | Result |
|---|---|
| `go test ./... -count=1` | PASS |
| `go test -race ./... -count=1` | PASS |
| `go vet ./...` and `go vet -tags e2e ./tests/e2e/...` | PASS |
| `gofmt -l .` | PASS (empty) |
| `go mod verify` | PASS |
| `git diff --check` | PASS |
| `bash deploy/scripts/security-test.sh --static` | PASS, ShellCheck warning |
| Stage 1 E2E | PASS 17.53s |
| Stage 2 E2E | PASS 22.38s |
| Stage 3 E2E | PASS 68.60s |
| Stage 4 E2E (3 tests) | PASS 80.25s; true-crash lease and PEM items recorded BLOCKED |
| Task 14B tests | NOT RUN (VPS release gate) |
| ShellCheck | UNAVAILABLE (release blocker/limitation) |
| Phase 1.1 OpenAPI route consistency | PASS (38 routes) |
| Phase 1.1 pinned Xray/TLS preflight tests | PASS |
| Phase 1.1 Stage 5 management API E2E | PASS 23.54s (final rerun) |
| Phase 1.1 true SIGKILL lease recovery | PASS 29.58s (final rerun) |
| Phase 1.1 race gates (`internal` and integration, count=2) | PASS |

## Cleanup / safety

- No production VPS contacted; no systemd/nftables/polkit/firewall/nginx/
  Docker changes.
- E2E used 0700 temp dirs, pinned Xray, ephemeral ports and fixed 10085 mutex;
  all signals via ProcessIdentity/pidfd; no pkill/killall.
- Final E2E runs released 10085 and ephemeral ports and left no test processes.
- Working tree is committed except documented untracked evidence; no push.

## Sign-off

Release owner: not assigned. Release decision: **NO-GO** for the VPS until
Task 14B and the residual items above have evidence and explicit acceptance.
Phase 1.1 backend development is complete; no `git push` was performed.
