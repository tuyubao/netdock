# NetDock Phase 4 实施计划：Control Server 与 Agent

> 依据：`docs/superpowers/specs/2026-11-01-phase3-phase4-design.md`（已批准）
> 前置：Phase 1/1.1/2/3
> 方法：红—绿—重构；每个 Task 可独立验收；测试日志写入 `/tmp`。

## 固定边界

- Control 持有管理员、期望状态、revision、命令、审计、监控、订阅与中央流量账本。
- Agent 只持有本节点身份、证书元数据、命令 journal、待上传流量批次和本地观察快照；主动出站 mTLS 长轮询，不监听公网管理端口。
- 首台 VPS 上 Control 与 Agent 可同机部署，但仍走相同 mTLS 协议；`control` 模式不存在隐藏的本机 Xray 写路径。
- Agent CA 与入站 TLS 证书分离；CA 私钥由 keyring 加密。Xray 服务 TLS 私钥只存在 Agent `tls_dir`。
- 命令为封闭集合：`OBSERVE_STATUS`、`RECONCILE_USERS`、`APPLY_CONFIG`、`RESTART_CORE`、`RUN_DIAGNOSTIC`、`COLLECT_TRAFFIC`；禁止 shell、任意命令、unit、路径、URL、环境变量、gRPC endpoint。
- 重复、过期、乱序、篡改、错误节点、落后 fencing 命令一律 fail closed；未知副作用先观察再决定。
- 远程 mutation 统一 `202 Accepted + command/operation ID`；前端轮询，不同步等待 Agent。
- `/api/v1` 在 standalone 保持兼容；control 模式只对唯一迁移节点提供有期限的兼容层并返回 `Deprecation`/`Sunset` 头。

---

## 4A 模式、节点、enrollment 与 mTLS

### Task 4A-1：模式与配置

- `cmd/netdock/main.go`：`netdock standalone`（无子命令等价）、`netdock control`、`netdock agent enroll|run`。
- `internal/bootstrap`：拆出 `LoadModeConfig`，standalone/control 共用管理 API 配置；新增严格 JSON：
  - control：`mode`、`agent_listen`（默认 `0.0.0.0:9443`，显式配置）、`agent_tls_cert_file`、`agent_tls_key_file`、`public_base_url`、可选 `agent_client_ca_file`（仅额外信任，不替代 Agent CA）。
  - agent：`data_dir`、`node_id`、`control_url`（https，无 userinfo/query/fragment）、`control_ca_file`、`enrollment_token_file`、`agent_cert_file`、`agent_key_file`、`tls_dir`、`xray_binary_path`、`cache_max_batches`。
- 禁止 `insecure_skip_verify`；配置解析对未知字段报错；私钥/ token 文件权限 0600 校验。
- 新增 `internal/agentproto`：共享 DTO、错误码、schema version、固定枚举、payload canonical 校验；不导入 SQLite/systemd。

**测试**：CLI 模式解析、非法配置拒绝、control URL 校验、TLS 最低 1.3、私钥文件权限。

### Task 4A-2：节点 schema、Agent CA、证书与 enrollment

**迁移 `0011_agents.sql`**

- `nodes` 增 `advertised_host`（0009 已有）、`agent_managed INTEGER NOT NULL DEFAULT 0`、`agent_status TEXT NOT NULL DEFAULT 'UNKNOWN' CHECK (UNKNOWN/ONLINE/OFFLINE/REVOKED/DEGRADED)`、`last_seen_at_ms`、`agent_version`、`agent_capabilities_json`。
- `agent_ca(id TEXT PRIMARY KEY, cert_pem TEXT, key_ciphertext BLOB, key_nonce BLOB, key_version INTEGER, created_at_ms)` 单行。
- `agent_certificates(id,node_id,serial_hex UNIQUE,subject_uri,not_before_ms,not_after_ms,issued_at_ms,revoked_at_ms,revoke_reason)`。
- `agent_enrollment_tokens(id,node_id,token_hmac UNIQUE,label,created_by_admin_id,created_at_ms,expires_at_ms,used_at_ms)`。
- `agent_state(node_id PK,fencing_token INTEGER NOT NULL DEFAULT 0,last_agent_epoch_id,last_agent_sampled_at_ms,last_seen_at_ms)`。

