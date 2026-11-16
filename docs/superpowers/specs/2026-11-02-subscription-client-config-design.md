# NetDock 客户端订阅配置设计

日期：2026-11-02
状态：已确认

## 1. 意图

为管理员增加一个独立的“订阅配置”入口，用一套结构化配置维护客户端策略组与分流规则。NetDock 基于同一份配置，为每个有效用户动态生成 Clash 与 Surge 可消费的订阅内容。

用户收到的主订阅链接不再直接返回原始代理列表，而是打开一个禁止索引和缓存的订阅网页。网页展示受支持的客户端、简短说明和各自的“复制订阅地址”按钮；每个地址仍绑定该用户现有的可撤销订阅 token。

## 2. 目标与非目标

### 目标

- 管理员可在 Web Console 的“订阅配置”页面维护全局客户端配置。
- 用一份规范化策略组、规则和基础设置生成 Clash Meta YAML 与 Surge 配置。
- 支持规则新增、编辑、删除、启停、排序、校验和双格式预览。
- 用户主订阅 URL 打开品牌化网页，网页为 Clash、Surge 和通用分享链接生成并复制专属地址。
- 用户保存一次客户端订阅地址后，管理员更新规则无需轮换 token 或重新分发链接；客户端刷新订阅即获取最新已保存配置。
- 保留现有 token 的创建、轮换、吊销、过期、限流和统一 404 安全语义。
- 现有 `netdock`、`singbox` 和 `links` 输出保持兼容。

### 非目标

- 首版不允许管理员提交任意 Clash YAML、Surge 文本模板或 Go 模板。
- 不提供远程规则集下载、第三方订阅转换服务或脚本执行。
- 不承诺转换每个客户端的全部私有扩展；无法无损表达的字段必须在保存时拒绝，不能静默忽略。
- 不为每个用户维护独立规则；首版配置是实例级全局配置，用户差异只来自其有效节点与凭据。
- 不在首版实现客户端一键唤起或安装检测；按钮只复制订阅地址。

## 3. 方案选择

### 采用：统一规则模型 + 客户端渲染器

数据库保存客户端无关的结构化模型，Clash 与 Surge 编码器只消费已经校验的 `ClientProfile`，不直接查询数据库。这样规则只维护一次，并能对策略引用、重复名称、规则顺序和格式兼容性做确定性校验。

### 未采用：各客户端原始模板

自由度高，但需要重复维护规则，无法可靠转换，也会引入模板注入和敏感字段泄漏风险。

### 延后：统一模型 + 客户端高级片段

将来可以为受控键值增加客户端覆盖项，但首版不接受任意文本片段，避免合并语义、校验和安全边界失控。

## 4. 领域模型

实例只有一份 `SubscriptionConfig`：

- `revision`：单调递增整数，用于乐观并发控制。
- `title`：用户订阅页标题，默认 `NetDock Subscription`。
- `description`：可选的用户说明，纯文本，限制长度。
- `default_policy`：最终兜底策略，必须引用内置动作或已定义策略组。
- `clash_mixed_port`：必填并提供安全默认值；仅输出合法的本地端口。
- `surge_log_level`：`notify`、`info`、`verbose` 或 `warning`。
- `client_cards`：管理员可启停和排序的客户端入口；首版支持 `clash`、`surge`、`links`、`singbox`、`netdock`，至少保留一个启用项。
- `groups`：有序策略组。
- `rules`：有序规则。
- `updated_at_ms`、`updated_by_admin_id`。

策略组 `PolicyGroup`：

- `id`：稳定标识，规则引用 ID，重命名不破坏引用。
- `name`：客户端显示名，实例内唯一。
- `type`：首版支持 `select`、`url_test`、`fallback`。
- `members`：可引用 `ALL_PROXIES`、内置 `DIRECT`、其他组 ID；禁止环形引用。
- `test_url`、`interval_seconds`：仅探测型组使用；URL 只允许 `https`，interval 有上下界。

规则 `RoutingRule`：

