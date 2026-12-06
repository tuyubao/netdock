# NetDock

NetDock 是一个面向 Xray 节点的自托管管理平台，提供 Web 控制台、用户与入站管理、订阅生成、流量统计、配置发布、节点健康监控和审计能力。

项目支持两种运行方式：

- **Standalone**：管理服务和 Xray 位于同一台主机，适合单节点部署。
- **Control / Agent**：Control 保存权威状态并提供 Web/API；每台节点运行 Agent，通过 mTLS 主动连接 Control，适合多节点部署。

> 当前版本为 `0.1.0`，建议先在测试环境完成证书、备份、恢复和权限验收，再用于正式环境。

## 功能概览

- 管理员、普通用户和基于角色的访问控制
- Trojan、VLESS 等 Xray 入站管理
- Clash / Mihomo、Surge、V2Ray 客户端订阅生成
- 用户订阅创建、轮换、撤销和到期控制
- 公共策略组与统一分流规则
- 流量采集、用量汇总、排名和 CSV 导出
- Xray 完整配置查看与受控发布
- Control / Agent 多节点管理与 mTLS 身份认证
- 节点状态、诊断、事件、Webhook 和审计日志
- SQLite 持久化、自动迁移和有界诊断数据保留
- React 管理控制台和用户门户

## 系统架构

```text
浏览器
  │ HTTPS
  ▼
反向代理 ── 静态前端
  │ /api、/health、/s
  ▼
NetDock Control ── SQLite
  │
  │ mTLS / 长轮询
  ▼
NetDock Agent ── Xray API / systemd / 节点配置
```

安全边界：

- 管理 API 只允许绑定 loopback，由反向代理提供公网 HTTPS。
- Xray 管理 API 固定为 `127.0.0.1:10085`。
- Agent 主动连接 Control，不暴露节点管理端口。
- Agent 私钥和入站 TLS 私钥保留在节点本机。
- 密码使用 Argon2id；敏感配置使用版本化 AES-256-GCM 主密钥保护。
- 修改请求使用 Secure Session、CSRF 和幂等键保护。

## 目录结构

```text
netdock/
├── cmd/netdock/          # netdock 命令入口、管理员与升级命令
├── internal/
│   ├── agent/            # 节点 Agent、注册、轮询、流量缓存
│   ├── api/              # HTTP API 和路由
│   ├── auth/             # 登录、会话、角色与账号
│   ├── bootstrap/        # 配置加载、依赖组合、生命周期
│   ├── config/           # 配置存储、渲染与版本
│   ├── control/          # Control 节点、命令、证书、远程流量
│   ├── subscription/     # 订阅格式与客户端配置
│   ├── traffic/          # 流量账本、汇总、完整性缺口
│   └── ...               # 健康检查、策略、诊断、部署等模块
├── migrations/           # Control SQLite 前向迁移
├── web/                  # React + TypeScript + Vite 控制台
├── openapi/              # OpenAPI 契约
├── deploy/
│   ├── systemd/          # systemd unit 与 Xray drop-in
│   ├── nftables/         # Xray 本地管理端口 ACL
│   ├── polkit/           # 最小权限 Xray restart 规则
│   └── scripts/          # 安装检查与安全检查
├── docs/operations/      # 部署、恢复、流量完整性运维文档
├── tests/                # 集成与端到端测试
├── tools/                # protobuf 生成与校验工具
└── Makefile
```

## 环境要求

- Ubuntu 24.04 LTS（推荐）
- Go `1.22.10` 或兼容版本
- Node.js 18+ 和 npm
- GCC / CGO（`go-sqlite3` 构建需要）
- Xray-core；当前部署需加载 NetDock 生成的运行配置
- systemd、nftables、polkit
- Nginx、Caddy 或其他支持 HTTPS 的反向代理
- 有效域名和 TLS 证书

## 本地开发

克隆仓库：

```bash
git clone https://github.com/tuyubao/netdock.git
cd netdock
```

运行后端检查：

```bash
go mod download
make test
make vet
make build
```

生成的后端位于 `bin/netdock`。

运行前端：

```bash
cd web
npm ci
npm test
npm run dev
```

生产构建：

```bash
cd web
npm ci
npm run build
```

静态文件输出到 `web/dist/`。

完整检查：

```bash
make check
bash deploy/scripts/security-test.sh --static
```

## 单节点部署

以下步骤展示 Ubuntu 上的基本部署流程。更严格的权限说明请阅读 [Ubuntu 24.04 运维文档](docs/operations/ubuntu-24.04.md)。

### 1. 创建系统用户和目录

```bash
sudo useradd --system --home /var/lib/netdock --shell /usr/sbin/nologin netdock
sudo install -d -m 0700 -o netdock -g netdock \
  /var/lib/netdock \
  /var/lib/netdock/keys \
  /var/lib/netdock/tls \
  /etc/netdock
```

### 2. 构建并安装

```bash
make build
cd web && npm ci && npm run build && cd ..

sudo install -m 0755 bin/netdock /usr/local/bin/netdock
sudo install -d -m 0755 /var/www/netdock
sudo rsync -a --delete web/dist/ /var/www/netdock/
```

