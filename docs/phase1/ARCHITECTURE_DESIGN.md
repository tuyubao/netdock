# NetDock Phase 1 后端架构设计

状态：有条件通过后的修订版；实施计划可生成，禁止未经确认开始编码  
日期：2026-10-27（UTC）  
默认内核：Xray-core `v26.10.21`  
依据：[Phase 0.5 实测报告](../phase0.5/RUNTIME_POC_REPORT.md)

## 1. 目标与非目标

### 1.1 目标

- 建立 Go + Gin + SQLite 的单机单体后端基础。
- 以 NetDock 数据库作为期望状态唯一事实源。
- 通过官方 Xray HandlerService 动态收敛 Trojan/VLESS 用户运行态。
- 通过官方 Xray StatsService 采集用户上下行 counter，形成独立持久化账本。
- 生成完整、确定性、可重建的 Xray recovery config，使动态用户在 Xray 重启后恢复。
- 完整配置发布具备预检、原子替换、受控重启、健康检查和自动回滚。
- 对内核异常退出、counter 清零、NetDock/采集器崩溃提供可恢复状态机。

### 1.2 非目标

- 不开发 Web UI、桌面或移动客户端。
- 不开发多节点控制面或 Agent。
- 不实现 SingBoxAdapter。
- 不修改或 fork Xray-core。
- 不在 Phase 1 实现订阅分发、复杂计费或跨节点配额。
- 不承诺 RemoveUser 自动终止已经认证的连接；该语义必须由调用方显式选择。

## 2. 方案选择

### 2.1 考虑过的方案

| 方案 | 优点 | 缺点 | 结论 |
|---|---|---|---|
| 只维护完整 JSON，每次用户变化重启 Xray | 状态来源简单 | 放弃 HandlerService 的无损优势；全部连接受影响 | 不采用 |
| 只调用 HandlerService，不更新完整配置 | 实时变更简单、不中断连接 | Xray 重启后动态用户丢失；无法可靠恢复 | 不采用 |
| SQLite 期望状态 + HandlerService + recovery config checkpoint | 动态操作无损；重启可恢复；可审计、可对账 | 需要处理三方一致性和崩溃窗口 | **采用** |
| 完整事件溯源系统 | 历史表达能力最强 | 对单机 MVP 过度复杂 | 不采用 |

### 2.2 选定架构

```text
HTTP request / background trigger
              |
              v
       Application Service
              |
      SQLite transaction
   desired state + operation
              |
              v
       Reconciliation Worker
        /        |         \
 HandlerService |    Config Renderer
 runtime users  |    recovery JSON
                |         |
          StatsService    v
                |    Atomic Config Store
                v         |
          Usage Collector |
                |         v
                +----> Xray-core
                         |
                      systemd
```

三个状态面必须分开记录：

1. **Desired**：SQLite 中希望存在的 inbound、用户和凭证。
2. **Observed**：最后一次通过 HandlerService/GetInboundUsers 和 StatsService 看到的内核状态。
3. **Recovery config**：Xray 下次启动将加载的完整、已校验 JSON 及其哈希。

只有三者一致时，用户凭证才能标记为 `IN_SYNC`。

## 3. 单体模块设计

建议目录是实施阶段的目标结构，不在本轮创建：

```text
cmd/netdock/                 进程装配、信号与优雅退出
internal/api/                Gin 路由、DTO、错误映射
internal/auth/               管理员认证与 session
internal/database/           SQLite 连接、迁移、事务助手
internal/core/               内核无关接口和值对象
internal/core/xray/          JSON renderer、gRPC client、版本约束
internal/inbound/            inbound 期望状态与校验
internal/user/               用户、凭证、状态机、对账任务
internal/traffic/            epoch、counter 采集和 usage ledger
internal/config/             revision、渲染、diff、敏感字段隐藏
internal/deployment/         发布状态机、锁、健康检查、回滚
internal/process/            systemd 受控操作与进程身份
internal/health/             API、listener、协议级健康检查
internal/audit/              结构化审计事件
internal/secret/             凭证加密接口和本机密钥提供者
migrations/                  仅追加 SQL migrations
deploy/systemd/              Xray/NetDock unit 与最小权限策略
tests/integration/           SQLite、gRPC fake、真实 Xray 集成测试
```

### 3.1 模块职责边界

| 模块 | 拥有 | 不拥有 |
|---|---|---|
| `core/xray` | protobuf 调用、Xray JSON、错误翻译、版本检查 | 业务事务、HTTP、SQLite schema |
| `user` | 用户期望状态、撤销模式、reconcile 决策 | Xray protobuf DTO |
| `traffic` | counter epoch、delta、不可变账本 | 用户凭证生命周期 |
| `deployment` | revision 激活、锁、健康检查、回滚 | JSON 字段拼装 |
| `process` | 固定动作的 start/stop/restart/status | 任意 shell 命令 |
| `api` | 鉴权、输入校验、响应映射 | 直接调用 Xray 或 systemd |

所有后台 worker 与 HTTP handler 调用同一 application service；不得形成两套写路径。

## 4. 数据库设计

### 4.1 SQLite 运行参数

- SQLite 开启 `PRAGMA foreign_keys=ON`、`journal_mode=WAL`、`synchronous=FULL`、`busy_timeout=5000`。
- 写事务保持短小；网络/gRPC/systemd 调用不得位于 SQLite 写事务内部。
- 单进程只配置一个写连接；读取连接可单独设置，但 Phase 1 可先使用受控连接池。
- migration 只前进，不在进程启动时自动执行破坏性 downgrade。
- 时间统一存 UTC Unix milliseconds；API 层负责本地化展示。
- 主键使用应用生成的 UUIDv7/ULID 文本，避免依赖 SQLite 自增 ID 暴露顺序。

### 4.2 Schema

以下是逻辑 DDL；迁移实现时需逐条测试，不应整段直接复制上线。