**新包 `internal/control`（节点/证书部分）**

- `CAService`：首次启动生成 ECDSA P-256 CA（10 年），key 由 keyring 加密；返回 `x509.CertPool`。
- `EnrollmentService`：
  - `CreateToken(ctx,nodeID,ttl,adminID)`：32 字节随机 token，HMAC-SHA-256（HKDF purpose `netdock/agent/enrollment/v1`），只返回一次明文。
  - `Enroll(ctx,token,csrPEM)`：单事务原子消费 token（`used_at_ms IS NULL` CAS）；校验 CSR 签名、P-256/RSA 公钥、URI SAN 精确等于 `netdock://node/<node_id>`；签发 24h 客户端证书（EKU ClientAuth，KeyUsage DigitalSignature）；审计。
  - `Renew(ctx,clientCert,csrPEM)`：校验当前证书 serial、未吊销、URI node ID、到期前；签发新证书；旧 serial 记录 superseded 但保留至到期（可吊销）。
  - `Revoke(ctx,nodeID,serial,reason,adminID)`：立即写 revoked_at；节点 `agent_status=REVOKED`；审计。
  - `Authenticate(ctx,peerCerts)`：链校验由 TLS 层完成；DB 校验 serial 未吊销、node 未 REVOKED、URI 与 node 匹配。
- Node CRUD：`CreateNode/UpdateNode/DeleteNode/ListNodes`；删除受 inbounds/revisions 外键限制；OWNER 创建/删除/轮换/吊销，ADMIN 可改 advertised_host 等普通属性。

**测试**：token 单次使用/过期/HMAC；CSR 无效/URI 不匹配/别的 node ID/未知 serial/吊销后拒绝；CA key 加密且 API 不返回；迁移前缀。

### Task 4A-3：mTLS listener 与管理 API

- `internal/control/server.go`：独立 `http.Server`，`tls.Config{MinVersion:TLS1.3,ClientAuth:RequireAndVerifyClientCert,ClientCAs:caPool,VerifyConnection:DB revocation+URI check}`；只注册 `/agent/v1/*`；请求体上限 1 MiB；ReadHeader 5s、Write 40s（长轮询）。
- 管理 Web/API 仍 loopback + reverse proxy；两个 listener 配置/证书/限流隔离。
- 管理 API：
  - `GET/POST /api/v2/nodes`；`PATCH/DELETE /api/v2/nodes/:node_id`。
  - `POST /api/v2/nodes/:node_id/enrollment-tokens`（OWNER）→ 一次性 token + 到期；`GET` 只返回元数据；`DELETE` 撤销。
  - `GET /api/v2/nodes/:node_id/certificates`；`POST /api/v2/nodes/:node_id/certificates/:serial/revoke`（OWNER）。
  - 全部审计、RBAC、CSRF、幂等；响应不含私钥/完整证书序列只返回 serial 摘要与到期。
- Agent enrollment 客户端：本机生成 P-256 key/CSR、POST `/agent/v1/enroll`、原子写入 cert/key（0600）与 CA 文件；服务端信任使用系统 CA 或 `control_ca_file`；禁止跳过校验。
- Agent 证书轮换：到期前 1/3 周期发起 renew；失败退避，旧证书有效期内继续；过期 fail closed。

**测试**：TLS 1.2 拒绝、无客户端证书拒绝、错误 CA 拒绝、吊销后下一请求拒绝、URI/节点不匹配拒绝、listener 与 admin listener 端口隔离；证书轮换 E2E（隔离 CA）。

---

## 4B Agent 协议与命令 journal

### Task 4B-1：Control 命令表与状态机

**迁移 `0012_agent_commands.sql`**

- `agent_commands(id ULID PK,node_id,type,payload_schema_version,generation,fencing_token,deadline_ms,payload_ciphertext,payload_nonce,payload_key_version,payload_sha256,state,attempts,lease_expires_at_ms,result_ciphertext,result_nonce,result_key_version,result_sha256,error_code,created_at_ms,updated_at_ms,finished_at_ms,idempotency_key UNIQUE)`。
- 状态 CHECK：`PENDING/LEASED/RUNNING/SUCCEEDED/FAILED/UNKNOWN/SUPERSEDED`。
- 部分唯一索引：每节点最多一个 `LEASED/RUNNING`；索引 `(node_id,state,created_at_ms)`。
- payload/result 用现有 keyring AES-GCM 加密；DB 不存明文命令载荷/结果。

