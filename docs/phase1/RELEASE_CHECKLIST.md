# Phase 1 Release Checklist (2026-10-31)

## Release decision

**NO-GO — PHASE 1 CODE COMPLETE, RELEASE BLOCKED.**

All safe development, unit/integration/E2E work and Task 15 documentation are
complete. The release is blocked by Task 14B host-permission acceptance and by
the explicit items below. This checklist must not be used to claim Phase 1
complete or production-ready.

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
| 6 | Invalid deployment rolls back; rollback failure DEGRADED and blocks mutations | **PASS (matrix) / BLOCKED (true crash)** | Stage4 matrix PASS including DEGRADED blocking; true SIGKILL immediate lease recovery blocked |
| 7 | Xray gRPC reachable only by NetDock identity on loopback | **BLOCKED** | Task 14B UID/nft/polkit acceptance not executed |
| 8 | NetDock non-root, restart only fixed Xray unit | **BLOCKED** | Task 14B not executed |
| 9 | NetDock restart/crash does not stop existing Xray connections | **PARTIAL** | Graceful NetDock-only restart E2E-3 PASS; true SIGKILL immediate recovery blocked by stale lease |
| 10 | No Phase 2 UI/client/Agent/SingBoxAdapter code | **PASS** | Repository contains no Phase 2 implementation |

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

## Task 14B — BLOCKED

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

No host systemd/nftables/polkit/firewall/user changes were made.

## Other release blockers / limitations

- **True-crash immediate recovery**: after a real SIGKILL following a
  controlled restart, the persisted five-minute deployment lease blocks an
  immediate restart; deployment stays APPLYING and readiness is false. No
  ACTIVE is falsely reported. Requires a reviewed stale-lease takeover/liveness
  policy with fencing and audit.
- **Garbage PEM validation**: Xray v26 `run -test` accepts empty/plain/invalid
  PEM and mismatched cert/key pairs as OK. E2E covers unreadable paths only;
  arbitrary garbage rejection requires extending the validator.
- **Logical reset**: `traffic.CycleService` is implemented and unit-tested but
  has no HTTP/CLI production entry and is not a public Phase 1 interface.
- **VLESS/REALITY**: live VLESS E2E missing; REALITY is not implemented.
- **Step 2/3 E2E gaps** listed in the matrix above; unit/integration coverage is
  not counted as E2E.
- **DEGRADED operator recovery**: no explicit manual recovery endpoint; an
  operator must repair/redeploy as documented.
- **ShellCheck**: unavailable; deploy static check warns and skips shell
  static analysis. Install to an isolated location or record as a blocker.
- **OpenAPI**: readiness and revoke/DROP_ALL descriptions were corrected;
  DEGRADED/error mapping and response envelopes may still need a schema-complete
  pass.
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
| Task 14B tests | NOT RUN (BLOCKED) |
| ShellCheck | UNAVAILABLE (release blocker/limitation) |

## Cleanup / safety

- No production VPS contacted; no systemd/nftables/polkit/firewall/nginx/
  Docker changes.
- E2E used 0700 temp dirs, pinned Xray, ephemeral ports and fixed 10085 mutex;
  all signals via ProcessIdentity/pidfd; no pkill/killall.
- Final E2E runs released 10085 and ephemeral ports and left no test processes.
- Working tree is committed except documented untracked evidence; no push.

## Sign-off

Release owner: not assigned. Release decision: **NO-GO** until Task 14B and the
blockers above have evidence and explicit acceptance.
