# NetDock Phase 2 收尾与 Phase 3/4 验收报告

日期：2026-11-01（UTC）  
环境：开发 VM（Ubuntu 24.04，Xray-core `v26.10.21` 隔离二进制）；未连接生产 VPS；未修改宿主 systemd、nftables、polkit、nginx、防火墙或生产证书。  
代码提交：`71dbc31`（Phase 4 数据面与控制台）、`316bacd`（Phase 4A/4B）、`4e3a3ce`（3D）、`1b4887e`（3C）、`0254c91`（3B）、`654c8b6`（3A）、`ee4f4fc`（Phase 2 收尾）、`1a2c59c`（Phase 2 控制台）、`fa99e43`/`4a27875`/`c3b3f44`（Phase 1.1 安全加固）；后续修复提交 `4a4a7d0`（control v1 deprecation）与 `ae2a027`（最终模式/健康页/迁移测试修复）。

## 1. 状态总览

| 阶段 | 状态 | 说明 |
|---|---|---|
| Phase 2 Web Console | 开发 VM 收尾完成 | 页面与真实 API 对齐；RBAC/CSRF/401/403/加载/错误/空状态已修复；生产构建通过；真实后端冒烟通过 |
| Phase 3A 订阅 | 完成 | HMAC token、轮换/吊销/过期、公共端点限流、四种格式、审计、UI |
| Phase 3B 策略 | 完成 | 到期/配额、全局 cycle、gap=`INDETERMINATE`、幂等 worker、API/UI |
| Phase 3C 监控 | 完成 | 事件去重/ACK/恢复、签名 webhook + SSRF 防护、Dashboard/事件页、Agent 心跳事件 |
| Phase 3D 诊断 | 完成 | 固定 DNS/TCP/TLS/Xray probe/canary、受控目标、10s 超时、并发限制 |
| Phase 4A 节点/enrollment/mTLS | 完成 | control/agent/standalone 模式、独立 Agent CA、一次性 token、证书签发/轮换/吊销、独立 TLS 1.3 listener |
| Phase 4B 命令协议/journal | 完成 | 加密命令队列、长轮询、fencing、租约、去重、UNKNOWN 恢复、fail-closed 校验 |
| Phase 4C 现有能力接入 | 完成（有边界） | 远程配置发布/回滚、用户对账、重启、诊断、观察；真实 Xray 软件级 E2E 通过 |
| Phase 4D 流量同步 | 完成 | 幂等 `(node,epoch,sequence)` 批次、有界缓存、补传、序列/溢出 gap |
| Phase 4E 多节点 API/UI | 完成（有边界） | v2 节点/资源读取、远程动作 202、节点选择器、节点页、v1 deprecation headers；入站 v2 写仍通过 v1 兼容层 |
| Phase 4F 升级与综合 E2E | 部分完成 | 原地升级准备与冻结检查 PASS；单真实 Xray Agent + 第二协议 Agent E2E PASS；两真实 Xray Agent 需 VPS 双机验收；SIGKILL 端到端未执行（租约/journal 恢复有单元测试） |

## 2. Phase 2 收尾证据

审核并修复的实际问题：

1. 入站编辑提交了不可变 `protocol` 字段，触发严格解码 400；已移除并增加创建时节点作用域。
2. VIEWER 会请求 OWNER/ADMIN-only 原始草稿并看到 mutation 按钮；现在不请求草稿、隐藏全部写控件，服务端仍返回 403 兜底。
3. 新标签页丢失 CSRF（仅 sessionStorage）导致写操作失败；后端增加非 HttpOnly、SameSite=Strict 的 `netdock_session_csrf` cookie，退出时清除。
4. 401 不回到登录页；现在全局 401 清理本地会话并回到登录。
5. 补齐用户/流量/版本/事件/诊断/节点页的 loading、empty、error、retry 状态；增加发布入口与远程 202 提示。
6. 浅色 Cloudflare 风格、中英双语、桌面优先、基础响应式断点保留；未添加手机专项实现。

冒烟（隔离端口、临时目录、真实后端进程）：

```text
/tmp/netdock-p2-smoke.sh        -> PHASE2_SMOKE_PASS
/tmp/netdock-3a-smoke.sh        -> PHASE3A_SMOKE_PASS
```

