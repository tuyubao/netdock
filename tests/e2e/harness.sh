#!/usr/bin/env bash
# Isolated end-to-end harness. It never modifies host services, firewall,
# systemd or existing proxy configuration. It requires an explicitly
# authorized run (NETDOCK_E2E=1) and a pinned Xray binary. Host-permission
# tests (nftables UID probes, netns, polkit) are refused here and must run
# only on a dedicated isolated acceptance host.
set -euo pipefail

readonly ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
readonly BINARY="${NETDOCK_XRAY_BINARY:-}"

fail() { echo "e2e: $*" >&2; exit 1; }
on_exit() {
  local status=$?
  if [[ -n "${WORKDIR:-}" && -d "$WORKDIR" ]]; then
    rm -rf "$WORKDIR"
  fi
  exit "$status"
}
trap on_exit EXIT INT TERM

[[ "${NETDOCK_E2E:-0}" == "1" ]] || fail "refusing to run: set NETDOCK_E2E=1 for an approved isolated run"
[[ -n "$BINARY" && "$BINARY" == /* && -x "$BINARY" ]] || fail "NETDOCK_XRAY_BINARY must be an absolute executable path"
if [[ "${NETDOCK_E2E_HOST_PERMISSIONS:-0}" == "1" ]]; then
  fail "host-permission tests are not implemented in this harness; run them only on an authorized isolated acceptance host"
fi

WORKDIR="$(mktemp -d /tmp/netdock-e2e.XXXXXX)"
chmod 700 "$WORKDIR"
export NETDOCK_E2E_WORKDIR="$WORKDIR"
export NETDOCK_XRAY_BINARY="$BINARY"

if command -v ss >/dev/null 2>&1; then
  ss -ltn >"$WORKDIR/listeners.before" 2>/dev/null || true
fi

if command -v python3 >/dev/null 2>&1; then
  read -r http_port xray_port < <(python3 - <<'PY'
import socket
socks = []
ports = []
for _ in range(2):
    s = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    s.bind(("127.0.0.1", 0))
    ports.append(s.getsockname()[1])
    socks.append(s)
print(ports[0], ports[1])
for s in socks:
    s.close()
PY
)
  export NETDOCK_E2E_HTTP_PORT="$http_port"
  export NETDOCK_E2E_XRAY_PORT="$xray_port"
fi

cd "$ROOT"
go test -tags e2e ./tests/e2e/cases -count=1 -timeout 10m -v

echo "e2e: isolated checks finished; work directory cleaned on exit"