### 3. 创建主密钥

主密钥必须是恰好 32 字节的普通文件，并由 `netdock` 用户以 `0600` 权限持有：

```bash
sudo openssl rand 32 -out /var/lib/netdock/keys/master.1.key
sudo chown netdock:netdock /var/lib/netdock/keys/master.1.key
sudo chmod 0600 /var/lib/netdock/keys/master.1.key
```

主密钥和数据库必须一起备份。丢失主密钥后，加密凭据无法恢复。

### 4. 创建配置

`/etc/netdock/config.json`：

```json
{
  "data_dir": "/var/lib/netdock",
  "session_secret": "替换为至少32字节的随机字符串",
  "http_listen": "127.0.0.1:8080",
  "xray_api_endpoint": "127.0.0.1:10085",
  "xray_binary_path": "/usr/local/bin/xray",
  "keys_dir": "/var/lib/netdock/keys",
  "tls_dir": "/var/lib/netdock/tls",
  "public_base_url": "https://panel.example.com",
  "mode": "standalone"
}
```

```bash
sudo chown netdock:netdock /etc/netdock/config.json
sudo chmod 0600 /etc/netdock/config.json
```

`session_secret` 不得提交到 Git；推荐使用密码管理器或安全随机源生成。

### 5. 创建首个管理员

交互式终端会隐藏密码输入：

```bash
sudo -u netdock /usr/local/bin/netdock admin create \
  --username admin \
  --config /etc/netdock/config.json
```

也可以从受保护的标准输入读取密码，但不要通过命令行参数或环境变量传递密码。

### 6. 安装系统安全组件

部署目录提供以下文件：

- `deploy/systemd/netdock.service`
- `deploy/systemd/xray.service.d/10-netdock.conf`
- `deploy/nftables/netdock-api.nft`
- `deploy/polkit/50-netdock-xray.rules`
- `deploy/scripts/xray-preflight.sh`

