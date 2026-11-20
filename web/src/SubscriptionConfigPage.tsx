import { useEffect, useMemo, useRef, useState } from 'react'
import { ArrowDown, ArrowUp, Check, Code2, FileSliders, Plus, RefreshCw, Save, Trash2, X } from 'lucide-react'
import { api, APIError } from './api'
import { errorText, say } from './i18n'
import type { Admin, Locale, SubscriptionConfig, SubscriptionFieldError, SubscriptionRoutingRule, SubscriptionSourceError } from './types'

type Props = { locale: Locale; role: Admin['role']; fail: (message: string) => void; onDirtyChange?: (dirty: boolean) => void }
type RuleDraft = Omit<SubscriptionRoutingRule, 'id'|'position'>
type ClientKey = SubscriptionConfig['client_cards'][number]['client']
type EditorKey = ClientKey|'rules'
type SourceFormat = 'clash'|'surge'

const clientNames: Record<string,string> = { clash: 'Clash / Mihomo', surge: 'Surge', links: 'Links', singbox: 'sing-box', netdock: 'NetDock JSON' }
const splitList = (value: string) => value.split(/[\n,]/).map((item) => item.trim()).filter(Boolean)
const joinList = (value?: string[]) => (value ?? []).join(', ')

export function SubscriptionConfigPage({ locale, role, fail, onDirtyChange }: Props) {
  const [config, setConfig] = useState<SubscriptionConfig | null>(null)
  const [loading, setLoading] = useState(true)
  const [saving, setSaving] = useState(false)
  const [problems, setProblems] = useState<SubscriptionFieldError[]>([])
  const [selectedClient, setSelectedClient] = useState<EditorKey>('clash')
  const [editorMode, setEditorMode] = useState<'form'|'source'>('form')
  const [sourceDrafts, setSourceDrafts] = useState<Partial<Record<SourceFormat,string>>>({})
  const [sourceDirty, setSourceDirty] = useState<Partial<Record<SourceFormat,boolean>>>({})
  const [sourceErrors, setSourceErrors] = useState<SubscriptionSourceError[]>([])
  const [sourceLoading, setSourceLoading] = useState(false)
  const [generatedPreview, setGeneratedPreview] = useState('')
  const [generatedPreviewError, setGeneratedPreviewError] = useState('')
  const sourceVersions = useRef<Record<SourceFormat,number>>({ clash: 0, surge: 0 })
  const configVersion = useRef(0)
  const [conflict, setConflict] = useState(false)
  const [ruleDraft, setRuleDraft] = useState<RuleDraft | null>(null)
  const [ruleSearch, setRuleSearch] = useState('')
  const editable = role !== 'USER'
  const hasDirtySource = !!sourceDirty.clash || !!sourceDirty.surge

  useEffect(() => {
    onDirtyChange?.(hasDirtySource)
    const guard = (event: BeforeUnloadEvent) => { if (hasDirtySource) { event.preventDefault(); event.returnValue = '' } }
    window.addEventListener('beforeunload', guard)
    return () => window.removeEventListener('beforeunload', guard)
  }, [hasDirtySource, onDirtyChange])

  async function load() {
    setLoading(true); setConflict(false)
    sourceVersions.current.clash++; sourceVersions.current.surge++
    try {
      const next = await api.subscriptionConfig()
      setConfig({
        ...next,
        client_cards: next.client_cards ?? [],
        groups: (next.groups ?? []).map((group) => ({ ...group, members: group.members ?? [] })),
        rules: next.rules ?? [],
      })
      setSourceDrafts({}); setSourceDirty({}); setSourceErrors([]); setEditorMode('form')
      setProblems([])
    }
    catch (error) { fail(errorText(locale, error)) }
    finally { setLoading(false) }
  }
  useEffect(() => { void load() }, [])

  const payload = useMemo(() => config ? {
    expected_revision: config.revision, title: config.title, description: config.description,
    default_policy: config.default_policy, clash_mixed_port: Number(config.clash_mixed_port), surge_log_level: config.surge_log_level,
    clash: config.clash, surge: config.surge,
    client_cards: config.client_cards.map((item, position) => ({ ...item, position })),
    groups: config.groups.map((group, position) => ({ ...group, position, members: group.members.map((member, memberPosition) => ({ ...member, position: memberPosition })) })),
    rules: config.rules.map((rule, position) => ({ ...rule, position })),
  } : null, [config])
  const visibleRuleCount = useMemo(() => config?.rules.filter((rule) =>
    `${rule.type} ${rule.value} ${rule.policy}`.toLowerCase().includes(ruleSearch.trim().toLowerCase())).length ?? 0, [config, ruleSearch])
  const selectedCard = config?.client_cards.find((card) => card.client === selectedClient)

  useEffect(() => {
    setGeneratedPreview(''); setGeneratedPreviewError('')
    if (!payload || selectedClient === 'clash' || selectedClient === 'surge' || selectedClient === 'rules') return
    let active = true
    api.previewSubscriptionConfig(payload, selectedClient).then((result) => { if (active) setGeneratedPreview(result.text) }).catch((error) => { if (active) setGeneratedPreviewError(errorText(locale, error)) })
    return () => { active = false }
  }, [payload, selectedClient])

  function patch(value: Partial<SubscriptionConfig>) {
    if (hasDirtySource || saving) return
    setConfig((current) => current ? { ...current, ...value } : current)
    configVersion.current++
    setSourceDrafts({}); setSourceDirty({}); setSourceErrors([])
    setEditorMode('form')
    sourceVersions.current.clash++; sourceVersions.current.surge++
  }
  function move<T>(items: T[], from: number, to: number): T[] {
    if (to < 0 || to >= items.length) return items
    const next = [...items]; const [item] = next.splice(from, 1); next.splice(to, 0, item); return next
  }
  async function validate() {
    if (!payload || hasDirtySource) return
    try { const result = await api.validateSubscriptionConfig(payload); setProblems(result.errors) }
    catch (error) { fail(errorText(locale, error)) }
  }
  function leaveSourceAllowed() {
    if (editorMode !== 'source' || !sourceDirty[selectedClient as SourceFormat]) return true
    return window.confirm(say(locale, '源码有尚未同步到表单的修改，确定离开吗？', 'The source has unapplied changes. Leave anyway?'))
  }
  function selectClient(client: EditorKey) {
    if (saving || client === selectedClient || !leaveSourceAllowed()) return
    if (selectedClient === 'clash' || selectedClient === 'surge') sourceVersions.current[selectedClient]++
    if (selectedClient === 'clash' || selectedClient === 'surge') {
      setSourceDrafts((current) => { const next = { ...current }; delete next[selectedClient]; return next })
      setSourceDirty((current) => ({ ...current, [selectedClient]: false }))
    }
    setSelectedClient(client); setEditorMode('form'); setSourceErrors([])
  }
  function discardCurrentSource() {
    if (selectedClient !== 'clash' && selectedClient !== 'surge') return
    sourceVersions.current[selectedClient]++
    setSourceDrafts((current) => { const next = { ...current }; delete next[selectedClient]; return next })
    setSourceDirty((current) => ({ ...current, [selectedClient]: false }))
    setSourceErrors([]); setEditorMode('form')
  }
  function toggleSelectedClient() {
    if (!config || !selectedCard) return
    patch({ client_cards: config.client_cards.map((card) => card.client === selectedClient ? { ...card, enabled: !card.enabled } : card) })
  }
  async function openSource() {
    if (!payload || (selectedClient !== 'clash' && selectedClient !== 'surge')) return
    const format = selectedClient as SourceFormat
    if (sourceDrafts[format] !== undefined) { setEditorMode('source'); return }
    setSourceLoading(true); setSourceErrors([])
    const version = sourceVersions.current[format]
    const canonicalVersion = configVersion.current
    try {
      const result = await api.renderSubscriptionSource(payload, format)
      if (sourceVersions.current[format] !== version || configVersion.current !== canonicalVersion || selectedClient !== format) return
      setSourceDrafts((current) => ({ ...current, [format]: result.source }))
      setSourceDirty((current) => ({ ...current, [format]: false }))
      setEditorMode('source')
    } catch (error) { fail(errorText(locale, error)) }
    finally { setSourceLoading(false) }
  }
  async function applySource() {
    if (!payload || (selectedClient !== 'clash' && selectedClient !== 'surge')) return
    const format = selectedClient as SourceFormat
    const version = sourceVersions.current[format]
    const canonicalVersion = configVersion.current
    const source = sourceDrafts[format] ?? ''
    try {
      const result = await api.parseSubscriptionSource(payload, source, format)
      if (sourceVersions.current[format] !== version || configVersion.current !== canonicalVersion || selectedClient !== format) return
      if (!result.valid) { setSourceErrors(result.errors); return }
      setConfig({ ...result.config, client_cards: result.config.client_cards ?? [], groups: result.config.groups ?? [], rules: result.config.rules ?? [] })
      configVersion.current++
      setSourceErrors([]); setSourceDrafts({}); setSourceDirty({}); setEditorMode('form')
      sourceVersions.current.clash++; sourceVersions.current.surge++
    } catch (error) { fail(errorText(locale, error)) }
  }
  async function save() {
    if (!payload || saving || hasDirtySource) return
    setSaving(true); setConflict(false)
    sourceVersions.current.clash++; sourceVersions.current.surge++
    const version = configVersion.current
    try {
      const saved = await api.updateSubscriptionConfig(payload)
      if (configVersion.current !== version) return
      setConfig(saved); configVersion.current++
      sourceVersions.current.clash++; sourceVersions.current.surge++
      setSourceDrafts({}); setEditorMode('form'); setProblems([])
    }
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
      clash: { lazy: false, timeout_ms: 0, max_failed_times: 0, default_selected: '', include_all_proxies: false, filter: '', exclude_filter: '', expected_status: '', disable_udp: false, hidden: false, strategy: '' },
      surge: { timeout_seconds: 0, evaluate_before_use: false, no_alert: false, hidden: false, icon_url: '', category: '', underlying_proxy: '', persistent: false },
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
      {editable && <div className="header-actions"><button className="table-button" onClick={validate} disabled={hasDirtySource}><Check size={15}/>{say(locale, '校验', 'Validate')}</button><button className="primary" onClick={save} disabled={saving || hasDirtySource}><Save size={15}/>{say(locale, '保存配置', 'Save configuration')}</button></div>}
    </div>
    {!editable && <div className="read-only-note">{say(locale, '只读角色可以查看配置和顺序，但不能修改或预览凭据结构。', 'Viewers can inspect configuration and ordering, but cannot modify it or preview credential structure.')}</div>}
    {conflict && <div className="inline-warning subscription-conflict"><span>{say(locale, '配置已被其他管理员更新，请重新加载。', 'Another administrator updated this configuration. Reload it.')}</span><button className="table-button" onClick={() => { if (leaveSourceAllowed()) void load() }}>{say(locale, '重新加载', 'Reload')}</button></div>}
    {problems.length > 0 && <div className="inline-warning"><strong>{say(locale, '配置未通过校验', 'Configuration validation failed')}</strong><ul>{problems.map((item) => <li key={`${item.path}-${item.code}`}><code>{item.path}</code> {item.message}</li>)}</ul></div>}
    {hasDirtySource && <div className="inline-warning">{say(locale, '源码有尚未同步到表单的修改；同步后才能校验或保存。', 'Apply source changes to the form before validating or saving.')}</div>}

    <section className="subscription-client-cards" aria-label={say(locale, '客户端入口', 'Client entries')}>
      {config.client_cards.map((card) => <div className={`subscription-client-card${selectedClient === card.client ? ' selected' : ''}`} key={card.client}>
        <button className="client-card-select" aria-label={`${say(locale, '选择', 'Select')} ${clientNames[card.client]}`} aria-pressed={selectedClient === card.client} onClick={() => selectClient(card.client)}><strong>{clientNames[card.client]}</strong></button>
      </div>)}
      <div className={`subscription-client-card${selectedClient === 'rules' ? ' selected' : ''}`}>
        <button className="client-card-select" aria-label={`${say(locale, '选择', 'Select')} ${say(locale, '规则列表', 'Rules')}`} aria-pressed={selectedClient === 'rules'} onClick={() => selectClient('rules')}><strong>{say(locale, '规则列表', 'Rules')}</strong></button>
      </div>
    </section>

    <section className="panel subscription-config-section subscription-client-editor"><div className="section-heading"><div><h2>{selectedClient === 'rules' ? say(locale, '规则列表', 'Rules') : clientNames[selectedClient]}</h2><p>{selectedClient === 'rules' ? say(locale, '统一维护一次，并同步生成到所有支持规则的客户端配置', 'Maintain rules once and generate them for every compatible client') : selectedClient === 'clash' || selectedClient === 'surge' ? say(locale, '表单和安全源码共用同一份配置', 'Form and protected source share one configuration') : say(locale, '此格式由系统根据公共配置自动生成', 'This format is generated from shared settings')}</p></div><div className="header-actions">{editable && selectedCard && <button className={selectedCard.enabled ? 'table-button' : 'primary'} aria-label={`${selectedCard.enabled ? say(locale, '停用', 'Disable') : say(locale, '启用', 'Enable')} ${clientNames[selectedClient]}`} disabled={saving || hasDirtySource || (selectedCard.enabled && config.client_cards.filter((card) => card.enabled).length === 1)} onClick={toggleSelectedClient}>{selectedCard.enabled ? say(locale, '停用', 'Disable') : say(locale, '启用', 'Enable')}</button>}{editable && (selectedClient === 'clash' || selectedClient === 'surge') && <div className="editor-mode-tabs"><button className={editorMode === 'form' ? 'table-button active' : 'table-button'} disabled={saving} onClick={() => { if (leaveSourceAllowed()) discardCurrentSource() }}><FileSliders size={15}/>{say(locale, '表单编辑', 'Form')}</button><button className={editorMode === 'source' ? 'table-button active' : 'table-button'} disabled={sourceLoading || saving} onClick={() => void openSource()}><Code2 size={15}/>{say(locale, '源码编辑', 'Source')}</button></div>}</div></div>
      {((selectedClient === 'clash' || selectedClient === 'surge') && editorMode === 'form') || selectedClient === 'rules' ? <div className="subscription-policy-form" role="region" aria-label={say(locale, '策略与规则', 'Policies and rules')}>
        {selectedClient === 'clash' && <><div className="subscription-config-subsection"><div className="subsection-heading"><h3>{say(locale, '基础设置', 'General')}</h3></div><div className="subscription-option-grid">
          <label>Clash Mixed Port<input aria-label="Clash Mixed Port" type="number" disabled={!editable} value={config.clash_mixed_port} onChange={(e) => patch({ clash_mixed_port: Number(e.target.value) })}/></label>
          <label>{say(locale, 'Clash 运行模式', 'Clash mode')}<select aria-label={say(locale, 'Clash 运行模式', 'Clash mode')} disabled={!editable} value={config.clash.mode} onChange={(e) => patch({ clash: { ...config.clash, mode: e.target.value as typeof config.clash.mode } })}><option value="rule">rule</option><option value="global">global</option><option value="direct">direct</option></select></label>
          <label>{say(locale, 'Clash 日志级别', 'Clash log level')}<select disabled={!editable} value={config.clash.log_level} onChange={(e) => patch({ clash: { ...config.clash, log_level: e.target.value as typeof config.clash.log_level } })}>{['silent','error','warning','info','debug'].map((v) => <option key={v}>{v}</option>)}</select></label>
          <label>{say(locale, '最终策略（公共）', 'Final policy')}<select disabled={!editable} value={config.default_policy} onChange={(e) => patch({ default_policy: e.target.value })}><option value="DIRECT">DIRECT</option><option value="REJECT">REJECT</option>{config.groups.map((g) => <option key={g.id} value={g.id}>{g.name}</option>)}</select></label>
          <label>{say(locale, '绑定地址', 'Bind address')}<input disabled={!editable} value={config.clash.bind_address} onChange={(e) => patch({ clash: { ...config.clash, bind_address: e.target.value } })}/></label>
          <label className="checkbox-line"><input type="checkbox" disabled={!editable} checked={config.clash.ipv6} onChange={(e) => patch({ clash: { ...config.clash, ipv6: e.target.checked } })}/>{say(locale, '启用 IPv6', 'Enable IPv6')}</label>
          <label className="checkbox-line"><input type="checkbox" disabled={!editable} checked={config.clash.allow_lan} onChange={(e) => patch({ clash: { ...config.clash, allow_lan: e.target.checked } })}/>{say(locale, '允许局域网连接', 'Allow LAN')}</label>
        </div></div><div className="subscription-config-subsection"><div className="subsection-heading"><h3>DNS</h3></div><div className="subscription-option-grid">
          <label className="checkbox-line"><input type="checkbox" disabled={!editable} checked={config.clash.dns.enabled} onChange={(e) => patch({ clash: { ...config.clash, dns: { ...config.clash.dns, enabled: e.target.checked } } })}/>{say(locale, '启用 DNS', 'Enable DNS')}</label>
          <label className="checkbox-line"><input type="checkbox" disabled={!editable} checked={config.clash.dns.ipv6} onChange={(e) => patch({ clash: { ...config.clash, dns: { ...config.clash.dns, ipv6: e.target.checked } } })}/>{say(locale, 'DNS IPv6', 'DNS IPv6')}</label>
          <label className="checkbox-line"><input type="checkbox" disabled={!editable} checked={config.clash.dns.respect_rules} onChange={(e) => patch({ clash: { ...config.clash, dns: { ...config.clash.dns, respect_rules: e.target.checked } } })}/>{say(locale, 'DNS 遵循规则', 'DNS respect rules')}</label>
          <label>{say(locale, '增强模式', 'Enhanced mode')}<select disabled={!editable} value={config.clash.dns.enhanced_mode} onChange={(e) => patch({ clash: { ...config.clash, dns: { ...config.clash.dns, enhanced_mode: e.target.value as typeof config.clash.dns.enhanced_mode } } })}><option value="fake-ip">fake-ip</option><option value="redir-host">redir-host</option></select></label>
          <label className="wide">{say(locale, 'Clash DNS 服务器', 'Clash DNS servers')}<textarea aria-label={say(locale, 'Clash DNS 服务器', 'Clash DNS servers')} disabled={!editable} value={joinList(config.clash.dns.nameservers)} onChange={(e) => patch({ clash: { ...config.clash, dns: { ...config.clash.dns, nameservers: splitList(e.target.value) } } })}/></label>
          <label>{say(locale, '备用 DNS', 'Fallback DNS')}<textarea disabled={!editable} value={joinList(config.clash.dns.fallback_nameservers)} onChange={(e) => patch({ clash: { ...config.clash, dns: { ...config.clash.dns, fallback_nameservers: splitList(e.target.value) } } })}/></label>
          <label>{say(locale, '默认 DNS', 'Default DNS')}<textarea disabled={!editable} value={joinList(config.clash.dns.default_nameservers)} onChange={(e) => patch({ clash: { ...config.clash, dns: { ...config.clash.dns, default_nameservers: splitList(e.target.value) } } })}/></label>
          <label>{say(locale, '代理 DNS', 'Proxy DNS')}<textarea disabled={!editable} value={joinList(config.clash.dns.proxy_nameservers)} onChange={(e) => patch({ clash: { ...config.clash, dns: { ...config.clash.dns, proxy_nameservers: splitList(e.target.value) } } })}/></label>
          <label>{say(locale, 'Fake IP 网段', 'Fake IP range')}<input disabled={!editable} value={config.clash.dns.fake_ip_range} onChange={(e) => patch({ clash: { ...config.clash, dns: { ...config.clash.dns, fake_ip_range: e.target.value } } })}/></label>
          <label className="wide">{say(locale, 'Fake IP 过滤', 'Fake IP filter')}<textarea disabled={!editable} value={joinList(config.clash.dns.fake_ip_filter)} onChange={(e) => patch({ clash: { ...config.clash, dns: { ...config.clash.dns, fake_ip_filter: splitList(e.target.value) } } })}/></label>
        </div></div></>}
        {selectedClient === 'surge' && <div className="subscription-config-subsection"><div className="subsection-heading"><h3>{say(locale, '基础设置', 'General')}</h3></div><div className="subscription-option-grid">
          <label>{say(locale, 'Surge 日志级别', 'Surge log level')}<select aria-label={say(locale, 'Surge 日志级别', 'Surge log level')} disabled={!editable} value={config.surge.log_level} onChange={(e) => patch({ surge_log_level: e.target.value as typeof config.surge_log_level, surge: { ...config.surge, log_level: e.target.value as typeof config.surge.log_level } })}>{['notify','info','verbose','warning'].map((v) => <option key={v}>{v}</option>)}</select></label>
          <label>{say(locale, '最终策略（公共）', 'Final policy')}<select disabled={!editable} value={config.default_policy} onChange={(e) => patch({ default_policy: e.target.value })}><option value="DIRECT">DIRECT</option><option value="REJECT">REJECT</option>{config.groups.map((g) => <option key={g.id} value={g.id}>{g.name}</option>)}</select></label>
          <label className="wide">{say(locale, 'Surge DNS 服务器', 'Surge DNS servers')}<textarea aria-label={say(locale, 'Surge DNS 服务器', 'Surge DNS servers')} disabled={!editable} value={joinList(config.surge.dns_servers)} onChange={(e) => patch({ surge: { ...config.surge, dns_servers: splitList(e.target.value) } })}/></label>
          <label className="wide">{say(locale, '跳过代理', 'Skip proxy')}<textarea disabled={!editable} value={joinList(config.surge.skip_proxy)} onChange={(e) => patch({ surge: { ...config.surge, skip_proxy: splitList(e.target.value) } })}/></label>
          <label>{say(locale, '代理测试地址', 'Proxy test URL')}<input type="url" disabled={!editable} value={config.surge.proxy_test_url} onChange={(e) => patch({ surge: { ...config.surge, proxy_test_url: e.target.value } })}/></label>
          <label>{say(locale, '网络测试地址', 'Internet test URL')}<input type="url" disabled={!editable} value={config.surge.internet_test_url} onChange={(e) => patch({ surge: { ...config.surge, internet_test_url: e.target.value } })}/></label>
          <label>{say(locale, 'Surge 测试超时', 'Surge test timeout')}<input aria-label={say(locale, 'Surge 测试超时', 'Surge test timeout')} type="number" min={1} disabled={!editable} value={config.surge.test_timeout_seconds} onChange={(e) => patch({ surge: { ...config.surge, test_timeout_seconds: Number(e.target.value) } })}/></label>
          <label className="checkbox-line"><input type="checkbox" disabled={!editable} checked={config.surge.ipv6} onChange={(e) => patch({ surge: { ...config.surge, ipv6: e.target.checked } })}/>{say(locale, '启用 IPv6', 'Enable IPv6')}</label>
        </div></div>}
        {(selectedClient === 'clash' || selectedClient === 'surge') && <div className="subscription-config-subsection"><div className="subsection-heading"><h3>{say(locale, '策略组', 'Policy groups')}</h3>{editable && <button className="table-button" onClick={addGroup}><Plus size={15}/>{say(locale, '新增策略组', 'Add group')}</button>}</div><div className="subscription-group-list">{config.groups.map((group, index) => <div className="subscription-group-row" key={group.id}>
      <label>{say(locale, '名称', 'Name')}<input aria-label={say(locale, '策略组名称', 'Policy group name')} disabled={!editable} value={group.name} onChange={(e) => patch({ groups: config.groups.map((item, i) => i === index ? { ...item, name: e.target.value } : item) })}/></label>
      <label>{say(locale, '类型', 'Type')}<select disabled={!editable} value={group.type} onChange={(e) => { const type = e.target.value as typeof group.type; patch({ groups: config.groups.map((item, i) => i === index ? { ...item, type, test_url: type === 'select' ? '' : (item.test_url || 'https://www.gstatic.com/generate_204'), interval_seconds: type === 'select' ? 0 : (item.interval_seconds || 300) } : item) }) }}><option value="select">select</option><option value="url_test">url-test</option><option value="fallback">fallback</option><option value="load_balance">load-balance</option></select></label>
      <label className="group-members">{say(locale, '成员（逗号分隔）', 'Members (comma-separated)')}<input aria-label={say(locale, '策略组成员', 'Policy group members')} disabled={!editable} value={group.members.map((m) => m.target).join(', ')} onChange={(e) => patch({ groups: config.groups.map((item, i) => i === index ? { ...item, members: e.target.value.split(',').map((target, position) => ({ target: target.trim(), position })).filter((m) => m.target) } : item) })}/></label>
      {group.type !== 'select' && <><label>{say(locale, '探测 HTTPS 地址', 'Probe HTTPS URL')}<input type="url" disabled={!editable} value={group.test_url} onChange={(e) => patch({ groups: config.groups.map((item, i) => i === index ? { ...item, test_url: e.target.value } : item) })}/></label><label>{say(locale, '间隔（秒）', 'Interval (seconds)')}<input type="number" min={60} max={86400} disabled={!editable} value={group.interval_seconds} onChange={(e) => patch({ groups: config.groups.map((item, i) => i === index ? { ...item, interval_seconds: Number(e.target.value) } : item) })}/></label></>}
      <details className="group-advanced"><summary>{say(locale, '高级选项', 'Advanced options')}</summary><div className="subscription-option-grid compact">
        {selectedClient === 'clash' ? <>
          <label>{say(locale, '超时（毫秒）', 'Timeout (ms)')}<input type="number" disabled={!editable} value={group.clash.timeout_ms} onChange={(e) => patch({ groups: config.groups.map((item, i) => i === index ? { ...item, clash: { ...item.clash, timeout_ms: Number(e.target.value) } } : item) })}/></label>
          <label>{say(locale, '最大失败次数', 'Max failed times')}<input type="number" disabled={!editable} value={group.clash.max_failed_times} onChange={(e) => patch({ groups: config.groups.map((item, i) => i === index ? { ...item, clash: { ...item.clash, max_failed_times: Number(e.target.value) } } : item) })}/></label>
          <label>{say(locale, '默认选择', 'Default selection')}<input disabled={!editable} value={group.clash.default_selected} onChange={(e) => patch({ groups: config.groups.map((item, i) => i === index ? { ...item, clash: { ...item.clash, default_selected: e.target.value } } : item) })}/></label>
          <label>{say(locale, '过滤表达式', 'Filter')}<input disabled={!editable} value={group.clash.filter} onChange={(e) => patch({ groups: config.groups.map((item, i) => i === index ? { ...item, clash: { ...item.clash, filter: e.target.value } } : item) })}/></label>
          <label>{say(locale, '排除表达式', 'Exclude filter')}<input disabled={!editable} value={group.clash.exclude_filter} onChange={(e) => patch({ groups: config.groups.map((item, i) => i === index ? { ...item, clash: { ...item.clash, exclude_filter: e.target.value } } : item) })}/></label>
          <label>{say(locale, '期望状态码', 'Expected status')}<input disabled={!editable} value={group.clash.expected_status} onChange={(e) => patch({ groups: config.groups.map((item, i) => i === index ? { ...item, clash: { ...item.clash, expected_status: e.target.value } } : item) })}/></label>
          <label>{say(locale, '负载均衡策略', 'Load-balance strategy')}<input disabled={!editable} value={group.clash.strategy} onChange={(e) => patch({ groups: config.groups.map((item, i) => i === index ? { ...item, clash: { ...item.clash, strategy: e.target.value } } : item) })}/></label>
          {([['lazy','懒加载'],['include_all_proxies','包含全部代理'],['disable_udp','禁用 UDP'],['hidden','隐藏']] as const).map(([key, label]) => <label className="checkbox-line" key={key}><input type="checkbox" disabled={!editable} checked={group.clash[key]} onChange={(e) => patch({ groups: config.groups.map((item, i) => i === index ? { ...item, clash: { ...item.clash, [key]: e.target.checked } } : item) })}/>{say(locale, label, key)}</label>)}
        </> : <>
          <label>{say(locale, '超时（秒）', 'Timeout (seconds)')}<input type="number" disabled={!editable} value={group.surge.timeout_seconds} onChange={(e) => patch({ groups: config.groups.map((item, i) => i === index ? { ...item, surge: { ...item.surge, timeout_seconds: Number(e.target.value) } } : item) })}/></label>
          <label>{say(locale, '图标地址', 'Icon URL')}<input type="url" disabled={!editable} value={group.surge.icon_url} onChange={(e) => patch({ groups: config.groups.map((item, i) => i === index ? { ...item, surge: { ...item.surge, icon_url: e.target.value } } : item) })}/></label>
          <label>{say(locale, '分类', 'Category')}<input disabled={!editable} value={group.surge.category} onChange={(e) => patch({ groups: config.groups.map((item, i) => i === index ? { ...item, surge: { ...item.surge, category: e.target.value } } : item) })}/></label>
          <label>{say(locale, '底层代理', 'Underlying proxy')}<input disabled={!editable} value={group.surge.underlying_proxy} onChange={(e) => patch({ groups: config.groups.map((item, i) => i === index ? { ...item, surge: { ...item.surge, underlying_proxy: e.target.value } } : item) })}/></label>
          {([['evaluate_before_use','使用前测试'],['no_alert','关闭提醒'],['hidden','隐藏'],['persistent','持久化选择']] as const).map(([key, label]) => <label className="checkbox-line" key={key}><input type="checkbox" disabled={!editable} checked={group.surge[key]} onChange={(e) => patch({ groups: config.groups.map((item, i) => i === index ? { ...item, surge: { ...item.surge, [key]: e.target.checked } } : item) })}/>{say(locale, label, key)}</label>)}
        </>}
      </div></details>
      <div className="group-actions"><button disabled={!editable || index === 0} aria-label={`${say(locale, '上移策略组', 'Move group up')} ${group.name}`} onClick={() => patch({ groups: move(config.groups, index, index - 1) })}><ArrowUp size={14}/></button><button disabled={!editable || index === config.groups.length - 1} aria-label={`${say(locale, '下移策略组', 'Move group down')} ${group.name}`} onClick={() => patch({ groups: move(config.groups, index, index + 1) })}><ArrowDown size={14}/></button>{editable && <button aria-label={`${say(locale, '删除策略组', 'Delete group')} ${group.name}`} title={groupIsReferenced(group.id) ? say(locale, '该策略组仍被引用', 'This group is still referenced') : undefined} disabled={groupIsReferenced(group.id)} onClick={() => patch({ groups: config.groups.filter((_, i) => i !== index) })}><Trash2 size={14}/></button>}</div>
        </div>)}</div></div>}

        {selectedClient === 'rules' && <div className="subscription-config-subsection"><div className="shared-rules-note">{say(locale, '规则将同步生成到 Clash / Mihomo、Surge、sing-box 和 NetDock JSON；Links 是纯节点链接格式，无法承载路由规则。', 'Rules are generated for Clash / Mihomo, Surge, sing-box and NetDock JSON. Links is a node-link format and cannot carry routing rules.')}</div><div className="subsection-heading"><h3>{say(locale, '分流规则', 'Routing rules')} · {visibleRuleCount}/{config.rules.length}</h3><div className="header-actions"><input aria-label={say(locale, '搜索规则', 'Search rules')} placeholder={say(locale, '搜索规则', 'Search rules')} value={ruleSearch} onChange={(e) => setRuleSearch(e.target.value)}/>{editable && <button className="table-button" onClick={() => setRuleDraft({ enabled: true, type: 'domain_suffix', value: '', policy: config.default_policy, no_resolve: false })}><Plus size={15}/>{say(locale, '新增规则', 'Add rule')}</button>}</div></div>
      <div className="table-scroll"><table className="config-rules-table"><thead><tr><th>{say(locale, '启用', 'On')}</th><th>{say(locale, '类型', 'Type')}</th><th>{say(locale, '规则值', 'Value')}</th><th>{say(locale, '策略', 'Policy')}</th><th>no-resolve</th><th>{say(locale, '排序', 'Order')}</th><th></th></tr></thead><tbody>{config.rules.map((rule, index) => <tr key={rule.id}><td><input type="checkbox" disabled={!editable} checked={rule.enabled} onChange={(e) => patch({ rules: config.rules.map((item, i) => i === index ? { ...item, enabled: e.target.checked } : item) })}/></td><td><select disabled={!editable} value={rule.type} onChange={(e) => patch({ rules: config.rules.map((item, i) => i === index ? { ...item, type: e.target.value as typeof item.type } : item) })}>{['domain','domain_suffix','domain_keyword','ip_cidr','ip_cidr6','geoip'].map((value) => <option key={value}>{value}</option>)}</select></td><td><input aria-label={`${say(locale, '规则值', 'Rule value')} ${index + 1}`} disabled={!editable} value={rule.value} onChange={(e) => patch({ rules: config.rules.map((item, i) => i === index ? { ...item, value: e.target.value } : item) })}/></td><td><select disabled={!editable} value={rule.policy} onChange={(e) => patch({ rules: config.rules.map((item, i) => i === index ? { ...item, policy: e.target.value } : item) })}><option value="DIRECT">DIRECT</option><option value="REJECT">REJECT</option>{config.groups.map((group) => <option key={group.id} value={group.id}>{group.name}</option>)}</select></td><td><input type="checkbox" disabled={!editable} checked={rule.no_resolve} onChange={(e) => patch({ rules: config.rules.map((item, i) => i === index ? { ...item, no_resolve: e.target.checked } : item) })}/></td><td><button disabled={!editable || index === 0} aria-label={`${say(locale, '上移规则', 'Move rule up')} ${index + 1}`} onClick={() => patch({ rules: move(config.rules, index, index - 1) })}><ArrowUp size={14}/></button><button disabled={!editable || index === config.rules.length - 1} aria-label={`${say(locale, '下移规则', 'Move rule down')} ${index + 1}`} onClick={() => patch({ rules: move(config.rules, index, index + 1) })}><ArrowDown size={14}/></button></td><td>{editable && <button aria-label={`${say(locale, '删除规则', 'Delete rule')} ${index + 1}`} onClick={() => patch({ rules: config.rules.filter((_, i) => i !== index) })}><Trash2 size={14}/></button>}</td></tr>)}</tbody></table>{config.rules.length === 0 && <div className="empty-row">{say(locale, '暂无自定义规则', 'No custom rules')}</div>}</div>
        </div>}
      </div> : (selectedClient === 'clash' || selectedClient === 'surge') ? <div className="subscription-source-editor"><div className="protected-source-note">{say(locale, '节点、用户凭据和受管代理由 NetDock 生成，源码中不可修改。', 'Nodes, credentials, and managed proxies are generated by NetDock and cannot be edited here.')}</div><textarea disabled={saving} aria-label={`${clientNames[selectedClient].split(' / ')[0]} ${say(locale, '配置源码', 'configuration source')}`} value={sourceDrafts[selectedClient] ?? ''} onChange={(e) => { sourceVersions.current[selectedClient]++; setSourceDrafts((current) => ({ ...current, [selectedClient]: e.target.value })); setSourceDirty((current) => ({ ...current, [selectedClient]: true })) }}/>{sourceErrors.length > 0 && <div className="source-errors">{sourceErrors.map((item, index) => <div key={`${item.path}-${item.code}-${index}`}>{item.line ? `${say(locale, '第', 'Line ')} ${item.line} ${say(locale, '行', '')} · ` : ''}{item.path}: {item.message}</div>)}</div>}<div className="source-actions"><button className="primary" disabled={saving} onClick={() => void applySource()}>{say(locale, '同步到表单', 'Apply to form')}</button></div></div> : <div className="generated-client-note"><Code2 size={28}/><strong>{say(locale, '系统生成格式（只读）', 'System-generated format (read-only)')}</strong><span>{say(locale, '以下内容根据当前公共策略、规则和节点自动生成。', 'This content is generated from the current shared policies, rules, and nodes.')}</span><pre>{generatedPreviewError || generatedPreview || say(locale, '正在生成预览…', 'Generating preview…')}</pre></div>}
    </section>

    {ruleDraft && <div className="modal-backdrop" role="presentation" onMouseDown={(e) => { if (e.target === e.currentTarget) setRuleDraft(null) }}><div className="modal" role="dialog" aria-modal="true" aria-label={say(locale, '新增规则', 'Add rule')} onKeyDown={(e) => { if (e.key === 'Escape') setRuleDraft(null) }}><div className="modal-head"><h2>{say(locale, '新增规则', 'Add rule')}</h2><button aria-label={say(locale, '关闭', 'Close')} onClick={() => setRuleDraft(null)}><X/></button></div><div className="modal-body form-stack"><label>{say(locale, '规则类型', 'Rule type')}<select value={ruleDraft.type} onChange={(e) => setRuleDraft({ ...ruleDraft, type: e.target.value as RuleDraft['type'] })}>{['domain','domain_suffix','domain_keyword','ip_cidr','ip_cidr6','geoip'].map((value) => <option key={value}>{value}</option>)}</select></label><label>{say(locale, '规则值', 'Rule value')}<input autoFocus aria-label={say(locale, '规则值', 'Rule value')} value={ruleDraft.value} onChange={(e) => setRuleDraft({ ...ruleDraft, value: e.target.value })}/></label><label>{say(locale, '目标策略', 'Target policy')}<select value={ruleDraft.policy} onChange={(e) => setRuleDraft({ ...ruleDraft, policy: e.target.value })}><option value="DIRECT">DIRECT</option><option value="REJECT">REJECT</option>{config.groups.map((g) => <option key={g.id} value={g.id}>{g.name}</option>)}</select></label><label className="checkbox-line"><input type="checkbox" checked={ruleDraft.no_resolve} onChange={(e) => setRuleDraft({ ...ruleDraft, no_resolve: e.target.checked })}/>no-resolve</label></div><div className="modal-actions"><button className="table-button" onClick={() => setRuleDraft(null)}>{say(locale, '取消', 'Cancel')}</button><button className="primary" disabled={!ruleDraft.value.trim()} onClick={addRule}>{say(locale, '添加规则', 'Add rule')}</button></div></div></div>}
  </>
}
