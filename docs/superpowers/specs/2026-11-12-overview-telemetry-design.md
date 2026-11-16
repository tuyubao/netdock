# Overview Telemetry Design

## Intent

The overview is the control-plane summary for one management service and all registered Agent nodes. It must not silently treat the first Agent as the management host or require the browser to assemble a snapshot from many node-scoped requests.

## Goals

- Show global node, active-user, inbound, and selected-range traffic totals.
- Show CPU, memory, disk, and current network throughput of the management host.
- Show one row per Agent with inbound count/types, advertised IP, host resources, one-minute proxy bandwidth, and online state.
- Show one row per user with one-minute proxy bandwidth, used/quota traffic, inbound types, assigned-node count, and expiry.
- Return the complete view from one authenticated endpoint.
- Keep older Agents wire-compatible; unavailable telemetry is explicit.

## Non-goals

- The overview does not select a single Agent.
- It does not expose secrets or host interface names.
- It does not claim Agent NIC throughput; Agent/user bandwidth is proxy traffic from the ledger.
- It does not add automatic table refresh.

## Approach

The selected approach is a server-side aggregate endpoint plus optional Agent heartbeat telemetry. Browser-side fan-out was rejected because it is slow and produces inconsistent snapshots. Treating the first Agent as the current node was rejected because it is incorrect in a multi-node control plane.

`GET /api/v2/overview?since_ms=&until_ms=` returns global totals, management-host telemetry, node summaries, and user summaries. Agent polls carry an optional host snapshot. Control stores the latest snapshot and exposes it only while it is fresh enough to be meaningful. Management-host bandwidth is sampled from non-loopback network counters; Agent and user bandwidth is the most recent one-minute proxy-traffic average.

## Data and compatibility

- `PollRequest.host` is optional and does not change the command schema version.
- Host snapshots contain observation time, CPU percentage, memory and disk used/total, and cumulative network receive/transmit bytes.
- Control persists one latest snapshot per node. Rates are calculated from consecutive cumulative samples and clamped to non-negative values.
- Old Agents remain online and show unavailable resource cells until upgraded.
- The management host is always sampled locally by Control. No Agent is implicitly designated as the management node.

## UI

The page contains four global cards, four management-resource cards, a full node-status table, and a full user-status table. Missing values render as an em dash. Online state is green. The selected range affects total traffic and user used traffic; current bandwidth always uses the latest complete minute.

## Error behavior

The endpoint rejects invalid or oversized ranges. A missing telemetry sample is represented as unavailable rather than failing the entire response. Database or aggregation failures return the existing normalized API error format.