**`internal/control/commands.go`**

- `Enqueue(ctx,cmd)`: 校验类型白名单、node 存在且已 enrollment、deadline 未来、payload ≤1 MiB、canonical digest；同 node/type 未终态命令按规则 `SUPERSEDED`。
- `Lease(ctx,nodeID,wait time.Duration)`: 先收敛过期 lease→UNKNOWN；再领取最早 PENDING（deadline 未过），设置 LEASED、attempts++、lease 30s；无命令时每 500ms 重试直到 25s。
- `RecordResult(ctx,nodeID,commandID,state,result,digest)`: 只接受 LEASED/RUNNING 且属于该 node；digest 必须匹配；SUCCEEDED/FAILED/UNKNOWN；终态幂等返回已存结果。
- `MarkRunning` 可由 poll 携带的 last_result 前状态隐式完成（Agent 在开始时本地 journal RUNNING；下一次 poll 仍未完成时 Control 可把 LEASED→RUNNING）。
- `RecoverExpired`: LEASED/RUNNING 超时 → UNKNOWN，不自动重投。
- 状态转换全部 CAS；fencing token 每节点单调递增；只有新命令成功创建后才更新。

**测试**：并发 enqueue/lease 只发一条；超时转 UNKNOWN；重复 result 幂等；错误 node/digest/状态拒绝；加密载荷不可明文读；重启后 journal 恢复。

### Task 4B-2：Agent 本地 store 与 poll 客户端

- Agent 独立 SQLite（`internal/agent/migrations/*.sql`，通过导出的 `database.MigrateFS`）：
  - `agent_identity(node_id PK,control_url,cert_serial,cert_not_after_ms)`。
  - `agent_commands(command_id PK,type,schema_version,generation,fencing_token,deadline_ms,payload_sha256,payload_json,state,started_at_ms,finished_at_ms,result_json,result_sha256,error_code)`（payload 含凭据时必须 0600 文件/可选加密；agent DB 目录 0700）。
  - `agent_kv(key,value)`：`last_fencing_token`、`last_epoch_id`、`last_sequence`。
  - `agent_traffic_batches(epoch_id,sequence,batch_json,batch_sha256,created_at_ms,uploaded_at_ms, PRIMARY KEY(epoch_id,sequence))`。
- `PollClient`：mTLS HTTP、TLS1.3、固定 Control URL、`ClientTimeout=30s`、长轮询 25s、指数退避（1s→30s）、不跟随重定向。
- Poll 请求：`{node_id,agent_version,capabilities,last_result?,last_fencing_token,sequence_state}`；服务端核验证书 node ID 与 body 一致。
- Poll 响应：`{command_id?,type,payload_schema_version,generation,fencing_token,deadline_ms,payload,payload_sha256}`。
- Agent 收到命令：
  - 同 ID 已有终态 → 直接返回缓存结果，不执行。
  - 已存在 RUNNING → 不重入；崩溃后启动扫描，非幂等类型置 UNKNOWN 并上报。
  - schema 未知、类型未知、node ID 不符、deadline 已过、fencing < last → 记录 FAILED/拒绝，不产生副作用。
  - 执行前持久化 RUNNING；执行后持久化结果（含 digest）再上报；上报成功才删除/确认。
- 启动恢复：扫描 RUNNING；`OBSERVE_STATUS/COLLECT_TRAFFIC/RECONCILE_USERS` 可幂等重跑，`APPLY_CONFIG/RESTART_CORE` 先执行一次 OBSERVE_STATUS，若观察结果证明原效果已存在则记录 SUCCEEDED，否则 UNKNOWN。
- `COLLECT_TRAFFIC`：触发一次本地采样并入离线队列，返回采样序号。

**测试**：重复命令只执行一次；已过期/落后 fencing/错误 node/坏 digest fail closed；SIGKILL 恢复不重复重启/不伪造成功；长时间离线退避；未知类型拒绝。

### Task 4B-3：Poll/结果管理 API 与 UI

