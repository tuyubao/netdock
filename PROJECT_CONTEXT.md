# NetDock — 项目需求与技术架构

版本：v0.5（开发环境迁移至自有 VM）  
状态：Phase 1 实施计划已确认；Task 1（Go 进程骨架与可复现工具链）、Task 2（SQLite migrations 与事务边界）、Task 3（密钥、脱敏与审计基础）已完成并通过验收；Task 4（核心契约与 Xray gRPC 适配器）已验收通过，六项验收决议记录于 `docs/phase1/ARCHITECTURE_DESIGN.md` §5.4（版本门 fail-closed 待 P1.3、凭据漂移指纹待 P1.4）；Task 5（节点 mutation lease 与 fencing）已验收通过（提交 `ec9b0f0`）；Task 6（确定性 Xray Renderer 与 recovery revision store）已最终验收通过（提交 `b84195a`/`5c790ea`/`6d125ee`，真实 Xray v26.10.21 二进制验收已通过）；Task 7（期望用户、运行时操作与对账）已条件验收通过（提交 `8ac1f5a`/`7ca57cb`）；Task 8（epoch 感知流量账本与 gap 恢复）已条件验收通过（提交 `9aeb0d5`，三项核查修复见 `509305f`）；Task 9（进程控制与分层健康检查）已验收通过（提交 `2ae8221`），身份核查修复见 `2dc9ecf`（PID+boot_id+原始 ticks）；Task 10（完整配置发布与自动回滚）已验收通过（含专项核查修复 `da0a059`）；Task 11（认证、REST API、就绪探针与审计）已验收通过（含专项修复 `7e9e478`）；Task 12（启动恢复与后台 worker 监督）已验收通过（含专项修复 `736aeb9`）；Epoch 生命周期核查修复见 `15bc84e`；Task 13（Ubuntu 24.04 最小权限部署产物）已通过静态验收并完成只读专项核查（`b527def`：IPv6 闭环、preflight 严格匹配、ACL 边界文档、Epoch gap 可追溯），功能级 nft/polkit 测试按授权延后；Task 14 已拆分 14A/14B：14A 前置产品改动（可注入进程运行时、受控 RESTART_CORE_DROP_ALL、稳定 runtime 配置文件）已完成并通过单测，E2E-1（真实 NetDock/Xray 进程、Bootstrap、登录/注销、readiness、优雅关停）已 PASS，Runtime 一致性测试已通过；E2E-2（真实 Trojan/TLS 用户生命周期、REJECT_NEW、RESTART_CORE_DROP_ALL、运行时配置排除撤销凭据）功能 PASS；修复 drop-all 重启后 API 就绪竞态与候选文件 `.json` 扩展名问题，并按只读复核要求完成 E2E harness 进程安全整改（Registry 与注入 supervisor 统一使用完整 ProcessIdentity/pidfd，信号前复核 PID/exe/boot_id/start ticks/工作目录 argv 边界，身份不完整或变化时 fail-closed；Start/Adopt/Restart 均建立完整身份），最终阻塞项已修复；Task 14A E2E-2 功能与 E2E harness 进程安全均已通过 Codex 只读复核；E2E-3 A–D 已 PASS（提交 `99db971`）；E2E-4 部署/回滚/DEGRADED 矩阵与 seeded 崩溃恢复 PASS，真实 SIGKILL 即时恢复与任意垃圾 PEM 校验 BLOCKED；Task 15 运维文档与 Release Checklist 已完成；14B 主机权限验收 BLOCKED（开发 VM 非专用可破坏环境、无快照/控制台证据且承载多项服务）；未连接生产 VPS，未修改 systemd、nftables、polkit 或防火墙；开发环境已迁移至自有 VM（见第 17 节）;Phase 1.1 后端管理 API（入站管理、草稿/校验/Revision/回滚、运维恢复与系统状态、审计/流量报表、多管理员 RBAC、OpenAPI）已完成六个任务并通过单元/集成/真实 Xray E2E（提交 `da78328`/`5b708db`/`61873f1`/`ff16c6f`/`dce6f7c` 及文档提交；E2E Stage5 PASS）；真实 SIGKILL 后 deployment lease 即时接管与 TLS PEM/证书私钥配对预检已修复（提交 `bc4b489`，Stage4 真崩溃恢复 PASS）；Task 14B 仍为 VPS 上线前主机权限验收项，不阻塞 Phase 1.1 开发
项目类型：自托管代理服务端管理平台

