# NetDock Phase 0 PoC 测试计划

状态：待执行  
目标：把源码结论转化为 Ubuntu 24.04 上可重复、可量化的运行证据。本计划不实现 Web UI。

## 1. 固定测试矩阵

- OS：Ubuntu 24.04 LTS，全新 VM；记录 kernel、systemd、iptables/nftables 版本。
- sing-box：官方 `v1.14.4` 二进制；另建一个固定提交、仅额外启用 `with_v2ray_api` 的实验构建。
- Xray-core：官方 `v26.10.21` 二进制。
- 协议：Trojan+TLS、VLESS+TLS；VLESS+REALITY 单独列为扩展，不用其结果代替 TLS。
- 传输：原生 TCP；若 MVP 计划启用 WS/gRPC/mux，再作为独立行重复全部连接影响测试。
- 三台角色：server、client、observer/load-generator。至少 client 与 server 不在同一 network namespace。
- 所有二进制记录 SHA-256；配置、命令、pcap、journal、API 原始响应和时间戳归档。

## 2. 公共测试工具与数据

- 生成两个稳定用户：`user-a`、`user-b`；凭证不可写入普通日志，归档时脱敏。
- 生成确定性 payload：上行 64 MiB、下行 128 MiB，并记录应用端实际读写字节。
- 长连接每 100 ms 发送带递增序号的 frame，服务端回显；以序号缺口、EOF、重连和 RTT 峰值判断影响。
- UDP 使用递增 datagram 序号；mux 每连接至少 20 个并发子流。
- 所有事件采用 monotonic clock 记录；跨机另记录 NTP 偏差。

## 3. PoC A：sing-box 基线与 API

### 步骤

1. 建立 Trojan+TLS 与 VLESS+TLS inbound，API 只监听 `127.0.0.1`，设置非空 secret。
2. 运行 `sing-box check -c candidate.json`，分别验证正确配置成功、错误 UUID/端口冲突/证书错误被拒绝。
3. 连接两个用户，调用/订阅所有 NetDock 相关 RPC：version、startedAt、service status、status、logs、connections、groups、close connection。
4. 不带 token、错 token、正确 token 各调用一次；确认鉴权边界。
5. 检查 Dashboard 的 gRPC-Web/WebSocket 请求与 protobuf 方法一致。
6. 记录 CPU 指标不存在、systemd/listener/协议健康不存在等负面能力。

### 验收

- API method inventory 与固定版本 protobuf 一致；未知能力不得列为 supported。
- 无 token/错 token 返回 unauthenticated；API 未监听公网地址。
- Connection 事件对 Trojan/VLESS 都带正确非空 `user`，上下行值单调不减。
- 关闭指定连接只影响该 connection ID；结果保留原始事件证据。

## 4. PoC B：sing-box 用户和配置 reload

对 Trojan、VLESS 分别执行：

1. 保持 user-a 长 TCP、UDP（若协议支持）和 mux 流量。
2. 在配置加入 user-b，原子换文件并向进程发 SIGHUP。
3. 测 user-b 新连接成功、旧配置中的未知凭证失败。
4. 删除 user-a 后再次 SIGHUP；测 user-a 新连接失败，并观察旧连接。
5. 以“删除+新增”修改 user-b 凭证；分别测旧/新凭证。
6. 修改 inbound 端口；确认旧端口、新端口和既有连接行为。
7. 注入三类失败：reload 前 check 失败、替换后启动失败、健康检查失败；执行回滚。
8. 每项重复 30 次，记录 PID、startedAt、连接序号缺口、停机窗口、恢复时间和失败率。

### 验收

- PID 在 SIGHUP 中保持不变；API/startedAt 显示实例生命周期变化。
- 用户变更只能通过 full reload 生效，与源码结论一致。
- 报告必须给出既有连接中断比例及 p50/p95/p99 恢复窗口，不能只写“中断/不中断”。
- check 失败时 active 实例持续可用。
- 启动或健康失败时旧 revision 可恢复；恢复失败明确标记 `DEGRADED`。

## 5. PoC C：sing-box 流量统计

### C1 Dashboard connection stream