- Agent listener：`POST /agent/v1/poll`、`POST /agent/v1/traffic`、`POST /agent/v1/enroll`、`POST /agent/v1/renew`。
- 管理 API：`GET /api/v2/nodes/:node_id/commands?state=&limit=`、`GET .../commands/:id`；返回类型/状态/时间/错误码，不含敏感载荷。
- Web 节点详情：心跳、能力、证书、命令历史、事件；OWNER 管理节点身份，ADMIN 普通操作，VIEWER 只读。
- 验收：协议单元/属性测试（随机 DTO/字段缺失/超长/未知枚举）；mTLS 行为测试；命令状态机并发测试。

---

## 4C 现有能力接入远程命令

### Task 4C-1：节点无关配置模板与 Agent 应用

- `core.TLSConfig` 增 `CertificateRef/KeyRef`；`xray.Renderer` 增 `Portable` 模式，输出裸引用而非本地绝对路径。
- Control 校验：语义校验（固定 API、协议、tag、用户、TLS 引用格式）+ revision digest；不读取 Agent 本地证书。
- Agent 应用前：
  - 解析 JSON，拒绝任何绝对路径/点段/分隔符/符号链接逃逸的 TLS 引用；用 `inbound.TLSResolver` 在本地 `tls_dir` 解析引用并校验证书/私钥配对。
  - 将引用重写为本地绝对路径，运行 pinned `xray run -test`；原子替换 active 文件（0600、fsync）；备份 previous。
  - 调用固定 `ProcessController.Restart`，执行 health.Checker（进程/版本/API/Stats/listener/canary/reconcile）。
  - 失败恢复 previous、重启、复检；复检失败报告 DEGRADED；结果带 observed active hash/health 明细。
- `APPLY_CONFIG` payload：`{generation,config_sha256,config,expected_active_sha256,reason}`（payload 加密存储）。
- Control 处理结果：仅当 Agent 报告 SUCCEEDED 且 `observed_active_sha256 == candidate`、health 全通过才把 deployment 标 ACTIVE；否则 ROLLED_BACK/DEGRADED，不伪造成功。

### Task 4C-2：用户对账与重启/诊断命令

- `RECONCILE_USERS` payload：`{generation,config_sha256,config,users:[{inbound_tag,runtime_key,protocol,secret,present}],observe:true}`；Control 从权威期望状态生成，凭据只在加密 payload 中出现。
- Agent：先按引用/安全检查准备配置；对比运行态与期望（GetInboundUsers），对差异 ADD/REMOVE/REPLACE；不删除非 `nd:` 用户；完成后重新观察并返回 `observed_users` 与 `verified`。
- Control 仅在 `verified=true` 且 observed keys 与 desired 完全一致时调用 `user.Service.MarkRemoteSynced(generation)`，把对应 operation/credential 推进到 SUCCEEDED/IN_SYNC；否则保持非终态/DRIFTED。
- 现有 `user.Service` 新增 `RemoteSyncPlan(ctx,nodeID)` 与 `MarkRemoteSynced/MarkRemoteFailed`，复用状态机与 generation 规则；不复制业务规则到 Agent。
- `RESTART_CORE`：Agent 调用固定 ProcessController.Restart，随后 OBSERVE；Control 仅观察成功才记录 COMPLETED。
- `RUN_DIAGNOSTIC`：payload 只含 kind 与 node/inbound ID；Agent 从本地配置解析目标，复用 `internal/diagnostic` 固定动作；结果脱敏。
- Control worker：control 模式关闭本地 operation/reconcile/collector/deployment worker；新增 remote sync worker 轮询 PENDING operations/命令结果。
- 验收：真实隔离 Xray（Agent 本地）完成 APPLY_CONFIG、RECONCILE_USERS、RESTART_CORE、RUN_DIAGNOSTIC；Control 不直接连 Xray；双写检测为 0。

---

## 4D 流量同步

### Task 4D-1：Agent 本地采样与有界缓存