---

## 1. 项目背景

NetDock 是一套基于 Go + React 开发的代理服务端管理平台，目标是替代 3x-ui、3m-ui 等现有 Web 面板，提供更可靠的配置管理、更直观的运行状态、更完善的网络诊断和更灵活的多节点扩展能力。

### 现有工具存在的问题

1. 3x-ui 修改配置后，难以直观确认是否已经真正应用到运行中的代理内核。
2. 配置保存、内核重启、端口监听和实际协议可用性之间缺乏明确的状态反馈。
3. 当 VPS 端口无法连接时，现有面板缺少完整的网络诊断流程。
4. 配置发布失败后，需要可靠的自动回滚机制。
5. 希望未来通过一个 Web 控制台统一管理多台 VPS。

### 产品定位

NetDock 是管理平台，不是新的代理协议，也不是新的代理内核。

**核心原则：**

- 不重新实现 VLESS、Trojan、WireGuard 等协议。
- 不 Fork sing-box 或 Xray-core，除非后续存在明确且无法通过扩展解决的需求。
- NetDock V1 默认使用官方 Xray-core `v26.10.21`。
- sing-box 保留为未来第二适配器，本阶段不实现 SingBoxAdapter。
- 自研 Web Console、Go Backend、配置管理、用户管理和运行状态管理。
- 第一阶段只开发服务端，不涉及 macOS、Windows、Linux、iOS、Android 客户端。

---

## 2. 竞品参考

| 项目 | 内核 | 重点参考 |
|---|---|---|
| 3x-ui | Xray-core | 入站、用户、流量配额、订阅管理 |
| 3m-ui | Mihomo | 配置校验、发布和回滚 |
| sing-box Dashboard | sing-box | 实时连接、日志、流量和运行状态 |
| Marzban | Xray-core | 多节点、用户生命周期、API |
| s-ui | sing-box | sing-box 服务端管理方式 |

参考项目：

- https://github.com/SagerNet/sing-box
- https://github.com/SagerNet/sing-box-dashboard
- https://github.com/XTLS/Xray-core
- https://github.com/MHSanaei/3x-ui
- https://github.com/kazeyukiro/3m-ui
- https://github.com/Gozargah/Marzban

正式开发前应核对最新源码、API、版本兼容性和许可证。

---

## 3. 第一阶段开发范围

### 3.1 Web Console

前端技术：React + TypeScript + Vite。

功能包括：

- 管理员登录、退出。
- Dashboard 首页。
- Xray-core 运行状态。
- 入站管理（Inbound）。
- 用户管理。
- 配置管理。
- 配置发布历史。
- 实时日志。
- 连接与流量监控。
- 网络诊断。
- 系统设置。

界面要求：

- 简洁、现代、响应式。
- 支持深色和浅色模式。
- 支持中文，预留英文国际化。
- 明确区分配置已保存、待发布、发布中、运行成功、发布失败和回滚成功等状态。
- 不直接依赖任何内核自带 Dashboard 的前端页面。

### 3.2 入站管理

第一阶段优先支持：

- Trojan + TLS
- VLESS + TLS
- VLESS + REALITY（完成兼容性验证后实现）

支持操作：

- 新增入站。
- 编辑入站。
- 删除入站。
- 启用和禁用入站。
- 配置监听 IP、端口、协议参数。
- 配置 TLS 证书。
- 查看关联用户。
- 检查端口监听状态。
- 查看入站运行状态。

后续扩展：

- Hysteria2
- TUIC
- Shadowsocks
- WireGuard Endpoint

不同协议的用户和认证模型必须分别实现，不能强行使用完全相同的字段结构。

### 3.3 用户管理

功能：

- 创建用户。
- 编辑用户。
- 删除用户。
- 启用和禁用用户。
- 设置凭证。
- 设置到期时间。
- 设置流量配额。
- 查看用户上下行流量。
- 重置流量统计。
- 查看用户关联入站。
- 生成用户订阅。

