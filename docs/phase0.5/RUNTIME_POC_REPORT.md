# NetDock Phase 0.5 运行对照测试报告

测试日期：2026-10-27（Asia/Jakarta）  
状态：PoC 已执行；测试资源已清理；未进入 Phase 1  
测试对象：sing-box `v1.14.4`、Xray-core `v26.10.21`

## 1. 结论摘要

| 验证项 | sing-box 1.14.4 | Xray-core 26.10.21 |
|---|---|---|
| 新增 Trojan/VLESS 用户 | 没有动态用户 API；SIGHUP 完整 reload 后生效，已有连接全部断开 | HandlerService 原地生效；已有 Trojan/VLESS 连接无中断、无帧丢失 |
| 删除在线用户 | reload 使在线连接断开；删除后新连接失败 | 已认证在线连接继续传输；删除后新连接失败 |
| 配置操作生效时间 | 10 轮 SIGHUP：完整协议恢复中位 `187.2 ms`，范围 `176.9–199.9 ms` | 单个 HandlerService CLI 调用约 `207–218 ms`，包含 `docker exec`/CLI 启动开销；API 服务端真实处理时间不高于此值 |
| 已有 TCP 连接影响 | SIGHUP 后 EOF 中位 `60.8 ms`，范围 `56.2–69.3 ms` | AddUser/RemoveUser 的 5 秒持续探针全部完成，无 EOF、无帧缺口 |
| 用户流量精度 | Dashboard 逐连接 API 对 64 MiB 双向 payload 返回精确值；无持久化用户聚合 counter | StatsService 对 64 MiB 双向 payload 返回精确用户 counter |
| reload/restart 后统计 | SIGHUP 后归零 | 进程 restart 后归零 |
| 运行态用户持久性 | 用户来自配置；reload 读取配置 | HandlerService 新增用户不写回配置；restart 后丢失 |
| 错误配置与回滚 | 静态错误可预检拒绝；启动期端口冲突会使进程退出，恢复旧配置后协议恢复约 `539 ms` | 静态错误可预检拒绝；启动期 bind 错误需要外部重启/回滚，恢复旧配置后协议恢复约 `518 ms` |
| 推荐 | 默认内核仍可选 sing-box，但每次用户变化都是有中断部署，不能称为动态用户管理 | 若 V1 强调在线用户 CRUD、撤销新连接和用户配额，Xray 明显更适合 |

**最终推荐：NetDock V1 默认内核改为 Xray-core，sing-box 保留为第二适配器。** 原因不是协议能力，而是本次实测证明 Xray 的用户 CRUD 不影响既有连接，且有直接的用户统计 counter；这与 NetDock 的用户生命周期和配额目标更匹配。若产品优先级改为 sing-box 生态/运行 Dashboard，且接受每次用户变化约 0.18–0.20 秒不可新建连接并终止全部已有连接，则可维持 sing-box 默认。

## 2. 安全边界与测试环境

### 2.1 宿主环境

- Ubuntu `24.04.5 LTS`，kernel `6.8.0-146-generic`，x86_64。
- Docker Engine `29.9.2`，overlay2，非 rootless。
- 测试前已只读检查 `ss -lntup`、进程和 systemd service。
- 已有监听：nginx `80/443`、3m-ui `127.0.0.1:8080`、mihomo `127.0.0.1:9090` 与 `10443–10445`；未发现现有 sing-box/Xray 进程。
- PoC 使用独立 Docker bridge `netdock-phase05`，宿主只绑定 `127.0.0.1:19081–19085` 和 `127.0.0.1:19181–19185`。
- 没有修改 systemd、iptables/nftables、nginx、3m-ui、mihomo 或现有代理配置。
- 测试后六个测试容器及 bridge 均已删除；19xxx 端口全部释放；上述既有监听仍存在。

### 2.2 固定镜像

