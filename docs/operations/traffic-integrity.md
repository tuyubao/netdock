# NetDock 流量完整性与账本操作手册（Phase 1）

本文说明 `core_epochs`、`traffic_cursors`、`usage_ledger`、`traffic_gaps` 与
`usage_cycles` 的语义、可证明性和限制。流量账本只记录可观测增量，不估算不可观测
流量。

## 1. 数据来源与口径

- Xray StatsService 只读：counter 名称形如
  `user>>><runtime_key>>>traffic>>>(uplink|downlink)`，值为该进程生命周期的累计字节。
- 采集器从不调用 StatsService reset；用户 reset 只通过新的 usage cycle 表达。
- 统计的是代理 payload，不含 TCP/IP/TLS 线缆开销。Phase 0.5 与实际 E2E 均确认
  64 MiB 应用 payload 对应 uplink/downlink 各 67,108,864 字节，误差 0。
- `runtime_key` 形如 `nd:<ULID>`，经 `user_credentials.runtime_key` 映射到用户；无
  对应凭证的 counter 记录为 gap，不伪造 ledger。

## 2. 采样与事务

- 采集周期 5s；第一次采样发生在启动后的第一个 tick，不是启动瞬间。
- `ApplySample` 在一个 IMMEDIATE 事务中完成：counter 分类、cursor 前进、ledger
  插入（delta>0）、gap 记录、`core_epochs.last_sampled_at_ms` 更新。
- `idempotency_key = sha256(node|epoch|runtime_key|direction|before|after)`；重复
  窗口不会重复入账。相同 counter 重复采样不产生 ledger。
- 5s 只是**采集器持续健康时**的名义窗口；长时间暂停、API 不可达或进程重启时，
  必须使用持久化的 `last_sampled_at_ms` 和实际 gap，不能推断精确窗口。

## 3. Cursor baseline 与 Epoch

Baseline kinds：

- `KNOWN_ZERO_NEW_USER`：新用户 AddUser 前写入零 cursor，首个 counter 全额入账。
- `KNOWN_ZERO_NEW_EPOCH`：新内核进程 counter 从零开始。
- `CONTINUOUS`：同进程/同 epoch 继续使用持久 cursor。
- `UNKNOWN_TAKEOVER`：接管既有 runtime user 且无 cursor；当前值为基线，delta=0，
  记录 `UNKNOWN_TAKEOVER_BASELINE` gap，不把接管前流量归入当前账期。

Epoch identity 为 PID + boot_id + 原始 start ticks（另有 process_started_ms/uptime
展示字段）：

- 同一 identity 的 NetDock 重启：重开同一 epoch，保留 cursor，停机期间增量只入账
  一次，不产生 gap。
- 新 identity（Xray 重启）：不复制旧 cursor。NetDock 停机期间发生的重启产生新
  `DISCOVERED` epoch，旧 epoch 记录 `COLLECTOR_PAUSED` 停机 gap；首次 counter 建立
  `UNKNOWN_TAKEOVER` 基线。
- Counter 倒退：关闭旧 epoch 为 `INCOMPLETE/COUNTER_RESET`，记录 gap；替换 epoch
  采用**保守基线**（不把不可证明的首次值计入 ledger）。这是与架构文档某处
  “从零全额记账”表述的已知偏差，按保守原则保留。
- `integrity_status`：`OPEN`/`COMPLETE`/`INCOMPLETE`；INCOMPLETE 必须有 anomaly
  reason。`anomaly_reason` 的取值见 schema；`COLLECTOR_PAUSED` 是 `traffic_gaps`
  reason，不是 epoch anomaly。

## 4. Gap 语义

`traffic_gaps` 是历史事实，只追加，不删除/更新（除停机 gap 的结束时间由创建时写入）：

| reason | 含义 |
|---|---|
| `UNKNOWN_TAKEOVER_BASELINE` | 接管既有 counter，基线前流量不可归因 |
| `API_UNAVAILABLE` | 采样时 API 不可达 |
| `COLLECTOR_PAUSED` | 采集器停止期间（含 NetDock 停机期间 core 重启）不可观测 |
| `UNGRACEFUL_EXIT` | 非正常退出/identity 变化且无最终采样 |
| `COUNTER_RESET` | counter 倒退，旧值不可解释 |