注意：

按用户流量统计、动态用户增删和限额执行能力必须先验证内核支持情况。

Xray-core 的内存统计不得直接视为永久账本；必须持久化后才能用于配额。

### 3.4 订阅管理

第一阶段支持：

- 生成用户专属订阅。
- 生成常见代理分享链接。
- 订阅令牌生成和轮换。
- 订阅过期控制。
- 用户禁用后停止分发有效订阅。

注意：撤销订阅令牌并不等于撤销已经分发的代理凭证。禁用用户时还必须同步撤销内核中的有效凭证。

### 3.5 配置管理

这是 NetDock 的核心功能。

要求：

1. 所有配置先保存为草稿。
2. 生成完整的 Xray-core 配置文件。
3. 校验配置格式和语义。
4. 调用固定版本 Xray 二进制执行 `xray run -test -c <candidate>`。
5. 生成配置差异。
6. 备份当前可用版本。
7. 原子发布新配置。
8. 完整配置通过 systemd 受控重启；用户增删优先使用已经验证的 HandlerService 动态接口。
9. 检查进程状态。
10. 检查端口监听。
11. 执行协议级健康检查。
12. 发布失败时自动回滚。
13. 记录完整操作日志。

需要防止并发发布、配置版本冲突和发布中途进程崩溃。

### 3.6 运行监控

优先复用 Xray-core 官方 HandlerService、StatsService 和系统运行状态接口。

目标功能：

- 内核运行状态。
- 内核版本。
- 运行时间。
- CPU、内存。
- 实时上下行流量。
- 当前连接。
- 实时日志。
- 入站监听状态。

每项指标必须标明来源。

内核 API 不支持的指标，可以通过 Linux 系统接口补充。

### 3.7 网络诊断

目标是改善 VPS 端口无法访问时的排查体验。

第一阶段：

- TCP 端口监听检查。
- UDP 监听检查。
- systemd 状态检查。
- TLS 证书有效期。
- TLS 握手检查。
- DNS 解析。
- Linux 防火墙规则检查。
- 本机出站连通性检查。
- 关联日志展示。

后续：

- 远程探针。
- 不同运营商连通性测试。
- 网络延迟和丢包测试。
- 端口可达性历史记录。

不得仅凭本机端口监听成功就判断公网可访问。

---

## 4. 技术选型

| 组件 | 技术 |
|---|---|
| Web 前端 | React + TypeScript + Vite |
| UI 组件 | Ant Design |
| 后端 | Go + Gin |
| 数据库 | SQLite |
| 数据访问 | database/sql + SQL 查询层 |
| 代理内核 | Xray-core `v26.10.21`；sing-box 为未来第二适配器 |
| 运行状态接口 | Xray-core HandlerService、StatsService；Linux/systemd 补充 |
| 系统服务 | systemd |
| 配置格式 | JSON |
| API | REST + OpenAPI |
| 实时数据 | SSE 或 WebSocket |
| 日志 | 结构化日志 |
| 部署环境 | Ubuntu 24.04 LTS |

第一阶段使用单机部署，不引入 Kubernetes、Redis、消息队列或微服务架构。

---

## 5. 系统架构

```text
                 Browser
                    |
                  HTTPS
                    |
           NetDock Web Console
             React + Vite
                    |
                 REST API
                    |
             NetDock Backend
                  Go/Gin
                    |
       +------------+------------+
       |            |            |
    SQLite     Config Manager   Monitoring
       |            |            |
       |       Core Adapter      |
       |            |            |
       |       +----+----+       |
       |       |         |       |
       |    Xray      Future     |
       |   Adapter    Adapter    |
       |       |         |       |
       |  Xray-core  sing-box    |
       |       |                 |
       +-------+-----------------+
```

第一阶段仅实现 XrayAdapter。

SingBoxAdapter 只保留接口扩展边界，本阶段不实现。

---

## 6. 核心适配器设计

不要将 Xray JSON 字段或 protobuf 类型直接散落在业务代码中。

建议定义独立接口：