- `id`：稳定标识。
- `enabled`：停用后保留但不输出。
- `type`：首版只接受 Clash 与 Surge 能可靠共同表达的 `domain`、`domain_suffix`、`domain_keyword`、`ip_cidr`、`ip_cidr6`、`geoip`。
- `value`：按类型规范化并校验；CIDR 必须可解析，域名转小写且拒绝 URL/端口。
- `policy`：内置 `DIRECT`/`REJECT` 或策略组 ID。
- `no_resolve`：仅 IP/GeoIP 类规则可用。
- `position`：由服务端维护的连续顺序。

最终规则由 `default_policy` 生成：Clash 为 `MATCH,<policy>`，Surge 为 `FINAL,<policy>`。代理名称与用户真实可用代理在请求时注入 `ALL_PROXIES`，配置中不保存用户凭据或静态代理列表。

## 5. 格式转换

### Clash Meta

输出导入后无需手工补充即可运行的完整 YAML，包含：

- 当前用户的 `proxies`。
- 转换后的 `proxy-groups`。
- 启用的有序 `rules` 与最终 `MATCH`。
- `mixed-port`、`mode: rule`、日志级别及配置中明确支持的最低必要基础键；不输出服务端未知或未校验字段。

映射示例：`domain_suffix` → `DOMAIN-SUFFIX`，`ip_cidr` → `IP-CIDR`，`geoip` → `GEOIP`。

### Surge

输出导入后无需手工补充即可运行的 UTF-8 文本配置，目标为 Surge 5 当前配置语法，至少包含 `[General]`、`[Proxy]`、`[Proxy Group]`、`[Rule]` 及所需最低基础参数。首版输出官方语法可准确表达的 Trojan；VLESS 在完成真实 Surge 导入验收前不伪造兼容语法，而是进入响应 warning 并从 Surge 格式省略。若用户没有任何 Surge 可用代理，渲染返回明确错误，不输出只有规则但无法工作的配置。

映射示例：`domain_suffix` → `DOMAIN-SUFFIX`，`ip_cidr` → `IP-CIDR`，`geoip` → `GEOIP`。首版不接受 `geosite` 等无法在两个目标格式间可靠转换的规则。

编码器必须稳定排序、正确引用和转义名称，并禁止换行/分隔符注入。

## 6. 保存、草稿与发布语义

订阅配置采用“已保存即生效”的单版本模型，但写入前必须同时通过领域校验、Clash 渲染校验和 Surge 渲染校验。更新请求携带 `expected_revision`；版本冲突返回 409，不覆盖其他管理员的修改。token 只关联用户身份，不绑定配置 revision；每次订阅请求都读取一个一致的最新配置快照并动态渲染。客户端刷新原地址即可生效，绝不要求管理员轮换 token。

管理页面在提交前可调用校验/预览端点。保存成功写审计事件 `subscription.config.update`，审计只记录 revision、组/规则数量和校验结果，不记录用户凭据、token 或完整生成内容。

## 7. API 与路由

新增受保护 API：

- `GET /api/v1/subscription-config`：OWNER/ADMIN/VIEWER 可读取结构化配置。
- `PUT /api/v1/subscription-config`：OWNER/ADMIN，可用 CSRF 与 `expected_revision` 更新。
- `POST /api/v1/subscription-config/validate`：OWNER/ADMIN，校验请求并返回字段错误。
- `POST /api/v1/subscription-config/preview?format=clash|surge`：OWNER/ADMIN，使用脱敏示例代理预览结构，不读取任何真实用户凭据。

公共路由：

- `GET /s/:token`：订阅落地网页；只有 token 有效且用户有效时返回页面，否则沿用统一 404。
- `GET /api/v1/subscriptions/public/:token?format=clash|surge|links|netdock|singbox`：现有动态格式端点增加 `surge`。

创建和轮换订阅返回的 `url` 改为 `/s/:token`。既有 API 格式地址继续有效，旧 token 无需迁移。落地页用同一个 token 构造格式 URL，但不得把 token 写入日志、分析服务、第三方资源或 Referer。

## 8. Web Console

新增一级导航“订阅配置”，页面分为：

