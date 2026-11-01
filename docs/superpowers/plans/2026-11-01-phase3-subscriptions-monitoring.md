# NetDock Phase 3 实施计划：订阅、策略、监控与诊断

> 依据：`docs/superpowers/specs/2026-11-01-phase3-phase4-design.md`（已批准）
> 前置：Phase 1、Phase 1.1、Phase 2 已完成
> 方法：每个任务按红—绿—重构执行；先写失败测试，再实现，再运行门禁。

## 全局约束

- 不引入新数据库、消息队列、缓存服务或前端框架；新增依赖仅允许 `gopkg.in/yaml.v3`（go.sum 已锁定）。
- 所有 mutation 必须经过 session、CSRF、RBAC、Idempotency-Key 与审计；VIEWER 只读。
- 原始 token、用户凭据、TLS 私钥、session/CSRF token、HMAC 指纹不得进入日志、审计、错误或 API 响应（创建/轮换时一次性返回的订阅 token 除外）。
- 订阅只使用显式 `advertised_host` / `advertised_port` / `server_name`，绝不从 `0.0.0.0`、loopback 或监听地址推断公网地址。
- 流量未知时返回 `INDETERMINATE`，不得估算、补零或自动停用。
- 诊断目标只能来自数据库中的节点/入站配置，不接受任意 hostname、port、URL、路径、命令。
- 测试日志写入 `/tmp`，不得提交数据库、证书、日志或构建产物。

---

## 3A 订阅

### Task 3A-1：schema、token 服务与 profile 构建

**迁移 `0009_subscriptions.sql`**

- `ALTER TABLE nodes ADD COLUMN advertised_host TEXT;`
- `ALTER TABLE inbounds ADD COLUMN advertised_port INTEGER CHECK (advertised_port BETWEEN 1 AND 65535);`
- `subscription_tokens(id, user_id, token_hmac UNIQUE, label, created_by_admin_id, created_at_ms, expires_at_ms, revoked_at_ms, last_used_at_ms, last_client_hash)`；索引 `(user_id)`、`(token_hmac)`。
- `user_id` 引用 `users(id) ON DELETE CASCADE`，但用户通常软删除；不级联到凭据。

**新包 `internal/subscription`**

- `TokenService`：`Create/Rotate/Revoke/Resolve`。
  - token = 32 字节 `crypto/rand` base64url；HMAC-SHA-256 密钥由 master key 经 HKDF（purpose `netdock/subscription/token/v1`）派生；只存 hex HMAC。
  - `Resolve` 以 HMAC 查询，再常量时间比较；未知/过期/吊销统一 `ErrTokenNotFound`。
  - 明文 token 仅在 `Create/Rotate` 返回值中出现一次。
- `ProfileBuilder`：从 `user.Repository` 读取权威期望状态，输出 `Profile`：
  - 用户必须 `ACTIVE`；credential `desired_present=1`；inbound `enabled=1`。
  - 每条 `Proxy` 携带 tag、protocol、advertised host/port、SNI、ALPN、明文凭据（仅内存）。
  - 缺少 advertised 配置时加入 `Warnings`，不生成该条链接，不伪造地址。
- `user.Repository` 新只读方法 `SubscriptionMaterial(ctx,userID)`：一次查询并解密凭据，返回用户、节点 advertised_host、inbound advertised_port、TLS server_name；不复制用户生命周期规则。

**测试**

- token 明文只返回一次；DB 无可逆 token；HMAC 与 user 指纹使用不同派生密钥。
- 过期/吊销/未知 token 均同一错误；`Resolve` 不因错误分类泄漏 token 状态。
- profile 只含 ACTIVE + desired_present + enabled；缺 advertised 产生 warning。
- 迁移前缀测试：0001–0008 → 插入旧数据 → 应用 0009。

### Task 3A-2：四种格式编码器