```text
ghcr.io/sagernet/sing-box:v1.14.4
digest sha256:0788ffbddab2c68a99a2dd4780bbc50902f159af6f589df3ee74a8389d278279
revision c005f35300ce76427dc285481ec5695f5b179cd2

ghcr.io/xtls/xray-core:26.10.21
digest sha256:d5c3729dfeed7c412af17a63b941c48c76ba68afee5b6184fe4078f8fa8bedcc
```

Dashboard gRPC 原始值使用 `grpcurl v1.9.4` 通过 reflection 读取。TLS 使用本次生成、两天有效的 `poc.local` 自签名证书；未使用服务器现有证书。

### 2.3 测试拓扑

```text
host probe
  -> 127.0.0.1:19x8x SOCKS
  -> core client container
  -> Trojan/VLESS + TLS
  -> core server container
  -> isolated Python TCP echo container:9000
```

长连接探针每 `5–20 ms` 发送递增序号帧并等待相同 echo。发生 EOF、timeout、内容不匹配或序号缺失即失败。测试脚本位于 [socks_probe.py](/root/netdock/tests/poc/phase05/socks_probe.py)。

## 3. 代表性命令

### 3.1 配置预检

```bash
docker run --rm -v "$POC_DIR:/data:ro" \
  ghcr.io/sagernet/sing-box:v1.14.4 \
  check -c /data/sing/server-a.json

docker run --rm -v "$POC_DIR:/data:ro" \
  ghcr.io/xtls/xray-core:26.10.21 \
  run -test -c /data/xray/server-a.json
```

### 3.2 sing-box reload

```bash
mv "$POC_DIR/sing/active.next" "$POC_DIR/sing/active.json"
docker kill --signal HUP sing-server
```

### 3.3 Xray 动态用户操作

```bash
docker exec xray-server xray api adu \
  --server=127.0.0.1:20003 /data/xray/add-trojan-b.json

docker exec xray-server xray api rmu \
  --server=127.0.0.1:20003 -tag=trojan-in user-a
```

VLESS 使用相同命令，inbound tag 为 `vless-in`。

### 3.4 统计读取

```bash
xray api statsquery --server=127.0.0.1:20003 \
  -pattern 'user>>>user-b>>>traffic'

grpcurl -plaintext -H 'authorization: Bearer phase05-secret' \
  -d '{"interval":"1000000000"}' 127.0.0.1:19085 \
  daemon.StartedService/SubscribeConnections
```

## 4. 用户新增测试

### 4.1 sing-box

初始配置只有 user-a；user-b 的 Trojan/VLESS 新连接均失败。保持 user-a 两条长连接时把配置替换为 AB 并发送 SIGHUP：

```json
{"label":"sing-trojan-a-during-add","failure":"EOFError: unexpected EOF","failure_after_ms":1945.209,"frames":91,"sent_bytes":93184,"received_bytes":92160}
{"label":"sing-vless-a-during-add","failure":"EOFError: unexpected EOF","failure_after_ms":1948.693,"frames":91,"sent_bytes":93184,"received_bytes":92160}
```

信号在探针开始约 2 秒后发送，因此两条连接均在 reload 时立刻失效。user-b 的两种协议随后均成功。首次实验中“两种协议都完成新连接”的测量为 `385.98 ms`；该值包含两个串行健康探针，因此后续用单一 Trojan 端到端探针做 10 轮分布测量。

日志证据：

```text
inbound/trojan[trojan-in]: tcp server started at 0.0.0.0:10001
inbound/vless[vless-in]: tcp server started at 0.0.0.0:10002
service/api[api]: tcp server started at 0.0.0.0:10003
sing-box started (0.01s)
[user-b] inbound connection to poc-echo:9000
```

结论：sing-box 的用户新增实际是整实例 reload，会中断已有 Trojan/VLESS 连接。

### 4.2 Xray-core

user-b 在 AddUser 前连接失败。保持 user-a 的 Trojan/VLESS 长连接时分别调用 HandlerService：

