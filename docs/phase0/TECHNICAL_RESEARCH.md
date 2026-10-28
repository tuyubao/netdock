# NetDock Phase 0 技术调研报告

调研日期：2026-10-27（Asia/Jakarta）  
状态：源码审计完成；运行时 PoC 尚未执行  
范围：只研究服务端内核、官方 API 与配置生命周期，不涉及 Web UI 实现。

## 1. 版本与证据规则

本报告锁定以下官方版本/提交：

- sing-box `v1.14.4`，提交 `c005f35300ce76427dc285481ec5695f5b179cd2`，是调研日 GitHub `latest` 稳定版。[Release](https://github.com/SagerNet/sing-box/releases/tag/v1.14.4)
- sing-box Dashboard 提交 `3e4bf08e5bf5b9417cf9c36e5a2d5abcb21bdd34`（2026-10-11）。该仓库没有发布 tag，因此按提交固定。[Commit](https://github.com/SagerNet/sing-box-dashboard/tree/3e4bf08e5bf5b9417cf9c36e5a2d5abcb21bdd34)
- Xray-core `v26.10.21`，提交 `1b1647cd9ddf0abc34b981d4611fc03bcac1ca74`，是调研日 GitHub `latest` 稳定版。[Release](https://github.com/XTLS/Xray-core/releases/tag/v26.10.21)

证据等级：

- **已证实（源码）**：由上述固定提交中的接口定义或实现直接证明。
- **已证实（官方文档）**：由对应版本仓库内官方文档证明。
- **待 PoC**：源码不能替代真实网络、systemd、故障和字节精度实验的结论。

“准确流量”在本文中特指内核数据路径实际计入的 payload 字节，而不是包含 TCP/IP/TLS/传输层开销的网卡线速字节。任何配额方案都必须先通过 PoC 将内核计数与受控 payload 对账。

## 2. 执行摘要

| 问题 | 结论 | 证据等级 |
|---|---|---|
| sing-box 能否通过官方运行时 API 动态增删 Trojan/VLESS 用户？ | **不能。** 1.14.4 的公开 API protobuf 没有用户管理 RPC；Trojan/VLESS 用户只在 inbound 构造时装载。底层协议 service 有 `UpdateUsers` 并不等于 sing-box 暴露了受支持的运行时管理接口。 | 已证实（源码） |
| 修改 Trojan/VLESS 用户是否要重启 OS 进程？ | **不必退出 OS 进程，可向 CLI 进程发 SIGHUP 重载；但它会先关闭整个旧 Box 实例，再创建新实例。** 因而不是无损热更新。若不用 SIGHUP，就需由 systemd 重启进程。 | 已证实（源码）；连接影响待 PoC 量化 |
| sing-box 是否有按用户流量 API？ | **默认官方构建没有可直接用于配额的持久化用户聚合 API。** 新 Dashboard API 提供总量和带 `user` 的逐连接字节事件，可观测但不是持久化用户账本；另有实验性 V2Ray Stats API 可按配置的用户名计数，但默认构建明确不包含、无认证、内存计数且重载即丢失。 | 已证实（源码/文档）；字节精度待 PoC |
| 官方 Dashboard/API 能否管理配置和用户？ | **不能。** API 重点是状态、日志、连接、出站组和若干客户端/网络工具；附着式服务端 API 不注册 `ManagedService`，没有配置提交、用户 CRUD 或 inbound CRUD。 | 已证实（源码） |
| Xray-core 的相应能力？ | `HandlerService.AlterInbound` 通过 `AddUserOperation`/`RemoveUserOperation` 原地修改实现了 `proxy.UserManager` 的 inbound；Trojan 与 VLESS 均实现该接口。`StatsService` 提供按 email 的上下行计数。 | 已证实（源码） |
| 默认内核建议 | **仍以 sing-box 为 V1 默认内核，但 V1 必须把用户变更归类为“整实例 reload 部署”，不可宣传为动态用户管理；流量配额先不承诺。** 若“不中断的用户 CRUD + 原生用户统计”是硬门槛，则 Xray-core 在当前版本上能力更匹配，最终选择必须等 PoC 数据。 | 架构建议 |

## 3. sing-box 动态用户管理

### 3.1 Trojan/VLESS 的用户装载路径

Trojan inbound 在 `NewInbound` 中把 `options.Users` 保存到结构体，并调用底层 Trojan service 的 `UpdateUsers` 一次；VLESS inbound 同样在构造函数中调用底层 VLESS service 的 `UpdateUsers`。两个 inbound 类型自身均没有导出或实现用户增删接口。[Trojan inbound](https://github.com/SagerNet/sing-box/blob/c005f35300ce76427dc285481ec5695f5b179cd2/protocol/trojan/inbound.go#L42-L102) [VLESS inbound](https://github.com/SagerNet/sing-box/blob/c005f35300ce76427dc285481ec5695f5b179cd2/protocol/vless/inbound.go#L40-L74)

`StartedService` protobuf 的方法清单没有 AddUser、RemoveUser、AlterInbound 或配置写入 RPC。[started_service.proto](https://github.com/SagerNet/sing-box/blob/c005f35300ce76427dc285481ec5695f5b179cd2/daemon/started_service.proto#L8-L54)

因此结论是：**sing-box 1.14.4 不提供受支持的 Trojan/VLESS 运行时用户 CRUD API。** 底层库存在 `UpdateUsers` 只是内部实现细节，NetDock 不应通过 fork、反射或非公开对象引用利用它。

### 3.2 SIGHUP 是整实例重载，不是用户热更新

CLI 收到 SIGHUP 后先执行配置检查；检查通过后调用 `cancel()` 和 `instance.Close()`，然后重新读配置并创建下一实例。[cmd_run.go](https://github.com/SagerNet/sing-box/blob/c005f35300ce76427dc285481ec5695f5b179cd2/cmd/sing-box/cmd_run.go#L181-L221)

这说明：

- OS 进程 PID 可以不变；所以严格说不要求“进程重启”。
- 旧 Box 及其 listener/连接 tracker 会被关闭后才创建新 Box；这不是原地替换认证表。
- 从关闭路径可推断现有连接面临中断，但具体 TCP/UDP/mux 表现和停机窗口必须由 PoC 测量，不能仅凭源码写成实测结论。
- 若新配置在重载前的 `check()` 失败，旧实例继续运行；但如果关闭旧实例后重新读取/启动失败，CLI 路径会退出或留下服务失败，故 NetDock 仍需要外部备份、原子替换和回滚。

sing-box 另有面向图形客户端/守护宿主的 `StartOrReloadService`，实现同样先关闭 `oldInstance` 再启动新实例；并非蓝绿切换。[started_service.go](https://github.com/SagerNet/sing-box/blob/c005f35300ce76427dc285481ec5695f5b179cd2/daemon/started_service.go#L250-L318)

## 4. sing-box 流量统计能力

### 4.1 新官方 Dashboard API（自 1.14.0）

官方文档说明 API service 自 1.14.0 提供 gRPC，并接受 gRPC-Web；通过 `authorization: Bearer <secret>` metadata 鉴权。[API service 文档](https://github.com/SagerNet/sing-box/blob/c005f35300ce76427dc285481ec5695f5b179cd2/docs/configuration/service/api.md)

`SubscribeStatus` 返回内存、goroutine、连接数、总 uplink/downlink 及累计值；`SubscribeConnections` 返回逐连接事件。`Connection` 含 inbound、协议、`user`、目的地、上下行即时值与累计值。[protobuf 状态字段](https://github.com/SagerNet/sing-box/blob/c005f35300ce76427dc285481ec5695f5b179cd2/daemon/started_service.proto#L98-L110) [protobuf 连接字段](https://github.com/SagerNet/sing-box/blob/c005f35300ce76427dc285481ec5695f5b179cd2/daemon/started_service.proto#L156-L212)

Trojan/VLESS 认证成功后会把配置中的非空用户 `name` 写入 `metadata.User`，该值随后进入连接 protobuf。[Trojan 用户归因](https://github.com/SagerNet/sing-box/blob/c005f35300ce76427dc285481ec5695f5b179cd2/protocol/trojan/inbound.go#L188-L220) [VLESS 用户归因](https://github.com/SagerNet/sing-box/blob/c005f35300ce76427dc285481ec5695f5b179cd2/protocol/vless/inbound.go#L170-L202)

限制：

- API 没有 `GetUserStats` 或持久化用户 counter；按用户汇总只能由消费者基于逐连接事件自行计算。
- tracker 只保留最近 1000 条已关闭连接；更早记录只合入全局总量而失去用户维度。因此 API 断连后再订阅，无法可靠重建全部历史用户用量。[traffic manager](https://github.com/SagerNet/sing-box/blob/c005f35300ce76427dc285481ec5695f5b179cd2/common/trafficcontrol/manager.go#L20-L112)
- 计数位于实例内存；reload 创建新 manager，累计基线重置。
- 连接事件适合实时监控和尽力记账，但在未证明事件无丢失、断线可补偿和崩溃一致性前，不适合执行硬配额。

### 4.2 实验性 V2Ray Stats API

sing-box 仍包含实验性 `v2ray_api`：它把路由后的 connection/packet/flow 包装为字节计数器，能产生 `user>>><name>>>traffic>>>uplink|downlink`，并提供 `GetStats`、`QueryStats`、`GetSysStats`。[stats.go](https://github.com/SagerNet/sing-box/blob/c005f35300ce76427dc285481ec5695f5b179cd2/experimental/v2rayapi/stats.go#L22-L269) [stats.proto](https://github.com/SagerNet/sing-box/blob/c005f35300ce76427dc285481ec5695f5b179cd2/experimental/v2rayapi/stats.proto)

但它不满足 NetDock 直接生产采用的门槛：

- 官方文档明确“not included by default”，需 `with_v2ray_api` build tag；官方 release 默认 tags 也不含它。[文档](https://github.com/SagerNet/sing-box/blob/c005f35300ce76427dc285481ec5695f5b179cd2/docs/configuration/experimental/v2ray-api.md) [默认 build tags](https://github.com/SagerNet/sing-box/blob/c005f35300ce76427dc285481ec5695f5b179cd2/release/DEFAULT_BUILD_TAGS_OTHERS)
- server 以 insecure gRPC 启动，代码中没有 bearer auth interceptor，只应绑定 loopback 并由 NetDock 隔离。[server.go](https://github.com/SagerNet/sing-box/blob/c005f35300ce76427dc285481ec5695f5b179cd2/experimental/v2rayapi/server.go#L24-L75)
- counter 是进程内 `atomic.Int64` map，没有落盘；reload/restart 丢失。
- 仅统计 `stats.users` 白名单中的 `metadata.User`；配置用户必须有稳定且唯一的 `name`。

结论：**sing-box 有可按用户计数的实验性 API 实现，但默认官方发行能力和新 Dashboard API 都不能直接提供“可恢复、可审计、可执行硬配额”的准确用户账本。** Phase 0 PoC 应同时测 Dashboard 事件流与自编译 V2Ray Stats；未通过验收前 NetDock 不实现硬配额。

## 5. 官方 Dashboard 与 API 运行时能力

### 5.1 传输、部署和认证

- API service 是 HTTP/2/h2c 或 TLS 上的 gRPC，并桥接 gRPC-Web 与 gRPC-WebSocket；可在 `/dashboard/` 托管官方 Dashboard。[API server](https://github.com/SagerNet/sing-box/blob/c005f35300ce76427dc285481ec5695f5b179cd2/service/api/server.go#L29-L116) [web bridge](https://github.com/SagerNet/sing-box/blob/c005f35300ce76427dc285481ec5695f5b179cd2/service/api/web_bridge.go#L20-L91)
- `secret` 非空时用 bearer token；空值会完全关闭 API 鉴权。[server auth](https://github.com/SagerNet/sing-box/blob/c005f35300ce76427dc285481ec5695f5b179cd2/daemon/server.go#L23-L67)
- NetDock 必须绑定 `127.0.0.1`/Unix 隔离网络并设置随机 secret，绝不能公网暴露。

### 5.2 `StartedService` 对 NetDock 有用的能力

| 类别 | RPC/能力 | NetDock 用途 |
|---|---|---|
| 身份/生命周期 | `GetVersion`, `GetStartedAt`, `SubscribeServiceStatus`, `GetDeprecatedWarnings` | 内核版本、启动时间、状态、弃用预警 |
| 资源/总流量 | `SubscribeStatus` | memory、goroutines、连接数、总上下行速率与累计值；CPU 不提供 |
| 日志 | `SubscribeLog`, `GetDefaultLogLevel`, `ClearLogs` | 实时日志和缓冲清理；不是持久日志库 |
| 连接 | `SubscribeConnections`, `CloseConnection`, `CloseAllConnections` | 当前/最近连接、逐连接流量、主动断开 |
| 出站组 | `SubscribeGroups`, `URLTest`, `SelectOutbound`, `SetGroupExpand` | 组状态、延迟测试、选择器操作 |
| Clash 模式 | `GetClashModeStatus`, `SubscribeClashMode`, `SetClashMode` | 若配置了 clash mode，可观测/切换 |
| 网络/客户端扩展 | network quality、STUN、outbounds、Tailscale、Taildrop、USB/IP、OpenConnect、OpenVPN 等 | 多数不是 NetDock V1 服务端所需 |

完整 RPC 清单以固定版本 protobuf 为准。[started_service.proto](https://github.com/SagerNet/sing-box/blob/c005f35300ce76427dc285481ec5695f5b179cd2/daemon/started_service.proto#L8-L54)

为避免把 Dashboard UI 页面误当成 API，`StartedService` 1.14.4 的完整 RPC 名称如下（stream 方向和消息结构见上述 protobuf）：

```text
GetVersion, SubscribeServiceStatus, SubscribeLog, GetDefaultLogLevel, ClearLogs,
SubscribeStatus, SubscribeGroups, GetClashModeStatus, SubscribeClashMode,
SetClashMode, URLTest, SelectOutbound, SetGroupExpand, SubscribeConnections,
CloseConnection, CloseAllConnections, GetDeprecatedWarnings, GetStartedAt,
SubscribeOutbounds, StartNetworkQualityTest, StartSTUNTest,
SubscribeTailscaleStatus, StartTailscalePing, SetTailscaleExitNode,
TailscaleLogout, GetTailscaleCertificate, StartTailscaleSSHSession,
SubscribeTaildropInbox, MarkTaildropInboxRead, SendTaildropFiles,
DownloadTaildropFile, DeleteTaildropFile, CancelTaildropReceiving,
ProvideUSBDevices, SubscribeUSBIPServerStatus, SubscribeOpenConnectStatus,
SubmitOpenConnectAuthResponse, CancelOpenConnectAuthChallenge,
SubscribeOpenVPNStatus, SubmitOpenVPNChallengeResponse, CancelOpenVPNChallenge,
SubscribeNotifications
```

Dashboard 源码直接调用上述 gRPC-Web client，例如订阅 status/logs/connections/groups，以及关闭连接、切换 outbound/clash mode。[dashboard daemon.ts](https://github.com/SagerNet/sing-box-dashboard/blob/3e4bf08e5bf5b9417cf9c36e5a2d5abcb21bdd34/src/api/daemon.ts)

### 5.3 明确不具备的能力

API service 使用 `NewAttachedService`，`NewServer` 只注册 `StartedService`、health 与 reflection；不会注册 `ManagedService`。[API 注册](https://github.com/SagerNet/sing-box/blob/c005f35300ce76427dc285481ec5695f5b179cd2/daemon/server.go#L17-L28) [attached service](https://github.com/SagerNet/sing-box/blob/c005f35300ce76427dc285481ec5695f5b179cd2/daemon/attached_service.go#L9-L25)

仓库虽然定义了另一个 `ManagedService`（`StopService`, `ReloadService`, system proxy 与 debug/OOM 操作），它供拥有宿主 lifecycle handler 的图形客户端/daemon 使用；普通服务端 `service/api` 未注册它，不能把这些 RPC 计入 NetDock 可调用能力。[managed_service.proto](https://github.com/SagerNet/sing-box/blob/c005f35300ce76427dc285481ec5695f5b179cd2/daemon/managed_service.proto) [managed implementation](https://github.com/SagerNet/sing-box/blob/c005f35300ce76427dc285481ec5695f5b179cd2/daemon/managed_service.go)

因此服务端 API/Dashboard 没有：

- Trojan/VLESS 用户 CRUD；
- inbound/outbound 配置 CRUD；
- 写配置、校验、发布、回滚；
- 重载整个 CLI 服务；
- 持久化用户流量账本或配额执行；
- CPU 使用率、systemd 状态、socket/listener 健康、协议级健康检查。

这些能力必须由 NetDock 的配置发布器、systemd 控制面和 Linux 监控补齐。

## 6. 与 Xray-core 对照

| 能力 | sing-box 1.14.4 | Xray-core 26.10.21 |
|---|---|---|
| Trojan/VLESS 动态增删用户 | 官方 API 无此 RPC；需整实例 reload | `HandlerService.AlterInbound` + `AddUserOperation`/`RemoveUserOperation`；Trojan/VLESS 均实现 `proxy.UserManager` |
| 修改凭证 | 配置变更 + reload | 没有“修改”原语；应以受控的 remove + add 实现，失败时补偿恢复旧用户 |
| 动态 inbound | Dashboard API 无 | `AddInbound`, `RemoveInbound`, `AlterInbound`，但 `AlterInbound` 的通用操作实际取决于 inbound 实现 |
| 按用户统计 | Dashboard API 仅逐连接；实验 V2Ray API 可计数但默认不构建、无持久化 | `StatsService` 原生 counter，按 user email 命名；需 policy 开启 `statsUserUplink/Downlink` 且 email 非空 |
| 统计持久性 | 内存态，reload 重置 | 内存态，进程重启重置；NetDock 仍需周期采集和累计账本 |
| 重置统计 | Dashboard API 无按用户 reset；实验 API 支持 reset | `GetStats`/`QueryStats` 支持读取并原子 reset |
| 完整配置替换 | SIGHUP：check 后关闭旧 Box，再读/启新 Box | 未发现“完整配置热 reload” RPC；配置文件变化通常由外部进程重启。HandlerService 只覆盖 handler/用户运行态操作 |
| 现有连接影响 | 整实例 close，预计中断；必须 PoC | Add/RemoveUser 只改 validator，没有遍历关闭既有连接；源码表明既有已认证连接不会被主动关闭，但必须 PoC 验证各协议/传输；RemoveInbound 会 `handler.Close()`，影响 listener/连接的程度待测 |
| 运行观测 | 新 API 功能更丰富：状态、日志、连接、组、网络工具 | StatsService/SysStats、HandlerService 等；连接可视化不是同等的一体化 Dashboard API |

Xray 证据：

- HandlerService protobuf 定义 Add/Remove/Alter inbound 和 Add/Remove user operation。[command.proto](https://github.com/XTLS/Xray-core/blob/1b1647cd9ddf0abc34b981d4611fc03bcac1ca74/app/proxyman/command/command.proto)
- `AlterInbound` 取出目标 handler 并执行 operation；Add/Remove user 要求 inbound 实现 `proxy.UserManager`。[command.go](https://github.com/XTLS/Xray-core/blob/1b1647cd9ddf0abc34b981d4611fc03bcac1ca74/app/proxyman/command/command.go#L27-L104)
- Trojan 和 VLESS 的 Add/Remove 直接更新各自 validator。[Trojan](https://github.com/XTLS/Xray-core/blob/1b1647cd9ddf0abc34b981d4611fc03bcac1ca74/proxy/trojan/server.go#L117-L128) [VLESS](https://github.com/XTLS/Xray-core/blob/1b1647cd9ddf0abc34b981d4611fc03bcac1ca74/proxy/vless/inbound/inbound.go#L236-L247)
- dispatcher 在用户 email 非空、policy 开启时包装链路并累加用户上下行 counter。[dispatcher](https://github.com/XTLS/Xray-core/blob/1b1647cd9ddf0abc34b981d4611fc03bcac1ca74/app/dispatcher/default.go#L145-L217) [policy JSON](https://github.com/XTLS/Xray-core/blob/1b1647cd9ddf0abc34b981d4611fc03bcac1ca74/infra/conf/policy.go#L9-L39)
- StatsService 提供读取、查询、reset、系统统计和用户在线/流量接口。[stats proto](https://github.com/XTLS/Xray-core/blob/1b1647cd9ddf0abc34b981d4611fc03bcac1ca74/app/stats/command/command.proto) [stats implementation](https://github.com/XTLS/Xray-core/blob/1b1647cd9ddf0abc34b981d4611fc03bcac1ca74/app/stats/command/command.go)

## 7. 配置发布建议与内核选择门槛

### 7.1 sing-box V1 发布路径

1. 渲染到同目录临时文件，不修改当前 active 文件。
2. 用固定版本二进制执行 `sing-box check -c <candidate>`；check 命令会完整读取、合并并构建配置用于校验。[cmd_check.go](https://github.com/SagerNet/sing-box/blob/c005f35300ce76427dc285481ec5695f5b179cd2/cmd/sing-box/cmd_check.go)
3. 保存 active 文件、权限、哈希和数据库 revision。
4. 原子 rename candidate 为 active。
5. 通过受控 systemd unit 发 SIGHUP；不要由 HTTP 参数拼 shell。
6. 验证 API version/startedAt、PID、端口、协议级拨测。
7. 任一步失败则原子恢复旧文件并再次 SIGHUP/重启；若恢复失败进入 `DEGRADED`。

用户变更和入站端口变更都走同一部署事务。由于 SIGHUP 是整实例 reload，UI/审计必须标记预期连接影响。

### 7.2 决策建议

- 当前架构原则“优先 sing-box”仍可保持，因为协议面和运行观测更契合项目定位。
- V1 不应把 sing-box 用户变更实现为“动态操作”；应明确为有回滚的配置部署。
- 在 Phase 0 PoC 完成前，不开放用户硬流量配额；展示流量也要标出来源和重启边界。
- 若 PoC 证明 sing-box reload 的中断不可接受，或业务要求立即撤销新认证而保留既有连接，则把 Xray-core 提升为默认内核候选。
- 若硬配额是 V1 必须项，则优先验证 Xray StatsService；无论哪个内核，重启跨期累计都必须由 NetDock 事务化采集，不能依赖内核内存值。

## 8. 尚不能由源码回答的事项

以下全部标记为待 PoC，不作猜测：

- SIGHUP/systemd restart 对长连接、mux 子流、UDP session 的实际中断和恢复时间。
- Xray RemoveUser 后已建立连接是否在所有 Trojan/VLESS 传输组合中继续工作。
- 两个内核统计与受控 payload 的误差、TLS/协议开销归属、连接关闭尾部字节是否完整。
- API 流断线、慢消费者、1000 条 closed ring 淘汰和进程崩溃时的丢账窗口。
- 相同用户标识跨多个 inbound 时的聚合/冲突行为。
- 官方发行包与自编译 sing-box 在 `with_v2ray_api` 下的运维与许可证接受度。