**文件**：`internal/subscription/format_links.go`、`format_json.go`、`format_singbox.go`、`format_clash.go`。

- 所有编码器只接收 `Profile`，不查询数据库。
- `links`：
  - Trojan `trojan://password@host:port?security=tls&sni=...&type=tcp&alpn=...#tag`
  - VLESS `vless://uuid@host:port?encryption=none&security=tls&sni=...&type=tcp&alpn=...#tag`
  - 使用 `net/url`；IPv6 用 `net.JoinHostPort`；对用户名、密码、tag、SNI 做百分号编码。
- `netdock`：版本化 JSON，字段 `version/user/proxies/warnings/generated_at`，不包含内部 user/credential/node ID。
- `singbox`：`{"outbounds":[{type:trojan|vless, tag, server, server_port, password/uuid, tls:{enabled,server_name,alpn}}]}`。
- `clash`：YAML `proxies` 列表，`skip-cert-verify: false`；使用 `yaml.v3` 的 struct marshal。
- 空 profile 输出合法空集合；不输出 `0.0.0.0`。

**测试**：golden tests 覆盖 Trojan/VLESS、IPv6、特殊字符 tag/密码、缺 SNI、空 profile；JSON 输出可被 `encoding/json` 解析；YAML 可被 yaml.v3 解析；链接经 `url.Parse` 往返。

### Task 3A-3：管理 API、公开端点、OpenAPI、UI

**管理 API（`internal/api/subscriptions.go`）**

- `GET /api/v1/subscriptions?user_id=`（有界；返回 id/label/expires/revoked/last_used，绝不含 token/HMAC）。
- `POST /api/v1/subscriptions` `{user_id,label?,expires_at_ms?}` → 201，一次性 `token` + `url` + 元数据；审计 `subscription.create`。
- `POST /api/v1/subscriptions/:id/rotate` → 200/201，一次性新 token；旧 token 同事务吊销；审计。
- `DELETE /api/v1/subscriptions/:id` → 204（幂等吊销）；审计。
- `GET /api/v1/subscriptions/:id/preview?format=`：仅 OWNER/ADMIN；返回 `text/plain`，`no-store`；审计 `subscription.preview`（不含内容/token）。
- token URL 由可选配置 `public_base_url` 拼接；未配置时返回相对路径，并明确 `url_complete:false`。

**公开端点**

- `GET /api/v1/subscriptions/public/:token?format=links|netdock|singbox|clash`。
- 无 session/CSRF；`Cache-Control: no-store`、`Pragma: no-cache`、`X-Robots-Tag: noindex`；禁止 CORS。
- 未知/过期/吊销/非 ACTIVE 用户统一 404；响应体统一。
- 双层内存令牌桶：按来源 IP（默认 30/min）与按 token HMAC（默认 60/min），有界 map + 定期清理；超限 429。
- 响应更新 `last_used_at_ms` 与客户端摘要（仅 HMAC(User-Agent)+IP 前缀，不存原文）；失败不阻塞响应。
- 路径 token 不进入访问日志（Gin 无 access logger）或错误。

**OpenAPI + 路由一致性**：新增全部路由；公开端点无 security；管理端点 security + RBAC 说明。

**Web UI**

- 用户页新增“订阅”操作（OWNER/ADMIN）；弹窗创建/轮换/撤销、复制一次性 URL、格式预览；VIEWER 只读且不显示 mutation。
- 节点设置入口设置 `advertised_host`；入站表单新增 `advertised_port`；显示缺少公网配置的 warning。
- 中英双语、加载/错误/空状态。

**验收**：单元/API/OpenAPI 测试；真实后端冒烟创建 token → 公共拉取四种格式 → 吊销后统一 404。

---

## 3B 到期与配额策略

### Task 3B-1：schema 与评估器

**迁移 `0010_policies_monitoring.sql`（策略部分）**