```sql
CREATE TABLE schema_migrations (
    version         INTEGER PRIMARY KEY,
    applied_at_ms   INTEGER NOT NULL
);

CREATE TABLE admins (
    id              TEXT PRIMARY KEY,
    username        TEXT NOT NULL COLLATE NOCASE UNIQUE,
    password_hash   TEXT NOT NULL,
    disabled_at_ms  INTEGER,
    created_at_ms   INTEGER NOT NULL,
    updated_at_ms   INTEGER NOT NULL
);

CREATE TABLE nodes (
    id                    TEXT PRIMARY KEY,
    name                  TEXT NOT NULL UNIQUE,
    core_type             TEXT NOT NULL CHECK (core_type = 'xray'),
    core_version_required TEXT NOT NULL DEFAULT '26.10.21',
    grpc_endpoint         TEXT NOT NULL,
    active_revision_id    TEXT REFERENCES config_revisions(id) ON DELETE SET NULL,
    desired_generation    INTEGER NOT NULL DEFAULT 0,
    observed_generation   INTEGER NOT NULL DEFAULT 0,
    status                TEXT NOT NULL,
    created_at_ms         INTEGER NOT NULL,
    updated_at_ms         INTEGER NOT NULL
);

CREATE TABLE node_mutation_leases (
    node_id             TEXT PRIMARY KEY REFERENCES nodes(id) ON DELETE CASCADE,
    owner_kind          TEXT CHECK (owner_kind IN (
                            'DESIRED_WRITE','USER_OPERATION','CHECKPOINT',
                            'DEPLOYMENT','RECONCILE'
                        )),
    owner_id            TEXT,
    fencing_token       INTEGER NOT NULL DEFAULT 0 CHECK (fencing_token >= 0),
    acquired_at_ms      INTEGER,
    lease_expires_at_ms INTEGER,
    CHECK (
        (owner_kind IS NULL AND owner_id IS NULL AND acquired_at_ms IS NULL
         AND lease_expires_at_ms IS NULL)
        OR
        (owner_kind IS NOT NULL AND owner_id IS NOT NULL
         AND acquired_at_ms IS NOT NULL
         AND lease_expires_at_ms > acquired_at_ms)
    )
);

CREATE TABLE inbounds (
    id              TEXT PRIMARY KEY,
    node_id         TEXT NOT NULL REFERENCES nodes(id) ON DELETE RESTRICT,
    tag             TEXT NOT NULL,
    protocol        TEXT NOT NULL CHECK (protocol IN ('trojan','vless')),
    enabled         INTEGER NOT NULL CHECK (enabled IN (0,1)),
    listen_address  TEXT NOT NULL,
    listen_port     INTEGER NOT NULL CHECK (listen_port BETWEEN 1 AND 65535),
    transport_json  TEXT NOT NULL,
    tls_json        TEXT NOT NULL,
    revision        INTEGER NOT NULL DEFAULT 1,
    created_at_ms   INTEGER NOT NULL,
    updated_at_ms   INTEGER NOT NULL,
    UNIQUE(node_id, tag),
    UNIQUE(node_id, listen_address, listen_port)
);

CREATE TABLE users (
    id              TEXT PRIMARY KEY,
    display_name    TEXT NOT NULL,
    status          TEXT NOT NULL CHECK (status IN (
                        'PENDING','ACTIVE','SUSPENDED','REVOKING','REVOKED','ERROR'
                    )),
    expires_at_ms   INTEGER,
    traffic_limit_bytes INTEGER CHECK (
                        traffic_limit_bytes IS NULL OR traffic_limit_bytes >= 0
                    ),
    created_at_ms   INTEGER NOT NULL,
    updated_at_ms   INTEGER NOT NULL
);

CREATE TABLE user_credentials (
    id                 TEXT PRIMARY KEY,
    user_id            TEXT NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
    inbound_id         TEXT NOT NULL REFERENCES inbounds(id) ON DELETE RESTRICT,
    protocol           TEXT NOT NULL CHECK (protocol IN ('trojan','vless')),
    runtime_key        TEXT NOT NULL UNIQUE,
    secret_ciphertext  BLOB NOT NULL,
    secret_nonce       BLOB NOT NULL,
    key_version        INTEGER NOT NULL,
    desired_present    INTEGER NOT NULL CHECK (desired_present IN (0,1)),
    sync_state         TEXT NOT NULL CHECK (sync_state IN (
                           'PENDING','CHECKPOINTING','APPLYING_RUNTIME',
                           'VERIFYING','IN_SYNC','DRIFTED','ERROR'
                       )),
    observed_present   INTEGER,
    generation         INTEGER NOT NULL,
    last_error_code    TEXT,
    last_error_message TEXT,
    reconciled_at_ms   INTEGER,
    created_at_ms      INTEGER NOT NULL,
    updated_at_ms      INTEGER NOT NULL,
    UNIQUE(user_id, inbound_id)
);

CREATE TABLE runtime_user_operations (
    id                  TEXT PRIMARY KEY,
    node_id             TEXT NOT NULL REFERENCES nodes(id) ON DELETE RESTRICT,
    credential_id       TEXT NOT NULL REFERENCES user_credentials(id) ON DELETE RESTRICT,
    operation           TEXT NOT NULL CHECK (operation IN ('ADD','REMOVE','REPLACE')),
    revoke_mode         TEXT CHECK (revoke_mode IN (
                            'REJECT_NEW','RESTART_CORE_DROP_ALL'
                        )),
    target_generation   INTEGER NOT NULL,
    fencing_token       INTEGER,
    state               TEXT NOT NULL CHECK (state IN (
                            'PENDING','CHECKPOINTING','APPLYING_RUNTIME',
                            'VERIFYING','SUCCEEDED','RETRYABLE','FAILED','SUPERSEDED'
                        )),
    attempts            INTEGER NOT NULL DEFAULT 0,
    next_attempt_at_ms  INTEGER,
    lease_owner         TEXT,
    lease_expires_at_ms INTEGER,
    idempotency_key     TEXT NOT NULL UNIQUE,
    error_code          TEXT,
    error_message       TEXT,
    created_at_ms       INTEGER NOT NULL,
    updated_at_ms       INTEGER NOT NULL
);

CREATE TABLE config_revisions (
    id                   TEXT PRIMARY KEY,
    node_id              TEXT NOT NULL REFERENCES nodes(id) ON DELETE RESTRICT,
    generation           INTEGER NOT NULL,
    kind                 TEXT NOT NULL CHECK (kind IN ('DRAFT','RECOVERY','RELEASE')),
    state                TEXT NOT NULL CHECK (state IN (
                             'DRAFT','VALIDATED','ACTIVE','SUPERSEDED','REJECTED'
                         )),
    content_path         TEXT NOT NULL,
    content_sha256       TEXT NOT NULL,
    redacted_diff_json   TEXT,
    validation_json      TEXT,
    created_by_admin_id  TEXT REFERENCES admins(id) ON DELETE SET NULL,
    created_at_ms        INTEGER NOT NULL,
    UNIQUE(node_id, generation, kind)
);

CREATE INDEX idx_config_revisions_hash
    ON config_revisions(node_id, content_sha256);

CREATE TABLE deployments (
    id                    TEXT PRIMARY KEY,
    node_id               TEXT NOT NULL REFERENCES nodes(id) ON DELETE RESTRICT,
    candidate_revision_id TEXT NOT NULL REFERENCES config_revisions(id),
    previous_revision_id  TEXT REFERENCES config_revisions(id),
    expected_active_hash  TEXT,
    fencing_token         INTEGER,
    state                 TEXT NOT NULL CHECK (state IN (
                              'VALIDATING','READY','APPLYING','VERIFYING','ACTIVE',
                              'ROLLING_BACK','ROLLED_BACK','REJECTED','DEGRADED'
                          )),
    lease_owner           TEXT,
    lease_expires_at_ms   INTEGER,
    started_at_ms         INTEGER NOT NULL,
    finished_at_ms        INTEGER,
    error_code            TEXT,
    error_message         TEXT
);

CREATE UNIQUE INDEX one_live_deployment_per_node
ON deployments(node_id)
WHERE state IN ('VALIDATING','READY','APPLYING','VERIFYING','ROLLING_BACK');

CREATE TABLE deployment_checks (
    id              TEXT PRIMARY KEY,
    deployment_id   TEXT NOT NULL REFERENCES deployments(id) ON DELETE CASCADE,
    phase           TEXT NOT NULL CHECK (phase IN ('CANDIDATE','ACTIVE','ROLLBACK')),
    check_type      TEXT NOT NULL,
    status          TEXT NOT NULL CHECK (status IN ('PASS','FAIL','SKIP')),
    duration_ms     INTEGER NOT NULL,
    details_json    TEXT NOT NULL,
    created_at_ms   INTEGER NOT NULL
);

CREATE TABLE core_epochs (
    id                 TEXT PRIMARY KEY,
    node_id            TEXT NOT NULL REFERENCES nodes(id) ON DELETE RESTRICT,
    pid                 INTEGER,
    process_started_ms  INTEGER,
    xray_uptime_seconds INTEGER,
    config_sha256       TEXT,
    reason              TEXT NOT NULL CHECK (reason IN (
                            'DISCOVERED','START','RESTART','COUNTER_RESET','UNKNOWN'
                        )),
    integrity_status    TEXT NOT NULL CHECK (integrity_status IN (
                            'OPEN','COMPLETE','INCOMPLETE'
                        )),
    anomaly_reason      TEXT CHECK (anomaly_reason IN (
                            'API_UNAVAILABLE','UNGRACEFUL_EXIT','COUNTER_RESET',
                            'IDENTITY_AMBIGUOUS','SAMPLE_GAP'
                        )),
    opened_at_ms        INTEGER NOT NULL,
    last_sampled_at_ms  INTEGER,
    incomplete_since_ms INTEGER,
    closed_at_ms        INTEGER,
    CHECK (
        (integrity_status != 'INCOMPLETE') OR anomaly_reason IS NOT NULL
    ),
    UNIQUE(node_id, pid, process_started_ms)
);

CREATE TABLE traffic_cursors (
    node_id             TEXT NOT NULL REFERENCES nodes(id) ON DELETE RESTRICT,
    core_epoch_id       TEXT NOT NULL REFERENCES core_epochs(id) ON DELETE RESTRICT,
    runtime_key         TEXT NOT NULL,
    direction           TEXT NOT NULL CHECK (direction IN ('UPLINK','DOWNLINK')),
    last_counter_bytes  INTEGER NOT NULL CHECK (last_counter_bytes >= 0),
    baseline_kind       TEXT NOT NULL CHECK (baseline_kind IN (
                            'KNOWN_ZERO_NEW_USER','KNOWN_ZERO_NEW_EPOCH',
                            'CONTINUOUS','UNKNOWN_TAKEOVER'
                        )),
    observed_at_ms      INTEGER NOT NULL,
    PRIMARY KEY(node_id, core_epoch_id, runtime_key, direction)
);

CREATE TABLE traffic_gaps (
    id                  TEXT PRIMARY KEY,
    node_id             TEXT NOT NULL REFERENCES nodes(id) ON DELETE RESTRICT,
    core_epoch_id       TEXT NOT NULL REFERENCES core_epochs(id) ON DELETE RESTRICT,
    runtime_key         TEXT,
    reason              TEXT NOT NULL CHECK (reason IN (
                            'UNKNOWN_TAKEOVER_BASELINE','API_UNAVAILABLE',
                            'COLLECTOR_PAUSED','UNGRACEFUL_EXIT','COUNTER_RESET'
                        )),
    started_at_ms       INTEGER NOT NULL,
    ended_at_ms         INTEGER,
    last_known_counter  INTEGER CHECK (last_known_counter >= 0),
    details_json        TEXT NOT NULL,
    created_at_ms       INTEGER NOT NULL
);

CREATE TABLE usage_ledger (
    id                  TEXT PRIMARY KEY,
    node_id             TEXT NOT NULL REFERENCES nodes(id) ON DELETE RESTRICT,
    user_id             TEXT NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
    credential_id       TEXT NOT NULL REFERENCES user_credentials(id) ON DELETE RESTRICT,
    core_epoch_id       TEXT NOT NULL REFERENCES core_epochs(id) ON DELETE RESTRICT,
    direction           TEXT NOT NULL CHECK (direction IN ('UPLINK','DOWNLINK')),
    delta_bytes         INTEGER NOT NULL CHECK (delta_bytes >= 0),
    counter_before      INTEGER NOT NULL CHECK (counter_before >= 0),
    counter_after       INTEGER NOT NULL CHECK (counter_after >= 0),
    observed_at_ms      INTEGER NOT NULL,
    idempotency_key     TEXT NOT NULL UNIQUE,
    source              TEXT NOT NULL DEFAULT 'XRAY_STATS'
);

CREATE INDEX usage_ledger_user_time
ON usage_ledger(user_id, observed_at_ms);

CREATE TABLE usage_cycles (
    id              TEXT PRIMARY KEY,
    user_id         TEXT NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
    starts_at_ms    INTEGER NOT NULL,
    ends_at_ms      INTEGER,
    baseline_bytes  INTEGER NOT NULL DEFAULT 0,
    reason          TEXT NOT NULL CHECK (reason IN ('CREATED','MANUAL_RESET','BILLING')),
    created_at_ms   INTEGER NOT NULL
);

CREATE TABLE audit_logs (
    id              TEXT PRIMARY KEY,
    actor_type      TEXT NOT NULL CHECK (actor_type IN ('ADMIN','SYSTEM')),
    actor_id        TEXT,
    action          TEXT NOT NULL,
    resource_type   TEXT NOT NULL,
    resource_id     TEXT,
    request_id      TEXT,
    outcome         TEXT NOT NULL CHECK (outcome IN ('SUCCESS','FAILURE')),
    details_json    TEXT NOT NULL,
    created_at_ms   INTEGER NOT NULL
);

CREATE TABLE system_settings (
    key             TEXT PRIMARY KEY,
    value_json      TEXT NOT NULL,
    updated_at_ms   INTEGER NOT NULL
);
```