```text
processing inbound: trojan-in
add user: user-b
result: ok
Added 1 user(s) in total.

processing inbound: vless-in
add user: user-b
result: ok
Added 1 user(s) in total.
```

结果：

```json
{"trojan_rpc_ms":207.277,"vless_cumulative_rpc_ms":379.064}
{"label":"xray-trojan-a-during-add","failure":null,"frames":227,"sent_bytes":232448,"received_bytes":232448}
{"label":"xray-vless-a-during-add","failure":null,"frames":227,"sent_bytes":232448,"received_bytes":232448}
```

两个 user-a 连接均完整运行 5 秒，无 EOF、无帧缺失；user-b 在 RPC 返回后两种协议立即可用。计时包括两次独立 `docker exec` 与 CLI 建连，不能当作纯服务端 handler 延迟；它是实际控制路径的保守上界。

## 5. 删除在线用户测试

### 5.1 sing-box

AB 配置下保持 user-a 在线，切换到只含 user-b 的配置并 SIGHUP：

```json
{"label":"sing-trojan-a-during-delete","failure":"EOFError: unexpected EOF","frames":45,"received_bytes":45056,"sent_bytes":46080}
{"label":"sing-vless-a-during-delete","failure":"EOFError: unexpected EOF","frames":44,"received_bytes":44032,"sent_bytes":45056}
```

- user-a 已有连接全部中断。
- user-a 新 Trojan/VLESS 连接均失败。
- user-b 新 Trojan/VLESS 连接继续成功。

### 5.2 Xray-core

保持 user-a 在线并执行 RemoveUser：

```text
remove user: user-a
Removed 1 user(s) in total.
```

```json
{"trojan_rpc_ms":218.473,"vless_cumulative_rpc_ms":396.448}
{"label":"xray-trojan-a-during-delete","failure":null,"frames":228,"sent_bytes":233472,"received_bytes":233472}
{"label":"xray-vless-a-during-delete","failure":null,"frames":228,"sent_bytes":233472,"received_bytes":233472}
```

- 已认证的 user-a Trojan/VLESS 连接继续工作，完整完成 5 秒探针。
- user-a 新 VLESS 连接约 `10.8 ms` 后 EOF。
- user-a 新 Trojan 连接约 `1.01 s` 后 EOF；拒绝比 VLESS 慢，但没有获得代理数据。
- user-b 连接不受影响。

安全含义：Xray RemoveUser 阻止旧凭证建立**新连接**，但不会踢掉已认证在线连接。如产品要求“禁用即断开”，需要额外的连接追踪/断开策略，不能只调用 RemoveUser。

## 6. sing-box SIGHUP 中断分布

同一份 user-b 配置连续执行 10 次 SIGHUP；每次保持 Trojan TCP echo 长连接并并发探测新连接恢复：

```json
{
  "runs": 10,
  "eof_ms": [56.213,56.413,57.762,59.879,60.735,60.806,64.150,65.044,68.680,69.325],
  "ready_ms": [176.929,178.617,180.096,181.177,185.238,187.246,190.476,191.128,193.779,199.921],
  "eof_median": 60.806,
  "ready_median": 187.246
}
```

- `eof_ms`：发送 SIGHUP 到旧长连接观察到 EOF。
- `ready_ms`：发送 SIGHUP 到新的完整 Trojan+TLS+echo 探针成功完成。
- 这不是“旧连接暂停后恢复”：旧连接永久死亡，客户端必须重连。
- 结果来自同机 Docker bridge，不能代表公网客户端重连时延；只代表内核和本机控制路径。

对照：向 Xray 发送 SIGHUP 不会 reload 配置，而是终止进程。本次观察到长连接在信号后 `70.3 ms` EOF、容器进程约 `291.2 ms` 停止；外部 restart 后协议恢复约 `430.5 ms`。

## 7. 按用户流量统计

### 7.1 Xray StatsService