- `ALTER TABLE users ADD COLUMN expiry_action TEXT NOT NULL DEFAULT 'NONE' CHECK (expiry_action IN ('NONE','SUSPEND'));`
- `ALTER TABLE users ADD COLUMN quota_action TEXT NOT NULL DEFAULT 'NONE' CHECK (quota_action IN ('NONE','SUSPEND'));`
- `policy_actions(id,user_id,policy_kind,trigger_key,action,state,usage_cycle_id,attempts,error_code,details_json,created_at_ms,updated_at_ms, UNIQUE(user_id,policy_kind,trigger_key))`。
- 索引 `(state, updated_at_ms)`。

**新包 `internal/policy`**

- `Evaluator` 依赖：`user.Repository`（策略/状态）、`traffic.Repository`（usage cycle/ledger/gap）、`traffic.CycleService`、`Suspender` 接口（由 `user.Service.Suspend` 实现）。
- `EvaluateUser` 返回 `Status`：
  - expiry：`NONE/OK/DUE/TRIGGERED/FAILED`；UTC 毫秒比较。
  - quota：`NONE/OK/EXCEEDED/INDETERMINATE`；`used_bytes` 为当前 open cycle 的 `SUM(delta_bytes)`（全局跨节点）。
  - 重叠完整性：查询与 cycle 窗口重叠的 `traffic_gaps` 与 `INCOMPLETE` epoch；任一存在 → `INDETERMINATE`。
- `RunOnce`：
  - 只处理 `status IN ('ACTIVE')` 且 action=`SUSPEND` 的用户。
  - 先插入 `policy_actions(state='PENDING', trigger_key='EXPIRY:<expires_at_ms>'|'QUOTA:<cycle_id>:<limit>')`；冲突则跳过已成功/处理中项，FAILED 可在有界次数内重试。
  - 调用 `Suspender.Suspend`；SQLite 事务只标记状态，不包裹外部调用。
  - gap 情况写 `SKIPPED_GAP` + 审计，不调用 Suspend。
  - 审计 `policy.expiry.suspend`、`policy.quota.suspend`、`policy.quota.indeterminate`（SYSTEM actor，无凭据）。
- worker：bootstrap 监督循环，默认 30s；启动时一次；panic 由 supervisor 捕获。

**测试**

- 到期幂等：并发两次 RunOnce 只产生一个 suspend 调用/成功记录。
- 配额阈值：等于/超过；无 gap → 暂停；有重叠 gap → `INDETERMINATE` + 不暂停。
- 全局聚合：两个节点/两个 credential 的 ledger 求和；无关用户/gap 不影响。
- 重启后成功记录不重复；FAILED 有界重试。
- 迁移前缀测试。

### Task 3B-2：策略 API 与 UI

- `GET /api/v1/policies?user_id=`：用户策略、expiry/quota 状态、used/limit、cycle ID/起点、integrity、gaps 摘要、最近 action。
- `PATCH /api/v1/users/:id/policy` `{expiry_action,quota_action,expires_at_ms?,traffic_limit_bytes?}`：OWNER/ADMIN；严格校验；desired write lease + `desired_generation` 递增；审计。
- `GET /api/v1/policies/actions?...` 有界历史（可选，供 UI）。
- Web：用户列表显示到期/配额/状态；策略编辑弹窗；`INDETERMINATE` 醒目且说明不会自动停用。
- 验收：API/RBAC/幂等/审计测试；真实后端冒烟（fixture ledger 制造配额/gap）。

---

## 3C 监控、事件与告警

### Task 3C-1：事件 schema 与服务

**迁移 `0010_policies_monitoring.sql`（监控部分）**

