import type { Admin, AuditEntry, Deployment, Draft, Inbound, ManagedAdmin, ManagedUser, Revision, SystemStatus, TrafficReport, Worker } from './types'

let csrf = sessionStorage.getItem('netdock.csrf') ?? ''
export class APIError extends Error { constructor(public status:number, public code:string, message:string){ super(message) } }

async function request<T>(path:string, init:RequestInit={}):Promise<T>{
  const method=(init.method??'GET').toUpperCase(), headers=new Headers(init.headers)
  if(init.body) headers.set('Content-Type','application/json')
  if(!['GET','HEAD','OPTIONS'].includes(method)){ if(csrf) headers.set('X-CSRF-Token',csrf); headers.set('Idempotency-Key',crypto.randomUUID()) }
  const response=await fetch(path,{...init,headers,credentials:'include'})
  if(!response.ok){ const p=await response.json().catch(()=>({})) as {error?:{code?:string;message?:string}}; throw new APIError(response.status,p.error?.code??'REQUEST_FAILED',p.error?.message??`HTTP ${response.status}`) }
  if(response.status===204) return undefined as T
  return response.json() as Promise<T>
}

export const api={
  async login(username:string,password:string){const r=await request<{admin:Admin;csrf_token:string}>('/api/v1/auth/login',{method:'POST',body:JSON.stringify({username,password})});csrf=r.csrf_token;sessionStorage.setItem('netdock.csrf',csrf);return r.admin},
  async me(){const r=await request<{admin:Admin}>('/api/v1/auth/me');return r.admin},
  async logout(){await request<void>('/api/v1/auth/logout',{method:'POST'});csrf='';sessionStorage.removeItem('netdock.csrf')},
  inbounds:()=>request<{inbounds:Inbound[]}>('/api/v1/inbounds'),
  createInbound:(v:unknown)=>request<Inbound>('/api/v1/inbounds',{method:'POST',body:JSON.stringify(v)}),
  updateInbound:(id:string,v:unknown)=>request<Inbound>(`/api/v1/inbounds/${encodeURIComponent(id)}`,{method:'PATCH',body:JSON.stringify(v)}),
  deleteInbound:(id:string,revision:number)=>request<void>(`/api/v1/inbounds/${encodeURIComponent(id)}?expected_revision=${revision}`,{method:'DELETE'}),
  status:()=>request<SystemStatus>('/api/v1/system/status'), workers:()=>request<{workers:Worker[]}>('/api/v1/workers'),
  restart:(node_id:string)=>request('/api/v1/runtime/restart',{method:'POST',body:JSON.stringify({node_id})}),
  reconcile:(node_id:string)=>request('/api/v1/runtime/reconcile',{method:'POST',body:JSON.stringify({node_id})}),
  draft:(node:string)=>request<Draft>(`/api/v1/config/draft?node_id=${encodeURIComponent(node)}`),
  saveDraft:(node_id:string,content:unknown)=>request<{content_sha256:string}>('/api/v1/config/draft',{method:'PUT',body:JSON.stringify({node_id,content})}),
  validateDraft:(node_id:string)=>request<{valid:boolean;errors:string[];validator:string}>('/api/v1/config/validate',{method:'POST',body:JSON.stringify({node_id})}),
  audits:()=>request<{logs:AuditEntry[];total:number}>('/api/v1/audit-logs?limit=100'),
  users:(node='')=>request<{runtime_available:boolean;readiness_reason:string;users:ManagedUser[]}>(`/api/v1/users${node?`?node_id=${encodeURIComponent(node)}`:''}`),
  createUser:(value:unknown)=>request('/api/v1/users',{method:'POST',body:JSON.stringify(value)}),
  userAction:(id:string,action:'suspend'|'resume'|'revoke'|'rotate',body?:unknown)=>request(`/api/v1/users/${encodeURIComponent(id)}/${action}`,{method:'POST',body:body===undefined?undefined:JSON.stringify(body)}),
  revisions:(node:string)=>request<{revisions:Revision[]}>(`/api/v1/config/revisions?node_id=${encodeURIComponent(node)}`),
  revision:(id:string)=>request<Revision>(`/api/v1/config/revisions/${encodeURIComponent(id)}`),
  deployments:(node:string)=>request<{deployments:Deployment[]}>(`/api/v1/deployments?node_id=${encodeURIComponent(node)}`),
  deploy:(node_id:string,expected_active_hash:string)=>request<Deployment>('/api/v1/config/deploy',{method:'POST',body:JSON.stringify({node_id,expected_active_hash})}),
  rollback:(node_id:string,revision_id:string,expected_active_hash:string)=>request<Deployment>('/api/v1/config/rollback',{method:'POST',body:JSON.stringify({node_id,revision_id,expected_active_hash})}),
  trafficSeries:(node:string,since:number,until:number)=>request<TrafficReport>(`/api/v1/traffic/series?node_id=${encodeURIComponent(node)}&since_ms=${since}&until_ms=${until}&bucket_ms=3600000`),
  trafficRanking:(node:string,since:number,until:number)=>request<TrafficReport>(`/api/v1/traffic/ranking?node_id=${encodeURIComponent(node)}&since_ms=${since}&until_ms=${until}&limit=50`),
  trafficExportURL:(node:string,since:number,until:number)=>`/api/v1/traffic/export.csv?node_id=${encodeURIComponent(node)}&since_ms=${since}&until_ms=${until}&limit=100`,
  admins:()=>request<{admins:ManagedAdmin[]}>('/api/v1/admins'),
  createAdmin:(value:unknown)=>request<ManagedAdmin>('/api/v1/admins',{method:'POST',body:JSON.stringify(value)}),
  updateAdminRole:(id:string,role:string)=>request<ManagedAdmin>(`/api/v1/admins/${encodeURIComponent(id)}`,{method:'PATCH',body:JSON.stringify({role})}),
  deleteAdmin:(id:string)=>request<void>(`/api/v1/admins/${encodeURIComponent(id)}`,{method:'DELETE'}),
}