验证了登录、Secure/HttpOnly session cookie、CSRF cookie、VIEWER 403、入站创建/编辑、用户创建、订阅创建/轮换/吊销、四种格式、公共 404 一致性。

## 3. Phase 3 功能与证据

### 3A 订阅

- `subscription_tokens` 只存 HMAC；明文 token/URL 仅在创建/轮换返回一次。
- 公共 `/api/v1/subscriptions/public/:token`：无 session、`no-store`、`noindex`、IP/token 双限流；未知/过期/吊销/非 ACTIVE 统一 404。
- 编码器共享 `SubscriptionProfile`：Trojan/VLESS 标准链接、NetDock JSON、sing-box JSON、Clash Meta YAML。
- 只使用显式 `advertised_host`/`advertised_port`/`server_name`；缺失时省略并给 warning，绝不推断 `0.0.0.0`。
- 测试：`internal/subscription`、`internal/api/subscriptions_test.go`、真实后端冒烟。

### 3B 到期与配额

- `expiry_action`/`quota_action`（`NONE`/`SUSPEND`），全局 usage cycle 聚合。
- 重叠 `traffic_gaps` 或 `INCOMPLETE` epoch → `INDETERMINATE`，不自动停用、不估算。
- `policy_actions` 唯一触发键 + CAS 状态；并发 worker 只暂停一次；失败有界重试。
- 测试：`internal/policy`（并发、阈值、gap、跨周期、重启幂等）、`internal/api/policies_test.go`。

### 3C 监控与事件

- `monitor_events` OPEN/ACKNOWLEDGED/RESOLVED；fingerprint 部分唯一索引；恢复后再次发生产生新事件。
- 核心、worker、deployment、traffic gap、Agent 心跳信号；HTTP 存活不作为核心健康。
- 可选 webhook：HMAC-SHA-256(timestamp.body)，密钥 keyring 加密；仅 https；拒绝 loopback/私网/链路本地/CGNAT/元数据地址；连接时重新解析 DNS；禁重定向；超时/重试/响应体上限。
- 测试：`internal/monitoring`（去重/ACK/恢复、并发、SSRF、签名、重试、secret 加密）、API tests。

### 3D 诊断

- 固定 `DNS_RESOLVE`、`TCP_CONNECT`、`TLS_HANDSHAKE`、`XRAY_API_PROBE`、`PROTOCOL_CANARY`。
- 目标来自节点/入站配置；请求只含 kind 与 node/inbound ID；10 秒超时、并发 4；结果归一化、无凭据。
- 测试：`internal/diagnostic`（本地 TLS/TCP、失败、跨节点拒绝、busy）、`internal/api/diagnostics_test.go`。

## 4. Phase 4 功能与证据

### 4A 模式、CA、enrollment、mTLS

- `netdock standalone|control|agent enroll|agent run`；bare 命令等价 standalone。
- 专用 Agent CA（ECDSA P-256，10 年，私钥 keyring 加密）与入站 TLS 完全分离。
- 一次性 enrollment token 只存 HMAC；CSR 必须含唯一 `netdock://node/<node_id>` URI SAN，拒绝额外 SAN；证书 24h、ClientAuth、绑定 node ID。
- 独立 Agent listener 最低 TLS 1.3，直接终止 mTLS；管理 API 仍 loopback。
- 证书轮换与吊销立即生效；吊销节点后新连接拒绝。
- 证据：`internal/control/control_test.go`、`server_test.go`（真实 TLS 1.3、TLS1.2 拒绝、无客户端证书拒绝、吊销拒绝）、真实 E2E。

### 4B 命令协议与 Agent journal

- 命令封闭集合 6 类；ULID、schema version、generation、单调 fencing、deadline、canonical payload SHA-256。
- 命令 payload/result 用 keyring 加密存储；每节点最多一个 LEASED/RUNNING。
- 租约 30s；过期 LEASED/RUNNING → UNKNOWN，不自动重投；PENDING 过期 → FAILED。
- Agent 本地 SQLite journal：命令 ID 去重、fencing 拒绝、payload/result 加密、RUNNING 崩溃恢复为 UNKNOWN（不重放非幂等动作）。
- 测试：`internal/control/commands_test.go`、`internal/agent/store_test.go`、`internal/agent/runner_test.go`、`agentproto` fuzz seeds。

### 4C 远程配置/用户/重启/诊断