- Agent `TrafficSampler` 每 5s（jitter）：
  - 通过 `process.SystemdIdentityReader` 获取 PID/boot_id/start ticks；identity 变化生成新 `agent_epoch_id = sha256(node_id|pid|boot_id|ticks)`，sequence 从 1 开始。
  - 通过 xray StatsService 读取 `nd:` runtime_key 的累计 counter；连同 sampled_at、identity、sequence 写入本地 batch。
  - 上报成功后删除已确认 batch；离线最多 `cache_max_batches`（默认 10000），按最旧丢弃并写 `CACHE_OVERFLOW` gap marker（含被丢弃 epoch/序号范围/最后采样时间），不静默丢失。
  - 采样失败（API 不可达）写 gap marker；不估算流量。
- `POST /agent/v1/traffic` 批量上传：按 epoch/sequence 升序，最多 100 条/请求；body 含 node_id、epoch_id、identity、sequence、sampled_at、counters、digest、gap marker。
- 幂等键由 `(node_id,agent_epoch_id,sequence)` 唯一约束保证；响应 ack 最高已应用 sequence；请求/响应均经 mTLS。

### Task 4D-2：Control 入库与完整性

**迁移 `0013_agent_traffic_batches.sql`**

- `agent_traffic_batches(node_id,agent_epoch_id,sequence,sampled_at_ms,payload_sha256,payload_json,received_at_ms,applied_at_ms,state, PRIMARY KEY(node_id,agent_epoch_id,sequence))`。
- 扩展 `traffic_gaps.reason` 允许 `AGENT_CACHE_OVERFLOW`、`AGENT_SEQUENCE_GAP`、`AGENT_EPOCH_LOST`（重建表、保留旧行）。
- `agent_traffic_state(node_id PK,last_epoch_id,last_sequence,last_sampled_at_ms,expected_sequence)`。

- Control `TrafficIngest`：
  - 校验 node 与证书一致、digest、大小、计数/序号上限。
  - 同 `(node,epoch,sequence)` 重复：返回已应用 ack，不重复入账。
  - 新 epoch 且 sampled_at 早于上一样本 → `STALE_BATCH` 拒绝；新 epoch 晚于 → 允许；旧 epoch 晚到 → 拒绝。
  - sequence 跳号 → 先记录 `AGENT_SEQUENCE_GAP` traffic_gap（从缺失范围到当前样本），再应用当前；缺失批次迟到一律视为重复/忽略。
  - 用 `EpochManager.Observe` + `Repository.ApplySampleAt`（新增 observedAt 参数）写 ledger/cursors；不直接写账本 SQL。
  - Agent sampled_at 夹在 `[last, now]`；未来时间拒绝。
  - `CACHE_OVERFLOW` marker → 写 `AGENT_CACHE_OVERFLOW` gap（epoch/时间范围），不估算。
- 重启恢复：batch 已入库未应用（state=PENDING）→ 重新应用；已应用重复上传 → ack。
- 验收：重复/乱序/缺口/溢出/断网重连/Control 重启/Agent 重启；账本不重复、不丢失、不补零；UI 显示 gap 与完整性。

---

## 4E 多节点 API 与 UI

- `/api/v2/nodes/:node_id/...` 覆盖：status、inbounds、users、config/revisions、deploy/rollback、runtime/restart、diagnostics、traffic、commands、events、certificates。
- 所有资源显式 node scope；禁止默认节点写入；跨节点查询返回每节点 `integrity`/`gaps`/`observed_at`。
- 远程 mutation 返回 `202 {command_id,operation_id}`；GET 轮询命令/operation；只读同步。
- `/api/v1` compatibility：
  - standalone：行为不变。
  - control：仅当恰好一个 `agent_managed=1` 节点时注册兼容路由；中间件加 `Deprecation: true`、`Sunset: <日期>`、`Link: </api/v2/...>`；多节点返回 409 要求显式选择。
- RBAC：OWNER 节点身份/证书/enrollment；ADMIN 普通节点操作；VIEWER 只读。
- UI：全局节点选择器；Dashboard/入站/用户/流量/配置/诊断/事件按节点过滤；节点详情（状态、能力、证书、命令、事件）；跨节点聚合保留完整性；202 任务轮询与超时提示。
- 验收：两个隔离 Agent 同时连接，节点资源严格隔离（A 的 ID 不能用于 B 路由）；RBAC/审计/OpenAPI 路由一致性。

---

## 4F 原地升级与综合 E2E

### Task 4F-1：升级顺序

