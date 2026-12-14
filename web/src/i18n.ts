import { APIError } from './api'
import type { Locale } from './types'

const copy = {
  'zh-CN': {
    overview: '概述', inbounds: '入站', users: '用户',
    config: '完整配置', subscriptionConfig: '订阅配置', health: '服务健康', audit: '审计日志', admins: '管理员',
    node: '本机节点', singleNode: '单节点', loading: '加载中…', empty: '暂无数据',
    retry: '重试', refresh: '刷新', cancel: '取消', save: '保存', submit: '保存',
    add: '添加', edit: '编辑', remove: '删除', search: '搜索', logout: '退出登录',
    login: '登录 NetDock', username: '用户名', password: '密码', signIn: '登录',
    readOnly: '你可以查看，但无法修改。', sessionExpired: '登录已过期，请重新登录。',
    offline: '无法连接服务器，请检查网络。', events: '事件', subscriptions: '订阅',
    policies: '策略', diagnostics: '网络诊断', nodes: '节点',
  },
  en: {
    overview: 'Overview', inbounds: 'Inbounds', users: 'Users',
    config: 'Full configuration', subscriptionConfig: 'Subscription config', health: 'Service health', audit: 'Audit logs',
    admins: 'Administrators', node: 'Local node', singleNode: 'Single node',
    loading: 'Loading…', empty: 'No data', retry: 'Retry', refresh: 'Refresh',
    cancel: 'Cancel', save: 'Save', submit: 'Save', add: 'Add', edit: 'Edit',
    remove: 'Delete', search: 'Search', logout: 'Sign out', login: 'Sign in to NetDock',
    username: 'Username', password: 'Password', signIn: 'Sign in',
    readOnly: 'Read-only role: mutations are disabled.', sessionExpired: 'Your session expired. Sign in again.',
    offline: 'The NetDock management API cannot be reached.', events: 'Events',
    subscriptions: 'Subscriptions', policies: 'Policies', diagnostics: 'Diagnostics', nodes: 'Nodes',
  },
} as const

export function t(locale: Locale) { return copy[locale] }

export function say(locale: Locale, zh: string, en: string) { return locale === 'zh-CN' ? zh : en }

// errorText maps the stable API error codes to bilingual operator messages.
// Unknown errors fall back to the server's reviewed message or a generic one.
export function errorText(locale: Locale, error: unknown): string {
  const code = error instanceof APIError ? error.code : ''
  const zh = locale === 'zh-CN'
  switch (code) {
    case 'READ_TIMEOUT':
      return zh ? '读取超时，请重试。' : 'Loading timed out. Please retry.'
    case 'WRITE_TIMEOUT':
      return zh ? '请求超时，结果尚未确认。请先刷新核对，再决定是否重试。' : 'Request timed out. Refresh to check the result before retrying.'
    case 'UNAUTHORIZED':
      return zh ? '登录已过期，请重新登录。' : 'Your session expired. Sign in again.'
    case 'CSRF_INVALID':
    case 'READ_ONLY':
    case 'FORBIDDEN':
      return zh ? '当前角色无权执行此操作。' : 'The current role is not permitted to perform this action.'
    case 'INVALID_CREDENTIALS':
      return zh ? '用户名或密码错误。' : 'The username or password is incorrect.'
    case 'RATE_LIMITED':
      return zh ? '尝试次数过多，请稍后再试。' : 'Too many attempts. Try again later.'
    case 'DEGRADED':
      return zh ? '节点异常，暂时无法保存修改。' : 'The node is DEGRADED; mutations are blocked.'
    case 'BUSY':
    case 'DEPLOYMENT_IN_PROGRESS':
      return zh ? '另一个变更正在进行中，请稍后重试。' : 'Another mutation is in progress. Try again shortly.'
    case 'REVISION_CONFLICT':
    case 'ACTIVE_HASH_MISMATCH':
    case 'STALE_STATE':
      return zh ? '数据已变化，请刷新后重试。' : 'The data changed. Refresh and try again.'
    case 'UNAVAILABLE':
    case 'INCOMPLETE_RUNTIME':
    case 'VERSION_MISMATCH':
      return zh ? '暂时无法确认操作结果，请刷新后查看。' : 'The authoritative runtime state is unavailable; this operation is not confirmed successful.'
    case 'LAST_OWNER':
      return zh ? '请保留至少一位所有者。' : 'The last owner cannot be removed or demoted.'
    case 'IDEMPOTENCY_CONFLICT':
      return zh ? '操作发生冲突，请刷新后重试。' : 'That idempotency key was already used for another request.'
    case 'REQUEST_IN_PROGRESS':
      return zh ? '原请求仍在处理中。' : 'The original request is still in progress.'
  }
  if (error instanceof Error && error.message) return error.message
  return zh ? '请求失败。' : 'The request failed.'
}

