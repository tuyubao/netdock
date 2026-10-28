# NetDock CoreAdapter 接口设计（Phase 0）

状态：设计提案，未实现  
依据：[技术调研报告](./TECHNICAL_RESEARCH.md)

## 1. 设计原则

- 基础适配器只表达每个内核都必须具备的配置生命周期；运行时能力用可选接口表达。
- 能力是带语义的声明，不是简单布尔值。例如用户更新必须说明 `LIVE`、`FULL_RELOAD` 或 `UNSUPPORTED`，以及对既有连接的已验证影响。
- `Apply` 不是执行一条 restart 命令；它接受不可变 revision，执行校验、原子发布、受控 reload/restart、健康检查和回滚。
- API 返回值携带数据来源、采样/累计边界和内核启动 ID，避免把 reload 前后 counter 错误相加。
- 未通过 PoC 的能力必须返回 `VerificationUnverified`，业务层不得据此启用硬配额或承诺无中断。

## 2. 建议 Go 接口

以下是接口设计，不是本轮要落地的项目代码。

```go
type CoreAdapter interface {
    Identity(ctx context.Context) (CoreIdentity, error)
    Capabilities(ctx context.Context) (CapabilitySet, error)

    RenderConfig(ctx context.Context, desired DesiredConfig) (RenderedConfig, error)
    ValidateConfig(ctx context.Context, candidate RenderedConfig) (ValidationReport, error)
    PlanApply(ctx context.Context, current, candidate ConfigRevision) (ApplyPlan, error)
    Apply(ctx context.Context, req ApplyRequest) (ApplyResult, error)
    RuntimeStatus(ctx context.Context) (CoreStatus, error)
}

type RuntimeUserManager interface {
    AddUser(ctx context.Context, inboundID string, user RuntimeUser) (MutationResult, error)
    RemoveUser(ctx context.Context, inboundID, stableUserID string) (MutationResult, error)
    ReplaceUser(ctx context.Context, inboundID string, before, after RuntimeUser) (MutationResult, error)
    ListUsers(ctx context.Context, inboundID string) ([]RuntimeUser, error)
}

type TrafficReader interface {
    ReadTraffic(ctx context.Context, query TrafficQuery) (TrafficSnapshot, error)
    ResetTraffic(ctx context.Context, scope TrafficScope) (ResetResult, error)
}

type ConnectionObserver interface {
    StreamConnections(ctx context.Context, cursor StreamCursor) (ConnectionStream, error)
    CloseConnection(ctx context.Context, connectionID string) error
}

type LogObserver interface {
    StreamLogs(ctx context.Context, cursor StreamCursor) (LogStream, error)
}
```

## 3. 核心类型

```go
type ChangeMode string
const (
    ChangeLive        ChangeMode = "LIVE"
    ChangeFullReload  ChangeMode = "FULL_RELOAD"
    ChangeRestart     ChangeMode = "PROCESS_RESTART"
    ChangeUnsupported ChangeMode = "UNSUPPORTED"
)

type ConnectionEffect string
const (
    ConnectionsPreserved ConnectionEffect = "PRESERVED"
    ConnectionsDropped   ConnectionEffect = "DROPPED"
    ConnectionsUnknown   ConnectionEffect = "UNVERIFIED"
)

type VerificationLevel string
const (
    VerificationSourceOnly VerificationLevel = "SOURCE_ONLY"
    VerificationPoC        VerificationLevel = "POC_VERIFIED"
)

type Capability struct {
    Supported          bool
    Mode               ChangeMode
    ExistingConnection ConnectionEffect
    Verification       VerificationLevel
    SinceVersion       string
    Constraints        []string
}

type CapabilitySet struct {
    DynamicUsers       map[Protocol]Capability
    PerUserTraffic     Capability
    PerInboundTraffic  Capability
    ConnectionStream   Capability
    LogStream          Capability
    FullConfigApply    Capability
}

type ApplyRequest struct {
    DeploymentID      string
    ExpectedActiveHash string
    Candidate         ConfigRevision
    Rollback          ConfigRevision
    Strategy          ApplyStrategy
}

type ApplyResult struct {
    DeploymentID string
    State        DeploymentState
    ActiveHash   string
    CoreBootID   string
    PID          int
    Checks       []HealthCheckResult
    RolledBack   bool
}

type TrafficSnapshot struct {
    Source       TrafficSource
    Scope        TrafficScope
    UplinkBytes  uint64
    DownlinkBytes uint64
    ObservedAt   time.Time
    CoreBootID   string
    ResetEpoch   string
    Complete     bool
    Limitations  []string
}
```

