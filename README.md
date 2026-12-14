# NetDock

[中文使用手册](docs/user-guide.md) · [Docker Compose 部署](#docker-compose-部署)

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
NetDock Agent ── Xray 子进程 / 节点配置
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

公网部署请参阅 [Docker Compose 部署](#docker-compose-部署)。下面为本地源码开发环境。

- Ubuntu 24.04 LTS（推荐）
- Go `1.22.10` 或兼容版本
- Node.js 18+ 和 npm
- GCC / CGO（`go-sqlite3` 构建需要）
- Xray-core；当前部署需加载 NetDock 生成的运行配置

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

## Docker Compose 部署

### 首次安装

适用于公网 Linux VPS。将域名 A 记录指向本机。如果配置了 AAAA 记录，确保 IPv6 也能到达本机。开放 TCP 80、443；接入 Agent 时还需 TCP 9443。本机节点默认发布 TCP 8443。不要将内部管理端口 8080、10085 暴露到公网。

编辑 [config.docker.json](config.docker.json) 的 `public_base_url`，例如 `https://panel.example.com`。只填写一个实际域名，不带端口、路径或通配符。保留 `session_secret` 的 `__AUTO__`。下列命令均在仓库根目录运行。

**全新 Debian / Ubuntu 主机**可执行以下命令，脚本检查并按需安装 Docker Engine 和 Compose，随后构建并启动服务。它不会在宿主机安装 Web 服务器、证书续期服务、Go 或 Node.js。

```bash
sudo ./deploy/docker/install.sh
```

**已有 Docker 和 Compose v2 的主机**也可直接执行以下命令。所有服务使用同一个 [compose.yaml](compose.yaml)。

```bash
docker compose build prepare
docker compose up -d --no-build --wait --wait-timeout 240
docker compose ps
```

构建时前后端串行执行。小内存 VPS 可在同架构的构建机生成 `netdock:release`，使用 `docker save` 和 `docker load` 传到 VPS，直接执行上述第二条命令。已有旧版 Compose 数据的用户请先备份并迁移原有的数据库、密钥和会话文件；新目录不会自动导入旧版的 `./data`。

首次创建管理员时交互输入密码。控制台没有默认密码。

```bash
docker compose exec -u netdock netdock netdock admin create --username admin --config /var/lib/netdock/config.json
```

### 证书和主机资源

- `gateway` 使用 Caddy 提供 HTTPS、自动跳转、静态文件和反向代理，通过 Let's Encrypt 自动申请与续期。首次签发失败时检查 DNS、端口冲突和 `docker compose logs gateway prepare`。
- `prepare` 根据配置生成站点，并定时校验证书及私钥后同步到受限卷。NetDock 和可选本机节点只能读取站点证书与私钥。ACME 账户留在 Caddy 的数据卷中。
- `netdock` 等待证书就绪后启动，提供控制 API、SQLite 和 Agent mTLS。域名客户端在新 TLS 握手时读取已更新的证书。控制端和网关使用 Linux 主机网络，管理 API 只监听回环地址。
- 概述页的 CPU、内存、网络和磁盘信息来自控制端所在主机。容器根文件系统的容量对应 Docker 数据目录所在分区。跨主机部署前端时，这些指标仍然表示控制端主机。

### 可选的本机节点

1. 在「节点」页面创建节点，打开「注册 Agent」，复制节点 ID。将它填入配置的 `management_node_id`。这只标记本机身份，不会随着节点排序改变。多节点未设置时，进入节点相关页面需要手动选择。
2. 执行 `docker compose up -d --no-build --force-recreate prepare gateway netdock` 使配置生效。登录后为该节点生成一次性注册令牌。
3. 执行 `sudo ./deploy/docker/local-node.sh`，按提示输入令牌。脚本支持 amd64 和 arm64，按固定版本下载 Xray 并校验 SHA-256。已注册的节点不会被覆盖。脚本为新项目写入 `COMPOSE_PROFILES=local-node`，已有其他 profile 时请将 `local-node` 一并加入。
4. 在控制台为该节点添加入站并发布配置。首次发布前 Agent 可以等待配置。默认映射 TCP 8443，可在 `.env` 中设置 `NETDOCK_INBOUND_PORT` 并重建 agent。使用本站证书时填写 `panel.example.com.crt` 和 `panel.example.com.key`，将示例域名换成实际域名。其他端口须在 Compose 中显式映射。

Agent 与 Xray 同处独立容器网络，Agent 负责核心进程的启动、监控和重启。容器没有挂载 Docker 管理套接字。远端 Agent 可单独接入，控制台证书不会分发给远端节点。

### 运维与备份

```bash
docker compose ps
docker compose logs -f --tail=100
docker stats --no-stream
docker compose stop
docker compose start
```

默认宿主机状态目录为 `/var/lib/netdock-compose`，可通过 `.env` 的 `NETDOCK_STATE` 修改。自定义配置文件使用 `NETDOCK_CONFIG` 指定。备份时先停止服务，复制整个状态目录、实际配置及 `.env`，并备份 `caddy-data`、`caddy-config`、`leaf` 命名卷，按私钥级别保护备份。避免执行 `docker compose down -v`。更新代码后重新构建 prepare，再运行 `docker compose up -d --no-build --wait`。修改域名时需重建 prepare、gateway 和 netdock，并更新 Agent 的控制地址、证书引用。

参考 [旧版宿主机运维文档](docs/operations/legacy-host.md) 和 [控制台性能审查](docs/console-review.md)。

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