### 4.3 Schema 约束说明

- `runtime_key` 是写入 Xray user `email` 的不透明稳定标识，例如 `nd:<credential-id>`；不得使用可变邮箱、显示名、密码或 VLESS 协议凭证 UUID。
- `runtime_key` 永不复用，即使用户删除后重建也生成新值，避免历史流量串账。
- `secret_ciphertext` 使用 AEAD；主密钥不放 SQLite，来自权限受控的本机文件或 systemd credential。
- 用户和 credential 初期使用软删除/墓碑语义；有账本或审计引用时禁止物理级联删除。
- `usage_ledger` 只追加，不 update/delete；展示总量通过聚合查询或后续 materialized summary 获得。
- `core_epochs.integrity_status` 表达内核生命周期整体完整性；`traffic_gaps` 表达用户/方向级未知基线或采样缺口。二者都不得用估算流量静默填平。
- `traffic_limit_bytes` 只在统计可靠性策略获批准后执行；Schema 先保留能力。

## 5. CoreAdapter 与 XrayAdapter

### 5.1 内核无关接口

```go
type CoreAdapter interface {
    Identity(ctx context.Context) (CoreIdentity, error)
    Capabilities(ctx context.Context) CapabilitySet

    RenderConfig(ctx context.Context, desired DesiredConfig) (RenderedConfig, error)
    ValidateConfig(ctx context.Context, candidate RenderedConfig) (ValidationReport, error)
    InspectRuntime(ctx context.Context) (RuntimeSnapshot, error)
}

type RuntimeUserManager interface {
    ListRuntimeUsers(ctx context.Context, inboundTag string) ([]RuntimeUser, error)
    AddRuntimeUser(ctx context.Context, inboundTag string, user RuntimeUser) error
    RemoveRuntimeUser(ctx context.Context, inboundTag, runtimeKey string) error
}

type TrafficCounterReader interface {
    ReadUserCounters(ctx context.Context) (CounterSnapshot, error)
}

type ConfigActivator interface {
    Activate(ctx context.Context, request ActivationRequest) (ActivationResult, error)
    Rollback(ctx context.Context, request RollbackRequest) (ActivationResult, error)
}

type ProcessController interface {
    Status(ctx context.Context) (ProcessStatus, error)
    Restart(ctx context.Context) error
}
```