const labels: Record<string, string> = {
  SESSION_CLEANUP: '过期登录清理', TRAFFIC_BATCH_CLEANUP: '历史流量清理', CORE_MONITOR: '核心监控',
  POLICY_EVALUATION: '策略检查', MONITOR_COLLECTION: '监控采集', WEBHOOK_DELIVERY: '事件通知',
  REMOTE_RESULT_WORKER: '节点任务结果', REMOTE_USER_SYNC: '用户同步', AGENT_MONITOR: '节点监控', TRAFFIC_GAP: '流量统计',
  AGENT_LIVENESS: '节点连接检查', OPERATION_WORKER: '操作队列', RECONCILER: '数据同步',
  TRAFFIC_COLLECTOR: '流量采集', DEPLOYMENT_RECOVERY: '发布恢复',
  'ADMIN.LOGIN': '管理员登录', 'ADMIN.LOGOUT': '管理员退出', 'ADMIN.CREATE': '创建管理员',
  'ADMIN.UPDATE_ROLE': '更改角色', 'AGENT.ENROLLMENT.CREATE': '生成注册令牌',
  'AGENT.ENROLL': '注册节点', 'AGENT.CERTIFICATE.RENEW': '节点证书续期',
  'REMOTE.RESTART': '重启节点服务', 'REMOTE.RECONCILE': '同步节点用户', 'REMOTE.DEPLOY': '发布节点配置',
  'USER.SUSPEND': '暂停用户', 'USER.RESUME': '恢复用户', 'USER.REVOKE': '撤销用户访问',
  'USER.ARCHIVE': '归档用户', 'USER.POLICY.UPDATE': '修改用户策略', 'USER.CHANGE_PASSWORD': '修改密码',
  'USER.REPLACE_INBOUNDS': '调整入站分配', 'NODE.CREATE': '添加节点', 'NODE.UPDATE': '编辑节点',
  'NODE.DELETE': '删除节点', 'SUBSCRIPTION.CREATE': '创建订阅', 'SUBSCRIPTION.PREVIEW': '预览订阅',
  'SUBSCRIPTION.REVOKE': '撤销订阅', 'SUBSCRIPTION.CONFIG.UPDATE': '保存订阅配置',
  'SUBSCRIPTION.ROTATE': '重新生成订阅', 'ANNOUNCEMENT.CREATE': '发布公告', 'ANNOUNCEMENT.UPDATE': '修改公告',
  'ANNOUNCEMENT.DELETE': '删除公告', 'CLIENT.CREATE': '添加客户端', 'CLIENT.UPDATE': '编辑客户端',
  'CLIENT.DELETE': '删除客户端', CLIENT: '客户端', ANNOUNCEMENT: '公告', AGENT: '节点代理',
  SUBSCRIPTION_CONFIG: '订阅配置', SUBSCRIPTION_TOKEN: '订阅链接', AGENT_CERTIFICATE: '节点证书',
  AGENT_ENROLLMENT: '节点注册', ENROLLMENT: '节点注册', DEPLOYMENT: '配置发布',
  MONITOR: '监控采集', CORE: '代理服务', WORKER: '后台任务', MONITOR_EVENT: '监控事件', WEBHOOK: '事件通知',
  'USER.RESET_PASSWORD': '重置密码', 'MONITOR.EVENT.ACK': '确认事件',
  'MONITOR.WEBHOOK.UPDATE': '修改通知设置', 'MONITOR.WEBHOOK.DELETE': '删除通知设置',
  OWNER: '所有者', ADMIN: '管理员', USER: '普通用户', VIEWER: '只读成员', SYSTEM: '系统',
  ACTIVE: '正常', ONLINE: '在线', OFFLINE: '离线', UNKNOWN: '暂无数据', ENABLED: '已启用',
  DISABLED: '已停用', PENDING: '待处理', SUCCEEDED: '成功', SUCCESS: '成功', FAILED: '失败',
  FAILURE: '失败', DENIED: '已拒绝', ERROR: '出错', SUSPENDED: '已暂停', DEGRADED: '服务异常',
  VERIFIED: '已验证', UNVERIFIABLE: '无法验证', IN_SYNC: '已同步', DRIFTED: '未同步',
  OPEN: '待处理', ACKNOWLEDGED: '已确认', RESOLVED: '已解决', WARNING: '警告', CRITICAL: '严重',
  INFO: '提示', EXPIRED: '已过期', REVOKED: '已撤销', VALID: '有效', USED: '已使用',
  PARTIAL: '部分缺失', COMPLETE: '完整', INCOMPLETE: '不完整', COMPLETED: '已完成', REJECTED: '已拒绝',
  HEALTHY: '正常', RUNNING: '运行中', INDETERMINATE: '待确认', NOT_SET: '未设置',
  NODE: '节点', INBOUND: '入站', SUBSCRIPTION: '订阅', SESSION: '登录会话', CONFIG: '配置',
  DNS_RESOLVE: '域名解析', TCP_CONNECT: 'TCP 连接', TLS_HANDSHAKE: 'TLS 握手',
  'USER.CREATE': '创建用户', 'USER.UPDATE': '编辑用户', 'USER.DELETE': '删除用户',
  'AUTH.LOGIN': '登录', 'AUTH.LOGOUT': '退出登录', 'INBOUND.CREATE': '添加入站',
  'INBOUND.UPDATE': '编辑入站', 'INBOUND.DELETE': '删除入站',
}
export function displayLabel(locale: Locale, value: string) {
  if (!value) return '—'
  return locale === 'zh-CN' ? labels[value.toUpperCase()] ?? value : value
}