```go
type CoreAdapter interface {
    Name() string
    Version(ctx context.Context) (string, error)

    ValidateConfig(
        ctx context.Context,
        config []byte,
    ) error

    RenderConfig(
        ctx context.Context,
        desired DesiredConfig,
    ) ([]byte, error)

    ApplyConfig(
        ctx context.Context,
        config []byte,
    ) error

    Status(ctx context.Context) (CoreStatus, error)
}
```

说明：

- `DesiredConfig` 是 NetDock 内部配置模型。
- `CoreStatus` 是统一运行状态模型。
- 运行时连接、日志和统计能力可以通过独立的可选接口扩展。
- 不能假设不同内核具有相同的动态管理能力。
- 适配器需要声明其支持的功能和版本范围。
- `ApplyConfig` 的实现必须满足发布事务与回滚设计，不应只是简单重启命令。

---

## 7. 配置发布状态机

```text
DRAFT
  |
  v
VALIDATING
  |
  +---- validation failed ---> REJECTED
  |
  v
READY
  |
  v
APPLYING
  |
  v
VERIFYING
  |
  +---- success -------------> ACTIVE
  |
  +---- failure -------------> ROLLING_BACK
                                  |
                                  v
                              ROLLED_BACK
                                  |
                                  +-- recovery failed
                                         |
                                         v
                                    DEGRADED
```

关键要求：

- 同一节点同时只能执行一个发布任务。
- 配置版本具有唯一编号和内容哈希。
- 发布操作必须具备幂等性或可恢复机制。
- 回滚失败必须明确告警。
- 数据库中的期望配置与内核实际运行配置必须分别记录。
- 服务异常重启后能够恢复或核对发布状态。
- 禁止通过 Web 请求直接拼接 shell 命令。

---

## 8. 数据模型

建议第一阶段包含：

```text
admins
nodes
inbounds
users
user_credentials
subscriptions
config_revisions
deployments
usage_records
audit_logs
system_settings
```

重要关系：

```text
Node
  ├── Inbound
  │     └── UserCredential
  │             └── User
  ├── ConfigRevision
  └── Deployment

User
  ├── UserCredential
  ├── Subscription
  └── UsageRecord
```

敏感凭证不得明文记录到普通日志中。

数据库设计必须考虑：

- 唯一性约束。
- 外键。
- 数据库迁移。
- 凭证加密与密钥管理。
- 配置版本与发布版本关联。
- 删除用户后的凭证撤销。
- 配额和统计数据一致性。

---

## 9. 初始 API 设计

```text
/api/v1/auth/login
/api/v1/auth/logout
/api/v1/auth/me

/api/v1/system/status
/api/v1/system/version

/api/v1/nodes
/api/v1/nodes/:id

/api/v1/inbounds
/api/v1/inbounds/:id

/api/v1/users
/api/v1/users/:id

/api/v1/subscriptions
/api/v1/subscriptions/:id

/api/v1/config/draft
/api/v1/config/validate
/api/v1/config/diff
/api/v1/config/deploy
/api/v1/config/revisions
/api/v1/config/rollback

/api/v1/runtime/status
/api/v1/runtime/connections
/api/v1/runtime/traffic
/api/v1/runtime/logs

/api/v1/diagnostics
/api/v1/diagnostics/:id

/api/v1/audit-logs
```

以上为拟定 API，不代表已经实现。

所有修改操作必须鉴权，并记录审计日志。

---

## 10. 安全要求

必须满足：

- 管理端默认只监听本地或受控管理网络。
- 通过 HTTPS 访问 Web 管理界面。
- 密码使用 Argon2id 等适当的密码哈希算法。
- 使用安全 Session Cookie。
- 防止 CSRF、XSS 和暴力登录。
- Xray gRPC 管理 API 只绑定本机受控地址，不直接暴露公网。
- 后端以非 root 用户运行。
- 需要系统权限的操作通过最小权限的受控接口执行。
- 不允许任意命令执行。
- 配置文件权限最小化。
- 证书私钥和用户凭证安全存储。
- 配置差异和审计日志中隐藏敏感字段。
- 所有依赖和内核版本锁定并进行安全更新。
- 审查 Xray-core、sing-box 及相关依赖的许可证义务。

