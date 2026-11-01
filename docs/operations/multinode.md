# NetDock 多节点 Control/Agent 运维手册

状态：开发 VM 软件级验证完成；VPS 主机权限、真实域名/证书与公网验收待执行。  
适用版本：包含迁移 `0011`–`0014` 的构建。

## 1. 架构与信任边界

```text
Browser -> HTTPS/session/CSRF/RBAC -> Control (loopback admin API)
Control (SQLite 权威状态) <- outbound mTLS TLS1.3 long-poll <- Agent
Agent -> 固定本地能力 -> Xray/systemd/files
```

- Control 管理 API 只绑定 loopback，由反向代理终止公网 HTTPS。
- Agent listener 是独立 TLS listener，直接终止客户端证书校验；反向代理不得代替。
- 专用 Agent CA 只签节点客户端证书；Xray 入站 TLS 证书/私钥只存在 Agent `tls_dir`。
- Control 只保存 TLS 引用名与公开元数据，不接收私钥。
- 首台 VPS 仍必须以 Agent 模式运行；不存在本机隐藏写入旁路。

## 2. Control 配置（示例）

```json
{
  "data_dir": "/var/lib/netdock",
  "session_secret": "<至少 32 字节，不提交仓库>",
  "http_listen": "127.0.0.1:8080",
  "keys_dir": "/var/lib/netdock/keys",
  "tls_dir": "/var/lib/netdock/tls",
  "mode": "control",
  "agent_listen": "0.0.0.0:9443",
  "agent_tls_cert_file": "/etc/netdock/agent-server.crt",
  "agent_tls_key_file": "/etc/netdock/agent-server.key",
  "public_base_url": "https://panel.example.com"
}
```

- `agent_tls_*` 是 Control 面向 Agent 的服务器证书（公共 Web PKI 或 ACME）。
- Control 不读取 Agent 本地入站证书。
- 文件权限：配置/密钥 0600，目录 0700。
- 启动前执行 `netdock admin create --username <name> --config <path>`（密码从 stdin/终端读取）。

## 3. 节点与 enrollment

1. OWNER 登录控制台，在“节点”页创建节点（稳定 node ID）并设置 advertised_host。
2. 生成一次性 enrollment token（短有效期，只显示一次）。服务端仅存 HMAC。
3. 在节点主机写 Agent 配置并执行 `netdock agent enroll --config <path>`：

```json
{
  "data_dir": "/var/lib/netdock-agent",
  "node_id": "<节点 ID>",
  "control_url": "https://control.example.com:9443",
  "control_ca_file": "/etc/netdock-agent/control-ca.pem",
  "enrollment_token_file": "/etc/netdock-agent/enroll.token",
  "cert_file": "/var/lib/netdock-agent/identity/agent.crt",
  "key_file": "/var/lib/netdock-agent/identity/agent.key",
  "tls_dir": "/etc/netdock-agent/tls",
  "xray_binary_path": "/usr/local/bin/xray",
  "agent_version": "0.1.0",
  "cache_max_batches": 10000,
  "poll_wait": "25s",
  "traffic_interval": "5s"
}
```

- `control_ca_file` 可选；使用时作为 Control 服务器证书的信任根。没有该字段时使用系统信任库。
- 禁止 `insecure_skip_verify`；代码不提供该选项。
- 私钥在 Agent 本机生成，永不离开；token 文件必须 0600，使用后建议删除。
- 启动 `netdock agent run --config <path>`。Agent 主动出站，不监听管理端口。
- 证书在到期前 8 小时自动轮换；OWNER 可立即吊销节点全部证书，节点显示 `REVOKED/OFFLINE`。

## 4. 配置与用户变更

- 入站/用户 desired state 通过 Control 管理 API/UI 修改。
- 配置发布使用 `/api/v2/nodes/:node_id/config/deploy`（202）。Control 渲染节点无关模板、提升 desired generation、保存 RELEASE，并下发 `APPLY_CONFIG`。
- Agent 本地解析 TLS 引用、pinned `xray run -test`、原子切换、受控重启与分层健康检查；失败恢复上一配置并复检。
- 只有 Agent 回报 healthy 且模板 digest 匹配时，Control 才把 deployment 标为 `ACTIVE`。
- 用户增删通过 `RECONCILE_USERS`；先写 recovery config，再动态调用 HandlerService，不删除非 `nd:` 用户。
- 远程 mutation 返回 202；前端/运维轮询命令与 deployment 状态。不得把 202 当成成功。
- v1 `/api/v1` 在 control 模式带 `Deprecation`/`Sunset`/`Link` 头；新集成使用 `/api/v2/nodes/:node_id/...`。

## 5. 原地升级

1. 停止 standalone NetDock 进程。
2. 准备 control 配置与 Agent TLS 服务器证书。
3. 执行：

```text
netdock upgrade prepare --config /etc/netdock/control.json --token-out /root/netdock-enroll.token
```

命令会：迁移 schema、保留原 node ID/管理员/desired state/revision/deployment/审计/账本/未完成 operation、写入 `standalone_frozen`、生成原 node ID 的一次性 enrollment token（0600 文件）。

4. 用该 token 在节点主机执行 `netdock agent enroll`，写 Agent 配置。
5. 启动 `netdock agent run`，再启动 `netdock control`。
6. 在控制台执行 Observe，确认节点 ONLINE 与权威观察；随后发布配置/对账。
7. 确认不存在 standalone 进程（frozen 会拒绝启动）与双写。

如果任一步失败：保持/恢复 standalone；不要同时运行两种写入路径。未完成 operation 切换后由远程 sync worker 先观察后重投。

## 6. 故障与恢复

- Control 不可用：Agent 保持当前配置，有界采集流量并重试连接；不自行执行新的 desired mutation。
- Agent 离线：Control 命令保持 PENDING/UNKNOWN，节点超时 OFFLINE；不宣称操作成功。
- 命令租约过期：转 UNKNOWN，不自动重投；需要人工重新发起或先观察。
- Agent 崩溃：本地 journal 中 RUNNING 命令转 UNKNOWN 并上报；非幂等动作不重放。
- 流量批序列缺口/缓存溢出：创建可见 traffic gap，不估算/补零。
- 证书吊销/过期：新连接立即拒绝，节点 REVOKED/OFFLINE；重新 enrollment 需要新的 token。

## 7. VPS 上线前检查

- [ ] systemd unit/polkit/nftables 最小权限验收（Phase 1 Task 14B）
- [ ] 管理域名 + 反向代理 + HSTS/证书
- [ ] Agent listener 仅开放必要端口，TLS 1.3，真实客户端证书链
- [ ] 两真实节点隔离 E2E（不同主机）
- [ ] 跨公网断网/重连/补传/缓存溢出
- [ ] Control/Agent SIGKILL 进程级恢复
- [ ] 备份/恢复 SQLite、keyring、Agent CA、Agent 身份
- [ ] 审计/监控/告警值班流程

VPS 连接信息、域名、端口占用与证书路径由用户另行提供；私钥、密码、token 不进入仓库或报告。
