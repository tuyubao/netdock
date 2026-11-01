import type { Admin, AgentCertificate, AgentCommand, AuditEntry, CreatedSubscription, Deployment, DiagnosticRun, DiagnosticTarget, Draft, EnrollmentToken, Inbound, ManagedAdmin, ManagedUser, MonitorEvent, MonitorSummary, Node, PolicyAction, PolicyStatus, RemoteAccepted, Revision, SubscriptionPreview, SubscriptionToken, SystemStatus, TrafficReport, WebhookView, Worker } from './types'

const CSRF_STORAGE = 'netdock.csrf'
const CSRF_COOKIE = 'netdock_session_csrf'

function readCookie(name: string): string {
  if (typeof document === 'undefined') return ''
  for (const part of document.cookie.split(';')) {
    const [key, ...rest] = part.trim().split('=')
    if (key === name) return decodeURIComponent(rest.join('='))
  }
  return ''
}

function clearCSRF() {
  csrf = ''
  try { sessionStorage.removeItem(CSRF_STORAGE) } catch { /* storage may be disabled */ }
}

function loadCSRF(): string {
  if (typeof sessionStorage !== 'undefined') {
    const stored = sessionStorage.getItem(CSRF_STORAGE) ?? ''
    if (stored) return stored
  }
  return readCookie(CSRF_COOKIE)
}

let csrf = loadCSRF()
let unauthorizedHandler: (() => void) | null = null

// setUnauthorizedHandler installs the console-wide 401 handler. Returning a
// cleanup keeps React StrictMode double-mounts from stacking callbacks.
export function setUnauthorizedHandler(handler: (() => void) | null): () => void {
  unauthorizedHandler = handler
  return () => { if (unauthorizedHandler === handler) unauthorizedHandler = null }
}

export class APIError extends Error {
  constructor(public status: number, public code: string, message: string) { super(message) }
}

async function request<T>(path: string, init: RequestInit = {}): Promise<T> {
  const method = (init.method ?? 'GET').toUpperCase()
  const headers = new Headers(init.headers)
  if (init.body) headers.set('Content-Type', 'application/json')
  if (!['GET', 'HEAD', 'OPTIONS'].includes(method)) {
    if (csrf) headers.set('X-CSRF-Token', csrf)
    headers.set('Idempotency-Key', crypto.randomUUID())
  }
  const response = await fetch(path, { ...init, headers, credentials: 'include' })
  if (!response.ok) {
    const payload = await response.json().catch(() => ({})) as { error?: { code?: string; message?: string } }
    if (response.status === 401) {
      clearCSRF()
      unauthorizedHandler?.()
    }
    throw new APIError(response.status, payload.error?.code ?? 'REQUEST_FAILED', payload.error?.message ?? `HTTP ${response.status}`)
  }
  if (response.status === 204) return undefined as T
  return response.json() as Promise<T>
}