---

## 11. 第一阶段代码结构

```text
netdock/
├── cmd/
│   └── netdock/
│       └── main.go
│
├── internal/
│   ├── api/
│   ├── auth/
│   ├── database/
│   ├── models/
│   ├── inbound/
│   ├── user/
│   ├── subscription/
│   ├── config/
│   ├── deployment/
│   ├── runtime/
│   ├── monitoring/
│   ├── diagnostics/
│   └── core/
│       ├── adapter.go
│       └── xray/
│
├── web/
│   ├── src/
│   ├── package.json
│   └── vite.config.ts
│
├── migrations/
├── deploy/
│   └── systemd/
│
├── tests/
│   ├── integration/
│   └── e2e/
│
├── docs/
├── go.mod
└── README.md
```

---

## 12. 必须先完成的技术验证

正式实现完整业务功能前，先做以下 PoC。

### PoC 1：sing-box 基础服务端

- 安装官方稳定版 sing-box。
- 创建 Trojan + TLS 入站。
- 验证客户端可以连接。
- 验证服务正常监听。
- 验证配置校验命令。

### PoC 2：动态用户管理

测试：

- 新增用户。
- 删除用户。
- 修改密码。
- 禁用用户。
- 修改入站端口。

记录：

- 是否支持动态操作。
- 是否需要重启内核。
- 现有连接是否中断。
- 新配置生效延迟。
- 失败后的恢复行为。

### PoC 3：流量统计

测试：

- 总上下行流量。
- 按入站统计。
- 按用户统计。
- 连接关闭后的统计一致性。
- 重启后的统计行为。

必须验证数据来源和统计精度。

### PoC 4：官方管理 API

研究 sing-box Dashboard 和 API 源码。

输出：

- API 方法清单。
- Protobuf 服务定义。
- 认证方式。
- 实时连接接口。
- 日志接口。
- 流量接口。
- 可用的运行时操作。
- 不支持的功能。
- 对应的最低内核版本。

### PoC 5：Xray-core 对照测试

仅验证关键能力：

- 动态新增、删除用户。
- gRPC HandlerService。
- 按用户流量统计。
- 配置应用影响。
- 现有连接中断情况。

最终根据测试结果决定 NetDock V1 使用的默认内核。

---

## 13. 开发阶段

### Phase 0：技术验证

交付物：

- sing-box API 能力清单。
- sing-box 与 Xray-core 对照测试。
- 内核选择结论。
- 已验证的配置生成与发布原型。

### Phase 1：后端 MVP

实现：

- Go HTTP 服务。
- SQLite。
- 管理员认证。
- CoreAdapter 与 XrayAdapter。
- 通过官方 HandlerService / StatsService 管理 Xray 运行态。
- Trojan / VLESS 入站基础管理。
- 数据库期望状态与 Xray 运行状态对账。
- 动态用户重启恢复配置。
- 独立的用户流量持久化账本与计数器恢复。
- 配置校验、健康检查、发布与自动回滚。
- Xray 进程与运行状态管理。

### Phase 2：Web Console

实现：

- 登录页面。
- Dashboard。
- 入站列表。
- 用户列表。
- 配置编辑与发布。
- 日志和状态查看。

### Phase 3：订阅与监控

实现：

- 用户订阅。
- 流量可视化、聚合报表与导出。
- 到期和配额策略自动化。
- 运行监控。
- 网络诊断。

### Phase 4：多节点

未来再拆分：

```text
NetDock Control Server
          |
     HTTPS / mTLS
          |
     NetDock Agent
          |
      Xray-core
```

不在第一阶段实现。

---

## 14. MVP 验收标准

完成第一版时，必须能够：

1. 在 Ubuntu 24.04 上安装 NetDock。
2. 通过浏览器登录管理后台。
3. 查看 Xray-core 内核版本与运行状态。
4. 创建一个 Trojan 入站。
5. 创建至少两个用户。
6. 生成正确的 Xray-core JSON。
7. 配置校验通过后发布。
8. 通过真实协议连接验证服务可用。
9. 修改一个用户凭证并确认生效。
10. 人为提交错误配置时拒绝发布。
11. 模拟发布失败时恢复上一版本。
12. 查看发布记录与审计日志。
13. 确保管理 API 不直接暴露公网。
14. 确保 Web 服务异常不会导致现有代理连接停止。