先用 `statsquery -reset` 清零，再让 user-b Trojan 通过 echo 发送 1024 个 65536-byte frame：

```json
{"label":"xray-trojan-b-64m","frames":1024,"sent_bytes":67108864,"received_bytes":67108864,"failure":null}
```

API 返回：

```json
{
  "stat": [
    {"name":"user>>>user-b>>>traffic>>>uplink","value":67108864},
    {"name":"user>>>user-b>>>traffic>>>downlink","value":67108864}
  ]
}
```

本场景误差为 0 byte。这里统计的是 Xray 数据路径处理的代理 payload，不是含 TCP/IP/TLS 开销的网卡字节。

进程 restart 后 `statsquery` 返回空对象，64 MiB counter 丢失；HandlerService 动态加入的 user-b 同时丢失，静态配置中的 user-a 恢复。

### 7.2 sing-box Dashboard API

对 user-b VLESS 执行相同 64 MiB 双向 echo；连接保持打开时读取 `SubscribeConnections`：

```json
{
  "connection": {
    "inbound": "vless-in",
    "inboundType": "vless",
    "user": "user-b",
    "uplinkTotal": "67108864",
    "downlinkTotal": "67108864"
  }
}
```

本场景同样误差为 0 byte。Trojan 的 CLI 视图显示 `user-b`、`↑67 MB ↓67 MB`，但 CLI 会做人类可读格式化；精确验证以 protobuf 的 VLESS int64 为准。

SIGHUP 前 `SubscribeStatus`：

```json
{"trafficAvailable":true,"uplinkTotal":"67108864","downlinkTotal":"67108864"}
```

SIGHUP 后：

```json
{"trafficAvailable":true}
```

缺省数值即 0，证明实例 reload 后清零。Dashboard API 只有逐连接 `user` 字段，没有持久化用户聚合 counter；断流、进程崩溃或 closed ring 淘汰后无法从 API 补齐完整用户账本。

### 7.3 可持久化方案

Xray 推荐方案：

1. NetDock 为每次内核进程生成 `core_epoch`。
2. 周期调用 `QueryStats(reset=false)`，以 `(node, core_epoch, counter_name, observed_value)` 保存单调快照。
3. 数据库事务中计算与上一快照的非负 delta，幂等写入 `usage_records`。
4. counter 倒退或进程 uptime/PID 改变时开启新 epoch，不把归零误判成负流量。
5. 可以使用原子 `reset=true` 降低 counter 溢出风险，但必须先将返回值事务化落盘；调用成功、数据库失败是需要 WAL/outbox 处理的丢账窗口。

sing-box 推荐方案：Dashboard connection stream 仅作为展示级实时数据。由于协议没有可恢复 cursor，不能保证 NetDock/API 断线期间无遗漏；在不采用默认构建之外的实验 API前，不建议硬配额。即使采用实验 V2Ray Stats API，仍要使用与 Xray 相同的 epoch/delta 持久化，并承担自编译、无 API 鉴权和升级维护成本。

## 8. 错误配置和回滚

### 8.1 sing-box

明显非法的 `listen_port: 70000` 被 `sing-box check` 拒绝：

```text
listen_port: json: cannot unmarshal number 70000 ... into ... uint16
```

未发送 SIGHUP，旧服务继续完成 10-frame 健康探针。

第二个配置在 `check` 阶段通过，但让 Trojan 和 API 同时绑定 `10003`。SIGHUP 关闭旧实例后启动失败：

```text
FATAL start service: ... service/api[api]: listen tcp4 0.0.0.0:10003:
bind: address already in use
```

结果：进程约 `284.0 ms` 后退出；恢复旧文件并启动测试容器后，协议级健康检查约 `539.4 ms` 成功；从错误激活开始到恢复总窗口 `888.3 ms`。

这证明 `sing-box check` 不能发现所有启动期资源冲突，发布事务必须在 activation 后做端口和协议健康检查，并由外部 supervisor 回滚。

