#!/usr/bin/env bash
# NetDock deployment security checks.
#
# --static (default): read-only assertions over the repository artifacts,
#   nft syntax checking (no rules are loaded) and systemd unit syntax
#   verification on a temporary copy with ExecStart substituted (the
#   development host does not carry the installed binary).
# --runtime: requires an isolated, explicitly authorized host
#   (NETDOCK_SECURITY_TESTS=1, root). It runs the read-only install check and
#   refuses to perform the functional UID/namespace/polkit tests here; those
#   belong to the isolated deployment acceptance (Task 14 / P1.8) and must
#   never run against production.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
readonly ROOT
readonly DEPLOY="${ROOT}/deploy"
readonly UNIT="${DEPLOY}/systemd/netdock.service"
readonly XRAY_DROPIN="${DEPLOY}/systemd/xray.service.d/10-netdock.conf"
readonly NFT_FILE="${DEPLOY}/nftables/netdock-api.nft"
readonly POLKIT_RULE="${DEPLOY}/polkit/50-netdock-xray.rules"
readonly PREFLIGHT="${DEPLOY}/scripts/xray-preflight.sh"
readonly INSTALL_CHECK="${DEPLOY}/scripts/install-check.sh"
readonly DOC="${ROOT}/docs/operations/ubuntu-24.04.md"

fail() { echo "FAIL: $*" >&2; exit 1; }
note() { echo "OK: $*"; }

require_file() {
  [[ -f "$1" ]] || fail "missing artifact: ${1#"${ROOT}/"}"
}