---

## 15. Codex 开发要求

Codex 必须遵守：

1. 首先阅读本文件。
2. 不要立即生成整个项目的全部业务代码。
3. Phase 0/0.5 的 sing-box 与 Xray-core 官方源码调研及运行 PoC 是后续设计依据。
4. XrayAdapter 只调用固定版本官方 protobuf HandlerService 和 StatsService，不凭猜测编写 API。
5. 用户动态操作必须维护数据库期望状态、运行状态和 recovery config 三方一致性。
6. 用户流量使用独立持久化账本，不能把内核内存 counter 当作永久账本。
7. 不修改 Xray-core 或 sing-box 官方源码。
8. 不要引入不必要的微服务或基础设施。
9. 优先使用 Go 标准库和成熟依赖。
10. 每个模块都需要可测试的接口。
11. 配置发布和回滚属于高优先级功能。
12. 不允许通过简单字符串替换修改 JSON 配置。
13. 所有影响网络连接的操作必须具备恢复策略。
14. 当前只开发服务端，不讨论客户端实现。
15. 未验证的技术能力必须明确标记为待验证。

---

## 16. Phase 0/0.5 结论与 Phase 1 边界

Phase 0 与 Phase 0.5 已完成，证据见：

- `docs/phase0/TECHNICAL_RESEARCH.md`
- `docs/phase0.5/RUNTIME_POC_REPORT.md`
- `docs/phase0.5/MEASUREMENTS.json`

正式结论：

1. NetDock V1 默认内核为 Xray-core `v26.10.21`。
2. Xray HandlerService 动态新增/删除 Trojan、VLESS 用户不会中断已认证连接。
3. 删除用户只拒绝新连接；不会自动终止该用户已经建立的连接。
4. StatsService 用户 counter 在单个内核生命周期内准确，但进程重启后清零，必须由 NetDock 持久化。
5. HandlerService 动态用户不会写回配置，NetDock 必须维护 recovery config 并在重启后对账。
6. 完整配置发布仍需校验、受控重启、健康检查和自动回滚。
7. Xray gRPC 管理入口只允许本机受控访问，不得暴露公网。

Phase 1 只开发 Go/Gin/SQLite 单机后端、CoreAdapter、XrayAdapter、用户对账、流量账本和配置发布/回滚。暂不开发 Web UI、客户端、多节点 Agent 或 SingBoxAdapter。修订架构见 `docs/phase1/ARCHITECTURE_DESIGN.md`，实施计划见 `docs/superpowers/plans/2026-10-27-phase1-backend.md`；按实施计划逐任务执行，每个任务完成后需单独确认。开发环境决策见第 17 节。

---

## 17. 开发环境决策（2026-10-28）

1. NetDock 开发工作整体从原 VPS 迁移到用户自有 VM；VM 是唯一的主要开发环境。
2. 原 VPS 保留为后期部署、集成测试和最终验收环境；未获单独授权不得连接或修改。
3. 开发阶段在 VM 上使用本地 SQLite 和 mock/fake gRPC server 进行单元测试；需要时使用隔离端口和临时配置的独立 Xray 测试实例做集成测试。
4. 代码与配置不得依赖任何特定 VPS 的固定 IP、目录或证书；环境差异通过配置文件或环境变量管理，构建必须可在 Ubuntu 24.04 上复现。
5. 本决策不改变技术选型、Phase 0/0.5 实测结论与 Phase 1 架构方案，也不修改历史实测报告。
6. 原 VPS 上遗留的 `/root/netdock` 目录不再是项目事实来源；以当前 VM 上的项目目录为准。

---

## 18. Phase 1.1 后端管理 API 状态（2026-10-31）

Phase 1.1 的目标是为 Phase 2 Web Console 提供完整、稳定、安全的管理 API，已完成：