先按 [Ubuntu 24.04 运维文档](docs/operations/ubuntu-24.04.md) 将上述文件安装到对应的系统路径，确认上游 `xray.service` 使用
`/var/lib/netdock/config/runtime/current.json`，并将 nftables 片段持久化到主机防火墙配置。完成主机级验证后执行：

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now nftables
sudo systemctl enable --now netdock
sudo systemctl enable --now xray
sudo bash deploy/scripts/install-check.sh
```

首次启动前必须已有可供 Xray 加载的运行配置；如果尚未生成，请先启动 NetDock 并在控制台发布一版配置，再启动 Xray。不要在生产主机上未经验证地覆盖现有 nftables 规则。

不要直接把 `127.0.0.1:8080` 暴露到公网。

### 7. 配置反向代理

下面是简化的 Nginx 示例：

```nginx
server {
    listen 443 ssl http2;
    server_name panel.example.com;

    root /var/www/netdock;
    index index.html;

    location /api/ {
        proxy_pass http://127.0.0.1:8080;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-Proto https;
    }

    location ~ ^/(health|s)/ {
        proxy_pass http://127.0.0.1:8080;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-Proto https;
    }

    location / {
        try_files $uri $uri/ /index.html;
    }
}
```

请补充真实证书配置，并根据需要配置 HSTS、访问日志和请求大小限制。

### 8. 验证服务

```bash
curl http://127.0.0.1:8080/health/live
curl http://127.0.0.1:8080/health/ready
sudo systemctl status netdock xray
```

- `/health/live`：管理进程是否存活。
- `/health/ready`：Xray、工作线程和依赖是否已就绪。

## Control / Agent 多节点部署

Control 配置示例：

```json
{
  "data_dir": "/var/lib/netdock",
  "session_secret": "替换为至少32字节的随机字符串",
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

启动 Control：

```bash
netdock control --config /etc/netdock/control.json
```

在控制台创建节点并生成一次性 enrollment token，然后在节点上配置 Agent：

```json
{
  "data_dir": "/var/lib/netdock-agent",
  "node_id": "节点ID",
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

```bash
netdock agent enroll --config /etc/netdock-agent/config.json
netdock agent run --config /etc/netdock-agent/config.json
```

生产环境应为 Control 和 Agent 分别创建受限的 systemd unit。完整流程参见 [多节点运维手册](docs/operations/multinode.md)。

## Docker Compose 部署

Compose 部署运行 **Control 模式**：Web 控制台和 Control 在容器中运行，Xray 节点通过宿主机上的 Agent 接入。项目不会把 Docker Socket 挂进容器，也不需要 `privileged`。Standalone 模式依赖 systemd 对 Xray 进行受控重启，因此不伪装成普通容器部署。

### 1. 修改配置文件

编辑仓库根目录的 [`config.docker.json`](config.docker.json)，至少把 `public_base_url` 改为真实的 HTTPS 地址。首次启动会从该地址自动提取域名并生成 Agent 服务端证书；例如 `https://control.example.com` 会生成包含 `control.example.com` SAN 的证书。

`session_secret` 保持为 `__AUTO__` 时会自动生成并持久化，也可以直接填写至少 32 字节的随机值。`8080` 只绑定宿主机 `127.0.0.1`，应由宿主机 Nginx/Caddy 提供公网 HTTPS；`9443` 是 Agent mTLS 通道，需要在防火墙中仅允许节点来源访问。

### 2. 构建并启动

```bash
docker compose build
docker compose up -d
docker compose ps
curl http://127.0.0.1:8080/health/live
```

首次启动会在当前目录的 `data/` 中生成数据库、主密钥、Session Secret 和 Agent 服务端证书。证书根据 `config.docker.json` 的 `public_base_url` 自动生成。生产环境应使用受信任证书；地址变更后，删除 `data/control-tls/` 并重新启动即可按新域名生成。

### 3. 创建管理员

```bash
docker compose exec netdock netdock admin create \
  --username admin \
  --config /var/lib/netdock/config.json
```

浏览器访问 `http://127.0.0.1:8080`。接入节点时，把 Control 证书或签发 CA 安装到 Agent 主机，并按照 [Control / Agent 多节点部署](#control--agent-多节点部署) 完成 enrollment。

### 4. 日志、升级和备份

```bash
# 查看日志
docker compose logs -f --tail=200

# 重建并滚动启动
docker compose build --pull
docker compose up -d

# 停止（保留数据）
docker compose down
```

正式升级前应备份当前目录的 `data/`。`docker compose down` 不会删除该目录；只有手动删除 `data/` 才会移除数据库、主密钥、证书和业务数据。

## 数据与备份

Control 主要持久化内容：

```text
/var/lib/netdock/
├── netdock.db             # SQLite 权威数据库
├── keys/master.*.key      # 版本化主密钥
├── tls/                   # 受控 TLS 文件
├── config/                # 运行配置与有效配置
└── remote/                # 远程节点配置数据
```

Agent 主要持久化内容：

```text
/var/lib/netdock-agent/
├── agent.db               # 命令状态与流量补传缓存
├── agent.key              # Agent 本地数据密钥
├── identity/              # mTLS 客户端证书和私钥
└── config/                # 节点当前配置
```

备份前建议停止 Control，至少备份：

- `netdock.db`
- `keys/`
- Control 的 Agent CA 相关状态
- Control 和 Agent 配置
- Agent `identity/`
- Xray 入站 TLS 文件

示例：

```bash
sudo systemctl stop netdock
sudo tar -C / -czf /root/netdock-backup.tar.gz \
  var/lib/netdock \
  etc/netdock
sudo systemctl start netdock
```

恢复步骤和一致性要求参见 [恢复文档](docs/operations/recovery.md)。

## 升级

常规升级：

1. 备份数据库、主密钥和配置。
2. 构建新的后端与前端。
3. 停止 NetDock 服务。
4. 替换二进制和静态文件。
5. 启动服务；数据库迁移会自动执行。
6. 检查 `/health/live`、`/health/ready` 和服务日志。

从 Standalone 原地迁移到 Control / Agent：

```bash
netdock upgrade prepare \
  --config /etc/netdock/control.json \
  --token-out /root/netdock-enroll.token
```

该命令会保留节点 ID、用户、订阅、审计、配置和流量账本。详细步骤见 [多节点运维手册](docs/operations/multinode.md#5-原地升级)。

## 常用运维命令

```bash
# 查看服务
systemctl status netdock xray

# 查看日志
journalctl -u netdock -f

# 检查健康
curl http://127.0.0.1:8080/health/live
curl http://127.0.0.1:8080/health/ready

# 运行只读安装检查
sudo bash deploy/scripts/install-check.sh

# 运行仓库静态安全检查
bash deploy/scripts/security-test.sh --static
```

## API

- 健康检查：`/health/live`、`/health/ready`
- 管理 API：`/api/v1/*`
- 多节点 API：`/api/v2/*`
- 订阅入口：`/s/:token`

API 修改操作需要登录 Session、CSRF Token 和幂等键。API 契约位于 [`openapi/`](openapi/)。

## 安全注意事项

- 不要提交配置、数据库、主密钥、证书私钥、密码或 enrollment token。
- 不要把管理 API 或 Xray API 直接暴露到公网。
- `public_base_url` 必须是 HTTPS origin。
- Agent 不支持 `insecure_skip_verify`。
- nftables 和 polkit 配置应先在隔离环境验证。
- 定期验证备份能够恢复，而不只是确认备份文件存在。
- 当前部署脚本包含只读检查，主机级权限验收仍需要在授权的隔离环境执行。

## 相关文档

- [Ubuntu 24.04 部署与最小权限](docs/operations/ubuntu-24.04.md)
- [Control / Agent 多节点运维](docs/operations/multinode.md)
- [故障恢复](docs/operations/recovery.md)
- [流量完整性](docs/operations/traffic-integrity.md)
- [架构设计](docs/phase1/ARCHITECTURE_DESIGN.md)

## License

本项目使用 [MIT License](LICENSE)。