1. 基础设置：标题、说明、兜底策略及有限的客户端基础选项。
2. 策略组：表格排序、组类型、成员与探测参数。
3. 分流规则：可搜索表格，支持新增、编辑、启停、删除、拖动或上下移动排序。
4. 客户端入口：启停并排序 Clash、Surge、通用链接、sing-box 与 NetDock 卡片。
5. 预览与校验：Clash/Surge 标签页，显示结构预览、字段错误和兼容性 warning。

VIEWER 只读；OWNER/ADMIN 可保存。页面遵循现有中英双语、桌面优先和响应式样式。

## 9. 用户订阅网页

落地页由 NetDock 后端返回最小 HTML，不依赖登录态，也不加载第三方脚本、字体或图片。页面按管理员保存的启用状态和顺序显示客户端卡片：

- Clash：复制 `...?format=clash`。
- Surge：复制 `...?format=surge`。
- 通用链接：复制 `...?format=links`。
- 可选兼容入口：sing-box 与 NetDock JSON。

复制操作使用浏览器 Clipboard API，并提供失败时的可选择文本。响应设置 `Cache-Control: no-store`、`Pragma: no-cache`、`X-Robots-Tag: noindex`、`Referrer-Policy: no-referrer` 和严格 CSP。网页不展示裸 token，只展示包含 token 的完整地址；不会发起各格式内容请求。各订阅格式响应同样 `no-store/no-cache`，确保客户端主动刷新时获得最新 revision；响应增加不含敏感信息的 `X-NetDock-Config-Revision`，便于确认刷新结果。

## 10. 数据库与兼容性

新增向前迁移：

- `subscription_configs`：单例配置、revision、基础字段、客户端卡片配置、更新时间与管理员。
- `subscription_policy_groups`：有序组和受控参数。
- `subscription_policy_group_members`：有序成员。
- `subscription_routing_rules`：有序规则。

迁移插入默认配置：`AUTO` 选择组引用 `ALL_PROXIES` 与 `DIRECT`，无自定义规则，最终策略为 `AUTO`；默认启用 Clash、Surge 和通用链接，并保留 sing-box/NetDock 开关。这使现有 Clash 输出升级为可直接使用的完整配置，同时不改变已有 token 表。

## 11. 安全与正确性

- 订阅 token 仍只保存 HMAC，明文只存在 URL 路径和请求生命周期。
- 管理端结构化配置不得包含 token、代理密码、UUID、TLS 私钥或任意脚本。
- 公共落地页与格式端点共用现有限流和统一不可用响应，避免 token 枚举。
- 所有名称和值限制长度与字符；渲染器执行格式级转义，防止 YAML/Surge 换行注入。
- 服务端校验所有引用、环、顺序、重复项、URL、端口和 CIDR；不能依赖前端校验。
- 编码器保持纯函数，不访问数据库，不记录生成内容。
- 公共响应禁止缓存、索引和第三方资源加载。

## 12. 测试与验收

- 迁移与仓储测试覆盖默认配置、revision 冲突、事务回滚和级联关系。
- 领域测试覆盖重复名称、悬空引用、组环、非法 CIDR/域名、错误 `no_resolve` 和格式不兼容。
- Clash/Surge golden tests 覆盖 Trojan/VLESS、转义、规则顺序、策略映射、warning 与最终规则。
- API 测试覆盖 RBAC、CSRF、审计脱敏、更新冲突、预览不含真实凭据。
- 公共端点测试覆盖落地页、所有复制 URL、无第三方资源、安全头、token 吊销/过期/用户停用与限流。
- 刷新测试覆盖同一 token 在 revision 更新前后生成不同规则内容、旧 URL 不变、响应 revision 更新且没有缓存命中旧内容。
- 前端测试覆盖规则增删改排、策略引用、客户端预览、VIEWER 只读及复制成功/失败状态。
- 部署后以真实 HTTPS 验证订阅页、Clash YAML 和 Surge 配置均可获取，且现有 `links/netdock/singbox` 仍兼容。

## 13. 约束与后续扩展

首版规则集合刻意取 Clash 与 Surge 的可靠交集。后续增加客户端时扩展格式能力矩阵；若引入客户端专有字段，采用受控 typed override，而不是任意模板文本。远程规则集、规则供应商更新和一键唤起另行设计。
