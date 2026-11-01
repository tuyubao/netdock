# NetDock Phase 3/4 设计

状态：待用户确认后进入实施计划与编码  
日期：2026-11-01（UTC）  
前置：Phase 1/1.1 后端能力、Phase 2 Web Console

## 1. 意图

Phase 3 将单机管理能力补齐为可交付的订阅、策略自动化、监控与诊断产品；Phase 4 在不破坏现有单机正确性边界的前提下，引入中央 Control Server 与最小权限 Agent，使一个控制面能够安全管理多个 Xray 节点。

首台 VPS 允许同时运行 Control Server 与本机 Agent，但两者仍通过与远程节点相同的协议交互，禁止保留一套仅本机可用的隐藏写路径。

## 2. 目标与非目标

### 2.1 目标

- 为每个用户提供可撤销、可轮换、不可枚举的订阅地址。
- 输出 Trojan/VLESS 标准分享链接、通用 JSON 订阅以及 sing-box/Clash Meta 可消费配置。
- 基于数据库期望状态自动执行到期停用与流量软配额策略，并保留审计和可恢复 operation。
- 提供运行监控、事件、告警状态和受控网络诊断；不执行任意命令。
- 将节点注册、心跳、能力、命令、结果和流量上传纳入中央控制面。
- 使用双向 TLS 认证 Agent，支持证书签发、轮换和吊销。
- 网络中断、命令重放、Control Server 重启和 Agent 重启后均可收敛，不伪造成功。

### 2.2 非目标

- 不实现计费、支付、套餐商城或客户自助购买。
- 不承诺硬实时流量封顶；StatsService 账本存在 gap 时明确标记不完整。
- 不允许远程传入 shell、systemd unit、可执行文件路径、gRPC endpoint 或任意文件路径。
- 不在此阶段实现 sing-box 运行时适配器；订阅输出格式不等于代理核心支持。
- 不把 SQLite 改为外部数据库，不引入消息队列或 Kubernetes。
- 不在开发 VM 上修改防火墙、systemd 或生产证书；主机级验收留到 VPS。

## 3. 方案比较与选择

### 3.1 Phase 3

| 方案 | 取舍 | 结论 |
|---|---|---|
| 订阅内容静态落盘 | 读取快，但凭据轮换、吊销和泄漏面难控制 | 不采用 |
| 请求时从权威状态生成并短时缓存 | 与当前用户/入站状态一致，便于撤销和审计 | **采用** |
| 依赖第三方订阅转换服务 | 格式丰富，但泄漏凭据并增加外部依赖 | 不采用 |

策略自动化复用现有 `user.Service`、operation/reconcile 和流量账本，不另建直接修改 Xray 的旁路。

### 3.2 Phase 4

| 方案 | 取舍 | 结论 |
|---|---|---|
| Control Server 直接连每个 Agent 的入站 API | 交互直接，但要求暴露节点端口并处理 NAT/防火墙 | 不采用 |
| Agent 主动 mTLS 长轮询 Control Server | 节点只需出站访问，断线恢复与部署更简单 | **采用** |
| 引入 NATS/Kafka 等消息系统 | 扩展性高，但超出当前规模且增加运维面 | 不采用 |

选定架构：Control Server 持有权威期望状态和管理员 API；Agent 只持有该节点必要状态，主动建立 mTLS HTTPS 通道，领取固定类型命令并回传结果。命令表即持久化队列，不引入额外基础设施。

## 4. Phase 3 设计

### 4.0 用户与公开端点模型

- `User` 保持全局身份；一个用户可在多个节点/入站拥有凭据。订阅聚合其全部有效凭据。
- 生命周期动作按凭据所在节点扇出，顶层结果必须表达 `COMPLETED`、`PARTIAL` 或 `FAILED`，不能用部分成功冒充全局成功。
- 配额默认按用户的全局 usage cycle 聚合；任一相关节点存在重叠 gap 时整体状态为 `INDETERMINATE`。后续可增加节点级策略，但不混入首版。
- 节点新增 `advertised_host`，入站新增可选 `advertised_port` 与 `server_name`；订阅与公网诊断只使用这些显式公开值，绝不使用 `0.0.0.0`、loopback 或本地监听地址推断。

### 4.1 订阅