拆分理由：

- `CoreAdapter` 只表达格式、能力和运行态读取。
- HandlerService 与 StatsService 是可选能力，未来 SingBoxAdapter 不需要伪造相同能力。
- 配置部署事务由 `deployment` service 协调，不能隐藏在一个模糊的 `ApplyConfig([]byte)` 中。
- `ProcessController` 是受控系统能力，不属于 protobuf adapter。

### 5.2 关键值对象

```go
type CoreIdentity struct {
    Kind       string
    Version    string
    APIAddress string
}

type CapabilitySet struct {
    DynamicUsers       map[Protocol]MutationCapability
    UserTraffic        TrafficCapability
    FullConfigApply    ApplyCapability
    ConnectionControl  ConnectionCapability
}

type MutationCapability struct {
    Supported                bool
    PreservesExistingStreams bool
    Persistence              string // "EXTERNAL_CHECKPOINT_REQUIRED"
}

type RuntimeUser struct {
    RuntimeKey string
    Protocol   Protocol
    Level      uint32
    Credential CredentialMaterial
}

type CounterSnapshot struct {
    ObservedAt time.Time
    Core       CoreProcessIdentity
    Counters   []UserCounter
}

type UserCounter struct {
    RuntimeKey string
    Direction  Direction
    Bytes      uint64
}
```

`internal/core` 不导入 Xray protobuf package；XrayAdapter 在边界内完成 protobuf 与领域类型互转。

### 5.3 XrayAdapter 实现约束

- 版本启动门：连接 API 后核对版本严格等于或属于显式允许范围；未知版本拒绝写操作。
- gRPC 使用 deadline、连接复用、keepalive 和规范化 status code；不进行无界重试。
- `AddRuntimeUser` 使用 HandlerService `AlterInbound(AddUserOperation)`。
- `RemoveRuntimeUser` 使用 HandlerService `AlterInbound(RemoveUserOperation)`。
- `ListRuntimeUsers` 使用 `GetInboundUsers`，只比较 `runtime_key` 与协议必要字段。
- `ReadUserCounters` 使用 StatsService `QueryStats`，只接受严格匹配 `user>>><runtime_key>>>traffic>>>uplink|downlink` 的名称。
- 不使用 StatsService reset 作为常规采集手段。
- renderer 使用 Go typed structs + `encoding/json`，不得使用字符串替换。
- Xray API inbound/outbound 和 routing rule 由 renderer 固定生成，管理端口不接受普通业务输入。

### 5.4 Task 4 验收决议（2026-10-30，已批准）

以下决议是对 §5.3、§8.3 的修订与澄清，作为后续任务的约束：

1. **版本门必须 fail-closed，且当前无真实观测源。** Xray-core v26.10.21 的 gRPC API 没有 version RPC（§5.3「连接 API 后核对版本」、§8.3「Xray gRPC API version/StatsService 可用」在 v26.10.21 上不可实现）。Task 4 以可注入的 `VersionProbe` 抽象版本观测源；**未获得真实版本观测时不得视为版本验证成功**。P1.3 必须实现 fail-closed 版本门（例如通过 systemd 版本输出观测），未知或无法观测的版本拒绝写操作。
2. **`ListRuntimeUsers` 返回脱敏凭据**（§5.3「只比较 runtime_key 与协议必要字段」的凭据比较部分推迟）。当前运行态视图不携带 `Secret`，因此 Task 4 无法检测凭据漂移。
3. **凭据漂移检测推迟至 P1.4。** 届时评估 HMAC-SHA-256 指纹与运行态可观测性；无法验证时必须明确标记 `UNKNOWN`/`UNVERIFIABLE`，不得冒充一致。
4. 接受方案 B：自行生成 Xray protobuf/gRPC stubs（`internal/xraypb/`，完整官方导入闭包、独立 `tools/` 模块与哈希清单，见 `internal/xraypb/MANIFEST.md`），不引入 `github.com/xtls/xray-core` 到主模块依赖。

## 6. 用户状态机与对账

### 6.1 用户业务状态

```text
PENDING
   | create desired credential
   v
ACTIVE <-----------------------------+
   | suspend / expire / quota         | resume
   v                                  |
SUSPENDED ----------------------------+
   |
   | delete
   v
REVOKING ---- reconcile success ----> REVOKED
   |
   +---- terminal failure ----------> ERROR
```

业务状态与同步状态分离。一个 `ACTIVE` 用户仍可能因 Xray 不可达而具有 `credential.sync_state=DRIFTED`，API 必须同时返回两个维度。

### 6.2 credential 同步状态

```text
PENDING -> CHECKPOINTING -> APPLYING_RUNTIME -> VERIFYING -> IN_SYNC
              |                  |                 |           |
              +---- retry -------+-----------------+           | observed mismatch
                                                               v
                         ERROR <-------- retry ------------ DRIFTED
```

`IN_SYNC` 是一个可证明状态，而不是乐观状态：必须同时满足数据库 desired generation、active recovery revision generation 和刚刚成功读取的 Xray observed state 一致。API 不可达、读取超时或结果不完整时只能保持/转为 `DRIFTED`，绝不能据历史缓存标记 `IN_SYNC`。

### 6.3 统一节点 mutation lease 与 generation fencing

所有会改变 desired state、recovery config、Xray 用户运行态或 active config 的动作，共用一个节点级 mutation coordinator：

- `node_mutation_leases` 包含 `node_id`、`owner_kind`、`owner_id`、`lease_expires_at_ms` 和单调递增 `fencing_token`；用户 operation、checkpoint 和 deployment 都保存取得的 token。
- HTTP desired-state 写入也必须先取得短 lease，在同一 SQLite 事务内递增 `nodes.desired_generation` 并创建 operation；完整发布持有长 lease 时，请求返回 accepted/queued 或 conflict，不绕过协调器直接改表。
- worker 每次产生外部副作用前、每次把状态推进到终态前，都以 `node_id + fencing_token + target_generation` 做 compare-and-swap。过期 owner 即使稍后恢复，也不能覆盖新 owner 的结果。
- recovery revision 保存 `generation`；atomic rename 前再次核对 lease token 与 current desired generation。任一不匹配都丢弃候选并从新快照重渲染。
- traffic collector 只读并可并发；它通过 epoch/cursor 事务保证自身一致性，不取得 mutation lease。

**Task 5 验收决议（2026-10-30，已批准）：** 接受节点级 SQLite 持久化租约、单调 fencing token 与 TTL 过期接管；租约时间判断只使用数据库时钟（`unixepoch('subsec')*1000`），续期有界且过期只能重新获取；数据库 fencing 仅守卫 NetDock 自身派生状态（SQLite、配置文件、经适配器下发的操作），**不能撤销已经派发的 Xray/systemd 外部副作用**，这类操作必须幂等并由观察态对账收敛。`Lease.AssertCurrent` 当前不接受 `context.Context`、内部使用 `context.Background()`；它是单行读且不会阻塞于外部调用，但集成时必须复核该阻塞风险，并优先评估为 `AssertCurrent` 增加 context 支持。

