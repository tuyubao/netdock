# NetDock 桌面管理功能对照

本次依据各项目的公开文档、界面说明和 NetDock 源码进行比较。下文区分了列表、编辑器和详情页。未在本机部署对照产品，也未进行跨产品性能跑分。

## 资源管理

| 页面 | 其他项目展示什么、怎么操作 | NetDock 这次能做什么 | 仍有差距 |
|---|---|---|---|
| 节点 | [Remnawave Nodes](https://docs.rw/learn-en/nodes/) 用节点卡显示连接状态、地址和用量。详情提供连接数和核心版本，可查看指定时间段的用户用量。配置中有月流量上限、重置日和预警比例。 | 列表展示身份、客户端地址、连接、版本同步、最后在线。快捷操作可打开该节点的健康、入站和用户流量排行。排行按近 1、7、30 天统计上传、下载与合计，最多 50 人。修改地址可预览各启用入站的新地址。 | 尚无节点月度账单、重置日、阈值告警。排行是已记账的用户流量，不能替代供应商账单。 |
| 入站 | [3X-UI 入站](https://github.com/MHSanaei/3x-ui/blob/main/docs/content/docs/en/config/inbounds.mdx) 编辑备注、协议、监听地址和端口、传输、安全、流量上限和有效期。[Remnawave Hosts](https://docs.rw/learn-en/hosts/) 单独定义客户端看到的地址、端口与可见性，绑定入站后可继承端口。 | 用两列区分服务监听与客户端订阅地址。按节点筛选，找出缺地址或端口的线路，跳转到已分配用户。修改前可看分配人数、订阅地址和 TLS 域名。 | 仍是现有协议集合。没有新增传输层、入站独立计量、到期策略或独立 Host 实体。 |
| 用户 | [Remnawave Users](https://docs.rw/learn-en/users/) 在创建时设额度、重置方式与期限，列表可选列。详情能看设备、订阅请求、二维码和使用明细。[3X-UI Clients](https://github.com/MHSanaei/3x-ui/blob/main/docs/content/docs/en/config/clients.mdx) 按客户端配置身份、IP 数、额度、到期和续期。 | 保留账号、登录与代理访问的区别。创建时可分配当前节点的多个入站，设置流量和本地到期时间，选择超限时自动暂停或仅记录。列表可按入站、未同步、近到期和高用量筛选。 | 没有新增设备上限、自动续期或订阅请求历史。账号、策略、其他入站分别提交。部分失败时保留临时密码并提示复核，不能把多次提交视为一次原子事务。 |

## 运行监控

| 页面 | 其他项目的做法 | NetDock 本次实现 | 数据边界 |
|---|---|---|---|
| 服务健康 | [Atlassian Statuspage](https://support.atlassian.com/statuspage/docs/what-is-a-component/) 将系统拆为单独组件，区分正常、降级和不同程度中断。 | 节点连接、Xray、流量记录和配置同步分别给出判定依据。后台任务与节点检查分开。查看节点事件时自动带上节点。 | 进程状态未知时显示待检测。未做外部拨测，不能由本机进程推导端到端可用率。 |
| 事件 | [Grafana Alerting](https://grafana.com/docs/grafana/latest/alerting/monitor-status/view-alert-state-history/) 用状态变化时间线追踪告警，用[筛选条件](https://grafana.com/docs/grafana/latest/alerting/monitor-status/view-alert-rules/)定位问题。 | 选择记录查看首次发现、最近检测、确认、恢复等已记录的时间。可按节点、级别和状态查询，确认后仍持续监测，可返回该节点健康页。 | 时间线由已有时间戳构成，没有伪造每次采样。检测次数不代表故障次数。全站严重数只计算尚未解决的事件。 |
| 审计日志 | [GitHub 审计日志](https://docs.github.com/en/organizations/keeping-your-organization-secure/managing-security-settings-for-your-organization/reviewing-the-audit-log-for-your-organization) 按操作者、动作、时间等条件追查变更。 | 主表突出操作、对象、时间、操作者、结果。右侧详情展示可用的请求编号、失败码、节点与资源编号，可追查同一主体、对象或操作。 | 只展示接口返回的指定字段。没有新增变更前后快照。事件和审计按 50 条翻页，关键词和排序作用于本页，结构化筛选由服务端执行。 |

## 建议的验收路径

1. 从节点打开流量排行，切换周期，再打开该节点入站。检查缺失地址筛选，打开编辑器确认修改后的客户端地址，取消即可。
2. 从入站进入已分配用户。确认入站筛选自动选中。打开添加用户，检查多选和额度选项，无需创建真实账号。
3. 从服务健康打开节点事件。确认筛选来源、首次发现和最近检测。已确认和已解决是不同的状态。
4. 在审计日志选择某条记录，比较成功与失败结果。点击操作者或筛选同类操作，检查翻页与清除条件。