- `subscription_tokens` 只保存 token 的 HMAC 指纹；明文仅创建或轮换时返回一次。
- 公共入口使用至少 256 bit 随机 token，不使用用户 ID；响应统一处理不存在、吊销和禁用，避免枚举。
- token 可设置到期时间、最近使用时间和最后客户端摘要；日志、审计和错误不得记录 token 或用户凭据。
- 只输出 `ACTIVE` 且 `desired_present=1` 的凭据和启用入站；失效用户返回空订阅或统一 404，具体行为固定为统一 404。
- 格式：标准分享 URI 列表、NetDock JSON、sing-box JSON、Clash Meta YAML。所有编码器共享一个脱敏前的内部 `SubscriptionProfile`，格式实现不得查询数据库。
- Web Console 提供 token 创建、轮换、撤销、复制一次性 URL 和格式预览；预览只对 OWNER/ADMIN 开放。

### 4.2 到期与配额策略

- 新增每用户策略：`expiry_action`、`quota_action`，V1 固定支持 `SUSPEND` 和 `NONE`。
- 周期 worker 从账本与 usage cycle 计算已知流量；达到阈值且完整性可判断时，通过既有 `user.Service.Suspend` 创建操作。
- 若范围内存在 gap，配额状态为 `INDETERMINATE`，默认不自动停用并产生告警；禁止将未知流量估算为零。
- 同一用户/周期/策略触发使用持久幂等键，重复 worker、重启或多实例不得重复执行。
- 到期判断基于数据库 UTC 时间；策略动作、跳过原因和失败都进入审计日志。

### 4.3 监控、事件与告警

- 采集现有 readiness、进程身份、Xray API、deployment、worker、traffic gap、Agent 心跳等信号，生成持久 `monitor_events`。
- 事件状态：`OPEN`、`ACKNOWLEDGED`、`RESOLVED`；严重度：`INFO`、`WARNING`、`CRITICAL`。
- 事件按稳定 fingerprint 去重，状态恢复后关闭；不依赖邮件/短信第三方渠道。Webhook 作为可选通知出口，签名密钥加密保存，具有超时、重试和 SSRF 防护。
- Dashboard 展示节点可用性、未解决事件、最近策略动作和流量完整性，不把“HTTP 存活”等同于“核心健康”。

### 4.4 网络诊断

- 只支持固定动作：DNS 解析、TCP connect、TLS handshake、Xray API probe 和受控协议 canary。
- 目标来自节点/入站受控配置；管理员不能提交任意主机、端口、命令或 URL。
- 每次诊断有 10 秒总超时、并发限制、结构化结果与审计；结果不包含证书私钥、凭据或原始系统错误。

## 5. Phase 4 设计

### 5.1 进程与信任边界

```text
Browser
   |
 HTTPS + admin session/CSRF/RBAC
   v
NetDock Control Server ---- SQLite (authoritative desired state)
   ^
   | outbound mTLS HTTPS long-poll + bounded payloads
   v
NetDock Agent ---- fixed local services ---- Xray/systemd/files
```

- `netdock control` 运行 Web/API、策略、调度、审计和中央数据库。
- `netdock agent` 不暴露公网管理端口；只主动连接配置中的固定 Control URL。
- Agent 使用独立节点证书，证书 SAN/URI 绑定 node ID；Control 校验证书链、用途、node ID 和吊销状态。
- 首台 VPS 的 Agent 也必须走此通道；仅 bootstrap/灾难恢复工具允许明确记录的本机流程。
- 二进制提供 `control`、`agent` 与迁移期 `standalone` 三种显式模式。`standalone` 保持现有单机行为；切换到 control+agent 后同一节点的本地 mutation worker 必须停用，避免双写。

### 5.2 节点注册与证书生命周期

- OWNER 创建一次性 enrollment token；数据库只存 HMAC，token 有短时有效期且成功使用后原子失效。
- Agent 生成本机私钥和 CSR，使用 enrollment token 换取短期客户端证书；私钥永不离开 Agent。
- Control 内置专用 Agent CA；CA 私钥由现有 keyring 加密保护，和 TLS 入站证书完全分离。
- Agent 在证书过期前自动轮换；OWNER 可吊销节点证书。吊销后新连接立即拒绝，节点显示 `REVOKED/OFFLINE`。
- enrollment、签发、轮换、吊销全部审计，响应与日志不泄漏 token、私钥或完整证书序列。
- Agent 首次 enrollment 通过管理域名的公开 Web PKI 证书建立服务端信任；可选配置额外 CA 文件用于私有 PKI，但禁止 `insecure_skip_verify`。
- Control 使用独立 Agent TLS listener 直接终止 mTLS，反向代理不得代替客户端证书校验。管理 Web/API 仍维持 loopback listener + 反向代理模型；两类 listener、证书和限流相互隔离。