节点配置相关工作只有一条串行提交序列：

```text
desired DB commit(generation N)
        -> validated recovery checkpoint(N)
        -> HandlerService runtime mutation(N)
        -> observed verification(N)
        -> IN_SYNC(N)
```

完整配置发布同样在该序列中取得 lease，始终从最新 generation 渲染。这样动态用户操作与发布并发时只有明确的先后顺序，不存在两个 writer 同时替换 active/recovery 文件。

### 6.4 创建/启用用户

1. SQLite 事务：创建/更新 user 与 credential，递增 generation，插入 `runtime_user_operations(ADD)`。
2. worker 取得节点 mutation lease；读取最新 generation，旧 operation 自动标记 superseded，不能产生副作用。
3. 从该 generation 的数据库快照渲染完整 recovery config，执行 `xray run -test`；核对 fencing token/generation 后原子替换 recovery 文件并持久化 revision。
4. 为全新且可证明此前不存在的 `runtime_key`，在当前 epoch 写入 `KNOWN_ZERO_NEW_USER` 的零值 traffic cursor；这必须先于 AddUser，使 AddUser 后立即产生的流量能从零累计。
5. 调用 HandlerService AddUser；`already exists` 不直接当成功，随后读取运行态核对内容。
6. 通过 GetInboundUsers 验证 `runtime_key` 和凭证内容与 target generation 一致。
7. SQLite CAS 事务标记 operation `SUCCEEDED`、credential `IN_SYNC`；若 API 不可达则保持非终态并重试。
8. API 只有在运行态验证与 recovery checkpoint 都成功后才返回完全成功；否则返回 accepted/pending 或明确失败状态。

checkpoint 必须先于 runtime mutation。这样 checkpoint 失败不会制造只能存在于 Xray 内存的用户；若 checkpoint 成功后 NetDock 崩溃，启动恢复会依据 generation 继续 HandlerService 操作。

### 6.5 删除/禁用用户

调用方必须选择撤销模式：

- `REJECT_NEW`：HandlerService RemoveUser；已有已认证连接继续工作。这是默认且无损的行为。
- `RESTART_CORE_DROP_ALL`：先从 recovery config 移除目标用户，再受控重启整个 Xray；会断开该节点全部连接，不只目标用户。需要更高权限、二次确认和独立审计事件。

当前 Xray API 没有按用户列出并关闭所有现有连接的可靠接口，所以 Phase 1 不提供虚假的“仅踢此用户”选项。

默认删除流程：

1. SQLite 事务设置 `desired_present=0`、user `REVOKING`，插入 REMOVE operation。
2. worker 取得节点 lease，先渲染、校验并原子 checkpoint 不含该凭证的 recovery config。
3. worker 调用 RemoveUser。
4. GetInboundUsers 验证 `runtime_key` 不存在。
5. fencing/generation CAS 成功后标记 credential `IN_SYNC`、user `REVOKED`。

先 checkpoint 再 RemoveUser 可保证任意时刻 Xray 重启都不会从旧配置复活已完成撤销的凭证。REPLACE 同样先 checkpoint 新凭证，再执行旧凭证 Remove + 新凭证 Add；中途失败保持非 `IN_SYNC` 并按 observed state 幂等补偿。

### 6.6 各阶段崩溃恢复

| 崩溃/失败点 | 可观察状态 | 恢复动作 |
|---|---|---|
| desired commit 后、checkpoint 前 | DB generation 新，recovery/运行态旧 | 新 owner 取得更高 fencing token，重做 checkpoint |
| checkpoint 临时文件写入中 | active recovery 仍旧 | 删除孤立临时文件，重渲染 |
| atomic rename 后、revision DB commit 前 | 文件 hash 新，DB revision 旧 | 以文件 hash + generation manifest 校验后补记 revision；不匹配则重渲染 |
| checkpoint 成功、gRPC 调用前 | DB/recovery 新，运行态旧 | 对账后执行 HandlerService |
| gRPC 成功、结果持久化前 | DB/recovery 新，运行态可能新 | GetInboundUsers 验证后幂等推进，不盲目重复 |
| observed verify 时 API 不可达 | 无法证明运行态 | 标记 `DRIFTED`/retryable，禁止 `IN_SYNC` |
| checkpoint 失败后 Xray 重启 | Xray 加载旧 recovery | readiness 保持非 ready；取得 lease 后按最新 desired 重新 checkpoint、reconcile，最终收敛 |
| lease 过期的旧 worker恢复 | token 已失效 | 所有 CAS 与文件发布均拒绝，旧 worker退出 |

### 6.7 启动与周期对账

启动顺序：数据库迁移检查 → Xray 进程/API 身份检查 → core epoch 判定 → recovery config hash 检查 → 用户全量 reconcile → 启动增量 worker → 启动流量采集。

周期 reconcile：

1. 从 DB 读取每个启用 inbound 的 desired runtime keys。
2. 从 HandlerService 读取 observed keys。
3. `desired - observed` 生成 ADD；`observed - desired` 生成 REMOVE，但只有在 API 查询成功且结果完整时才能计算差集。
4. 对同 key 但凭证材料不一致生成 REPLACE（Remove + Add，带补偿和验证）。
5. 不认识且非 `nd:` namespace 的外部用户默认报告 drift，不自动删除；避免误删人工管理对象。
6. 对 `nd:` namespace 内的孤儿用户可按策略自动删除。

触发条件：NetDock 启动、检测到 Xray PID/uptime 变化、gRPC 重新连接、每 30 秒周期巡检、管理员显式 reconcile。

启动时先恢复/终结 active deployment，再取得 mutation lease，从最新 desired generation 生成 recovery checkpoint并完成全量 reconcile；完成前 mutation readiness 为 false。只读 API 可以返回 `CORE_UNAVAILABLE` 或 `RECONCILING`，但不得返回伪造的同步状态。

## 7. 流量统计与持久化

### 7.1 不使用 reset 的原因

StatsService counter reset 与 SQLite commit 无法组成原子事务：

- API reset 成功、DB 写失败会永久丢量。
- DB 先写、API reset 失败会重复累计。

因此 Phase 1 读取单调累计 counter，不调用 reset；“用户重置流量”通过新的 `usage_cycle` 基线实现。

### 7.2 采集算法

每个采集周期：

