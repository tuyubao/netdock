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
- Xray refuses to start when the table, set or either ACL rule is missing
  (`xray-preflight.sh`). The preflight only reads nftables state.
- The polkit rule is limited to subject `netdock`, action
  `org.freedesktop.systemd1.manage-units`, unit `xray.service`, verb
  `restart`. There is no sudo grant and no wildcard systemd permission.
- If the deployed polkit version cannot reliably distinguish the `verb`
  detail, do not widen the rule: replace it with a root-owned, zero-argument
  restart helper (per the architecture) before enabling deployment.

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