- Control 渲染节点无关模板（TLS 只写裸引用）；canonical compact + SHA-256。
- `APPLY_CONFIG`：Agent 解析受控引用、拒绝绝对路径/点段/分隔符/逃逸、本地 `tls_dir` 解析、证书/私钥配对、pinned `xray run -test`、原子替换、受控重启、分层健康检查、失败恢复 previous 并复检；复检失败 DEGRADED。
- `RECONCILE_USERS`：先写 recovery config 再动态 Add/Remove/Replace；不删除非 `nd:` 用户；重新观察运行态后报告 verified。
- Control 只在 Agent 报告 healthy/verified 且 digest 匹配后把 deployment/operation 标 ACTIVE/SUCCEEDED。
- 证据：`internal/agent/executor_test.go`、`internal/control/remote_test.go`、真实 E2E（真实 pinned Xray 发布、重启、健康检查、用户对账 IN_SYNC）。

### 4D 流量同步

- Agent 每 5s 采样累计 counter，`(node_id, agent_epoch_id, sequence)` 幂等批次；离线有界缓存。
- 缓存溢出插入 `AGENT_CACHE_OVERFLOW` gap marker；Control 序列跳号写 `AGENT_SEQUENCE_GAP`；旧 epoch/乱序 fail closed；重复批次不重复入账。
- Control 复用 `EpochManager` + `ApplySample` 写 append-only ledger；首次未知 counter 记 `UNKNOWN_TAKEOVER_BASELINE`，不把接管前流量归入账期。
- 证据：`internal/agent/traffic_test.go`、`internal/control/traffic_test.go`、真实 E2E 中 Agent 经 mTLS 上传批次并落库。

### 4E 多节点 API/UI

- `/api/v2/nodes` CRUD、enrollment token、证书、命令历史；OWNER 管理节点身份，ADMIN 普通远程操作，VIEWER 只读。
- 节点作用域读：`/status`、inbounds、users、revisions、traffic series/ranking/CSV、events、diagnostics；跨节点 ID 返回 404。
- 远程 mutation：config deploy/rollback、restart/observe/reconcile、diagnostic 统一 202 + command/deployment ID；前端节点页显示命令历史。
- 节点选择器驱动 Dashboard、入站、用户、流量、配置、事件、诊断、健康页；节点页展示 agent 状态、证书、enrollment、命令。
- control 模式 `/api/v1` 返回 `Deprecation`、`Sunset`、`Link` 头；standalone 不加。
- 证据：`internal/api/node_scope_test.go`、E2E 双节点隔离/吊销、Web 生产构建。
- 边界：v2 入站写尚未提供；入站 desired-state 写通过 v1 兼容层，随后由 v2 config deploy 应用到 Agent。**这是 4E 的已知差距。**

### 4F 原地升级与综合 E2E

- `netdock upgrade prepare --config <control> --token-out <file>`：迁移 schema、写 `standalone_frozen`、为原 node ID 生成一次性 enrollment token；不创建新节点、不删除数据。
- standalone 检测 frozen 后拒绝启动，避免双写。
- 升级检查（隔离 DB）PASS：node ID/inbound/audit 保留、token 0600、standalone 拒绝启动。日志：`/tmp/netdock-upgrade-check.log`。
- 综合软件 E2E（`tests/integration/control_agent_e2e_test.go`，真实 pinned Xray）：
  - 一个 Control + 真实 Xray Agent + 第二个 mTLS 协议 Agent（fake executor）；
  - 真实 APPLY_CONFIG 重启/健康检查/ACTIVE；用户 reconcile → IN_SYNC；节点作用域隔离；第二 Agent 错节点/吊销证书拒绝；Agent 真实 traffic 批次上传；
  - 连续运行 2 次 PASS；`-race` PASS。
- 未完成：两个真实 Xray Agent 同 VM 由于固定 `127.0.0.1:10085` 冲突，需 VPS 双机验收；Control/Agent 进程 SIGKILL 端到端未执行（租约过期 → UNKNOWN、journal RUNNING → UNKNOWN 有单元测试）。

## 5. 数据库迁移

`0007_encrypt_config_drafts.sql`、`0008_api_idempotency.sql`、`0009_subscriptions.sql`、`0010_policies_monitoring.sql`、`0011_agents.sql`、`0012_agent_commands.sql`、`0013_command_contexts.sql`、`0014_agent_traffic.sql`。

