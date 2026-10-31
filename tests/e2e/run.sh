#!/usr/bin/env bash
# Entry point for the isolated Task 14 acceptance. See harness.sh for the
# safety contract (no host service/firewall changes, cleanup traps).
set -euo pipefail
exec "$(dirname "${BASH_SOURCE[0]}")/harness.sh" "$@"