- 提供 `netdock control migrate-standalone`（或启动时显式 `upgrade` 子命令）：
  1. 迁移 Control schema（前向）。
  2. 冻结 standalone mutation worker（写 `system_settings.standalone_frozen=1`；worker 检查后退出且不领取）。
  3. 为原 node ID 创建 enrollment（复用原 `nodes.id`，不新建节点）。
  4. 启动 Agent 并完成 enrollment/首次权威 OBSERVE。
  5. 切换远程执行（node `agent_managed=1`）。
  6. 检查 `runtime_user_operations`/deployments 无本地写入、无双写、未完成 operation 先观察后重投。
- 保留：node ID、管理员、desired state、revision/deployment、审计、流量账本、未完成 operation。
- 任一步失败：保持/恢复 standalone，禁止两侧同时写。
- 测试：fixture 升级前后行数/哈希对比；中断点注入；双写断言。

### Task 4F-2：VM 软件级综合 E2E

隔离目录/端口/临时 CA/临时 SQLite；不连接 VPS、不改宿主服务。

1. 一个 Control + 两个 Agent（两个独立 data/tls/xray 进程，隔离端口）。
2. enrollment、mTLS、轮换、吊销。
3. 资源隔离：节点 A 的 inbound/user/revision 不可经节点 B 访问。
4. 配置发布（真实 pinned Xray，Agent 本地重启/健康检查/回滚）。
5. 用户对账（HandlerService 动态增删）与恢复配置。
6. Xray 重启、网络诊断（本地 TLS/TCP/canary）。
7. 流量上传：真实计数器；重复/乱序/缺口/溢出/断网补传。
8. fail closed：重复、过期、乱序、篡改 digest、错误 node、落后 fencing、未知类型。
9. Control SIGKILL → 租约/状态恢复；Agent SIGKILL → journal 恢复，不重复副作用、不伪造成功。
10. 断网/重连/缓存溢出 gap；跨节点聚合完整性。
11. 升级原地保留状态。

**测试门禁**：同 Phase 3，另加 `go test -race ./tests/e2e/... -count=1`（软件级 E2E；宿主权限项留 VPS）。

---

## 明确留给 VPS 的验收

- systemd/polkit/nftables 权限、真实域名与 ACME 证书、反向代理、防火墙、公网端口、真实 mTLS 信任链（公共 Web PKI）、跨公网时延/断网。
- 不在开发 VM 修改宿主服务/防火墙/systemd/polkit/nginx/证书。
- VPS 输入（连接方式、管理域名、节点域名、端口占用、反向代理信息）在开发完成后另行提供；秘密不进入仓库/报告/日志。

---

## 执行记录（2026-11-01）

Phase 4A/4B 与 4C/4D/4E/4F 软件级实现已完成，提交：

- `316bacd` feat: add control agent enrollment and mTLS command protocol
- `71dbc31` feat: complete control agent data plane and multi-node console

证据：

- `go test ./... -count=1`、`go test -race ./internal/... -count=2`、`go test -race ./tests/integration -count=2`、`go vet ./...`、`go vet -tags e2e ./tests/e2e/...`、`gofmt -l .`、`go mod verify`、`git diff --check` 全 PASS。
- `tests/integration/control_agent_e2e_test.go` 使用真实 pinned Xray `v26.10.21`：Control + 真实 Xray Agent + 第二 mTLS Agent；真实 APPLY_CONFIG 重启/健康检查/ACTIVE、RECONCILE_USERS → IN_SYNC、traffic 批次上传、节点隔离、错误节点/吊销拒绝；`-count=2` 与 `-race` PASS。
- 原地升级检查 `/tmp/netdock-upgrade-check.sh` PASS：原 node ID/inbound/audit 保留、token 0600、standalone 冻结拒绝启动。
- 详细证据和命令日志见 `docs/phase4/ACCEPTANCE_REPORT.md`。

未完成/留待 VPS：

1. 两个真实 Xray Agent 同 VM 因固定 `127.0.0.1:10085` 冲突；需双机验收。
2. Control/Agent SIGKILL 进程级端到端恢复（租约/journal 恢复有单元测试）。
3. v2 入站写（当前 v1 兼容层 + v2 deploy）。
4. 宿主 systemd/nftables/polkit、真实域名/ACME、反向代理、公网 mTLS、跨公网断网/时延。
