# NetDock 恢复与一致性操作手册（Phase 1）

本文描述 Phase 1 后端在用户操作、配置发布、崩溃和重启后的恢复语义。它不替代
`docs/phase1/ARCHITECTURE_DESIGN.md`；如与代码冲突，以代码和验收证据为准，并登记
Release Checklist。

## 1. 四个状态维度

| 维度 | 权威来源 | 说明 |
|---|---|---|
| 期望状态 | SQLite `users` / `user_credentials` / `nodes.desired_generation` | 管理员意图；所有 mutation 的权威源 |
| Recovery revision | `config_revisions` + 不可变 revision 文件 + `runtime/current.json` | Xray 重启时加载的恢复配置 |
| 运行态 | Xray HandlerService / StatsService 的实时读取 | 只能通过 API 观察，不能从数据库推断 |
| 进程态 | `/proc` 的 PID、boot_id、start ticks + 探测 | 只用于 identity 与 health，不证明配置内容 |

`runtime/current.json` 的磁盘哈希只证明文件内容；**不证明运行中的 Xray 已加载该内容**。
Xray 只在进程启动时读取配置。部署恢复使用磁盘哈希判断 candidate/previous 哪一个已被
写入，随后必须重启并做健康检查；健康检查不通过不得报告 ACTIVE。

## 2. 用户业务状态与同步状态

- 业务状态：`ACTIVE`、`SUSPENDED`、`REVOKING`、`REVOKED`、`ERROR`。
- 同步状态：`PENDING`、`CHECKPOINTING`、`APPLYING_RUNTIME`、`VERIFYING`、
  `IN_SYNC`、`DRIFTED`、`ERROR`。
- `IN_SYNC` 是可证明状态：desired generation、recovery revision generation 与刚刚
  成功读取的 Xray 运行态必须一致。API 不可达、超时或读取不完整时只能保持/转为
  `DRIFTED`，绝不能根据历史缓存报告 `IN_SYNC`。
- 凭证内容无法从 Xray API 读回，`credential_verified` 只能是 `UNVERIFIABLE`；
  `IN_SYNC` 证明的是运行态存在性/generation，不是凭证内容一致。

## 3. Checkpoint、重试与崩溃边界

用户 operation 的顺序固定为：

```text
lease -> supersede stale -> checkpoint -> runtime mutation -> fresh observation -> fenced CAS
```

- checkpoint 失败：验证拒绝（desired 本身无效）是终态 `FAILED`；其他错误标记
  `RETRYABLE`/`DRIFTED`，按 5s 退避重试。启动恢复会重新 checkpoint 并 reconcile。
- checkpoint 必须先于 AddUser/RemoveUser/Replace；否则 Xray 重启可能复活已撤销凭证。
- 崩溃恢复按 `ARCHITECTURE_DESIGN.md` §6.6：未完成 operation 由新 owner 重新观察、
  幂等收敛；lease 过期后旧 worker 的 CAS 被拒绝，不能覆盖新 owner 的结果。
- fencing 只能守住 NetDock 自己派生的状态，无法撤销已派发给 Xray/systemd 的外部
  副作用；这类操作必须幂等并靠观察态对账收敛。

## 4. 配置发布状态机

实际状态（与数据库 CHECK 一致）：

```text
VALIDATING -> READY -> APPLYING -> VERIFYING -> ACTIVE
     |          |          |           |
     v          v          v           v
  REJECTED   REJECTED  ROLLING_BACK  ROLLING_BACK -> ROLLED_BACK
                          |                |
                          v                v
                       DEGRADED         DEGRADED
```

- 非终态：`VALIDATING`、`READY`、`APPLYING`、`VERIFYING`、`ROLLING_BACK`。
- 终态：`ACTIVE`、`ROLLED_BACK`、`REJECTED`、`DEGRADED`。
- 发布前校验候选；激活使用原子文件替换和 revision 记录；重启后做分层健康检查
  （进程、版本、API、StatsService、监听归属、TLS canary、运行态用户对账）。
- `APPLYING` 覆盖激活与重启；`ROLLING_BACK` 覆盖恢复文件与回滚重启。
- 任何失败都必须记录审计；回滚失败进入 `DEGRADED`，未知 runtime 内容不得被覆盖。
- `DEGRADED` 的 mutation 阻断行为以代码和 Release Checklist 为准；若尚未实现，
  必须列为 release blocker，不能把只读状态当作可继续发布。

## 5. 启动恢复顺序

```text
migrations
-> deployment recovery（只处理非终态 deployment）
-> Xray identity / core epoch
-> recovery checkpoint
-> full user reconcile
-> workers
-> HTTP listener；readiness 仅在 DB 可写且核心状态已知时为 true
```

恢复步骤的失败分层处理：必需步骤失败终止启动；核心相关步骤失败允许管理 API
以非 ready 状态启动，但不得伪造 `IN_SYNC` 或 ACTIVE。

## 6. 优雅关停与崩溃

顺序：停止 HTTP → 停止 workers → 最终采样（独立 3s 预算）→ 采样成功才
`CloseOrderly` → 关闭 gRPC/SQLite。NetDock 自身**不停止 Xray**；systemd 中两个
unit 相互独立。

- 最终采样失败/超时：epoch 保持 OPEN，下一次观察记录 INCOMPLETE/anomaly，不得
  误报 COMPLETE。
- NetDock 崩溃：Xray 与既有代理连接继续运行；重启后按 identity 与 desired 状态
  恢复，不得因 NetDock 崩溃主动断开代理连接。

## 7. 撤销模式与 blast radius

- `REJECT_NEW`（默认）：从 Xray runtime 移除凭据；已认证连接可能继续工作，新连接
  被拒绝。不得描述为立即选择性断开。
- `RESTART_CORE_DROP_ALL`：checkpoint 排除用户后重启整个 Xray，影响该节点全部连接，
  不只是目标用户。需要更高权限、二次确认和独立审计事件；Phase 1 的实现/审计现状
  见 Release Checklist。

## 8. 运维检查清单

1. 检查 `/health/live`、`/health/ready` 与 `/api/v1/runtime` 的 epoch integrity/gaps。
2. 检查 `users` 的 `stored_sync_state` 与当前 `sync_state`；readiness=false 时列表会
   将 IN_SYNC 显示为 UNKNOWN，这是真实性保护。
3. 检查 `deployments` 的最新非终态/终态；不要仅凭 `runtime/current.json` 哈希宣布
   发布成功。
4. 检查 `config_revisions`、`nodes.active_revision_id`、revision 文件与审计记录。
5. DEGRADED 时只进行只读诊断；解除前不得继续发布或修改用户。
6. 处理完成后重新验证协议、监听、StatsService 和运行态用户。

## 9. 已知限制

- 凭证内容不可验证（UNVERIFIABLE）。
- 逻辑 reset 目前只有内部 `traffic.CycleService`，没有 HTTP/CLI 入口；不作为
  Phase 1 公共接口，详见 `traffic-integrity.md` 与 Release Checklist。
- Task 14B 主机权限验收未执行；见 Release Checklist 的 BLOCKED 证据。
- 发布/崩溃矩阵的真实 E2E 覆盖状态以 `ACCEPTANCE_REPORT.md` 和 Release Checklist
  为准；单元/集成测试不得冒充 E2E。