停机 gap 的 `started_at_ms` 等于旧 epoch 的持久最后采样时间，`ended_at_ms` 等于新
epoch 的 open 时间；其他 gap 可能保持 open-ended。不得用估算流量填平 gap。

## 5. 逻辑 reset 与 quota

- 设计：逻辑 reset 关闭当前 `usage_cycles` 行并以累计使用量作为新 cycle 的
  `baseline_bytes`；不 reset StatsService counter，不删除 ledger。
- 实现：`internal/traffic.CycleService.EnsureOpen/ResetLogical` 已实现并有单元测试；
  **目前没有 HTTP/CLI 生产入口**，Phase 1 公开 API 不包含 usage reset。E2E-3 没有
  通过直接写库伪造该验收；Release Checklist 将“无公开入口”登记为范围限制/待办，
  而不是 Phase 1 Final Acceptance Gate 的 PASS 证据。
- Quota 只在统计可靠性策略批准后执行；Phase 1 不承诺 exact hard quota。已有连接在
  配额拒绝后可能继续工作，除非选择 `RESTART_CORE_DROP_ALL`。

## 6. 崩溃与恢复

| 事件 | 结果 |
|---|---|
| NetDock 正常关停 | 最终采样成功后 epoch COMPLETE；同 identity 重启重开，cursor 连续 |
| NetDock 崩溃（Xray 不变） | epoch 保持 OPEN；同 identity 恢复，cursor 连续，停机累计可计数 |
| Xray 正常重启（NetDock 停机） | 新 DISCOVERED epoch，不复制 cursor；COLLECTOR_PAUSED gap；UNKNOWN_TAKEOVER 基线 |
| Xray 崩溃/非正常退出 | 旧 epoch INCOMPLETE/UNGRACEFUL_EXIT（或 API_UNAVAILABLE），gap 从最后采样开始 |
| 采集中断 + 崩溃 | 使用持久 `last_sampled_at_ms` 作为 gap 起点，不按 5s 推断 |
| 重复采样/重放 | idempotency key 与 cursor CAS 保证不重复；相同 counter 不产生 ledger |

## 7. API 可见性

`GET /api/v1/runtime?node_id=...` 返回 readiness、最新 epoch（reason/integrity/
anomaly/opened/last_sampled/closed）和最新 gap（reason/started/ended/last counter）。
它不声称绝对计费级无损；完整 ledger/cursor 查询目前通过只读 SQLite 验收，不对外
提供 HTTP 接口。

## 8. E2E-3 证据（已执行）

- 64 MiB：sent/received 各 67,108,864；StatsService 与 ledger 各方向 67,108,864；
  cursor baseline `KNOWN_ZERO_NEW_USER`，无 gap。
- NetDock-only restart：Xray identity 不变；停机流量 2,097,152/方向；cursor
  69,206,016/方向；同 epoch 重开，无 gap。
- Xray restart while NetDock down：新 identity；新进程首次 3,145,728/方向，建立
  `UNKNOWN_TAKEOVER` cursor 与 gap，ledger 不变；后续 2,097,152/方向入账；
  `COLLECTOR_PAUSED` gap 从旧 last sample 到新 epoch open。
- 重复采样窗口无新增 ledger；idempotency key 唯一。

## 9. 1 GB VPS 与实现限制

- E2E 使用 64 KiB 复用缓冲，不分配 64 MiB 多份副本；真实服务端流量采集只读 counter。
- SQLite 为权威账本；不把 Xray 内存 counter 当永久账本。
- 已知偏差：lazy zero-cursor seeding；counter reset 后 replacement epoch 无进程
  identity（保守基线）；同 identity 关闭 epoch 的重开；`config_sha256` 未写入。
- Task 14B（主机 ACL/polkit）未执行，见 Release Checklist；不得据此宣称流量路径
  已受主机级保护。
