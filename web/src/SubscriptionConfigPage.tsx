import { useEffect, useMemo, useState } from 'react'
import { ArrowDown, ArrowUp, Check, Eye, Plus, RefreshCw, Save, Trash2, X } from 'lucide-react'
import { api, APIError } from './api'
import { errorText, say } from './i18n'
import type { Admin, Locale, SubscriptionConfig, SubscriptionFieldError, SubscriptionRoutingRule } from './types'

type Props = { locale: Locale; role: Admin['role']; fail: (message: string) => void }
type RuleDraft = Omit<SubscriptionRoutingRule, 'id'|'position'>

const clientNames: Record<string,string> = { clash: 'Clash / Mihomo', surge: 'Surge', links: 'Links', singbox: 'sing-box', netdock: 'NetDock JSON' }

export function SubscriptionConfigPage({ locale, role, fail }: Props) {
  const [config, setConfig] = useState<SubscriptionConfig | null>(null)
  const [loading, setLoading] = useState(true)
  const [saving, setSaving] = useState(false)
  const [problems, setProblems] = useState<SubscriptionFieldError[]>([])
  const [preview, setPreview] = useState('')
  const [previewFormat, setPreviewFormat] = useState<'clash'|'surge'>('clash')
  const [conflict, setConflict] = useState(false)
  const [ruleDraft, setRuleDraft] = useState<RuleDraft | null>(null)
  const [ruleSearch, setRuleSearch] = useState('')
  const editable = role !== 'USER'

  async function load() {
    setLoading(true); setConflict(false)
    try {
      const next = await api.subscriptionConfig()
      setConfig({
        ...next,
        client_cards: next.client_cards ?? [],
        groups: (next.groups ?? []).map((group) => ({ ...group, members: group.members ?? [] })),
        rules: next.rules ?? [],
      })
      setProblems([])
    }
    catch (error) { fail(errorText(locale, error)) }
    finally { setLoading(false) }
  }
  useEffect(() => { void load() }, [])

  const payload = useMemo(() => config ? {
    expected_revision: config.revision, title: config.title, description: config.description,
    default_policy: config.default_policy, clash_mixed_port: Number(config.clash_mixed_port), surge_log_level: config.surge_log_level,
    client_cards: config.client_cards.map((item, position) => ({ ...item, position })),
    groups: config.groups.map((group, position) => ({ ...group, position, members: group.members.map((member, memberPosition) => ({ ...member, position: memberPosition })) })),
    rules: config.rules.map((rule, position) => ({ ...rule, position })),
  } : null, [config])
  const visibleRuleCount = useMemo(() => config?.rules.filter((rule) =>
    `${rule.type} ${rule.value} ${rule.policy}`.toLowerCase().includes(ruleSearch.trim().toLowerCase())).length ?? 0, [config, ruleSearch])

  function patch(value: Partial<SubscriptionConfig>) { setConfig((current) => current ? { ...current, ...value } : current) }
  function move<T>(items: T[], from: number, to: number): T[] {
    if (to < 0 || to >= items.length) return items
    const next = [...items]; const [item] = next.splice(from, 1); next.splice(to, 0, item); return next
  }
  async function validate() {
    if (!payload) return
    try { const result = await api.validateSubscriptionConfig(payload); setProblems(result.errors) }
    catch (error) { fail(errorText(locale, error)) }
  }
  async function showPreview(format: 'clash'|'surge') {
    if (!payload) return
    try { const result = await api.previewSubscriptionConfig(payload, format); setPreviewFormat(format); setPreview(result.text) }
    catch (error) { fail(errorText(locale, error)) }
  }
  async function save() {
    if (!payload || saving) return
    setSaving(true); setConflict(false)
    try { setConfig(await api.updateSubscriptionConfig(payload)); setProblems([]) }
    catch (error) {
      if ((error as APIError).status === 409) setConflict(true)
      else fail(errorText(locale, error))
    } finally { setSaving(false) }
  }
  function addRule() {
    if (!ruleDraft || !config) return
    patch({ rules: [...config.rules, { ...ruleDraft, value: ruleDraft.value.trim(), id: `rule-${Date.now()}`, position: config.rules.length }] })
    setRuleDraft(null)
  }
  function addGroup() {
    if (!config) return
    patch({ groups: [...config.groups, {
      id: `group-${Date.now()}`, name: 'New Group', type: 'select', position: config.groups.length,
      test_url: '', interval_seconds: 0,
      members: [{ target: 'ALL_PROXIES', position: 0 }, { target: 'DIRECT', position: 1 }],
    }] })
  }
  function groupIsReferenced(groupID: string) {
    return config?.default_policy === groupID || config?.rules.some((rule) => rule.policy === groupID) ||
      config?.groups.some((group) => group.id !== groupID && group.members.some((member) => member.target === groupID))
  }

  if (loading) return <div className="center-screen"><RefreshCw className="spin" />{say(locale, '加载中…', 'Loading…')}</div>
  if (!config) return <div className="empty-state">{say(locale, '无法读取订阅配置。', 'Subscription configuration is unavailable.')}</div>

  return <>
    <div className="page-head"><div><h1>{say(locale, '订阅配置', 'Subscription configuration')}</h1></div>
      {editable && <div className="header-actions"><button className="table-button" onClick={validate}><Check size={15}/>{say(locale, '校验', 'Validate')}</button><button className="primary" onClick={save} disabled={saving}><Save size={15}/>{say(locale, '保存配置', 'Save configuration')}</button></div>}
    </div>
    {!editable && <div className="read-only-note">{say(locale, '只读角色可以查看配置和顺序，但不能修改或预览凭据结构。', 'Viewers can inspect configuration and ordering, but cannot modify it or preview credential structure.')}</div>}
    {conflict && <div className="inline-warning subscription-conflict"><span>{say(locale, '配置已被其他管理员更新，请重新加载。', 'Another administrator updated this configuration. Reload it.')}</span><button className="table-button" onClick={() => void load()}>{say(locale, '重新加载', 'Reload')}</button></div>}
    {problems.length > 0 && <div className="inline-warning"><strong>{say(locale, '配置未通过校验', 'Configuration validation failed')}</strong><ul>{problems.map((item) => <li key={`${item.path}-${item.code}`}><code>{item.path}</code> {item.message}</li>)}</ul></div>}

    <section className="panel subscription-config-section"><div className="section-heading"><h2>{say(locale, '基础设置', 'General')}</h2></div><div className="subscription-settings-grid">
      <label>{say(locale, '页面标题', 'Page title')}<input disabled={!editable} value={config.title} onChange={(e) => patch({ title: e.target.value })}/></label>
      <label>{say(locale, 'Clash Mixed Port', 'Clash mixed port')}<input disabled={!editable} type="number" value={config.clash_mixed_port} onChange={(e) => patch({ clash_mixed_port: Number(e.target.value) })}/></label>
      <label>{say(locale, 'Surge 日志级别', 'Surge log level')}<select disabled={!editable} value={config.surge_log_level} onChange={(e) => patch({ surge_log_level: e.target.value as SubscriptionConfig['surge_log_level'] })}>{['notify','info','verbose','warning'].map((v) => <option key={v}>{v}</option>)}</select></label>
      <label>{say(locale, '最终策略', 'Final policy')}<select disabled={!editable} value={config.default_policy} onChange={(e) => patch({ default_policy: e.target.value })}><option value="DIRECT">DIRECT</option><option value="REJECT">REJECT</option>{config.groups.map((g) => <option key={g.id} value={g.id}>{g.name}</option>)}</select></label>
      <label className="wide">{say(locale, '页面说明', 'Page description')}<textarea disabled={!editable} value={config.description} onChange={(e) => patch({ description: e.target.value })}/></label>
    </div></section>

    <section className="panel subscription-config-section"><div className="section-heading"><div><h2>{say(locale, '客户端入口', 'Client entries')}</h2></div></div><div className="subscription-client-list">
      {config.client_cards.map((card, index) => <div className="subscription-client-row" key={card.client}><label><input type="checkbox" disabled={!editable || (card.enabled && config.client_cards.filter((item) => item.enabled).length === 1)} checked={card.enabled} onChange={(e) => patch({ client_cards: config.client_cards.map((item, i) => i === index ? { ...item, enabled: e.target.checked } : item) })}/><strong>{clientNames[card.client]}</strong></label><div><button disabled={!editable || index === 0} aria-label={`${say(locale, '上移', 'Move up')} ${clientNames[card.client]}`} onClick={() => patch({ client_cards: move(config.client_cards, index, index - 1) })}><ArrowUp size={15}/></button><button disabled={!editable || index === config.client_cards.length - 1} aria-label={`${say(locale, '下移', 'Move down')} ${clientNames[card.client]}`} onClick={() => patch({ client_cards: move(config.client_cards, index, index + 1) })}><ArrowDown size={15}/></button></div></div>)}
    </div></section>

    <section className="panel subscription-config-section"><div className="section-heading"><div><h2>{say(locale, '策略组', 'Policy groups')}</h2></div>{editable && <button className="table-button" onClick={addGroup}><Plus size={15}/>{say(locale, '新增策略组', 'Add group')}</button>}</div><div className="subscription-group-list">{config.groups.map((group, index) => <div className="subscription-group-row" key={group.id}>
      <label>{say(locale, '名称', 'Name')}<input aria-label={say(locale, '策略组名称', 'Policy group name')} disabled={!editable} value={group.name} onChange={(e) => patch({ groups: config.groups.map((item, i) => i === index ? { ...item, name: e.target.value } : item) })}/></label>
      <label>{say(locale, '类型', 'Type')}<select disabled={!editable} value={group.type} onChange={(e) => { const type = e.target.value as typeof group.type; patch({ groups: config.groups.map((item, i) => i === index ? { ...item, type, test_url: type === 'select' ? '' : (item.test_url || 'https://www.gstatic.com/generate_204'), interval_seconds: type === 'select' ? 0 : (item.interval_seconds || 300) } : item) }) }}><option value="select">select</option><option value="url_test">url-test</option><option value="fallback">fallback</option></select></label>
      <label className="group-members">{say(locale, '成员（逗号分隔）', 'Members (comma-separated)')}<input aria-label={say(locale, '策略组成员', 'Policy group members')} disabled={!editable} value={group.members.map((m) => m.target).join(', ')} onChange={(e) => patch({ groups: config.groups.map((item, i) => i === index ? { ...item, members: e.target.value.split(',').map((target, position) => ({ target: target.trim(), position })).filter((m) => m.target) } : item) })}/></label>
      {group.type !== 'select' && <><label>{say(locale, '探测 HTTPS 地址', 'Probe HTTPS URL')}<input type="url" disabled={!editable} value={group.test_url} onChange={(e) => patch({ groups: config.groups.map((item, i) => i === index ? { ...item, test_url: e.target.value } : item) })}/></label><label>{say(locale, '间隔（秒）', 'Interval (seconds)')}<input type="number" min={60} max={86400} disabled={!editable} value={group.interval_seconds} onChange={(e) => patch({ groups: config.groups.map((item, i) => i === index ? { ...item, interval_seconds: Number(e.target.value) } : item) })}/></label></>}
      <div className="group-actions"><button disabled={!editable || index === 0} aria-label={`${say(locale, '上移策略组', 'Move group up')} ${group.name}`} onClick={() => patch({ groups: move(config.groups, index, index - 1) })}><ArrowUp size={14}/></button><button disabled={!editable || index === config.groups.length - 1} aria-label={`${say(locale, '下移策略组', 'Move group down')} ${group.name}`} onClick={() => patch({ groups: move(config.groups, index, index + 1) })}><ArrowDown size={14}/></button>{editable && <button aria-label={`${say(locale, '删除策略组', 'Delete group')} ${group.name}`} title={groupIsReferenced(group.id) ? say(locale, '该策略组仍被引用', 'This group is still referenced') : undefined} disabled={groupIsReferenced(group.id)} onClick={() => patch({ groups: config.groups.filter((_, i) => i !== index) })}><Trash2 size={14}/></button>}</div>
    </div>)}</div></section>

    <section className="panel subscription-config-section"><div className="section-heading"><h2>{say(locale, '分流规则', 'Routing rules')} · {visibleRuleCount}/{config.rules.length}</h2><div className="header-actions"><input aria-label={say(locale, '搜索规则', 'Search rules')} placeholder={say(locale, '搜索规则', 'Search rules')} value={ruleSearch} onChange={(e) => setRuleSearch(e.target.value)}/>{editable && <button className="table-button" onClick={() => setRuleDraft({ enabled: true, type: 'domain_suffix', value: '', policy: config.default_policy, no_resolve: false })}><Plus size={15}/>{say(locale, '新增规则', 'Add rule')}</button>}</div></div>
      <div className="table-scroll"><table className="config-rules-table"><thead><tr><th>{say(locale, '启用', 'On')}</th><th>{say(locale, '类型', 'Type')}</th><th>{say(locale, '规则值', 'Value')}</th><th>{say(locale, '策略', 'Policy')}</th><th>no-resolve</th><th>{say(locale, '排序', 'Order')}</th><th></th></tr></thead><tbody>{config.rules.map((rule, index) => <tr key={rule.id}><td><input type="checkbox" disabled={!editable} checked={rule.enabled} onChange={(e) => patch({ rules: config.rules.map((item, i) => i === index ? { ...item, enabled: e.target.checked } : item) })}/></td><td><select disabled={!editable} value={rule.type} onChange={(e) => patch({ rules: config.rules.map((item, i) => i === index ? { ...item, type: e.target.value as typeof item.type } : item) })}>{['domain','domain_suffix','domain_keyword','ip_cidr','ip_cidr6','geoip'].map((value) => <option key={value}>{value}</option>)}</select></td><td><input aria-label={`${say(locale, '规则值', 'Rule value')} ${index + 1}`} disabled={!editable} value={rule.value} onChange={(e) => patch({ rules: config.rules.map((item, i) => i === index ? { ...item, value: e.target.value } : item) })}/></td><td><select disabled={!editable} value={rule.policy} onChange={(e) => patch({ rules: config.rules.map((item, i) => i === index ? { ...item, policy: e.target.value } : item) })}><option value="DIRECT">DIRECT</option><option value="REJECT">REJECT</option>{config.groups.map((group) => <option key={group.id} value={group.id}>{group.name}</option>)}</select></td><td><input type="checkbox" disabled={!editable} checked={rule.no_resolve} onChange={(e) => patch({ rules: config.rules.map((item, i) => i === index ? { ...item, no_resolve: e.target.checked } : item) })}/></td><td><button disabled={!editable || index === 0} aria-label={`${say(locale, '上移规则', 'Move rule up')} ${index + 1}`} onClick={() => patch({ rules: move(config.rules, index, index - 1) })}><ArrowUp size={14}/></button><button disabled={!editable || index === config.rules.length - 1} aria-label={`${say(locale, '下移规则', 'Move rule down')} ${index + 1}`} onClick={() => patch({ rules: move(config.rules, index, index + 1) })}><ArrowDown size={14}/></button></td><td>{editable && <button aria-label={`${say(locale, '删除规则', 'Delete rule')} ${index + 1}`} onClick={() => patch({ rules: config.rules.filter((_, i) => i !== index) })}><Trash2 size={14}/></button>}</td></tr>)}</tbody></table>{config.rules.length === 0 && <div className="empty-row">{say(locale, '暂无自定义规则', 'No custom rules')}</div>}</div>
    </section>

    {editable && <section className="panel subscription-config-section"><div className="section-heading"><h2>{say(locale, '配置预览', 'Configuration preview')}</h2><div className="header-actions"><button className={previewFormat === 'clash' ? 'table-button active' : 'table-button'} aria-label={say(locale, '预览 Clash', 'Preview Clash')} onClick={() => void showPreview('clash')}><Eye size={15}/>Clash</button><button className={previewFormat === 'surge' ? 'table-button active' : 'table-button'} aria-label={say(locale, '预览 Surge', 'Preview Surge')} onClick={() => void showPreview('surge')}><Eye size={15}/>Surge</button></div></div>{preview ? <pre className="subscription-preview">{preview}</pre> : <div className="empty-row">{say(locale, '选择客户端查看生成结果', 'Choose a client to preview')}</div>}</section>}

    {ruleDraft && <div className="modal-backdrop" role="presentation" onMouseDown={(e) => { if (e.target === e.currentTarget) setRuleDraft(null) }}><div className="modal" role="dialog" aria-modal="true" aria-label={say(locale, '新增规则', 'Add rule')} onKeyDown={(e) => { if (e.key === 'Escape') setRuleDraft(null) }}><div className="modal-head"><h2>{say(locale, '新增规则', 'Add rule')}</h2><button aria-label={say(locale, '关闭', 'Close')} onClick={() => setRuleDraft(null)}><X/></button></div><div className="modal-body form-stack"><label>{say(locale, '规则类型', 'Rule type')}<select value={ruleDraft.type} onChange={(e) => setRuleDraft({ ...ruleDraft, type: e.target.value as RuleDraft['type'] })}>{['domain','domain_suffix','domain_keyword','ip_cidr','ip_cidr6','geoip'].map((value) => <option key={value}>{value}</option>)}</select></label><label>{say(locale, '规则值', 'Rule value')}<input autoFocus aria-label={say(locale, '规则值', 'Rule value')} value={ruleDraft.value} onChange={(e) => setRuleDraft({ ...ruleDraft, value: e.target.value })}/></label><label>{say(locale, '目标策略', 'Target policy')}<select value={ruleDraft.policy} onChange={(e) => setRuleDraft({ ...ruleDraft, policy: e.target.value })}><option value="DIRECT">DIRECT</option><option value="REJECT">REJECT</option>{config.groups.map((g) => <option key={g.id} value={g.id}>{g.name}</option>)}</select></label><label className="checkbox-line"><input type="checkbox" checked={ruleDraft.no_resolve} onChange={(e) => setRuleDraft({ ...ruleDraft, no_resolve: e.target.checked })}/>no-resolve</label></div><div className="modal-actions"><button className="table-button" onClick={() => setRuleDraft(null)}>{say(locale, '取消', 'Cancel')}</button><button className="primary" disabled={!ruleDraft.value.trim()} onClick={addRule}>{say(locale, '添加规则', 'Add rule')}</button></div></div></div>}
  </>
}