`CoreBootID` 不是 OS boot ID，而是 NetDock 为一次内核实例生命周期生成/推导的标识。sing-box 可组合 PID、`GetStartedAt` 和 deployment revision；Xray 可组合 PID、StatsService uptime 和 revision。

## 4. 能力映射

| 能力 | SingBoxAdapter 1.14.x | XrayAdapter 26.10.x |
|---|---|---|
| Trojan/VLESS `DynamicUsers` | `Supported=false`, `Mode=FULL_RELOAD`（业务仍可通过完整配置实现结果） | `Supported=true`, `Mode=LIVE`，连接影响先为 `UNVERIFIED` |
| `PerUserTraffic` | 默认构建：不满足可靠聚合；实验构建：可读但约束含 non-default/in-memory/no-auth | 原生 StatsService；约束含 policy/email/in-memory |
| `ConnectionStream` | 官方 StartedService，支持 | 不声明，除非后续找到并验证等价官方接口 |
| `LogStream` | 官方 StartedService，支持 | 单独调研后声明 |
| `FullConfigApply` | `FULL_RELOAD` 或 `PROCESS_RESTART`，由部署策略决定 | `PROCESS_RESTART`；HandlerService 的局部变更不能冒充完整配置应用 |

业务层必须通过 Go type assertion 获取可选接口，并同时检查 `Capabilities`；不得根据 adapter 名称硬编码分支。

## 5. 发布事务边界

`Apply` 的唯一成功条件是候选 revision 已成为已验证的 active revision。建议内部阶段：

```text
VALIDATE -> PREPARE -> ATOMIC_SWAP -> ACTIVATE -> VERIFY
     |                                      |
     +---- no mutation                      +-- failure -> RESTORE -> REACTIVATE -> VERIFY_ROLLBACK
```

- `ExpectedActiveHash` 实现乐观并发控制。
- 同节点以数据库租约/互斥锁保证单发布者。
- `ATOMIC_SWAP` 前 fsync 文件与父目录；保留候选、旧版本和权限元数据。
- `ACTIVATE` 只能调用固定参数的受控 service manager，不接受用户 shell 字符串。
- 验证至少包括 PID/API、端口监听和真实协议健康检查。
- 返回超时不等于失败：恢复任务必须按 `DeploymentID` 查询并收敛状态。
- rollback 也必须经过验证；失败时明确进入 `DEGRADED`。

## 6. 用户变更语义

- SingBoxAdapter 不实现 `RuntimeUserManager`。创建、禁用、删除、换密都生成新 `DesiredConfig` 并走 `Apply`。
- XrayAdapter 的 `ReplaceUser` 用 remove + add 组合，但必须带补偿：add 失败则恢复 before；整个操作写审计日志。
- 数据库 desired state 与内核运行态分开记录。动态 Xray 操作成功后，还必须更新可重建的配置 revision，防止进程重启恢复旧用户表。
- “禁用用户”不能只撤销订阅 token，必须完成内核凭证撤销并验证旧凭证的新连接失败。

## 7. 流量语义

- `TrafficSnapshot.Complete=false` 时只允许展示，不允许触发硬配额。
- 读取并 reset 内核 counter 与写入 `usage_records` 必须作为带幂等 key 的采集事务；崩溃恢复时避免重复累计。
- 对不支持原子读取/reset 的来源，采用单调 counter + boot/reset epoch；检测倒退即开启新 epoch。
- 用户键使用 NetDock stable user ID 映射到 sing-box `name` / Xray `email`，并在单节点范围强制唯一；不要把密码或 UUID 直接用作统计键。
- 对 Dashboard connection stream，必须持久化 cursor/事件 ID 才能声明可恢复；当前官方协议没有可恢复 cursor，故默认 `Complete=false`。

