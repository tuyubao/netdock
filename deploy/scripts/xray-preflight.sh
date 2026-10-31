#!/usr/bin/env bash
# Fail-closed Xray preflight. Runs as root via ExecStartPre=+ and refuses to
# start Xray unless the reviewed nftables table, set and both ACL rules exist.
# It only reads state; it never modifies the firewall.
set -euo pipefail

readonly NFT="/usr/sbin/nft"
readonly TABLE="inet"
readonly TABLE_NAME="netdock_acl"

fail() { echo "xray-preflight: $*" >&2; exit 1; }

[[ -x "$NFT" ]] || fail "nft is not available at ${NFT}"
"$NFT" list table "$TABLE" "$TABLE_NAME" >/dev/null 2>&1 || fail "table ${TABLE} ${TABLE_NAME} is missing"
"$NFT" list set "$TABLE" "$TABLE_NAME" api_clients >/dev/null 2>&1 || fail "set api_clients is missing"
"$NFT" list chain "$TABLE" "$TABLE_NAME" output >/dev/null 2>&1 || fail "chain output is missing"
chain="$("$NFT" list chain "$TABLE" "$TABLE_NAME" output)" || fail "the output chain is unreadable"

grep -q 'ip daddr 127.0.0.1 tcp dport 10085 meta skuid @api_clients accept' <<<"$chain" \
  || fail "the allow rule for 127.0.0.1:10085 is missing"
grep -q 'ip daddr 127.0.0.1 tcp dport 10085 meta skuid != @api_clients reject' <<<"$chain" \
  || fail "the fail-closed reject rule is missing"
exit 0
