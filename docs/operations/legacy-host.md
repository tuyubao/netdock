# 旧版宿主机部署与迁移参考

现有 Compose 部署请使用 [项目首页](../../README.md) 的运维步骤。

## 单节点部署

以下步骤展示 Ubuntu 上的基本部署流程。更严格的权限说明请阅读 [Ubuntu 24.04 运维文档](ubuntu-24.04.md)。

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

先按 [Ubuntu 24.04 运维文档](ubuntu-24.04.md) 将上述文件安装到对应的系统路径，确认上游 `xray.service` 使用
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

生产环境应为 Control 和 Agent 分别创建受限的 systemd unit。完整流程参见 [多节点运维手册](multinode.md)。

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

恢复步骤和一致性要求参见 [恢复文档](recovery.md)。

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

该命令会保留节点 ID、用户、订阅、审计、配置和流量账本。详细步骤见 [多节点运维手册](multinode.md#5-原地升级)。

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