1. 读取 Xray process identity：PID、process start time、StatsService uptime、active config hash。
2. 与当前 open `core_epoch` 比较；identity 变化时先判定旧 epoch 是否有受控关停前最终采样。正常闭合标记 `COMPLETE`；非正常退出、API 长期不可达或无法解释的 counter 倒退标记 `INCOMPLETE`，写 `anomaly_reason`、`incomplete_since_ms` 和 `traffic_gaps`，再开启新 epoch。
3. 调用 QueryStats 获取所有 NetDock `runtime_key` counter。
4. 在一个 SQLite `IMMEDIATE` 事务中逐项读取 cursor：
   - `KNOWN_ZERO_NEW_USER`：用户创建流程已经在 AddUser 前写入零 cursor；首次读数全部记入 ledger，避免“创建后立即用量”被当作 baseline 丢弃。
   - `KNOWN_ZERO_NEW_EPOCH`：Xray 新进程 counter 从零开始；对所有已知 desired credential 预置零 cursor，首次读数全部记账。旧 epoch 是否丢量单独由完整性状态表达。
   - `CONTINUOUS`：NetDock/collector 重启但 Xray identity 未变，使用 SQLite 持久 cursor 继续计算，不重建 baseline。
   - 无 cursor 且是接管既有 runtime user：当前值来源不明，写 `UNKNOWN_TAKEOVER` baseline、delta=0，并创建 `UNKNOWN_TAKEOVER_BASELINE` gap；不得把接管前流量归给当前账期。
   - `current >= previous`：delta=`current-previous`。
   - `current < previous`：不能简单吞掉差值；关闭旧 epoch为 `INCOMPLETE/COUNTER_RESET`、记录 gap，开启 `KNOWN_ZERO_NEW_EPOCH` 后把当前值从零记入新 epoch。
5. 对 delta>0 写入不可变 `usage_ledger`，同时更新 cursor。
6. 同一事务更新 `core_epochs.last_sampled_at_ms`；提交后再更新 worker 内存状态，内存不是事实源。

`idempotency_key = sha256(node|epoch|runtime_key|direction|before|after)`，相同窗口重放不会重复入账。

### 7.3 崩溃恢复

| 故障点 | 恢复行为 |
|---|---|
| collector 在读 API 前崩溃 | 无状态变化，下次正常采集 |
| 读 API 后、DB 事务前崩溃 | counter 未 reset，下次包含相同累计值 |
| ledger 写入中途崩溃 | SQLite 原子回滚，cursor 不前进 |
| DB commit 后、worker 确认前崩溃 | idempotency key 阻止重复 ledger |
| NetDock/collector 重启，Xray 未变 | 从持久 cursor 连续采集，不丢量、不重复 |
| Xray 正常重启 | pre-stop 最终采样成功则旧 epoch `COMPLETE`；新 epoch 从已知零基线累计 |
| Xray kill -9 | 最后采样至进程死亡的字节不可恢复；旧 epoch 标记 `INCOMPLETE/UNGRACEFUL_EXIT` 并记录 gap |
| 长时间采集暂停后 Xray 崩溃 | gap 从 `last_sampled_at_ms` 开始，到可确定的进程死亡时间或故障发现时间结束；不声称缺口小于实际暂停时间 |
| 管理员逻辑重置 | 新建 usage cycle，不 reset 内核 counter |

采集间隔提案为 5 秒，jitter ±500 ms。只有 collector 持续健康时，突然崩溃的通常不可恢复窗口才约等于采集间隔加调度延迟；暂停期间不能使用该上界。API 必须返回 epoch integrity、最后采样时间和 gap 区间，不能声称绝对计费级无损。

### 7.4 配额

- 配额判断基于当前 `usage_cycle` 中 ledger 聚合，不直接读取 Xray 当前 counter。
- 达限后创建 `REJECT_NEW` REMOVE operation。
- 已有连接可能继续产生流量；配额语义定义为“达到阈值后拒绝新连接”，不是立即切断在线流。
- 若选择 `RESTART_CORE_DROP_ALL`，必须明确会影响节点全部用户。

## 8. 配置发布与回滚

### 8.1 两类配置写入

1. **Recovery checkpoint**：用户动态变化后重建完整 JSON、校验并原子替换，但不重启 Xray。
2. **Release deployment**：inbound、TLS、transport、API 或其他结构变化，需要受控重启与健康检查。

两者共享同一 deterministic renderer、文件存储和节点 mutation lease，不允许使用互相独立的锁。checkpoint 不重启；release deployment 会替换 active 文件并重启，但二者都必须携带 desired generation 与 fencing token。

### 8.2 发布状态机

```text
VALIDATING --fail--> REJECTED
    |
    v
  READY
    |
    v
 APPLYING
    |
    v
 VERIFYING --success--> ACTIVE
    |
    +--failure--> ROLLING_BACK --> ROLLED_BACK
                                      |
                                      +-- rollback verification fail --> DEGRADED
```

### 8.3 发布步骤

1. 获取统一节点 mutation lease，记录 fencing token，并验证 `expected_active_hash`；等待/接管早先非终态 operation 后再从最新 desired generation 建立一致快照。
2. 在 revision store 写包含 generation manifest 的 candidate 临时文件；设置 `0600`，fsync 文件。
3. 执行固定 argv：`xray run -test -c <candidate>`，禁止 shell 拼接。
4. 做 NetDock 语义检查：tag/runtime_key 唯一、管理 API 固定 loopback、端口冲突策略、证书文件权限和引用完整性。
5. 备份当前 active revision 的路径、hash、mode、owner。
6. 在原子 rename 前以 fencing token + desired generation 做 CAS；generation 已变化则候选作废并从步骤 1 重来。CAS 成功才 rename candidate 到 active path并 fsync 父目录。
7. 通过受控 `ProcessController.Restart` 重启 Xray。
8. 健康检查按顺序执行：
   - systemd active + PID/process start time 改变；
   - Xray gRPC StatsService 可用；内核版本经 `VersionProbe` 观测（v26.10.21 gRPC API 无 version RPC，见 §5.4）;
   - 期望 TCP listeners 存在且归属 Xray PID；
   - Trojan/VLESS 本机协议级 canary；
   - HandlerService 用户抽样/全量 reconcile。
9. 全部通过后再次核对 fencing token/generation，标记 revision/deployment ACTIVE，开启新 core epoch，然后在同一 lease 内做用户全量 observed reconcile。
10. 任一失败：恢复 previous 文件、再次 restart、执行 rollback 同等级健康检查。

### 8.4 异常恢复

- 每个 deployment 步骤前后持久化状态；进程重启后扫描非终态 deployment。
- active file hash 等于 candidate 且健康检查通过：收敛为 ACTIVE。
- active file hash 等于 previous：继续/确认 rollback。
- hash 两者都不等：进入 DEGRADED，不自动覆盖未知文件，要求人工处理。
- lease 有超时但 operation 必须幂等；超时只允许另一 worker接管，不代表操作失败。
- 完整发布持有 lease 时到达的用户修改不得直接调用 HandlerService；它在 lease 后排队。若 desired 写入发生在 candidate 渲染前则被纳入本次发布，发生在发布后则由下一 operation checkpoint + 动态 reconcile 收敛。
- 发布重启后若 Xray API 暂不可达，deployment 保持 `VERIFYING`；不得把任何 credential 标记为 `IN_SYNC`。只有健康检查与全量 observed reconcile 都成功才能 ACTIVE。
- `DEGRADED` 时禁止新发布和动态用户写操作，但保留只读状态、诊断和回滚入口。

## 9. 进程与本地 gRPC 安全

### 9.1 Xray 管理接口

