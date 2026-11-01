import type { Locale } from './types'

const copy = {
  'zh-CN': { overview: '概述', inbounds: '入站', users: '用户', traffic: '流量分析', config: '配置与版本', health: '服务健康', audit: '审计日志', admins: '管理员', settings: '设置', title: '入站管理', subtitle: '管理 Xray 入站、监听端口与运行状态。', add: '添加入站', search: '搜索入站', protocol: '协议', address: '监听地址', status: '状态', userCount: '用户', actions: '操作', healthy: '健康', offline: '已停用', enabled: '已启用', disabled: '已停用', node: '本机节点', plan: '单节点', docs: 'API 文档' },
  en: { overview: 'Overview', inbounds: 'Inbounds', users: 'Users', traffic: 'Traffic', config: 'Config & revisions', health: 'Service health', audit: 'Audit logs', admins: 'Administrators', settings: 'Settings', title: 'Inbound management', subtitle: 'Manage Xray inbounds, listeners, and runtime status.', add: 'Add inbound', search: 'Search inbounds', protocol: 'Protocol', address: 'Listen address', status: 'Status', userCount: 'Users', actions: 'Actions', healthy: 'Healthy', offline: 'Disabled', enabled: 'Enabled', disabled: 'Disabled', node: 'Local node', plan: 'Single node', docs: 'API docs' },
} as const

export const t = (locale: Locale) => copy[locale]