static_checks() {
  local file
  for file in "$UNIT" "$XRAY_DROPIN" "$NFT_FILE" "$POLKIT_RULE" "$PREFLIGHT" "$INSTALL_CHECK" "$DOC"; do
    require_file "$file"
  done
  note "all deployment artifacts exist"

  # The only Xray management endpoint anywhere in deploy/ must be the fixed
  # loopback tuple.
  local endpoints
  mapfile -t endpoints < <(grep -rhoE '([0-9]{1,3}\.){3}[0-9]{1,3}:[0-9]{2,5}' "$DEPLOY" | sort -u)
  (( ${#endpoints[@]} > 0 )) || fail "no Xray endpoint is declared"
  for endpoint in "${endpoints[@]}"; do
    [[ "$endpoint" == "127.0.0.1:10085" ]] || fail "unexpected network endpoint ${endpoint}"
  done
  note "only 127.0.0.1:10085 is referenced"

  # Only the reviewed units may be referenced.
  local units unit
  mapfile -t units < <(grep -rhoE '[A-Za-z0-9_.@-]+\.service' "$DEPLOY" | sort -u)
  for unit in "${units[@]}"; do
    case "$unit" in
      netdock.service|xray.service|nftables.service) ;;
      *) fail "unexpected unit reference: ${unit}" ;;
    esac
  done
  note "only reviewed systemd units are referenced"

  grep -q '^User=netdock$' "$UNIT" || fail "netdock.service must run as netdock"
  grep -q 'NFTSet=user:inet:netdock_acl:api_clients' "$UNIT" || fail "NFTSet registration is missing"
  grep -q '^NoNewPrivileges=yes$' "$UNIT" || fail "NoNewPrivileges is missing"
  grep -q '^ProtectSystem=strict$' "$UNIT" || fail "ProtectSystem=strict is missing"
  grep -q '^Requires=nftables.service$' "$XRAY_DROPIN" || fail "Xray must require nftables.service"
  grep -q '^After=nftables.service$' "$XRAY_DROPIN" || fail "Xray must start after nftables.service"
  grep -q '^ExecStartPre=+/usr/local/lib/netdock/xray-preflight.sh$' "$XRAY_DROPIN" \
    || fail "the Xray preflight guard is missing"
  grep -q 'runtime/current.json' "$XRAY_DROPIN" \
    || fail "the Xray runtime configuration path is not documented"
  note "units carry the reviewed identity and hardening"

  grep -q 'table inet netdock_acl' "$NFT_FILE" || fail "nftables table is missing"
  grep -q 'set api_clients' "$NFT_FILE" || fail "nftables set is missing"
  grep -q 'typeof meta skuid' "$NFT_FILE" || fail "the set must be typed by skuid"
  grep -q 'priority -10' "$NFT_FILE" || fail "the output hook priority is wrong"
  grep -q 'meta skuid @api_clients accept' "$NFT_FILE" || fail "the allow rule is missing"
  grep -q 'meta skuid != @api_clients reject' "$NFT_FILE" || fail "the fail-closed reject rule is missing"
  grep -q 'ip6 daddr ::1 tcp dport 10085 reject' "$NFT_FILE" || fail "the IPv6 loopback management port is not closed"
  note "nftables rules are fail-closed"

  grep -q 'subject.user === "netdock"' "$POLKIT_RULE" || fail "the polkit subject is not netdock"
  grep -q 'org.freedesktop.systemd1.manage-units' "$POLKIT_RULE" || fail "the polkit action is wrong"
  grep -q 'action.lookup("unit") === "xray.service"' "$POLKIT_RULE" || fail "the polkit unit is not fixed"
  grep -q 'action.lookup("verb") === "restart"' "$POLKIT_RULE" || fail "the polkit verb is not fixed"

  if grep -RqE --exclude=security-test.sh 'NOPASSWD[[:space:]]*:[[:space:]]*ALL|sudo[[:space:]]+ALL|subject\.user[[:space:]]*===[[:space:]]*"\*"' "$DEPLOY"; then
    fail "a wildcard privilege grant was found"
  fi
  if grep -Rq --exclude=security-test.sh 'systemctl' "$DEPLOY"; then
    fail "deployment artifacts must not shell out to systemctl"
  fi
  note "no wildcard privilege grant and no shell systemctl path"

  grep -q 'list table' "$PREFLIGHT" || fail "the preflight does not check the nft table"
  grep -q 'list set' "$PREFLIGHT" || fail "the preflight does not check the nft set"
  grep -q 'list chain' "$PREFLIGHT" || fail "the preflight does not check the nft chain"
  grep -q 'meta skuid @api_clients accept' "$PREFLIGHT" || fail "the preflight does not check the allow rule"
  grep -q 'meta skuid != @api_clients reject' "$PREFLIGHT" || fail "the preflight does not check the reject rule"
  grep -q 'expected exactly two IPv4 ACL rules' "$PREFLIGHT" || fail "the preflight does not reject extra IPv4 rules"
  grep -q 'ip6 daddr ::1 tcp dport 10085 reject' "$PREFLIGHT" || fail "the preflight does not check the IPv6 close"
  if grep -RqE --exclude=security-test.sh 'nft[[:space:]]+(add|delete|flush)|systemctl[[:space:]]+(start|stop|restart|enable|disable)' "$DEPLOY"; then
    fail "a deployment script modifies host state"
  fi
  note "preflight is fail-closed and scripts are read-only"

  if command -v shellcheck >/dev/null 2>&1; then
    shellcheck -x "$DEPLOY"/scripts/*.sh || fail "shellcheck reported problems"
    note "shellcheck passed"
  else
    echo "WARN: shellcheck is not installed; shell static analysis was skipped" >&2
  fi

  if command -v nft >/dev/null 2>&1; then
    nft -c -f "$NFT_FILE" || fail "nftables syntax check failed"
    note "nftables syntax check passed (rules were not loaded)"
  else
    echo "WARN: nft is not installed; nft syntax check skipped" >&2
  fi

  if command -v systemd-analyze >/dev/null 2>&1; then
    local tmp
    tmp="$(mktemp /tmp/netdock-unit.XXXXXX).service"
    # The development host does not have the installed binary; verify the
    # unit syntax with a harmless ExecStart substitution.
    sed 's|^ExecStart=.*|ExecStart=/bin/true|' "$UNIT" > "$tmp"
    if ! systemd-analyze verify --man=no "$tmp"; then
      rm -f "$tmp"
      fail "systemd unit syntax verification failed"
    fi
    rm -f "$tmp"
    note "systemd unit syntax verified (ExecStart substituted for the dev host)"
  else
    echo "WARN: systemd-analyze is not installed; unit syntax check skipped" >&2
  fi
}

runtime_checks() {
  [[ "${NETDOCK_SECURITY_TESTS:-0}" == "1" ]] || fail "set NETDOCK_SECURITY_TESTS=1 and run on an isolated authorized host"
  [[ "${EUID}" -eq 0 ]] || fail "runtime checks require root"
  require_file "$INSTALL_CHECK"
  bash "$INSTALL_CHECK"
  echo "NOTE: functional UID, network-namespace and polkit authorization tests are deferred to the isolated Task 14 acceptance" >&2
}

case "${1:---static}" in
  --static) static_checks ;;
  --runtime) runtime_checks ;;
  *) fail "usage: $0 [--static|--runtime]" ;;
esac