- API inbound 固定绑定 `127.0.0.1`，地址和端口不允许经普通 API 修改。
- 不发布 Docker/公网端口；生产环境直接使用 host loopback。
- Xray gRPC 本身不提供满足 NetDock 要求的强认证，不能只依靠“秘密端口”。
- Xray 官方 `ApiObject.listen` 文档只承诺 IP:port，本设计不假设 Unix domain socket。固定端口示例为 `127.0.0.1:10085`。[Xray 官方 API 文档](https://xtls.github.io/en/config/api.html)
- Ubuntu 24.04 最小实现使用 nftables output hook 的 socket UID allow-list。systemd 255 的 `NFTSet=user:inet:netdock_acl:api_clients` 自动维护服务 UID 集合，nftables 用 `meta skuid` 匹配发起 socket 的 UID。[systemd 255 NFTSet 文档](https://www.freedesktop.org/software/systemd/man/255/systemd.resource-control.html)；[nftables skuid 文档](https://wiki.nftables.org/wiki-nftables/index.php/Matching_packet_metainformation)
- NetDock 与 Xray 使用独立非 root 用户；配置/凭证文件按最小权限共享组读取。
- gRPC client 只连接配置中的固定 endpoint，不接受 HTTP 请求参数指定地址。

建议由安装包写入 `/etc/nftables.d/netdock-api.nft`，核心规则为：

```text
table inet netdock_acl {
  set api_clients { typeof meta skuid; }
  chain output {
    type filter hook output priority -10; policy accept;
    ip daddr 127.0.0.1 tcp dport 10085 meta skuid @api_clients accept
    ip daddr 127.0.0.1 tcp dport 10085 reject with tcp reset
  }
}
```

`netdock.service` 增加 `NFTSet=user:inet:netdock_acl:api_clients`。集合为空时规则拒绝全部 API 访问，属于 fail-closed；Xray unit 使用 `Requires=nftables.service`/`After=nftables.service` 并在 `ExecStartPre` 检查表、集合、拒绝规则存在，缺失时拒绝启动。固定 UID 的 NetDock 进程加入 allow-list；其他普通本机用户、`nobody` 及公网来源均不能连接。root 仍可修改防火墙，这是主机管理员信任边界，不宣称能抵御已获得 root 的攻击者。

2026-10-27 在当前 Ubuntu 24.04.5 LTS 主机上完成只读/语法验证：kernel `6.8.0-146-generic`、systemd `255.4-1ubuntu8.18`、nftables `1.0.9`；本机 man page 包含 `NFTSet`/`meta skuid`，以上 ruleset 经 `nft -c -f /dev/stdin` 返回 0，且没有加载或改动现有防火墙。功能验收仍必须在 P1.8 隔离端口以真实 Xray 进程完成。

### 9.2 systemd 权限

- NetDock 主进程不以 root 运行。
- 通过 systemd D-Bus `RestartUnit("xray.service", "replace")` 执行重启，并以 polkit rule 同时限定 `subject.user == "netdock"`、action `org.freedesktop.systemd1.manage-units`、detail `unit == "xray.service"`、detail `verb == "restart"`；其他 unit 和 start/stop/kill 均拒绝。systemd 官方说明 RestartUnit 等状态修改需要该 action。[systemd D-Bus 官方文档](https://www.freedesktop.org/software/systemd/man/255/org.freedesktop.systemd1.html)
- 若使用 helper，其协议只能表达枚举动作 `status|restart`，不得接收命令、路径或 shell fragment。
- unit 启用 `NoNewPrivileges`、`ProtectSystem`、`PrivateTmp`、受控 writable paths 等 hardening；具体组合在实施阶段以 Xray 实际需要验证。

Ubuntu 24.04 主机实测为 polkit `124`，`org.freedesktop.systemd1.manage-units` 默认需要管理员授权。P1.8 必须验证：`netdock` 可无交互 restart `xray.service`；同一用户 start/stop/kill Xray、restart 任意其他 unit 均失败；普通用户所有这些操作均失败。若 Ubuntu 实际 action details 不能可靠区分 verb，安装必须失败，改用只接受零参数 `restart-xray` 的 root-owned helper；不得退化为宽泛 sudo/systemctl 权限。

## 10. 并发、一致性与错误模型

- 节点级 mutation coordinator 串行化 deployment 和 recovery checkpoint；traffic reader 可并发。
- 用户 operation 以 credential generation 做 compare-and-swap；旧 generation worker 不得覆盖新状态。
- HTTP mutation 必须接受/生成 idempotency key；重复请求返回原 operation。
- 外部调用统一错误分类：`INVALID_ARGUMENT`、`CONFLICT`、`UNAVAILABLE`、`DEADLINE`、`VERSION_MISMATCH`、`DRIFT`、`DEGRADED`。
- gRPC `Unavailable`/deadline 可指数退避重试；InvalidArgument/permission/version mismatch 不自动重试。
- 日志、diff、audit details 必须经过 secret redactor；不得输出 password、UUID credential、完整 protobuf user payload。

## 11. 启动与关停顺序

### 启动

1. 加载不可变系统配置和密钥。
2. 打开 SQLite，设置 PRAGMA，核对 migration 版本。
3. 初始化 audit、revision store 和 process controller。
4. 连接 Xray API，校验固定版本与 loopback endpoint。
5. 恢复非终态 deployment/operation。
6. 判定 core epoch，执行用户全量 reconcile。
7. 启动 traffic collector、周期 reconciler。
8. 最后开放 Gin listener；readiness 只有在 DB 可写且 Xray 状态已知时为 true。

### 关停

1. Gin 停止接收新 mutation。
2. 停止领取新 operation/deployment。
3. 等待在途 operation 到安全点或释放 lease。
4. traffic collector 尽力执行一次最终采样。
5. 关闭 gRPC 与 SQLite。

NetDock 异常退出不得停止 Xray；两个 systemd unit 不设置相互 `PartOf=`。

## 12. 分阶段开发任务与测试标准

以下是架构级任务拆分，不是实施计划；审核通过后再用 `writing-plans` 细化到文件、测试和提交。

### P1.1 基础进程与数据库

交付：Go module、配置加载、Gin health endpoints、SQLite migrations、结构化日志。

测试标准：

- migration 在空库成功、重复执行幂等、未知更高版本拒绝启动。
- WAL/foreign key/synchronous/busy timeout 实际生效。
- SIGTERM 优雅关闭；NetDock 退出不影响真实 Xray 连接。
- secret redaction 单元测试覆盖密码、UUID、protobuf/JSON 嵌套字段。

### P1.2 CoreAdapter 与 Xray gRPC client

交付：领域接口、capability、版本门、HandlerService/StatsService client。

测试标准：

- 使用 fake gRPC server 覆盖成功、deadline、Unavailable、InvalidArgument、版本不匹配。
- protobuf 不泄漏到 application service API。
- 真实 Xray 26.10.21 集成测试可 list/add/remove Trojan/VLESS 用户并读取 counter。
- 管理 endpoint 非 loopback 时启动拒绝。

### P1.3 确定性配置 renderer

交付：DesiredConfig、Trojan/VLESS+TLS renderer、API/stats/policy 固定配置、validation。

测试标准：

- 相同期望状态生成 byte-identical JSON 与相同 SHA-256。
- golden tests 覆盖至少两个 inbound、多个用户、禁用用户、特殊字符。
- 每个 golden config 通过固定镜像/二进制 `xray run -test`。
- runtime_key 唯一、API loopback、TLS 引用和端口冲突语义检查失败用例齐全。

### P1.4 用户 mutation 与 reconcile

交付：状态机、operation lease、ADD/REMOVE/REPLACE、recovery checkpoint、启动对账。

测试标准：

- 创建用户后运行态存在、recovery config 包含、DB 为 IN_SYNC。
- 在 DB commit、gRPC、verify、checkpoint 各边界注入崩溃，重启后最终收敛。
- checkpoint 失败后触发 Xray 重启，启动期间不误报 IN_SYNC，重试后 recovery、运行态与 desired generation 最终一致。
- 阻断 NetDock 到 Xray API，验证 credential 保持 `DRIFTED`/retryable，绝不进入 IN_SYNC；恢复 API 后自动收敛。
- Xray restart 后动态用户从 recovery config/对账恢复。
- 重复 idempotency key 不产生第二个用户或 operation。
- 外部非 `nd:` 用户只报告 drift，不自动删除。
- `REJECT_NEW` 验证旧连接继续、新连接失败；`RESTART_CORE_DROP_ALL` 验证全部连接中断并有审计。

### P1.5 流量账本

交付：epoch detector、collector、cursor、ledger、usage cycle、查询服务。

测试标准：

- 64 MiB 双向真实流量账本结果与 Phase 0.5 counter 一致。
- 新用户 AddUser 后立即传输数据、并在首次周期采集前结束连接，账本仍从已知零基线记录全部 Xray counter。
- 接管已有 runtime user 时建立 UNKNOWN_TAKEOVER baseline/gap，不把接管前 counter 当作 NetDock 新增用量。
- collector 在 API read 后、事务中、commit 后崩溃均不重复计费。
- Xray restart/counter reset 创建新 epoch，不产生负 delta 或跨 epoch 串账。
- runtime_key 永不复用，两个 credential 的历史严格隔离。
- 逻辑 reset 不调用 StatsService reset，旧账本保留、新 cycle 从零展示。
- kill -9 场景标记 incomplete epoch，并报告理论丢失窗口。
- 暂停 collector 至少三个采集周期、继续产生流量后 kill -9 Xray：旧 epoch 为 `INCOMPLETE`，gap 从持久化 `last_sampled_at_ms` 开始，不错误套用五秒上界。

### P1.6 配置发布与回滚

交付：revision store、deployment lease、atomic file swap、process controller、health checks、recovery。

测试标准：

- 静态错误在修改 active 文件前拒绝。
- bind/listener 启动失败自动恢复旧 revision。
- API 不健康、协议 canary 失败分别触发回滚。
- rollback 自身失败进入 DEGRADED，禁止后续 mutation。
- 在每个状态机边界 kill NetDock，重启后能判断 active/candidate/previous hash 并收敛。
- 两个并发发布只有一个获得 lease；错误 expected hash 返回 conflict。
- 动态 AddUser 与完整发布并发：通过统一 lease/fencing 得到确定顺序；发布完成后 active/recovery revision generation、GetInboundUsers 与 DB desired keys 完全一致。
- lease 超时后旧 worker恢复时，其 checkpoint rename、runtime 状态提交和 deployment 完成 CAS 均被新 fencing token 拒绝。

### P1.7 最小 REST API 与审计

交付：无 Web UI 的管理员认证、inbound/user/config/runtime REST endpoints、OpenAPI、audit。

测试标准：

- 所有 mutation 需要鉴权、CSRF/Session 策略和 idempotency key。
- HTTP 请求不能指定 gRPC endpoint、systemd unit 或文件路径。
- 每个成功/失败 mutation 有不含 secret 的 audit record。
- API 同时暴露 desired/observed/sync state，不能把 DB 保存成功伪装成内核已生效。

### P1.8 Ubuntu 24.04 真实验收

交付：systemd units、权限策略、安装检查、端到端脚本和操作手册。

测试标准：

- `ss` 验证 gRPC 仅监听 `127.0.0.1:10085`；以 `netdock` UID 调用成功，以 `nobody` 和另一普通 UID 调用被 nftables 拒绝，公网 namespace/远端扫描不可达。
- 清空/停止 NetDock 后 allow-list 为空且 API fail-closed；删除 nftables 表后 Xray `ExecStartPre` 拒绝启动，恢复规则后才能启动。
- NetDock 非 root；只可 restart 固定 `xray.service`，不可 start/stop/kill Xray，不可操作其他 unit；普通用户不可执行上述特权动作。
- NetDock 重启不影响代理连接；Xray 重启后用户自动恢复。
- Phase 0.5 的新增、删除、统计、错误发布、回滚场景全部回归通过。

## 13. 已确认架构决策

2026-10-27 审核已确认：

1. Xray RemoveUser 默认只拒绝新连接；强制模式通过重启整个内核实现。
2. 突发 kill -9 可能造成不可恢复流量，以 incomplete epoch 和实际 gap 区间明示；只有 collector 连续健康时才可用采集周期估算上界。
3. 流量“重置”只创建逻辑 usage cycle，不 reset Xray counter。
4. 外部非 `nd:` 用户只告警，不自动删除。
5. Xray V1 严格锁定 `26.10.21`，升级必须重新执行兼容性与 Phase 0.5 回归测试。

本修订版补齐 epoch 完整性字段、首次采集分类、统一 mutation lease/fencing、崩溃矩阵及 Ubuntu 24.04 本地访问控制方案。下一步允许生成详细实施计划，仍不得自动开始编码。


## 实施状态与偏差（2026-10-31）

- Phase 1 实际交付 Trojan+TLS 与 VLESS+TLS；VLESS+REALITY 未实现，不得宣称支持。
- `DEGRADED` 已实现 mutation 门禁：发布与用户写操作被拒绝，只读诊断和
  `/health/live` 保持可用；启动 checkpoint 不覆盖 DEGRADED 节点的未知 runtime。
- 逻辑 reset 仅实现内部 `traffic.CycleService`，无 HTTP/CLI 公共入口；不作为
  Phase 1 公开接口，详见 Release Checklist。
- E2E-3 A–D PASS；E2E-4 部署/回滚/DEGRADED 矩阵与 seeded 崩溃恢复 PASS。
- **两项原 release blocker 已在 Phase 1.1 修复（2026-10-31，提交 `bc4b489`）并重新
  取得证据：**（1）deployment lease 现在携带拥有者进程身份（boot id、PID、start
  ticks），可证明原进程已死亡时新拥有者可立即接管并递增 fencing token；遗留/无法
  验证的 owner 仍受 TTL 保护。Stage 4 `TestStage4TrueCrashLeaseRecovery` PASS。
  （2）Xray 预检在调用 pinned 二进制前读取候选 TLS 证书/私钥并要求
  `tls.X509KeyPair` 成功，垃圾 PEM、空内容与证书/私钥不匹配均被拒绝；单元测试与
  真实 pinned 二进制测试 PASS。
- Task 14B（宿主 systemd/nftables/polkit 权限验收）为 **VPS 上线前主机权限验收**，
  在当前开发 VM 上不可执行；未执行任何宿主权限修改，且不阻塞 Phase 1.1 开发。
- Phase 1.1 后端管理 API 已完成：入站 fenced CRUD、受控 TLS 引用、草稿/语义与
  pinned Xray 校验、Revision 详情（不含 content_path）、指定 RELEASE 回滚（新受控
  deployment）、手工重启/reconcile/operation retry、系统与 worker 状态、有界审计
  与流量报表（显式 epoch integrity/gap、CSV 防注入）、OWNER/ADMIN/VIEWER RBAC
  （迁移 0005/0006，前向兼容）。E2E Stage5 使用真实 pinned Xray 通过。