- `monitor_events(id,fingerprint,kind,severity,state,node_id,resource_type,resource_id,title,details_json,occurrence_count,first_seen_at_ms,last_seen_at_ms,acknowledged_at_ms,acknowledged_by_admin_id,resolved_at_ms,created_at_ms,updated_at_ms)`。
- 部分唯一索引：`UNIQUE(fingerprint) WHERE state IN ('OPEN','ACKNOWLEDGED')`。
- `monitor_webhooks(id,url,secret_ciphertext,secret_nonce,key_version,enabled,created_at_ms,updated_at_ms)` 单行（`id='default'`）。
- `monitor_deliveries(id,event_id,state,attempts,next_attempt_at_ms,last_error_code,created_at_ms,updated_at_ms)`。

**新包 `internal/monitoring`**

- `Signal{Fingerprint,Kind,Severity,Title,Details,NodeID,ResourceType,ResourceID}`；fingerprint 稳定且不含凭据。
- `EventService.Observe(ctx, scope, signals)`：
  - scope 内活动 signal 集合与 DB 中 OPEN/ACKNOWLEDGED 事件比较；新 signal 创建或更新（severity 取最高、count++、last_seen）。
  - 不在集合中的非 RESOLVED 事件 → RESOLVED。
  - OPEN→ACKNOWLEDGED 保留；ACK 后 signal 仍存在不改回 OPEN。
  - 单事务写入；唯一索引兜底并发。
- `EventService.Acknowledge(ctx,eventID,adminID)`：只允许 OPEN/ACK；审计。
- `Summary`：按 severity/state 计数、最早未解决事件。
- `DeliveryWorker`：到期投递；最多 3 次指数退避；超时 5s；4xx 不重试；响应体 ≤4KiB 且不落库。
- `Webhook` 校验：仅 https；拒绝 userinfo/fragment；解析域名并拒绝 loopback/私网/链路本地/未指定/组播地址；自定义 `DialContext` 在连接时重新解析并校验全部 IP，禁止重定向；HMAC-SHA-256 签名 `timestamp.body`，secret 由 keyring 加密。
- `SignalCollector`（`internal/monitoring/collector.go`）每 15s 产生：
  - `core:<node>`：进程/身份/版本/StatsService/readiness；HTTP 存活不作为健康。
  - `worker:<name>`：supervisor 最新状态。
  - `deployment:<node>:<id>`：非终态超时或 DEGRADED。
  - `traffic-gap:<gap-id>`：未关闭 gap。
  - `agent-heartbeat:<node>`：Phase 4 提供者接入；本阶段接口可空。
- 审计只记录 event id/severity/fingerprint 的不可逆摘要（如需），不记录凭据。

**测试**：去重、ACK/恢复、并发 Observe、webhook SSRF（localhost/RFC1918/redirect/DNS 解析到私网）、签名、超时/重试、secret 加密与 API 不返回。

### Task 3C-2：监控 API 与 Dashboard/事件 UI

- `GET /api/v1/monitor/events?state=&severity=&kind=&limit=&offset=`（有界）。
- `POST /api/v1/monitor/events/:id/ack`（VIEWER 禁止；审计）。
- `GET /api/v1/monitor/summary`。
- `GET/PUT/DELETE /api/v1/monitor/webhook`：仅 OWNER；`PUT` 返回 `secret_set:true`，不返回 secret；URL 校验失败 400。
- Web：新增“事件”页；Dashboard 展示未解决/CRITICAL/流量完整性；ACK 按钮按角色隐藏；中英双语、加载/空/错误。
- 验收：API/RBAC/审计/OpenAPI；冒烟制造 worker/core 不可用信号并确认事件 OPEN→ACK→RESOLVED。

---

## 3D 固定网络诊断

### Task 3D-1：诊断领域与执行器

**迁移 `0010_policies_monitoring.sql`（诊断部分）**

- `diagnostic_runs(id,actor_admin_id,node_id,inbound_id,kind,state,started_at_ms,finished_at_ms,results_json,error_code)`；索引 `(node_id,started_at_ms)`。

**新包 `internal/diagnostic`**