export const api = {
  async login(username: string, password: string) {
    const result = await request<{ admin: Admin; csrf_token: string }>('/api/v1/auth/login', {
      method: 'POST', body: JSON.stringify({ username, password }),
    })
    csrf = result.csrf_token
    try { sessionStorage.setItem(CSRF_STORAGE, csrf) } catch { /* storage may be disabled */ }
    return result.admin
  },
  async me() { const result = await request<{ admin: Admin }>('/api/v1/auth/me'); return result.admin },
  async logout() {
    try { await request<void>('/api/v1/auth/logout', { method: 'POST' }) } finally { clearCSRF() }
  },
  inbounds: (node = '') => request<{ inbounds: Inbound[] }>(`/api/v1/inbounds${node ? `?node_id=${encodeURIComponent(node)}` : ''}`),
  createInbound: (value: unknown) => request<Inbound>('/api/v1/inbounds', { method: 'POST', body: JSON.stringify(value) }),
  updateInbound: (id: string, value: unknown) => request<Inbound>(`/api/v1/inbounds/${encodeURIComponent(id)}`, { method: 'PATCH', body: JSON.stringify(value) }),
  deleteInbound: (id: string, revision: number) => request<void>(`/api/v1/inbounds/${encodeURIComponent(id)}?expected_revision=${revision}`, { method: 'DELETE' }),
  status: () => request<SystemStatus>('/api/v1/system/status'),
  nodes: () => request<{ nodes: Node[] }>('/api/v1/nodes'),
  controlNodes: () => request<{ nodes: Node[] }>('/api/v2/nodes'),
  createControlNode: (name: string, advertisedHost: string) => request<Node>('/api/v2/nodes', { method: 'POST', body: JSON.stringify({ name, advertised_host: advertisedHost }) }),
  updateControlNode: (id: string, value: unknown) => request<Node>(`/api/v2/nodes/${encodeURIComponent(id)}`, { method: 'PATCH', body: JSON.stringify(value) }),
  deleteControlNode: (id: string) => request<void>(`/api/v2/nodes/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  nodeStatus: (id: string) => request<{ node: Node; traffic: { open_gaps: number }; deployment?: Deployment }>(`/api/v2/nodes/${encodeURIComponent(id)}/status`),
  enrollmentTokens: (nodeID: string) => request<{ enrollments: EnrollmentToken[] }>(`/api/v2/nodes/${encodeURIComponent(nodeID)}/enrollment-tokens`),
  createEnrollmentToken: (nodeID: string, label: string, ttlSeconds: number) => request<{ enrollment: EnrollmentToken; token: string; expires_at_ms: number }>(`/api/v2/nodes/${encodeURIComponent(nodeID)}/enrollment-tokens`, { method: 'POST', body: JSON.stringify({ label, ttl_seconds: ttlSeconds }) }),
  revokeEnrollmentToken: (nodeID: string, tokenID: string) => request<void>(`/api/v2/nodes/${encodeURIComponent(nodeID)}/enrollment-tokens/${encodeURIComponent(tokenID)}`, { method: 'DELETE' }),
  certificates: (nodeID: string) => request<{ certificates: AgentCertificate[] }>(`/api/v2/nodes/${encodeURIComponent(nodeID)}/certificates`),
  revokeCertificate: (nodeID: string, serial: string) => request<void>(`/api/v2/nodes/${encodeURIComponent(nodeID)}/certificates/${encodeURIComponent(serial)}/revoke`, { method: 'POST' }),
  commands: (nodeID: string, state = '') => request<{ commands: AgentCommand[] }>(`/api/v2/nodes/${encodeURIComponent(nodeID)}/commands?limit=50${state ? `&state=${encodeURIComponent(state)}` : ''}`),
  remoteDeploy: (nodeID: string, expectedActiveHash: string) => request<RemoteAccepted>(`/api/v2/nodes/${encodeURIComponent(nodeID)}/config/deploy`, { method: 'POST', body: JSON.stringify({ expected_active_hash: expectedActiveHash }) }),
  remoteRollback: (nodeID: string, revisionID: string, expectedActiveHash: string) => request<RemoteAccepted>(`/api/v2/nodes/${encodeURIComponent(nodeID)}/config/rollback`, { method: 'POST', body: JSON.stringify({ revision_id: revisionID, expected_active_hash: expectedActiveHash }) }),
  remoteRestart: (nodeID: string) => request<RemoteAccepted>(`/api/v2/nodes/${encodeURIComponent(nodeID)}/runtime/restart`, { method: 'POST', body: '{}' }),
  remoteReconcile: (nodeID: string) => request<RemoteAccepted>(`/api/v2/nodes/${encodeURIComponent(nodeID)}/runtime/reconcile`, { method: 'POST', body: '{}' }),
  remoteObserve: (nodeID: string) => request<RemoteAccepted>(`/api/v2/nodes/${encodeURIComponent(nodeID)}/runtime/observe`, { method: 'POST', body: '{}' }),
  remoteDiagnostic: (nodeID: string, kind: string, inboundID: string) => request<RemoteAccepted>(`/api/v2/nodes/${encodeURIComponent(nodeID)}/diagnostics`, { method: 'POST', body: JSON.stringify({ kind, ...(inboundID ? { inbound_id: inboundID } : {}) }) }),
  remoteDeployments: (nodeID: string) => request<{ deployments: Deployment[] }>(`/api/v2/nodes/${encodeURIComponent(nodeID)}/deployments`),
  updateNode: (id: string, advertisedHost: string) => request<Node>(`/api/v1/nodes/${encodeURIComponent(id)}`, { method: 'PATCH', body: JSON.stringify({ advertised_host: advertisedHost }) }),
  subscriptions: (userID: string) => request<{ subscriptions: SubscriptionToken[] }>(`/api/v1/subscriptions?user_id=${encodeURIComponent(userID)}`),
  policies: (userID = '') => request<{ policies: PolicyStatus[] }>(`/api/v1/policies${userID ? `?user_id=${encodeURIComponent(userID)}` : ''}`),
  policyActions: (userID: string) => request<{ actions: PolicyAction[] }>(`/api/v1/policies/${encodeURIComponent(userID)}/actions?limit=50`),
  updatePolicy: (userID: string, value: unknown) => request<PolicyStatus>(`/api/v1/users/${encodeURIComponent(userID)}/policy`, { method: 'PATCH', body: JSON.stringify(value) }),
  monitorEvents: (params: { state?: string; severity?: string; kind?: string; node?: string; limit?: number } = {}) => {
    const query = new URLSearchParams({ limit: String(params.limit ?? 100) })
    if (params.state) query.set('state', params.state)
    if (params.severity) query.set('severity', params.severity)
    if (params.kind) query.set('kind', params.kind)
    if (params.node) query.set('node_id', params.node)
    return request<{ events: MonitorEvent[]; total: number }>(`/api/v1/monitor/events?${query.toString()}`)
  },
  monitorSummary: () => request<MonitorSummary>('/api/v1/monitor/summary'),
  acknowledgeEvent: (id: string) => request<MonitorEvent>(`/api/v1/monitor/events/${encodeURIComponent(id)}/ack`, { method: 'POST' }),
  webhook: () => request<WebhookView>('/api/v1/monitor/webhook'),
  putWebhook: (url: string, secret: string) => request<WebhookView>('/api/v1/monitor/webhook', { method: 'PUT', body: JSON.stringify({ url, secret }) }),
  deleteWebhook: () => request<void>('/api/v1/monitor/webhook', { method: 'DELETE' }),
  diagnosticTargets: () => request<{ targets: DiagnosticTarget[] }>('/api/v1/diagnostics/targets'),
  runDiagnostic: (kind: string, nodeID: string, inboundID?: string) => request<DiagnosticRun>('/api/v1/diagnostics', { method: 'POST', body: JSON.stringify({ kind, node_id: nodeID, ...(inboundID ? { inbound_id: inboundID } : {}) }) }),
  diagnostics: (node = '') => request<{ diagnostics: DiagnosticRun[] }>(`/api/v1/diagnostics?limit=50${node ? `&node_id=${encodeURIComponent(node)}` : ''}`),
  createSubscription: (userID: string, label: string, expiresAtMs?: number) => request<CreatedSubscription>('/api/v1/subscriptions', { method: 'POST', body: JSON.stringify({ user_id: userID, label, ...(expiresAtMs ? { expires_at_ms: expiresAtMs } : {}) }) }),
  rotateSubscription: (id: string) => request<CreatedSubscription>(`/api/v1/subscriptions/${encodeURIComponent(id)}/rotate`, { method: 'POST' }),
  revokeSubscription: (id: string) => request<void>(`/api/v1/subscriptions/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  async previewSubscription(id: string, format: string): Promise<SubscriptionPreview> {
    const response = await fetch(`/api/v1/subscriptions/${encodeURIComponent(id)}/preview?format=${encodeURIComponent(format)}`, { credentials: 'include' })
    if (!response.ok) {
      const payload = await response.json().catch(() => ({})) as { error?: { code?: string; message?: string } }
      if (response.status === 401) { clearCSRF(); unauthorizedHandler?.() }
      throw new APIError(response.status, payload.error?.code ?? 'REQUEST_FAILED', payload.error?.message ?? `HTTP ${response.status}`)
    }
    return { contentType: response.headers.get('Content-Type') ?? '', warnings: Number(response.headers.get('X-NetDock-Warnings') ?? 0), text: await response.text() }
  },
  workers: () => request<{ workers: Worker[] }>('/api/v1/workers'),
  restart: (nodeID: string) => request('/api/v1/runtime/restart', { method: 'POST', body: JSON.stringify({ node_id: nodeID }) }),
  reconcile: (nodeID: string) => request('/api/v1/runtime/reconcile', { method: 'POST', body: JSON.stringify({ node_id: nodeID }) }),
  draft: (node: string) => request<Draft>(`/api/v1/config/draft?node_id=${encodeURIComponent(node)}`),
  saveDraft: (nodeID: string, content: unknown) => request<{ node_id: string; content_sha256: string; updated_at_ms: number }>('/api/v1/config/draft', { method: 'PUT', body: JSON.stringify({ node_id: nodeID, content }) }),
  validateDraft: (nodeID: string) => request<{ valid: boolean; semantic_valid: boolean; pinned_checked: boolean; errors: string[]; validator: string; binary_sha256?: string; content_sha256: string }>('/api/v1/config/validate', { method: 'POST', body: JSON.stringify({ node_id: nodeID }) }),
  audits: (params: { limit?: number; action?: string; outcome?: string } = {}) => {
    const query = new URLSearchParams({ limit: String(params.limit ?? 100) })
    if (params.action) query.set('action', params.action)
    if (params.outcome) query.set('outcome', params.outcome)
    return request<{ logs: AuditEntry[]; total: number; limit: number; offset: number }>(`/api/v1/audit-logs?${query.toString()}`)
  },
  users: (node = '') => request<{ runtime_available: boolean; readiness_reason: string; users: ManagedUser[] }>(`/api/v1/users${node ? `?node_id=${encodeURIComponent(node)}` : ''}`),
  createUser: (value: unknown) => request('/api/v1/users', { method: 'POST', body: JSON.stringify(value) }),
  userAction: (id: string, action: 'suspend' | 'resume' | 'revoke' | 'rotate', body?: unknown) => request(`/api/v1/users/${encodeURIComponent(id)}/${action}`, { method: 'POST', body: body === undefined ? undefined : JSON.stringify(body) }),
  revisions: (node: string) => request<{ revisions: Revision[] }>(`/api/v1/config/revisions?node_id=${encodeURIComponent(node)}`),
  revision: (id: string) => request<Revision>(`/api/v1/config/revisions/${encodeURIComponent(id)}`),
  deployments: (node: string) => request<{ deployments: Deployment[] }>(`/api/v1/deployments?node_id=${encodeURIComponent(node)}`),
  deploy: (nodeID: string, expectedActiveHash: string) => request<Deployment>('/api/v1/config/deploy', { method: 'POST', body: JSON.stringify({ node_id: nodeID, expected_active_hash: expectedActiveHash }) }),
  rollback: (nodeID: string, revisionID: string, expectedActiveHash: string) => request<Deployment>('/api/v1/config/rollback', { method: 'POST', body: JSON.stringify({ node_id: nodeID, revision_id: revisionID, expected_active_hash: expectedActiveHash }) }),
  trafficSeries: (node: string, since: number, until: number) => request<TrafficReport>(`/api/v1/traffic/series?node_id=${encodeURIComponent(node)}&since_ms=${since}&until_ms=${until}&bucket_ms=3600000`),
  trafficRanking: (node: string, since: number, until: number) => request<TrafficReport>(`/api/v1/traffic/ranking?node_id=${encodeURIComponent(node)}&since_ms=${since}&until_ms=${until}&limit=50`),
  trafficExportURL: (node: string, since: number, until: number) => `/api/v1/traffic/export.csv?node_id=${encodeURIComponent(node)}&since_ms=${since}&until_ms=${until}&limit=100`,
  admins: () => request<{ admins: ManagedAdmin[] }>('/api/v1/admins'),
  createAdmin: (value: unknown) => request<ManagedAdmin>('/api/v1/admins', { method: 'POST', body: JSON.stringify(value) }),
  updateAdminRole: (id: string, role: string) => request<ManagedAdmin>(`/api/v1/admins/${encodeURIComponent(id)}`, { method: 'PATCH', body: JSON.stringify({ role }) }),
  deleteAdmin: (id: string) => request<void>(`/api/v1/admins/${encodeURIComponent(id)}`, { method: 'DELETE' }),
}