1. **入站管理**：Trojan/VLESS+TLS 入站的创建、编辑、删除；使用节点 mutation lease/fencing 与 desired generation 单次递增；`revision` 乐观并发；tag/监听唯一性；被用户凭证引用的入站禁止删除；TLS 仅接受受控引用（服务端 `tls_dir` 内的文件名），拒绝绝对路径、路径分隔符、点段与逃逸符号链接，并在写入前用 `tls.X509KeyPair` 校验证书/私钥配对。
2. **配置与 Revision**：原始 Xray JSON 草稿的读取/保存（256 KiB 上限、UTF-8、单对象、唯一键、深度上限）；NetDock 语义校验（固定 `127.0.0.1:10085` 管理 API、HandlerService/StatsService、Trojan/VLESS+TLS、TLS 文件位于受控目录、tag/runtime key 唯一）与 pinned Xray `run -test` 校验；Revision 详情只返回元数据和脱敏摘要，绝不返回 `content_path`；指定历史 RELEASE Revision 的回滚创建新的受控 deployment，重新校验 digest 与 pinned Xray，保留 fencing、受控重启、分层健康检查、失败自动回滚与审计；回滚后 desired 用户或入站缺失时明确返回 `ACTIVE_WITH_DESIRED_DRIFT`。
3. **恢复与操作接口**：手工重启固定 Xray 进程（固定注入的 ProcessController，不接受命令/unit/路径/endpoint；DEGRADED 与未完成 deployment 返回冲突；结果只有 `COMPLETED` 才表示观察到了运行中的进程，`UNKNOWN`/`FAILED` 返回 503）；手工全量 reconcile 返回权威报告；RETRYABLE/FAILED 用户操作可在目标 generation 未过期时重新入队，且不改变 desired generation；`/system/status` 分别报告 readiness、SQLite、核心进程/身份/版本/StatsService、deployment、流量 epoch/gap 与 worker 明细，无法观测的层保持 false 并给出通用原因，版本门按允许列表 fail-closed。
4. **查询与报表**：审计日志支持 actor/action/resource/outcome/时间范围筛选与有界分页；流量时间序列与用户排行只聚合 append-only ledger，未知流量不估算、不补零；每个报表显式返回重叠 epoch 的 integrity/anomaly 与 traffic gaps（有截断标志）；CSV 导出包含 integrity/gap 列并对公式注入做前缀转义；所有查询都有数量、时间范围或分页上限。
5. **多管理员与 RBAC**：迁移 `0006_admin_roles.sql` 增加 OWNER/ADMIN/VIEWER，默认 OWNER 使既有 bootstrap 管理员前向兼容；每次受保护请求从数据库解析管理员，角色变更立即生效；VIEWER 只读；ADMIN 可执行普通管理但不能访问 `/admins`；仅 OWNER 可创建、改角色、删除管理员；最后一个活跃 OWNER 不能删除或降级（单事务保护并有并发测试）；登录与 `/auth/me` 返回角色；管理员创建/改角色/删除均审计，响应和审计不含密码或哈希。
6. **合同与验收**：`openapi/phase1.yaml` 覆盖全部实际路由并有路由一致性测试；新增 E2E Stage5（真实 pinned Xray）覆盖入站 CRUD、草稿 pinned 校验、发布、回滚、重启、reconcile、operation retry、RBAC、审计与流量报表。

数据库迁移：`0005_config_drafts.sql`（每节点当前草稿）、`0006_admin_roles.sql`（管理员角色，默认 OWNER）。两者均为前向兼容，`0006` 通过“先应用 0001–0005、插入旧管理员、再应用 0006”的迁移前缀测试验证。

安全边界：所有 mutation 仍要求 session、CSRF、RBAC、mutation lease/fencing 与审计；API/审计/错误/日志不返回密码、UUID 凭证、TLS 私钥、原始 JSON 或 session/CSRF token；HTTP 不能覆盖 `runtime/current.json` 或 active 文件；TLS 私钥只以受控路径引用；原始草稿仅 OWNER/ADMIN 可读。

已知剩余项：Task 14B（宿主 systemd/nftables/polkit 权限）仍为 VPS 上线前验收；VLESS 现场 E2E、REALITY、订阅、多节点与 Phase 2 前端未实现；ShellCheck 在开发 VM 不可用；逻辑 reset 仍只有内部 `CycleService`。

