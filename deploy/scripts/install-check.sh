#!/usr/bin/env bash
# Read-only installation verification for the NetDock deployment host. It
# never starts, stops or reconfigures a service and never modifies the
# firewall. Any missing or unsafe artifact is a hard failure.
set -euo pipefail

readonly CONFIG="/etc/netdock/config.json"
readonly DATA_DIR="/var/lib/netdock"
readonly KEYS_DIR="/var/lib/netdock/keys"
readonly BINARY="/usr/local/bin/netdock"
readonly PREFLIGHT="/usr/local/lib/netdock/xray-preflight.sh"
readonly UNIT_FILE="/etc/systemd/system/netdock.service"
readonly XRAY_DROPIN="/etc/systemd/system/xray.service.d/10-netdock.conf"
readonly POLKIT_RULE="/etc/polkit-1/rules.d/50-netdock-xray.rules"
readonly NFT="/usr/sbin/nft"

fail() { echo "install-check: $*" >&2; exit 1; }
ok() { echo "OK: $*"; }

[[ "${EUID}" -eq 0 ]] || fail "run as root (read-only checks)"
id netdock >/dev/null 2>&1 || fail "the netdock service user does not exist"

[[ -f "$CONFIG" ]] || fail "missing ${CONFIG}"
[[ "$(stat -c '%a %U' "$CONFIG")" == "600 netdock" ]] || fail "${CONFIG} must be 0600 owned by netdock"
[[ -d "$DATA_DIR" && -d "$KEYS_DIR" ]] || fail "the data or key directory is missing"
[[ -x "$BINARY" ]] || fail "missing executable ${BINARY}"
[[ -x "$PREFLIGHT" ]] || fail "missing preflight ${PREFLIGHT}"
[[ "$(stat -c '%U' "$PREFLIGHT")" == "root" ]] || fail "${PREFLIGHT} must be root-owned"
[[ -f "$UNIT_FILE" && -f "$XRAY_DROPIN" && -f "$POLKIT_RULE" ]] || fail "a unit or polkit rule is not installed"
ok "required users, directories, binaries and unit files exist"

shopt -s nullglob
keys=("$KEYS_DIR"/master.*.key)
shopt -u nullglob
(( ${#keys[@]} > 0 )) || fail "no master key files found in ${KEYS_DIR}"
for key in "${keys[@]}"; do
  [[ "$(stat -c '%a %U' "$key")" == "600 netdock" ]] || fail "${key} must be 0600 owned by netdock"
done
ok "master key files are permission-restricted"

[[ -x "$NFT" ]] || fail "nft is not installed"
"$NFT" list table inet netdock_acl >/dev/null 2>&1 || fail "nft table inet netdock_acl is not loaded"
"$NFT" list set inet netdock_acl api_clients >/dev/null 2>&1 || fail "nft set api_clients is missing"
chain="$("$NFT" list chain inet netdock_acl output)" || fail "the nft output chain is missing"
grep -q '127.0.0.1' <<<"$chain" || fail "the ACL does not target the fixed loopback tuple"
grep -q '10085' <<<"$chain" || fail "the ACL does not target the fixed management port"
grep -q 'meta skuid @api_clients accept' <<<"$chain" || fail "the allow rule is missing"
grep -q 'meta skuid != @api_clients reject' <<<"$chain" || fail "the fail-closed rule is missing"
ok "nftables ACL is loaded and fail-closed"

grep -q 'subject.user === "netdock"' "$POLKIT_RULE" || fail "the polkit subject is not netdock"
grep -q 'action.lookup("unit") === "xray.service"' "$POLKIT_RULE" || fail "the polkit unit is not fixed"
grep -q 'action.lookup("verb") === "restart"' "$POLKIT_RULE" || fail "the polkit verb is not fixed"
if grep -RqE 'NOPASSWD[[:space:]]*:[[:space:]]*ALL|subject\.user[[:space:]]*===[[:space:]]*"\*"' /etc/sudoers /etc/sudoers.d /etc/polkit-1 2>/dev/null; then
  fail "a wildcard privilege grant was found"
fi
ok "polkit grants only netdock restart of xray.service"

if grep -q 'xray_api_endpoint' "$CONFIG"; then
  mapfile -t endpoints < <(grep -oE '([0-9]{1,3}\.){3}[0-9]{1,3}:[0-9]{2,5}' "$CONFIG" | sort -u)
  for endpoint in "${endpoints[@]}"; do
    [[ "$endpoint" == "127.0.0.1:10085" ]] || fail "unexpected Xray endpoint ${endpoint}"
  done
fi
ok "the Xray management endpoint is the fixed loopback tuple"
echo "install-check: all read-only checks passed"