全部前向迁移；`internal/database/migrate_test.go` 校验表/索引集合；Phase 1.1 前缀测试继续通过。

## 6. API / OpenAPI

- OpenAPI 50+ 路由与 Gin 路由由 `TestOpenAPIDocumentsEveryRouteAndNoPhantomRoute` 双向校验。
- 新增 `/api/v2` 节点、enrollment、证书、命令、部署、restart/observe/reconcile、diagnostics、节点作用域读取与用户操作。
- v1 保持 standalone 兼容；control 模式返回 deprecation 头。
- 公开订阅端点无 security scheme。

## 7. 前端

- 登录、Dashboard、节点、入站、用户、订阅、策略、流量、配置/Revision、健康、事件、诊断、审计、管理员。
- 节点选择器、节点 enrollment/证书/命令/远程动作；Agent 节点隐藏本地原始草稿编辑器。
- 中英双语、浅色桌面优先、基础响应式；生产构建通过（`web/dist` 未提交）。

## 8. 安全边界与恢复语义

- 管理 API loopback；Agent listener 独立 mTLS TLS 1.3；禁止 insecure skip verify。
- Agent CA/入站 TLS/服务 TLS 分离；Xray TLS 私钥只在 Agent `tls_dir`。
- 命令/payload/result/订阅 token/enrollment token 的明文不落库、不进审计/日志。
- 远程 mutation 一律 202；只有 Agent 权威观察 + Control 校验后才 ACTIVE/SUCCEEDED。
- 未知 side effect → UNKNOWN，不自动重投；重复命令返回持久结果。
- 流量未知 → gap 或 INDETERMINATE，不估算、不补零。

## 9. 测试命令、结果与日志

全部在开发 VM 执行：

```text
go test ./... -count=1                              PASS  /tmp/netdock-final2-test.log
go test -race ./internal/... -count=2               PASS  /tmp/netdock-final2-race-internal.log
go test -race ./tests/integration -count=2          PASS  /tmp/netdock-final2-race-int.log
go vet ./...                                        PASS  /tmp/netdock-final2-vet.log
go vet -tags e2e ./tests/e2e/...                    PASS  /tmp/netdock-final2-vet-e2e.log
gofmt -l .                                          （无 Go 格式问题）
go mod verify                                       PASS
git diff --check                                    PASS
cd web && npm run build                             PASS  /tmp/netdock-final-web.log
NETDOCK_XRAY_BINARY=... go test ./tests/integration -run TestControlAgentMillisecondSoftwareE2E -count=2
                                                    PASS  /tmp/netdock-gate-agent-e2e.log
NETDOCK_XRAY_BINARY=... go test -race ... -count=1  PASS  /tmp/netdock-gate-agent-e2e-race.log
/tmp/netdock-upgrade-check.sh                       PASS  /tmp/netdock-upgrade-check.log
```

Phase 2/3 冒烟日志：`/tmp/netdock-p2-smoke.log`、`/tmp/netdock-3a-smoke.log`。

## 10. 剩余风险与 VPS 验收项

1. 两个真实 Xray Agent 同机受固定 `127.0.0.1:10085` 约束；需在 VPS 双机/双网络命名空间验收。
2. Control/Agent SIGKILL 端到端恢复未执行；租约/journal 恢复由单元测试覆盖，VPS 阶段需进程级验证。
3. v2 入站写未实现；入站 desired-state 通过 v1 兼容层 + v2 deploy。后续应补 202 入站编排。
4. 原始草稿在 Agent 节点被禁用；Control 本地文件草稿不适用于远程 TLS。
5. Webhook 外网投递未做真实第三方验收；SSRF/签名/重试有单元测试。
6. Task 14B 宿主 systemd/nftables/polkit 权限、真实域名/ACME、反向代理、公网 mTLS、跨公网断网/时延仍需 VPS 验收。
7. VLESS 现场协议 E2E、REALITY 未实现。
8. 订阅公共端点限流为单进程内存；多实例 Control 尚不支持（本阶段单实例）。

VPS 阶段需用户提供：连接方式、管理域名、节点域名、反向代理与端口占用、ACME 证书路径；秘密不得进入仓库/聊天/日志。现场变更需单独批准。