- 固定 kind：`DNS_RESOLVE`、`TCP_CONNECT`、`TLS_HANDSHAKE`、`XRAY_API_PROBE`、`PROTOCOL_CANARY`。
- 目标解析器只从 DB 读取：
  - DNS：node `advertised_host`。
  - TCP/TLS/CANARY：node `advertised_host` + inbound `advertised_port` + inbound TLS `server_name`/`alpn`。
  - XRAY API：固定 `127.0.0.1:10085`，通过注入的 `StatsProbe`。
- 总超时 10s；并发信号量（默认 4）；busy 返回 `ErrBusy`。
- 结果：每个检查 `name/ok/duration_ms/code/detail`；detail 只含固定分类（`DNS_NOT_FOUND`、`CONNECT_REFUSED`、`TIMEOUT`、`TLS_CERT_INVALID`、`API_UNAVAILABLE`、`CANARY_FAILED`），不含原始系统错误/证书私钥。
- TLS 校验证书链与 hostname，`InsecureSkipVerify=false`。
- CANARY 仅握手本地监听（0.0.0.0/:: 映射 loopback）并校验 ALPN；明确不验证凭据。
- 每次运行持久化 + 审计（kind/target IDs/outcome），从不记录 hostname 之外的用户输入（本就无）。

**测试**：成功/超时/DNS 失败/TLS 失败/拒绝任意目标/并发限制/结果脱敏/审计；使用本地临时 listener，不访问公网。

### Task 3D-2：诊断 API 与 UI

- `GET /api/v1/diagnostics/targets`：节点/入站允许目标列表（不含私密路径）。
- `POST /api/v1/diagnostics` `{kind,node_id,inbound_id?}`：OWNER/ADMIN；VIEWER 403；返回 run。
- `GET /api/v1/diagnostics?node_id=&limit=`：历史。
- Web：诊断页选择目标 + 固定动作；展示分层结果、耗时、分类错误；VIEWER 隐藏运行按钮；中英双语。
- 验收：API/OpenAPI/RBAC；真实后端冒烟 TCP/TLS 成功、拒绝未知 inbound、无任意目标字段。

---

## 3-验收与提交

每个 Task 独立提交；最终执行：

```text
go test ./... -count=1
go test -race ./internal/... -count=2
go test -race ./tests/integration -count=2
go vet ./...
go vet -tags e2e ./tests/e2e/...
gofmt -l .
go mod verify
git diff --check
cd web && npm run build
```

补充：API/OpenAPI 路由一致性、迁移前缀、RBAC/CSRF/幂等、订阅公共端点限流、策略 gap、webhook SSRF、诊断越权测试。日志保存 `/tmp`。

## 风险与明确不做

- 不做第三方订阅转换、计费、硬实时封顶。
- 订阅 URL 需要显式公网元数据；缺失时降级为 warning，不猜地址。
- Webhook 是可选出口；本阶段不做邮件/短信。
- 诊断不执行任意命令；协议 canary 不宣称凭据级验证。

---

## 执行记录（2026-11-01）

Phase 3A/3B/3C/3D 全部完成，提交：

- `654c8b6` feat: add subscription tokens and endpoint metadata
- `0254c91` feat: add expiry and quota policy automation
- `1b4887e` feat: add monitoring events and signed webhooks
- `4e3a3ce` feat: add fixed network diagnostics

证据：

- `go test ./... -count=1`、`go test -race ./internal/... -count=2`、`go test -race ./tests/integration -count=2`、`go vet ./...` 全 PASS。
- `cd web && npm run build` PASS。
- 真实后端冒烟 `/tmp/netdock-3a-smoke.sh` → `PHASE3A_SMOKE_PASS`（token 生命周期、四格式、吊销后统一 404、审计不含 token）。
- 详细功能/日志见 `docs/phase4/ACCEPTANCE_REPORT.md`。

已知限制：Webhook 未做真实第三方投递验收；公共订阅限流为单进程内存；多实例 Control 不在本阶段。