### 5.3 命令协议

- Agent 通过 `POST /agent/v1/poll` 提交心跳、能力与上次结果，并领取最多一个命令；服务端最长等待 25 秒。
- 命令为版本化封闭集合：`OBSERVE_STATUS`、`RECONCILE_USERS`、`APPLY_CONFIG`、`RESTART_CORE`、`RUN_DIAGNOSTIC`、`COLLECT_TRAFFIC`。
- 每条命令包含 ULID、node ID、类型、payload schema version、期望 generation、fencing token、截止时间和 canonical payload SHA-256。摘要用于持久化/传输损坏检测；来源认证与传输完整性由 TLS 1.3 双向认证提供，不增加一套容易失配的命令签名密钥。
- Agent 对命令 ID 和 fencing token 持久去重；过期、generation 落后、未知类型或 schema 不支持时 fail closed。
- 状态机：`PENDING`、`LEASED`、`RUNNING`、`SUCCEEDED`、`FAILED`、`UNKNOWN`、`SUPERSEDED`。租约到期可重投，但非天然幂等动作必须先观察实际状态。
- Control 只有收到 Agent 的权威结果并通过后置观察，才可把配置/操作标记成功。

### 5.4 数据归属与同步

- Control SQLite 保存管理员、期望状态、配置 revision、命令、审计、监控、订阅和中央流量账本。
- Agent SQLite 保存节点身份、证书元数据、最后 fencing token、命令去重记录、待上传流量批次和本地观察快照。
- 配置内容按 SHA-256 寻址并在 mTLS 内传输；Agent 在写入前重新计算 digest、做 pinned Xray 校验和本地安全边界检查。
- 流量批次使用 `(node_id, epoch_id, sequence)` 幂等；Control 只追加已确认 delta，序列缺口生成 traffic gap。
- Agent 离线时继续本地采集并有界缓存；缓存上限到达后显式记录 gap，不静默丢弃或估算。
- Xray 服务 TLS 私钥只存放在 Agent 的受控 `tls_dir`，由运维/ACME 在节点侧供应；Control 只保存证书引用名、公开元数据和 Agent 返回的配对校验结果，不接收或分发私钥。
- 原始 Xray JSON 继续支持，但 Control 保存的是节点无关模板：TLS 字段只能使用受控逻辑引用。Agent 将引用解析为本地固定目录中的文件，并拒绝绝对路径、点段、目录分隔符和符号链接逃逸。

### 5.5 多节点 API 与 UI

- 节点 CRUD、enrollment token、证书吊销、心跳/能力、命令历史和节点事件均纳入 RBAC 与审计。
- 所有现有资源 API 增加显式 node scope；禁止依赖“默认节点”做跨节点写入。
- Dashboard、入站、用户、流量、配置和诊断页提供节点选择器；跨节点聚合必须保留每个节点的完整性状态。
- OWNER 管理节点身份；ADMIN 可执行普通节点操作；VIEWER 只读。
- 新增 `/api/v2/nodes/:node_id/...` 作为多节点合同；现有 `/api/v1` 在 `standalone` 模式保持兼容，在 control 模式只对唯一迁移节点提供有期限的兼容层并返回 deprecation headers。
- 远程 mutation 统一返回 `202 Accepted` 与 operation/command ID，前端轮询状态；只读请求保持同步。不得为维持旧同步语义而让 HTTP 请求无限等待 Agent。

### 5.6 单机原地升级

- 必须支持保留现有 node ID、管理员、desired state、revision、deployment、审计、流量账本和未完成 operation 的原地升级。
- 升级流程先迁移 Control schema，再冻结单机 mutation worker，创建同 node ID 的 enrollment，启动 Agent 并完成权威观察，最后切换到远程执行；任一步失败均保持或恢复 standalone，不能两侧同时执行写操作。
- 历史未完成 operation 在切换后先观察再决定重投；不得直接复制为 Agent 命令并重复副作用。

## 6. 数据库与包边界

新增迁移只前进，建议按职责拆分：

- `0009_subscriptions.sql`
- `0010_policies_monitoring.sql`
- `0011_agents.sql`
- `0012_agent_commands.sql`
- `0013_agent_traffic_batches.sql`

新增包：

- `internal/subscription`：profile 与格式编码器、token 服务。
- `internal/policy`：到期/配额评估与幂等动作。
- `internal/monitoring`：信号归一化、事件状态机、可选 webhook。
- `internal/diagnostic`：固定诊断动作和结果模型。
- `internal/agentproto`：Control/Agent 共享 DTO、版本与校验，不包含数据库和 systemd。
- `internal/control`：注册、证书、命令调度和结果收敛。
- `internal/agent`：本地持久状态、poll client、命令执行适配。

