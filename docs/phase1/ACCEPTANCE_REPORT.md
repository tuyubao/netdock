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

| Item | Status |
|---|---|
| E2E-1 real NetDock/Xray, bootstrap, login/logout, readiness, graceful shutdown, cleanup | **PASS** |
| Runtime consistency (hash, failure, crash convergence, tamper, revoked user) | **PASS** (unit tests) |
| Real-binary renderer `run -test` | **PASS** |
| E2E-2 user lifecycle/Trojan/64 MiB | **NOT EXECUTED** (not counted as PASS) |
| E2E-3 traffic/epoch restart | **NOT EXECUTED** |
| E2E-4 deployment/rollback/crash | **NOT EXECUTED** |
| Task 14B host permissions | **NOT EXECUTED** |

ShellCheck remains unavailable. No host nftables/systemd/polkit changes were made.