1. 在单一用户/连接上发送确定性上、下行 payload；对比应用字节、API connection totals、全局 totals。
2. 两用户、每用户多连接并发，按 `Connection.user` 聚合。
3. 在发送中途断开 API 订阅 5 秒、30 秒，并重新订阅。
4. 快速建立并关闭 1200 个连接，验证 1000 条 closed ring 淘汰后的用户历史可恢复性。
5. 分别执行 SIGHUP、SIGTERM restart、kill -9，检查累计值和事件连续性。
6. 在连接 close 前后立即采样，检查尾部字节。

### C2 实验 V2Ray Stats API

1. 用固定 commit 自编译并明确记录 build tags；仅 loopback 监听。
2. 配置 `stats.users=[user-a,user-b]`，重复确定性 payload。
3. 验证 GetStats、QueryStats、reset 的原子语义；测试未列入 whitelist 的用户。
4. 重复 reload/restart/crash 测试，确认 counter 是否归零。
5. 尝试未认证本地调用并记录结果，证明其安全约束。

### 验收

- 为每个来源报告 `API bytes / application bytes` 差值及方向定义；30 轮误差分布完整。
- 任何断流、reload 或 crash 会造成无法补偿的用户维度缺口，则 `Complete=false`，禁止硬配额。
- 实验 API 即使 payload 计数精确，也只能标为 optional/non-default，除非项目明确接受维护自编译发行物。
- 形成“展示级”“计费/配额级”两档结论；不得用平均误差掩盖丢账窗口。

## 6. PoC D：Xray 动态用户与 StatsService

对 Trojan、VLESS 分别执行：

1. 启用 HandlerService、StatsService 和 user uplink/downlink policy；API 仅 loopback。
2. 在不改配置文件、不重启 PID 的情况下 AddUser；验证新用户连接。
3. 保持 user-a 长连接，RemoveUser；验证旧连接行为及 user-a 新连接失败。
4. 模拟换密：remove old + add new；在 add 失败时执行补偿恢复 old。
5. 重启 Xray，证明仅运行态新增用户不会自动持久化；再验证 NetDock desired config 重建策略。
6. 用 GetStats/QueryStats 读取并 reset `user>>>email>>>traffic>>>uplink/downlink`。
7. 重复 sing-box 的 payload、并发、close、restart、crash 对账矩阵。
8. Add/Remove inbound 并观察 listener 和既有连接；不要从用户操作结果推断 inbound 操作结果。

### 验收

- Add/RemoveUser 不改变 PID，且无需完整配置 reload。
- RemoveUser 后旧凭证的新连接 100% 失败；既有连接行为有 30 轮数据。
- StatsService 用户计数键与 email 精确对应，reset 返回值与后续增量无重复/遗漏。
- restart 后内核 counter 和运行态用户的行为被明确记录；NetDock 持久化恢复方案可验证。

## 7. 配置更新对现有连接的统一判定

每种操作输出以下结构化记录：

| 字段 | 含义 |
|---|---|
| core/version/hash | 可复现版本 |
| protocol/transport/mux | 测试组合 |
| operation | add-user/remove-user/change-secret/change-port/full-reload/restart |
| PID before/after | 是否进程重启 |
| core boot ID before/after | 是否实例替换 |
| existing TCP/UDP survived | 成功数/总数 |
| frame loss | 首末序号与缺口 |
| outage ms | p50/p95/p99/max |
| new credential result | 成功/失败及延迟 |
| old credential result | 成功/失败及延迟 |
| rollback result | revision、耗时、健康检查 |

判定规则：只有 30/30 轮无 EOF、无 frame 缺口且 RTT 未超过预先记录的网络基线阈值，才可标记 `ConnectionsPreserved`；否则标为 `Dropped` 或 `Unverified`。

## 8. 最终内核决策门

Phase 0 执行完后按以下顺序决策：

1. 安全与回滚：错误配置、激活失败、健康失败均能恢复，否则任何内核都不进入 Phase 1。
2. 用户撤销：禁用后的新连接必须可靠失败。
3. 连接影响：若业务接受 sing-box reload 的实测窗口，保持 sing-box 默认；否则评估 Xray 默认。
4. 统计：只有跨 API 断线和进程生命周期仍能闭合账本，才启用硬配额；否则只提供带来源说明的展示指标。
5. 运维成本：若 sing-box 用户统计依赖自编译 tag，需单独批准版本供应链、升级和安全响应成本。

PoC 完成的交付证据应包括原始结果、复现脚本、pcap/journal、哈希清单和汇总报告；脚本的实现属于收到本计划确认后的下一步，不在本轮范围。
