# NetDock on Ubuntu 24.04 - least-privilege deployment

This document describes the reviewed Phase 1 deployment on Ubuntu 24.04. It
does not authorize changes to an existing production host by itself.

## Identities and paths

- Service user: `netdock` (non-root). Xray keeps its own service identity.
- Binary: `/usr/local/bin/netdock`
- Configuration: `/etc/netdock/config.json`, mode `0600`, owner `netdock`
- Data: `/var/lib/netdock` (SQLite, revision files, `keys/`)
- Management API: loopback only (`http_listen` must be loopback). Put a TLS
  reverse proxy in front of it; never expose the API directly.
- Xray API: fixed `127.0.0.1:10085`; the loopback tuple is compiled in and
  cannot be changed by configuration or HTTP input.
- Xray runtime configuration: the upstream `xray.service` ExecStart must load
  `-c /var/lib/netdock/config/runtime/current.json`. Recovery checkpoints and
  release deployments atomically update that stable file (0600, temp+fsync+
  rename) and mirror it to `runtime/<node>.json`; revision files under
  `active/` and the generation manifests remain immutable audit artifacts.
  A restart therefore always loads the latest checkpointed desired state,
  including the removal of revoked users.

## Bootstrap

1. Create the `netdock` user and the directories above with restrictive
   permissions.
2. Generate a versioned master key in `/var/lib/netdock/keys` (mode `0600`,
   owner `netdock`) using the NetDock key tooling. A missing keyring refuses
   startup.
3. Write `/etc/netdock/config.json` with `data_dir`, `session_secret`
   (at least 32 bytes), optional `http_listen` (loopback), optional absolute
   `xray_binary_path` and `keys_dir`.
4. Create the first administrator from a secret source (never a flag or an
   environment variable; an interactive terminal uses hidden input):

   ```sh
   printf '%s\n' "$ADMIN_PASSWORD" | netdock admin create --username admin --config /etc/netdock/config.json
   ```

5. Install the repository artifacts:
   - `deploy/nftables/netdock-api.nft` into the host nftables configuration
     and load it before Xray; the empty set rejects all API access.
   - `deploy/systemd/netdock.service`, `deploy/systemd/xray.service.d/10-netdock.conf`,
     `deploy/polkit/50-netdock-xray.rules`, and
     `deploy/scripts/xray-preflight.sh` at the paths referenced by the units.
6. Run `deploy/scripts/install-check.sh` as root (read-only) and
   `deploy/scripts/security-test.sh --static` in the repository checkout.

## Access control

- `NFTSet=user:inet:netdock_acl:api_clients` registers the netdock UID in the
  nftables set. An empty set rejects every API connection (fail-closed).
  Only `127.0.0.1:10085` is filtered; other host traffic is untouched.
- Xray refuses to start when the table, set or the ACL rules are missing
  (`xray-preflight.sh`). The preflight only reads nftables state. **It is a
  point-in-time startup gate, not continuous enforcement**: a later
  `nft flush ruleset` or a reload that omits this fragment removes the
  protection while Xray keeps running. Persist the fragment in the host's
  nftables configuration, never reload with a bare flush, and re-run
  `install-check.sh` after any firewall change. Continuous tamper detection
  is deferred to the isolated acceptance.
- The ACL matches IPv4 `127.0.0.1:10085` and rejects IPv6 `::1:10085`
  explicitly; Xray never binds the IPv6 tuple. Other loopback aliases are
  not listeners for the fixed Xray endpoint. Root and any process holding
  `CAP_NET_ADMIN` can modify the rules or connect directly and are outside
  the UID ACL threat model.
- Docker manages its own iptables/nftables tables; the separate
  `inet netdock_acl` table does not conflict with Docker chains. A host-wide
  `nft flush ruleset` is the dangerous operation described above.
- The polkit rule is limited to subject `netdock`, action
  `org.freedesktop.systemd1.manage-units`, unit `xray.service`, verb
  `restart`. There is no sudo grant and no wildcard systemd permission.
- If the deployed polkit version cannot reliably distinguish the `verb`
  detail, do not widen the rule: replace it with a root-owned, zero-argument
  restart helper (per the architecture) before enabling deployment.
  **Status: the verb-detail restriction is not yet verified on a live
  polkit host; least-privilege acceptance remains open until the runtime
  restart/start/stop/kill tests pass on an isolated host.**

## Health and reverse proxy

- `/health/live` reports process liveness only and must be the endpoint used
  to decide whether the management listener stays reachable.
- `/health/ready` is informational (core process, observed allowed version,
  StatsService). It may be false while Xray is down; it never mutates stored
  sync state and must not be used to remove the management listener.
- Session cookies are `HttpOnly`, `SameSite=Strict`, `Path=/` and always
  `Secure` in the production composition. Terminate TLS at the proxy and do
  not rewrite or strip `Set-Cookie` attributes.
- `X-Forwarded-For` is not trusted. Behind a proxy the login rate limit is
  keyed by the proxy address, so administrators share that budget; this is
  deliberate anti-spoofing behavior.

## Deferred acceptance

The destructive/functional checks (UID allow-list behavior, network namespace
probes, empty-set rejection, missing-ACL startup failure, polkit
start/stop/kill denial) require an isolated authorized host with a real Xray
binary and must run there (Task 14 / P1.8). Do not run them against
production. The repository's `security-test.sh --runtime` performs only the
read-only install check and explicitly defers those tests.


## Task 14B blocked evidence (2026-10-31)

The current host is a KVM/QEMU development VM, not a proven dedicated disposable
acceptance host. It has 63 days uptime, 11 Docker containers, active
nginx/apache2/HAProxy/keepalived/MariaDB/PostgreSQL/Redis/BIND/NetBird/NFS,
126 TCP listeners, and root/password SSH. No snapshot, tested restore path or
out-of-band console evidence was found; `/etc/nftables.conf` contains
`flush ruleset`; there are no `netdock`/`xray` units and no NetDock polkit rule.
The harness explicitly refuses host-permission tests.

Task 14B remains BLOCKED until a different dedicated disposable Ubuntu 24.04
host, a tested snapshot/restore procedure, an out-of-band console, explicit
authorization, a complete cleanup plan and an implemented 14B harness are
provided. No systemd/nftables/polkit/firewall/user change was made.