---

## 19. Phase 2 收尾与 Phase 3/4 状态（2026-11-01）

Phase 2 Web Console 已在开发 VM 收尾：页面与真实 API 对齐；OWNER/ADMIN/VIEWER 控件与服务端拒绝一致；VIEWER 不请求原始配置草稿；登录、Secure/HttpOnly session cookie、CSRF cookie、退出与 401/403 行为通过真实后端冒烟；补充加载/错误/空/降级状态；前端生产构建通过。`web/dist`、`node_modules`、临时凭据、数据库和日志均未提交。

Phase 3 已完成：

- **3A 订阅**：HMAC-only token、创建/轮换/吊销/过期、公共 no-store/限流/防枚举端点、四种格式（分享链接、NetDock JSON、sing-box JSON、Clash Meta YAML）、显式 advertised 元数据、审计与管理 UI。
- **3B 策略**：到期/配额动作、全局 usage cycle、重叠 gap → `INDETERMINATE` 且不自动停用、持久幂等触发、API/审计/UI。
- **3C 监控**：`monitor_events` 去重/ACK/自动恢复、核心/worker/deployment/traffic gap/Agent 心跳信号、签名 webhook（keyring 加密、SSRF 防护、超时/重试）、Dashboard/事件页。
- **3D 诊断**：固定 DNS/TCP/TLS/Xray API probe/本地 TLS-ALPN canary；目标仅来自受控配置；10 秒超时、并发限制、脱敏结果、API/UI。

Phase 4 已完成（软件级，VPS 主机验收待执行）：

- **4A**：`standalone|control|agent` 模式；专用 Agent CA（keyring 加密）；一次性 HMAC enrollment token；Agent 本地密钥/CSR；URI SAN 绑定 node ID；独立 TLS 1.3 mTLS listener；证书签发/轮换/吊销。
- **4B**：封闭命令集合、加密 payload/result 命令队列、25 秒长轮询、单调 fencing、租约、持久去重、UNKNOWN 崩溃恢复、fail-closed 校验。
- **4C**：节点无关配置模板与受控 TLS 引用；远程 APPLY_CONFIG 原子切换/受控重启/分层健康检查/失败回滚；RECONCILE_USERS 复用用户生命周期；重启/诊断/观察命令；Control 仅在权威观察后收敛 ACTIVE/SUCCEEDED。
- **4D**：Agent 本地采集与有界缓存；`(node,agent_epoch_id,sequence)` 幂等批次；序列缺口/缓存溢出/丢失 epoch 生成可见 traffic gap；Control 只追加确认后的 ledger delta。
- **4E**：`/api/v2/nodes/:node_id/...` 节点作用域读取、远程动作 202、多节点控制台、节点选择器、enrollment/证书/命令页；v1 在 control 模式返回 deprecation headers。v2 入站写仍通过 v1 兼容层加 v2 deploy，属于已知差距。
- **4F**：`netdock upgrade prepare` 保留原 node ID/管理员/desired state/revision/deployment/审计/账本/未完成 operation，写入 standalone 冻结标志并生成一次性 enrollment token；standalone 冻结后拒绝启动。真实 pinned Xray Control+Agent E2E 通过（配置发布、用户对账 IN_SYNC、流量批次上传、第二 Agent 隔离与吊销）。

数据库迁移新增：`0007`–`0014`（草稿加密、API 幂等、订阅、策略/监控/诊断、Agent、命令、命令上下文、Agent 流量）。全部前向；迁移前缀测试继续通过。

主要剩余项：两个真实 Xray Agent 需 VPS 双机验收（同 VM 固定 `127.0.0.1:10085` 冲突）；Control/Agent SIGKILL 进程级端到端验收；v2 入站写；Task 14B 宿主 systemd/nftables/polkit 权限；真实域名/ACME/反向代理/公网 mTLS；VLESS 现场 E2E、REALITY；多实例 Control 限流与调度。开发 VM 未连接或修改生产 VPS。

详细证据见 `docs/phase4/ACCEPTANCE_REPORT.md`，多节点操作见 `docs/operations/multinode.md`。
