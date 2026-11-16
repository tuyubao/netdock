import { APIError } from './api'
import type { Locale } from './types'

const copy = {
  'zh-CN': {
    overview: '概述', inbounds: '入站', users: '用户',
    config: '配置与版本', subscriptionConfig: '订阅配置', health: '服务健康', audit: '审计日志', admins: '管理员',
    node: '本机节点', singleNode: '单节点', loading: '加载中…', empty: '暂无数据',
    retry: '重试', refresh: '刷新', cancel: '取消', save: '保存', submit: '保存',
    add: '添加', edit: '编辑', remove: '删除', search: '搜索', logout: '退出登录',
    login: '登录 NetDock', username: '用户名', password: '密码', signIn: '登录',
    readOnly: '只读角色：不可执行变更操作。', sessionExpired: '登录已过期，请重新登录。',
    offline: '无法连接 NetDock 管理 API。', events: '事件', subscriptions: '订阅',
    policies: '策略', diagnostics: '网络诊断', nodes: '节点',
  },
  en: {
    overview: 'Overview', inbounds: 'Inbounds', users: 'Users',
    config: 'Config & revisions', subscriptionConfig: 'Subscription config', health: 'Service health', audit: 'Audit logs',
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
      return zh ? '节点处于 DEGRADED 状态，写操作已被阻止。' : 'The node is DEGRADED; mutations are blocked.'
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
      return zh ? '权威运行状态暂不可用，本次操作未被确认成功。' : 'The authoritative runtime state is unavailable; this operation is not confirmed successful.'
    case 'LAST_OWNER':
      return zh ? '最后一个 OWNER 不能被删除或降级。' : 'The last owner cannot be removed or demoted.'
    case 'IDEMPOTENCY_CONFLICT':
      return zh ? '该幂等键已用于另一个请求。' : 'That idempotency key was already used for another request.'
    case 'REQUEST_IN_PROGRESS':
      return zh ? '原请求仍在处理中。' : 'The original request is still in progress.'
  }
  if (error instanceof Error && error.message) return error.message
  return zh ? '请求失败。' : 'The request failed.'
}