现有 `user`、`traffic`、`deployment`、`process` 保持业务事实源；Agent 通过小接口调用这些能力，不复制规则。

## 7. 安全要求

- 公共订阅端点单独限流，响应禁止缓存，token 比较使用常量时间/HMAC。
- 所有管理 mutation 保持 session、CSRF、RBAC、审计和持久幂等。
- mTLS 最低 TLS 1.3；禁止跳过证书校验，禁止信任系统任意 CA 作为 Agent CA。
- Agent payload、配置、诊断结果和流量批次均有大小与数量上限。
- Agent 运行身份最小权限；固定 polkit/systemd 动作延续 Phase 1 安全模型。
- Control 不向 Agent 下发任意 URL、路径、命令、环境变量或二进制。
- 敏感字段使用现有 keyring 加密，并支持版本迁移；任何 API/日志/审计不得输出明文秘密。

## 8. 失败与恢复语义

- Control 不可用：Agent 保持已激活配置，继续有界采集；不自行执行新的 desired mutation。
- Agent 不可用：Control 保留命令为待处理/未知，节点超时转 `OFFLINE`，不宣称操作成功。
- mTLS 轮换失败：旧证书在有效期内继续使用并退避重试；过期后 fail closed。
- 重复命令：返回先前持久结果；不得重复重启或重复累计流量。
- Control 崩溃：从命令租约、deployment 和 operation 表恢复；先观察后重投。
- Agent 崩溃：从本地命令 journal 恢复；副作用未知时先观察，不能直接重放。
- SQLite 损坏、证书丢失或 node ID 不匹配：Agent 进入显式 `DEGRADED`，需要重新 enrollment，不自动创建新身份。

## 9. 验收标准

### Phase 3

1. 订阅 token 创建、读取、轮换、吊销和过期行为通过单元/API/E2E。
2. 四种订阅格式可由真实 Trojan/VLESS 凭据生成，并在禁用后立即不可用。
3. 到期策略幂等暂停用户；完整流量达到配额时执行策略，存在 gap 时显示 `INDETERMINATE` 且不误停。
4. 监控事件可去重、确认和恢复；核心故障不会被 HTTP 存活掩盖。
5. 固定网络诊断覆盖成功、超时、DNS/TLS 失败且无法越权探测任意目标。
6. Web Console 完成订阅、策略、事件、监控和诊断页面，中英双语、浅色桌面 UI，并预留响应式布局。

### Phase 4

1. Agent enrollment、mTLS 鉴权、轮换和吊销通过隔离 E2E。
2. 两个隔离 Agent 同时连接一个 Control，节点状态与资源严格隔离。
3. 配置发布、用户对账、核心重启、诊断和流量上传均通过 Agent 命令完成。
4. 重复、过期、乱序、篡改、错误节点和落后 fencing 命令全部 fail closed。
5. Control/Agent 任一侧在关键窗口 SIGKILL 后恢复，不重复副作用、不伪造成功。
6. 断网后 Agent 有界缓存并重连补传；超界产生可见 gap。
7. Web Console 所有资源支持节点选择，RBAC 与审计继续生效。
8. VM 完成软件级 E2E；VPS 阶段再执行 systemd、polkit、nftables、真实域名/证书、反向代理和公网协议验收。

## 10. 实施顺序

按可独立验收的任务推进，每个任务完成后停下报告：

1. Phase 3A：订阅领域、API 与 UI。
2. Phase 3B：到期/配额策略 worker、API 与 UI。
3. Phase 3C：监控事件、告警状态与 Dashboard。
4. Phase 3D：固定网络诊断与 UI。
5. Phase 4A：Control/Agent 协议、节点 schema 与 enrollment/mTLS。
6. Phase 4B：Agent 命令 journal、长轮询和故障恢复。
7. Phase 4C：现有配置/用户/进程/诊断能力接入远程命令。
8. Phase 4D：流量批次同步、离线缓存与完整性。
9. Phase 4E：多节点 API/UI、隔离与跨节点验收。
10. Phase 4F：VM 软件级综合 E2E 与 VPS 验收手册。

## 11. 后续 VPS 输入

开发完成后才需要用户提供：VPS 连接方式、管理域名、节点域名、现有反向代理与端口占用信息。私钥、密码和 token 不进入仓库、聊天报告或测试日志；现场变更须另行批准。