### 8.2 Xray-core

非法 port 类型被 `xray run -test` 拒绝，旧服务继续工作。使用不可绑定的测试地址 `192.0.2.1:20001` 时，`run -test` 返回 `Configuration OK`，实际启动失败：

```text
failed to listen tcp on 192.0.2.1:20001:
bind: cannot assign requested address
```

失败启动用时约 `521.4 ms`；恢复旧容器后协议健康约 `517.9 ms`；总失败窗口约 `1116.3 ms`。Xray 没有完整配置 reload RPC，因此完整配置发布需要 NetDock/systemd 管理进程 restart 和回滚。

额外发现：Xray 允许两个 inbound 共享同一监听端口，该尝试没有产生预期冲突，不能用“同端口”作为 Xray 的通用失败用例。

## 9. API 与配置复杂度对比

### sing-box

- 优点：统一官方 API 提供版本、uptime、状态、日志、总流量、逐连接流量、连接关闭和 outbound group；Bearer secret；gRPC-Web；可用 SIGHUP 保持 PID。
- 缺点：没有用户 CRUD、完整配置 apply/rollback、持久化用户 counter；SIGHUP 虽保持 PID，却替换整个 Box 并杀死连接。
- 运维模型：配置文件是唯一事实源，任何用户变化都是完整部署。

### Xray-core

- 优点：HandlerService 的 Trojan/VLESS 用户 CRUD 实测无损；StatsService 直接提供用户 counter 与 reset；动态操作无需替换实例。
- 缺点：完整配置仍需进程重启；动态用户不会自动写回配置；观测 API 不如 sing-box Dashboard 集中；RemoveUser 不踢已有连接。
- 新版本配置约束：`allowInsecure` 已移除，测试必须使用 `pinnedPeerCertSha256`；Freedom 对 Trojan/VLESS 访问私网默认 blackhole，本 PoC 仅对隔离 Docker CIDR 添加显式 allow finalRule。这些都是面板生成配置时必须建模的版本差异。

## 10. 限制

- 用户动态操作各做了一次明确的 Trojan/VLESS add/delete 场景；SIGHUP 分布做了 10 轮，不是长期压力测试。
- 环境是单机 Docker bridge，未测公网 RTT、丢包、NAT、WS/gRPC transport、REALITY、UDP 或 mux。
- Xray HandlerService 时间包含 `docker exec` 和 CLI 进程启动；需在 NetDock Go gRPC client PoC 中进一步测纯 RPC p50/p95。
- 64 MiB 对账覆盖 Trojan（Xray）和 VLESS（sing-box）；另一协议做了小流量功能验证，但未各自重复 30 轮 64 MiB。
- 未执行 kill -9 恢复、API 慢消费者、1000 条 closed connection 淘汰和数据库故障注入。
- Xray 官方镜像日志警告无 Flow 的 Trojan 已 deprecated；NetDock 不应把当前 Trojan 支持视为永久稳定承诺。
- 本次没有编译 sing-box 的实验 `with_v2ray_api`，因为默认官方镜像不包含它；结论针对项目要求的官方 `v1.14.4` 发行物。

## 11. Phase 1 前的决策建议

在进入 Phase 1 前建议确认以下产品决策：

1. 默认采用 Xray-core，还是接受 sing-box 用户变更必断现有连接的代价。
2. 禁用 Xray 用户时，是允许已有连接自然结束，还是要求 NetDock 追踪并主动断开。
3. 用户硬配额是否进入 V1；若进入，先实现 Xray counter 的 epoch/delta 持久化与故障注入 PoC。
4. sing-box 作为适配器时，UI/审计必须显示 `FULL_RELOAD / CONNECTIONS_DROPPED`，不得显示为动态更新。

本报告完成后仍停留在 Phase 0.5；未创建 NetDock 后端、数据库或 Web UI 代码。
