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
