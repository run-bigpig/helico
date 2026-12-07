import { keepProbe, probeProvider, useProviderProbes } from '../provider-probes'
import { askConfirm } from '../confirm-dialog'
import './collaboration-tables.css'
import './provider-create.css'
import { getLocale, t } from '../i18n'
import { useLayoutEffect, useId, useRef, useState, type FormEvent, type ReactNode } from 'react'
import {
  AGENT_KINDS, MODEL_PROVIDER_PRESETS, MODEL_PROVIDER_PRESET_IDS, agentDescriptor, providerUrlProblem, providerWireFor, sameModels,
  type AgentKind, type ModelProvider, type ModelProviderInput, type ModelProviderModels, type ProviderSmallJobs, type ModelProviderPreset, type ModelProviderPresetId, type ModelProviderProbe, type ProviderModel, type ProviderWire
} from '@helico/protocol'
import { perform, setSettingsOpen, useAccountsSupported, useCore } from '../core-store'
import { agentLabel } from '../labels'
import { formatTokens, pickedIds } from '../provider-model-limits'
import { blankRow, modelsOfRows, rowOf, rowProblems, withListedRows, withPastedRows, type ModelRow, type RowProblem } from '../provider-model-rows'
import { formatProviderHeaders, parseProviderHeaders } from '../provider-headers'
import { Segmented, SettingsGroup } from './SettingsControls'
import { PRESET_VENDOR } from '../provider-vendors'
import { SettingsEmptyState } from './SettingsEmptyState'
import { ChatPicker } from './ChatPicker'
import { ArrowLeftIcon, ChevronRightIcon, CloudIcon, LockIcon, PlusIcon } from './icons'

type Draft = {
  id: string | null
  name: string
  preset: ModelProviderPreset
  // The local gateway a custom provider was started from, its addresses filled in; null when none.
  template: ProviderTemplate | null
  apiKey: string
  hasKey: boolean
  // The models, one a row of the table.
  rows: readonly ModelRow[]
  // Extra request headers, one `Name: value` a line, and where small jobs go.
  headers: string
  smallJobs: ProviderSmallJobs
  defaultModel: string
  smallModel: string
  agents: AgentKind[]
  anthropicUrl: string
  anthropicAuth: 'auth_token' | 'api_key'
  chatUrl: string
  responsesUrl: string
}

// A custom provider for a gateway on this machine, addresses at its default port: not a preset, whose
// addresses are fixed, as the user may have moved the port.
const PROVIDER_TEMPLATES = ['cliproxyapi'] as const
type ProviderTemplate = (typeof PROVIDER_TEMPLATES)[number]
type Choice = ModelProviderPreset | ProviderTemplate
const CLIPROXYAPI_URL = 'http://127.0.0.1:8317'

// The most models a provider holds (ModelProvider.models).
const MODEL_LIMIT = 100

const presetName = (id: ModelProviderPresetId) => (getLocale() === 'en' ? MODEL_PROVIDER_PRESETS[id].translations.en.name : MODEL_PROVIDER_PRESETS[id].name)
const presetNotes = (id: ModelProviderPresetId) => MODEL_PROVIDER_PRESETS[id].notes.map((note) => (getLocale() === 'en' ? note.en : note.zh))

function draftOfPreset(preset: ModelProviderPreset): Draft {
  const blank = { id: null, template: null, apiKey: '', hasKey: false, anthropicUrl: '', anthropicAuth: 'auth_token' as const, chatUrl: '', responsesUrl: '', headers: '', smallJobs: 'provider' as const }
  if (preset === 'custom') return { ...blank, name: '', preset, rows: [blankRow()], defaultModel: '', smallModel: '', agents: [] }
  const entry = MODEL_PROVIDER_PRESETS[preset]
  return {
    ...blank, name: presetName(preset), preset, rows: entry.models.map(rowOf),
    defaultModel: entry.defaultModel, smallModel: entry.smallModel, agents: [...entry.agents]
  }
}

// CLIProxyAPI serves all three wires under one port and takes its key in either header; the models
// are whatever accounts it holds, so they come from its list.
function draftOfTemplate(template: ProviderTemplate): Draft {
  const draft: Draft = {
    // Its accounts are subscriptions: nothing goes to them but what an agent sends itself.
    ...draftOfPreset('custom'), name: 'CLIProxyAPI', template, smallJobs: 'off',
    anthropicUrl: CLIPROXYAPI_URL, responsesUrl: `${CLIPROXYAPI_URL}/v1`, chatUrl: `${CLIPROXYAPI_URL}/v1`
  }
  const endpoints = endpointsOf(draft)
  return { ...draft, agents: (['claude', 'codex', 'opencode'] as const).filter((agent) => providerWireFor(endpoints, agent)) }
}

const draftOfChoice = (choice: Choice): Draft => (choice === 'cliproxyapi' ? draftOfTemplate(choice) : draftOfPreset(choice))

function draftOf(provider: ModelProvider): Draft {
  return {
    id: provider.id, template: null, name: provider.name, preset: provider.preset, apiKey: '', hasKey: provider.hasKey, headers: formatProviderHeaders(provider.headers ?? {}), smallJobs: provider.smallJobs ?? 'provider',
    rows: provider.models.map(rowOf),
    defaultModel: provider.defaultModel, smallModel: provider.smallModel, agents: [...provider.agents],
    anthropicUrl: provider.anthropic?.baseUrl ?? '', anthropicAuth: provider.anthropic?.auth ?? 'auth_token',
    chatUrl: provider.openai?.chatUrl ?? '', responsesUrl: provider.openai?.responsesUrl ?? ''
  }
}

// A preset's endpoints come from its table; a custom provider's from what was typed.
function endpointsOf(draft: Draft): Pick<ModelProvider, 'anthropic' | 'openai'> {
  if (draft.preset !== 'custom') return { anthropic: MODEL_PROVIDER_PRESETS[draft.preset].anthropic, openai: MODEL_PROVIDER_PRESETS[draft.preset].openai }
  const chatUrl = draft.chatUrl.trim() || null
  const responsesUrl = draft.responsesUrl.trim() || null
  return {
    anthropic: draft.anthropicUrl.trim() ? { baseUrl: draft.anthropicUrl.trim(), auth: draft.anthropicAuth, env: {} } : null,
    openai: chatUrl || responsesUrl ? { chatUrl, responsesUrl } : null
  }
}

// The rows as models; images: whether the table sets image support (a core that keeps it).
const modelsOf = (draft: Draft, images: boolean) => modelsOfRows(draft.rows, images)

// The rows as changed, the default and small model kept where they still are among them.
function withRows(draft: Draft, rows: readonly ModelRow[]): Draft {
  const next = modelsOfRows(rows, false).map((model) => model.id)
  return { ...draft, rows, defaultModel: next.includes(draft.defaultModel) ? draft.defaultModel : next[0] ?? '', smallModel: next.includes(draft.smallModel) ? draft.smallModel : next[0] ?? '' }
}

// An older core keeps neither headers nor where small jobs go: they are sent only to one that does.
function inputOf(draft: Draft, extras: boolean, images: boolean): ModelProviderInput {
  const endpoints = endpointsOf(draft)
  return {
    ...(extras ? { headers: parseProviderHeaders(draft.headers).headers, smallJobs: draft.smallJobs } : {}),
    id: draft.id, name: draft.name.trim(), preset: draft.preset, ...(draft.preset === 'custom' ? endpoints : {}),
    models: modelsOf(draft, images), defaultModel: draft.defaultModel, smallModel: draft.smallModel,
    agents: draft.agents.filter((agent) => providerWireFor(endpoints, agent)), apiKey: draft.apiKey.trim() || null
  }
}

// Where a key would go: a kept key goes only where it was saved to go (model-providers.ts in core).
function addressesOf(draft: Draft): string {
  const { anthropic, openai } = endpointsOf(draft)
  return JSON.stringify([anthropic?.baseUrl ?? null, openai?.chatUrl ?? null, openai?.responsesUrl ?? null])
}

function urlProblems(draft: Draft): string[] {
  if (draft.preset !== 'custom') return []
  return [draft.anthropicUrl, draft.chatUrl, draft.responsesUrl].map((url) => url.trim()).filter((url) => url && providerUrlProblem(url) !== null)
}

const PLAN_CHOICES: readonly Choice[] = [...MODEL_PROVIDER_PRESET_IDS, ...PROVIDER_TEMPLATES]
const ALL_CHOICES: readonly Choice[] = ['custom', ...PLAN_CHOICES]

function PlanPicker({ value, onPick, choices = ALL_CHOICES }: { value?: Choice; onPick: (choice: Choice) => void; choices?: readonly Choice[] }) {
  return <ChatPicker appearance="model" size="field" placement="below" label={t('ModelProviderSettings.plan')}
    value={value ?? null} placeholder={t('SettingsPage.providerChoosePlan')}
    search={{ label: t('ModelProviderSettings.searchPlans'), empty: t('ModelProviderSettings.noPlans') }}
    options={choices.map((choice) => ({
      value: choice, label: choiceName(choice), description: choiceHint(choice), icon: <ChoiceMark choice={choice} />,
      suffix: choice === 'custom' || choice === 'cliproxyapi' ? undefined : verifiedText(choice)
    }))}
    onChange={(value) => { const choice = choices.find((item) => item === value); if (choice) onPick(choice) }} />
}

function ChoiceMark({ choice }: { choice: Choice }) {
  if (choice === 'custom') return <span className="provider-mark" data-vendor="custom" aria-hidden="true">+</span>
  if (choice === 'cliproxyapi') return <span className="provider-mark" data-vendor="local" aria-hidden="true">C</span>
  return <span className="provider-mark" data-vendor={PRESET_VENDOR[choice].vendor} aria-hidden="true">{PRESET_VENDOR[choice].mark}</span>
}

const choiceName = (choice: Choice) => (choice === 'custom' ? t('ModelProviderSettings.custom') : choice === 'cliproxyapi' ? 'CLIProxyAPI' : presetName(choice))
const choiceHint = (choice: Choice) => (choice === 'custom' ? t('ModelProviderSettings.customHint') : choice === 'cliproxyapi' ? t('ModelProviderSettings.cliProxyHint') : presetHost(choice))

function presetHost(preset: ModelProviderPresetId): string {
  const { anthropic, openai } = MODEL_PROVIDER_PRESETS[preset]
  const url = anthropic?.baseUrl ?? openai?.chatUrl ?? openai?.responsesUrl ?? ''
  try {
    const parsed = new URL(url)
    return `${parsed.host}${parsed.pathname.replace(/\/$/, '')}`
  } catch {
    return url
  }
}

const verifiedText = (preset: ModelProviderPresetId) => MODEL_PROVIDER_PRESETS[preset].verified !== null ? t('ModelProviderSettings.verified') : t('ModelProviderSettings.unverified')

function VerifiedBadge({ preset }: { preset: ModelProviderPresetId }) {
  const verified = MODEL_PROVIDER_PRESETS[preset].verified !== null
  return <span className="provider-badge" data-verified={verified}>{verifiedText(preset)}</span>
}

type Listing = { result: ModelProviderModels; picked: ReadonlySet<string>; filter: string }

// The models the endpoints listed, to pick from: those already in the list start picked.
function ModelListing({ listing, current, onChange, onTake }: { listing: Listing; current: readonly string[]; onChange: (next: Listing | null) => void; onTake: (taken: Listing) => void }) {
  const { result, picked, filter } = listing
  const shown = result.models.filter((model) => !filter.trim() || `${model.id} ${model.label ?? ''}`.toLowerCase().includes(filter.trim().toLowerCase()))
  const total = pickedIds(current, result.models.map((model) => model.id), picked).length
  const toggle = (id: string, on: boolean) => {
    const next = new Set(picked)
    if (on) next.add(id)
    else next.delete(id)
    onChange({ ...listing, picked: next })
  }
  return (
    <div className="provider-model-listing">
      {result.models.length > 0 && <input className="input" value={filter} onChange={(event) => onChange({ ...listing, filter: event.target.value })} placeholder={t('ModelProviderSettings.listedSearch')} aria-label={t('ModelProviderSettings.listedSearch')} autoFocus />}
      {result.models.length > 0
        ? <ul className="provider-model-listed">
          {shown.map((model) => (
            <li key={model.id}><label>
              <input type="checkbox" checked={picked.has(model.id)} onChange={(event) => toggle(model.id, event.target.checked)} />
              <span className="mono">{model.id}</span>
              {(model.label || model.contextWindow !== null) && <span className="muted">{[model.label, model.contextWindow !== null ? t('ModelProviderSettings.listedContext', { value1: formatTokens(model.contextWindow) }) : null].filter(Boolean).join(' · ')}</span>}
            </label></li>
          ))}
        </ul>
        : <p className="settings-note">{t('ModelProviderSettings.listedEmpty')}</p>}
      {result.models.length > 0 && !shown.length && <p className="settings-note" role="status">{t('ChatPicker.noMatchingModels')}</p>}
      {result.endpoints.some((endpoint) => !endpoint.ok) && (
        <ul className="provider-checks" role="status">
          {result.endpoints.map((endpoint) => (
            <li key={endpoint.wire} className="provider-check" data-ok={endpoint.ok}>
              <span>{endpoint.ok ? '✓' : '✗'} {WIRE_LABELS[endpoint.wire]}</span>
              <span className="muted">{endpoint.ok ? ` · ${t('ModelProviderSettings.listedCount', { value1: endpoint.count })}` : ` · ${endpoint.status ?? t('ModelProviderSettings.noResponse')}${endpoint.message ? ` · ${endpoint.message}` : ''}`}</span>
            </li>
          ))}
        </ul>
      )}
      <div className="plugin-actions">
        {total > MODEL_LIMIT && <span className="settings-note warning">{t('ModelProviderSettings.tooManyModels', { value1: MODEL_LIMIT })}</span>}
        <button type="button" className="button ghost" onClick={() => onChange(null)}>{t('ChatCommandSettings.cancel')}</button>
        {result.models.length > 0 && <button type="button" className="button primary" disabled={total === 0 || total > MODEL_LIMIT} onClick={() => onTake(listing)}>{t('ModelProviderSettings.listedTake', { value1: total })}</button>}
      </div>
    </div>
  )
}

const SMALL_JOBS = ['provider', 'account', 'off'] as const satisfies readonly ProviderSmallJobs[]
const SMALL_JOB_LABELS = { provider: 'ModelProviderSettings.smallJobsProvider', account: 'ModelProviderSettings.smallJobsAccount', off: 'ModelProviderSettings.smallJobsOff' } as const satisfies Record<ProviderSmallJobs, string>

const ADDRESS_LABELS = { anthropic: 'ModelProviderSettings.anthropicUrl', 'openai-responses': 'ModelProviderSettings.responsesUrl', 'openai-chat': 'ModelProviderSettings.chatUrl' } as const satisfies Record<ProviderWire, string>

// Why an agent can't be ticked: for a custom provider, the address it would need (any of those its
// descriptor takes); an agent that takes no provider, or a preset's, which has the addresses it has.
function UnservableHint({ servable, custom }: { servable: readonly AgentKind[]; custom: boolean }) {
  const unservable = AGENT_KINDS.filter((agent) => !servable.includes(agent))
  const wiresOf = (agent: AgentKind) => agentDescriptor(agent).capabilities.modelProviders
  const needs = custom ? unservable.filter((agent) => wiresOf(agent).length > 0) : []
  const never = unservable.filter((agent) => !needs.includes(agent))
  if (unservable.length === 0) return null
  return (
    <span className="chat-command-hint">
      {needs.length > 0 && <>{t('ModelProviderSettings.agentsNeed', { value1: needs.map((agent) => t('ModelProviderSettings.agentAddress', { value1: agentLabel(agent), value2: wiresOf(agent).map((wire) => t(ADDRESS_LABELS[wire])).join(t('ModelProviderSettings.or')) })).join(t('ModelProviderSettings.listSeparator')) })} </>}
      {never.length > 0 && t('ModelProviderSettings.agentsUnservable', { value1: never.map(agentLabel).join('、') })}
    </span>
  )
}

// One row of the model table. locked: a preset's list on an older core, which keeps only its ids.
function ModelRowCells({ row, problems, locked, images, focus, onChange, onRemove }: {
  row: ModelRow; problems: readonly RowProblem[]; locked: boolean; images: boolean; focus: boolean
  onChange: (patch: Partial<ModelRow>) => void; onRemove: () => void
}) {
  const name = row.id.trim() || t('ModelProviderSettings.newModel')
  const cell = (field: 'id' | 'label' | 'context' | 'output' | 'efforts', label: string, placeholder: string, mono: boolean) => (
    <div className="provider-model-cell" role="cell" data-field={field}>
      <label>
        <span className="provider-model-cell-label">{label}</span>
        <input className={`input${mono ? ' mono' : ''}`} value={row[field]} onChange={(event) => onChange({ [field]: event.target.value })} placeholder={placeholder} spellCheck={false}
          aria-label={field === 'id' ? label : `${name} ${label}`} aria-invalid={problems.includes(field) || (field === 'id' && problems.includes('duplicate'))} disabled={locked} autoFocus={field === 'id' && focus} />
      </label>
    </div>
  )
  return (
    <div className="provider-model-row" role="row">
      {cell('id', t('ModelProviderSettings.modelId'), 'model-id', true)}
      {cell('label', t('ModelProviderSettings.modelLabel'), '', false)}
      {cell('context', t('ModelProviderSettings.limitContext'), t('ModelProviderSettings.limitUnknown'), true)}
      {cell('output', t('ModelProviderSettings.limitOutput'), t('ModelProviderSettings.limitUnknown'), true)}
      {cell('efforts', t('ModelProviderSettings.efforts'), 'low, high', true)}
      {images && <div role="cell"><label className="provider-model-images">
        <input type="checkbox" checked={row.images} disabled={locked} onChange={(event) => onChange({ images: event.target.checked })} aria-label={`${name} ${t('ModelProviderSettings.images')}`} />
        <span className="provider-model-cell-label">{t('ModelProviderSettings.images')}</span>
      </label></div>}
      <div role="cell" className="provider-model-remove-cell"><button type="button" className="icon-button provider-model-remove" disabled={locked} onClick={onRemove} aria-label={`${t('ModelProviderSettings.removeModel')} ${name}`}>×</button></div>
    </div>
  )
}

const SETUP_TABS = ['connection', 'models', 'agents'] as const
type SetupTab = (typeof SETUP_TABS)[number]
const SETUP_LABELS = { connection: 'SettingsPage.connection', models: 'ModelProviderSettings.models', agents: 'ModelProviderSettings.availableTo' } as const

function ProviderForm({ initial, onDone }: { initial: Draft; onDone: (saved: ModelProvider | null, retest?: boolean) => void }) {
  const creating = initial.id === null
  const [tab, setTab] = useState<SetupTab>('connection')
  const tabId = useId()
  const [saveFailed, setSaveFailed] = useState(false)
  const [draft, setDraft] = useState(initial)
  const [saving, setSaving] = useState(false)
  const [listing, setListing] = useState<Listing | 'running' | null>(null)
  const request = useRef(0)
  const canList = useCore((s) => s.rpc?.features.includes('model-provider-models') ?? false)
  const canExtras = useCore((s) => s.rpc?.features.includes('model-provider-headers') ?? false)
  const canImages = useCore((s) => s.rpc?.features.includes('provider-model-images') ?? false)
  const [pasting, setPasting] = useState<string | null>(null)
  const [focusKey, setFocusKey] = useState<string | null>(null)
  const authId = useId()
  const keyHintId = useId()
  const modelsId = useId()
  const form = useRef<HTMLFormElement>(null)
  useLayoutEffect(() => {
    if (!creating) return
    const input = initial.name ? 'input[type="password"]' : 'input[name="providerName"]'
    form.current?.querySelector<HTMLInputElement>(input)?.focus({ preventScroll: true })
  }, [creating, initial])
  useLayoutEffect(() => { form.current?.closest('.settings-content')?.scrollTo({ top: 0 }) }, [])
  const set = (patch: Partial<Draft>) => setDraft((current) => ({ ...current, ...patch }))
  const resetListing = () => {
    request.current++
    setListing(null)
  }
  const setConnection = (patch: Partial<Draft>) => { resetListing(); set(patch) }
  const endpoints = endpointsOf(draft)
  const models = modelsOf(draft, canImages)
  const ids = models.map((model) => model.id)
  const modelOptions = models.map((model) => ({ value: model.id, label: model.label || model.id, description: model.label && model.label !== model.id ? model.id : undefined }))
  const servable = AGENT_KINDS.filter((agent) => providerWireFor(endpoints, agent))
  const badUrls = urlProblems(draft)
  const presetId = draft.preset === 'custom' ? null : draft.preset
  const preset = presetId ? MODEL_PROVIDER_PRESETS[presetId] : null
  // Saved as the preset's own list, core keeps it following the preset (model-providers.ts).
  const followsPreset = preset !== null && sameModels(models, preset.models)
  // An older core keeps a preset's list by its ids alone, and would drop what is edited there.
  const locked = preset !== null && !canList
  const problems = rowProblems(draft.rows)
  const hasEndpoint = Boolean(endpoints.anthropic || endpoints.openai)
  const moved = draft.id !== null && addressesOf(draft) !== addressesOf(initial)
  const { headers: typedHeaders, bad: badHeaders } = parseProviderHeaders(draft.headers)
  const keyReady = Boolean(draft.apiKey.trim() || (draft.hasKey && !moved))
  const selectedAgents = draft.agents.filter((agent) => servable.includes(agent))
  const missingField = (): { tab: SetupTab; action: string; selector: string } | null => {
    const fill = (field: string) => t('ModelProviderSettings.fillField', { field })
    const check = (field: string) => t('ModelProviderSettings.checkField', { field })
    if (!draft.name.trim()) return { tab: 'connection', action: fill(t('ChatCommandSettings.name')), selector: 'input[name="providerName"]' }
    if (!keyReady) return { tab: 'connection', action: fill('API Key'), selector: 'input[type="password"]' }
    if (badUrls.length) return { tab: 'connection', action: check(t('ModelProviderSettings.addresses')), selector: 'input[aria-invalid="true"]' }
    if (!hasEndpoint) return { tab: 'connection', action: fill(t('ModelProviderSettings.addresses')), selector: 'input[name="anthropicUrl"]' }
    if (problems.size) return { tab: 'models', action: check(t('ModelProviderSettings.models')), selector: 'input[aria-invalid="true"]' }
    if (!ids.length) return { tab: 'models', action: t('ModelProviderSettings.addModel'), selector: '.provider-model-cell input, .provider-model-actions button' }
    if (ids.length > MODEL_LIMIT) return { tab: 'models', action: t('ModelProviderSettings.tooManyModels', { value1: MODEL_LIMIT }), selector: '.provider-model-remove' }
    if (!ids.includes(draft.defaultModel)) return { tab: 'models', action: check(t('ModelProviderSettings.defaultModel')), selector: '.provider-model-pickers button' }
    if (!ids.includes(draft.smallModel)) return { tab: 'models', action: check(t('ModelProviderSettings.smallModel')), selector: '.provider-model-pickers > :last-child button' }
    if (!selectedAgents.length) return { tab: 'agents', action: t('AutoInvestigation.chooseAgent'), selector: 'input[type="checkbox"]:enabled' }
    if (canExtras && badHeaders.length) return { tab: 'connection', action: check(t('ModelProviderSettings.headers')), selector: '.provider-form-advanced textarea' }
    return null
  }
  const missing = missingField()
  const ready = !missing
  const canFetch = canList && hasEndpoint && badUrls.length === 0 && keyReady && listing !== 'running'

  const pick = (next: Choice) => {
    resetListing()
    setPasting(null)
    setFocusKey(null)
    setTab('connection')
    setSaveFailed(false)
    setDraft(draftOfChoice(next))
  }
  const setRows = (update: (rows: readonly ModelRow[]) => readonly ModelRow[]) => setDraft((current) => withRows(current, update(current.rows)))
  const setCell = (key: string, patch: Partial<ModelRow>) => setRows((rows) => rows.map((row) => (row.key === key ? { ...row, ...patch } : row)))
  const addRow = () => { const row = blankRow(); setFocusKey(row.key); setRows((rows) => [...rows, row]) }
  // The preset's models whole, their contexts and efforts too.
  const restorePreset = (entry: NonNullable<typeof preset>) => setRows(() => entry.models.map(rowOf))
  const fetchModels = async () => {
    const version = ++request.current
    setListing('running')
    const result = await perform((rpc) => rpc.call('modelProviders.fetchModels', { id: draft.id, preset: draft.preset, ...endpoints, apiKey: draft.apiKey.trim() || null, ...(canExtras ? { headers: typedHeaders } : {}) }))
    if (version !== request.current) return
    setListing(result ? { result, picked: new Set(result.models.filter((model) => ids.includes(model.id)).map((model) => model.id)), filter: '' } : null)
  }
  const takeListed = (taken: Listing) => {
    setDraft((current) => {
      // What the endpoint tells fills a cell left empty, never one typed.
      return withRows(current, withListedRows(current.rows, taken.result.models, taken.picked))
    })
    setListing(null)
  }
  const save = async (event?: FormEvent) => {
    event?.preventDefault()
    if (!ready || saving) return
    setSaveFailed(false)
    setSaving(true)
    const saved = await perform((rpc) => rpc.call('modelProviders.save', inputOf(draft, canExtras, canImages)))
    setSaving(false)
    // Tested again only where a test could answer differently: each test is requests the provider sees.
    const retest = draft.id === null || Boolean(draft.apiKey.trim()) || addressesOf(draft) !== addressesOf(initial) || draft.anthropicAuth !== initial.anthropicAuth
      || draft.defaultModel !== initial.defaultModel || draft.smallModel !== initial.smallModel || draft.headers !== initial.headers || draft.smallJobs !== initial.smallJobs
    if (saved) onDone(saved, retest)
    else setSaveFailed(true)
  }

  useLayoutEffect(() => { form.current?.querySelector('.provider-section-body')?.scrollTo({ top: 0 }) }, [tab, draft.preset, draft.template])

  const panel = (section: SetupTab, children: ReactNode) => creating
    ? <div role="tabpanel" hidden={tab !== section} id={tabId + '-panel-' + section} aria-labelledby={tabId + '-' + section}>{children}</div>
    : children
  const showMissing = () => {
    if (!missing) return
    setTab(missing.tab)
    requestAnimationFrame(() => {
      const area = form.current?.querySelector('[role="tabpanel"]:not([hidden])')
      const field = area?.querySelector<HTMLElement>(missing.selector)
      const disclosure = field?.closest('details')
      if (disclosure) disclosure.open = true
      field?.focus()
    })
  }
  const presetInfo = preset && (
    <div className="chat-command-field">
      <ProviderEndpoints {...preset} />
      {preset.verified === null && <span className="chat-command-hint">{t('ModelProviderSettings.unverifiedHint')}</span>}
      {presetId && presetNotes(presetId).map((note) => <span key={note} className="chat-command-hint">{note}</span>)}
    </div>
  )
  const presetAddresses = creating ? (
    <details key={presetId} className="provider-preset-info">
      <summary>{t('ModelProviderSettings.addresses')}{presetId && <span>{presetHost(presetId).split('/')[0]}</span>}</summary>
      {presetInfo}
    </details>
  ) : <div className="chat-command-field"><span>{t('ModelProviderSettings.addresses')}</span>{presetInfo}</div>
  const advanced = canExtras && (
    <details className="settings-disclosure provider-form-advanced">
      <summary>{t('ModelProviderSettings.advanced')}{badHeaders.length > 0 && <span className="warning"> · {t('ModelProviderSettings.headersInvalid', { value1: badHeaders.map((each) => each.line).join('、') })}</span>}</summary>
      <div className="provider-form-fields">
        <label className="chat-command-field">
          <span>{t('ModelProviderSettings.smallJobs')}</span>
          <select className="input" value={draft.smallJobs} onChange={(event) => { const value = SMALL_JOBS.find((each) => each === event.target.value); if (value) set({ smallJobs: value }) }}>
            {SMALL_JOBS.map((value) => <option key={value} value={value}>{t(SMALL_JOB_LABELS[value])}</option>)}
          </select>
          <span className="chat-command-hint">{t('ModelProviderSettings.smallJobsHint')}</span>
        </label>
        <label className="chat-command-field">
          <span>{t('ModelProviderSettings.headers')}</span>
          <textarea className="input mono mcp-args" rows={3} value={draft.headers} onChange={(event) => setConnection({ headers: event.target.value })} spellCheck={false} placeholder="User-Agent: my-client/1.0" aria-invalid={badHeaders.length > 0} />
          <span className="chat-command-hint">{badHeaders.length
            ? <span className="warning">{t('ModelProviderSettings.headersInvalid', { value1: badHeaders.map((each) => each.line).join('、') })}</span>
            : t('ModelProviderSettings.headersHint')}</span>
        </label>
      </div>
    </details>
  )

  const modelFields = (
    <div className="chat-command-field provider-model-fields">
      <div className="provider-models-head">
        <span id={modelsId}>{t('ModelProviderSettings.models')}</span>
        {canList && <button type="button" className="link-button" disabled={!canFetch} onClick={() => void fetchModels()}>{listing === 'running' ? t('ModelProviderSettings.fetchingModels') : t('ModelProviderSettings.fetchModels')}</button>}
      </div>
      {canList && !canFetch && listing !== 'running' && <span className="chat-command-hint">{t('ModelProviderSettings.fetchModelsNeeds')}</span>}
      {listing && listing !== 'running' && <ModelListing listing={listing} current={ids} onChange={setListing} onTake={takeListed} />}
      <div className="provider-model-table" role="table" aria-labelledby={modelsId} data-images={canImages}>
        <div className="provider-model-row provider-model-row-head" role="row">
          {[t('ModelProviderSettings.modelId'), t('ModelProviderSettings.modelLabel'), t('ModelProviderSettings.limitContext'), t('ModelProviderSettings.limitOutput'), t('ModelProviderSettings.efforts'), ...(canImages ? [t('ModelProviderSettings.images')] : [])].map((title) => <span key={title} role="columnheader">{title}</span>)}
          <span role="columnheader" aria-label={t('ModelProviderSettings.removeModel')} />
        </div>
        {draft.rows.map((row) => <ModelRowCells key={row.key} row={row} problems={problems.get(row.key) ?? []} locked={locked} images={canImages} focus={row.key === focusKey}
          onChange={(patch) => setCell(row.key, patch)} onRemove={() => setRows((rows) => rows.filter((each) => each.key !== row.key))} />)}
      </div>
      <div className="provider-model-actions">
        <button type="button" className="button" disabled={locked} onClick={addRow}><PlusIcon />{t('ModelProviderSettings.addModel')}</button>
        <button type="button" className="link-button" disabled={locked} onClick={() => setPasting(pasting === null ? '' : null)}>{t('ModelProviderSettings.pasteModels')}</button>
        {preset && (followsPreset
          ? <span className="chat-command-hint">{t('ModelProviderSettings.modelsFollowPreset')}</span>
          : <button type="button" className="link-button" onClick={() => restorePreset(preset)}>{t('ModelProviderSettings.restorePresetModels')}</button>)}
      </div>
      {pasting !== null && (
        <div className="provider-model-paste">
          <textarea className="input mono mcp-args" rows={4} value={pasting} onChange={(event) => setPasting(event.target.value)} placeholder={t('ModelProviderSettings.pasteHint')} aria-label={t('ModelProviderSettings.pasteModels')} spellCheck={false} autoFocus />
          <div className="plugin-actions">
            <button type="button" className="button ghost" onClick={() => setPasting(null)}>{t('ChatCommandSettings.cancel')}</button>
            <button type="button" className="button primary" disabled={!pasting.trim()} onClick={() => { const text = pasting; setRows((rows) => withPastedRows(rows, text)); setPasting(null) }}>{t('ModelProviderSettings.pasteAdd')}</button>
          </div>
        </div>
      )}
      <span className="chat-command-hint">
        {problems.size > 0 ? <span className="warning">{t('ModelProviderSettings.rowsInvalid')}</span> : t('ModelProviderSettings.modelsHint')}
        {ids.length > MODEL_LIMIT && <span className="warning"> {t('ModelProviderSettings.tooManyModels', { value1: MODEL_LIMIT })}</span>}
      </span>
    </div>
  )
  const defaultPickers = (
    <div className="provider-model-pickers">
      <div className="chat-command-field">
        <span>{t('ModelProviderSettings.defaultModel')}</span>
        <ChatPicker appearance="model" size="field" placement="below" label={t('ModelProviderSettings.defaultModel')}
          value={draft.defaultModel} placeholder={t('ChatPicker.defaultModel')} disabled={ids.length === 0}
          options={modelOptions} showDescriptions={false}
          search={ids.length > 7 ? { label: t('ChatPicker.searchModels'), empty: t('ChatPicker.noMatchingModels') } : undefined}
          onChange={(value) => set({ defaultModel: value })} />
      </div>
      <div className="chat-command-field">
        <span>{t('ModelProviderSettings.smallModel')}</span>
        <ChatPicker appearance="model" size="field" placement="below" label={t('ModelProviderSettings.smallModel')}
          value={draft.smallModel} placeholder={t('ChatPicker.defaultModel')} disabled={ids.length === 0}
          options={modelOptions} showDescriptions={false}
          search={ids.length > 7 ? { label: t('ChatPicker.searchModels'), empty: t('ChatPicker.noMatchingModels') } : undefined}
          onChange={(value) => set({ smallModel: value })} />
        {(!canExtras || draft.smallJobs === 'provider') && <span className="chat-command-hint">{t('ModelProviderSettings.smallModelHint')}</span>}
      </div>
    </div>
  )

  return (
    <form ref={form} className="chat-command-form provider-settings-form" data-creating={creating || undefined} onSubmit={(event) => void save(event)}>
      <fieldset className="provider-form-body" disabled={saving}>
        <div className="settings-section-toolbar provider-form-heading">
          <div>
            <button type="button" className="link-button" onClick={() => onDone(null)}><ArrowLeftIcon />{t('SettingsPage.backToProviders')}</button>
            {creating ? <h2>{t('ModelProviderSettings.add')}</h2> : <h3>{draft.name || t('ModelProviderSettings.custom')}{presetId && <VerifiedBadge preset={presetId} />}</h3>}
          </div>
          {draft.id === null && (
            <div className="chat-command-field provider-plan-switcher">
              <span>{t('ModelProviderSettings.plan')}</span>
              <PlanPicker value={draft.template ?? draft.preset} onPick={pick} />
            </div>
          )}
        </div>
        {creating && <div className="provider-setup-tabs" role="tablist" aria-label={t('ModelProviderSettings.add')}>
          {SETUP_TABS.map((section, index) => <button type="button" key={section} id={tabId + '-' + section} role="tab" aria-selected={tab === section}
            aria-controls={tabId + '-panel-' + section} tabIndex={tab === section ? 0 : -1} onClick={() => setTab(section)}
            onKeyDown={(event) => {
              const next = { ArrowRight: (index + 1) % SETUP_TABS.length, ArrowLeft: (index + SETUP_TABS.length - 1) % SETUP_TABS.length, Home: 0, End: SETUP_TABS.length - 1 }[event.key]
              if (next === undefined) return
              event.preventDefault()
              const button = event.currentTarget.parentElement?.querySelectorAll<HTMLButtonElement>('[role="tab"]')[next]
              button?.focus()
              button?.click()
            }}>
            {t(SETUP_LABELS[section])}{section !== 'connection' && <span>{section === 'models' ? ids.length : selectedAgents.length}</span>}
          </button>)}
        </div>}
        <div className="provider-section-body">
          {panel('connection', <>
            <SettingsGroup title={t('ModelProviderSettings.connection')}>
              <div className="provider-form-fields">
                <div className="provider-identity-fields">
                  <label className="chat-command-field">
                    <span>{t('ChatCommandSettings.name')}</span>
                    <input className="input" name="providerName" value={draft.name} onChange={(event) => set({ name: event.target.value })} maxLength={60} autoFocus={draft.id !== null} />
                  </label>
                  <label className="chat-command-field">
                    <span className="provider-key-title">API Key{creating && preset && <a className="provider-link" href={preset.keyUrl} target="_blank" rel="noreferrer">{t('ModelProviderSettings.getKey')}</a>}</span>
                    <input className="input mono" aria-label="API Key" aria-describedby={keyHintId} type="password" autoComplete="new-password" value={draft.apiKey} onChange={(event) => setConnection({ apiKey: event.target.value })}
                      placeholder={draft.hasKey && !moved ? t('McpSettingsSection.alreadySetLeaveEmptyToKeep') : creating ? t('ModelProviderSettings.enterKey') : ''} />
                    <span id={keyHintId} className="chat-command-hint provider-key-hint">
                      {creating && <LockIcon />}
                      {draft.hasKey && moved && !draft.apiKey.trim() && <span className="warning">{t('ModelProviderSettings.keyAgain')} </span>}
                      {t('ModelProviderSettings.keyHint')}
                      {!creating && preset && <> <a className="provider-link" href={preset.keyUrl} target="_blank" rel="noreferrer">{t('ModelProviderSettings.getKey')}</a></>}
                    </span>
                  </label>
                </div>
                {preset ? presetAddresses : (
                  <div className="provider-custom-endpoints">
                    {creating && <h4>{t('ModelProviderSettings.protocolAddresses')}</h4>}
                    <label className="chat-command-field">
                      <span>{t('ModelProviderSettings.anthropicUrl')}</span>
                      <input className="input mono" name="anthropicUrl" aria-invalid={badUrls.includes(draft.anthropicUrl.trim())} value={draft.anthropicUrl} onChange={(event) => setConnection({ anthropicUrl: event.target.value })} placeholder="https://api.example.com/anthropic" spellCheck={false} />
                      <span className="chat-command-hint">{badUrls.includes(draft.anthropicUrl.trim()) ? t('ModelProviderSettings.badUrl') : t('ModelProviderSettings.anthropicUrlHint')}</span>
                    </label>
                    {draft.anthropicUrl.trim() && (
                      <div className="chat-command-field">
                        <span id={authId}>{t('ModelProviderSettings.keyHeader')}</span>
                        <Segmented labelId={authId} value={draft.anthropicAuth} options={[{ value: 'auth_token', label: 'Authorization: Bearer' }, { value: 'api_key', label: 'x-api-key' }]} onChange={(anthropicAuth) => setConnection({ anthropicAuth })} />
                      </div>
                    )}
                    <label className="chat-command-field provider-openai-url">
                      <span>{t('ModelProviderSettings.responsesUrl')}</span>
                      <input className="input mono" name="responsesUrl" aria-invalid={badUrls.includes(draft.responsesUrl.trim())} value={draft.responsesUrl} onChange={(event) => setConnection({ responsesUrl: event.target.value })} placeholder="https://api.example.com/v1" spellCheck={false} />
                      {badUrls.includes(draft.responsesUrl.trim()) && <span className="chat-command-hint warning">{t('ModelProviderSettings.badUrl')}</span>}
                    </label>
                    <label className="chat-command-field">
                      <span>{t('ModelProviderSettings.chatUrl')}</span>
                      <input className="input mono" name="chatUrl" aria-invalid={badUrls.includes(draft.chatUrl.trim())} value={draft.chatUrl} onChange={(event) => setConnection({ chatUrl: event.target.value })} placeholder="https://api.example.com/v1" spellCheck={false} />
                      <span className="chat-command-hint">{badUrls.includes(draft.chatUrl.trim()) ? t('ModelProviderSettings.badUrl') : t('ModelProviderSettings.openaiUrlHint')}</span>
                    </label>
                  </div>
                )}
                {draft.template === 'cliproxyapi' && <p className="settings-note">{t('ModelProviderSettings.cliProxyNote')}</p>}
              </div>
            </SettingsGroup>
            {creating && advanced}
          </>)}
          {panel('models', <SettingsGroup title={t('ModelProviderSettings.modelsAndDefaults')}>
            <div className="provider-form-fields">
              {creating && preset && defaultPickers}
              {creating && preset ? <details className="provider-catalog" key={presetId}>
                <summary>{t('ModelProviderSettings.editCatalog')}<span>{ids.length}</span></summary>
                {modelFields}
              </details> : modelFields}
              {(!creating || !preset) && defaultPickers}
            </div>
          </SettingsGroup>)}
          {panel('agents', <SettingsGroup title={t('ModelProviderSettings.agents')}>
            <div className="provider-form-fields">
              <div className="chat-command-field">
                <span className="mcp-agents">
                  {(creating ? servable : AGENT_KINDS).map((agent) => (
                    <label key={agent} className="mcp-agent">
                      <input type="checkbox" disabled={!servable.includes(agent)} checked={draft.agents.includes(agent) && servable.includes(agent)}
                        onChange={(event) => set({ agents: event.target.checked ? [...draft.agents, agent] : draft.agents.filter((each) => each !== agent) })} />
                      {agentLabel(agent)}
                    </label>
                  ))}
                </span>
                {creating && servable.length === 0 && <p className="settings-note">{t('ModelProviderSettings.endpointForAgents')}</p>}
                {creating && servable.length > 0 && servable.length < AGENT_KINDS.length
                  ? <details className="provider-compatibility"><summary>{t('ModelProviderSettings.compatibility')}</summary><UnservableHint servable={servable} custom={draft.preset === 'custom'} /></details>
                  : <UnservableHint servable={servable} custom={draft.preset === 'custom'} />}
              </div>
            </div>
          </SettingsGroup>)}
          {!creating && advanced}
        </div>
      </fieldset>
      <div className="chat-command-actions provider-form-footer">
        {creating && (missing
          ? <button type="button" className="provider-missing" disabled={saving} onClick={showMissing}>{missing.action}<ChevronRightIcon /></button>
          : <span className="provider-save-summary" title={draft.defaultModel}>{t('ModelProviderSettings.defaultModel')} · {draft.defaultModel}</span>)}
        {saveFailed && creating && <span role="alert" className="warning">{t('McpSettingsSection.saveFailed')}</span>}
        <button type="button" className="button ghost" disabled={saving} onClick={() => onDone(null)}>{t('ChatCommandSettings.cancel')}</button>
        <button type="submit" className="button primary" disabled={!ready || saving}>{saving ? t('McpSettingsSection.saving') : t('McpSettingsSection.saveAndTest')}</button>
      </div>
    </form>
  )
}

const WIRE_LABELS: Record<ProviderWire, string> = { anthropic: 'Anthropic', 'openai-responses': 'Responses', 'openai-chat': 'Chat Completions' }

function ProviderEndpoints({ anthropic, openai }: Pick<ModelProvider, 'anthropic' | 'openai'>) {
  return <ul className="provider-endpoints" aria-label={t('ModelProviderSettings.addresses')}>
    {anthropic && <li><span>Anthropic</span><code>{anthropic.baseUrl}</code></li>}
    {openai?.responsesUrl && <li><span>Responses</span><code>{openai.responsesUrl}</code></li>}
    {openai?.chatUrl && <li><span>Chat Completions</span><code>{openai.chatUrl}</code></li>}
  </ul>
}

function ProbeResult({ probe }: { probe: ModelProviderProbe | 'running' }) {
  if (probe === 'running') return <p className="settings-status" role="status">{t('ModelProviderSettings.testing')}</p>
  return (
    <ul className="provider-checks" role="status">
      {probe.checks.map((check) => (
        <li key={`${check.wire}/${check.model}`} className="provider-check provider-probe-line" data-ok={check.ok}>
          <span>{check.ok ? '✓' : '✗'} {WIRE_LABELS[check.wire]}</span>
          <span className="mono">{check.model}</span>
          {check.ok ? check.latencyMs != null && <span className="provider-latency">{check.latencyMs} ms</span>
            : <span className="provider-error">{check.status ?? t('ModelProviderSettings.noResponse')}{check.message && ` · ${check.message}`}</span>}
        </li>
      ))}
      {!probe.ok && <li className="settings-note">{t('ModelProviderSettings.probeFailedHint')}</li>}
    </ul>
  )
}

function ProviderRow({ provider, probe, onProbe, onEdit }: { provider: ModelProvider; probe: ModelProviderProbe | 'running' | undefined; onProbe: () => void; onEdit: () => void }) {
  const [expanded, setExpanded] = useState<boolean | null>(null)
  const [busy, setBusy] = useState(false)
  const panelId = useId()
  const open = expanded ?? Boolean(probe && probe !== 'running' && !probe.ok)
  const preset = provider.preset === 'custom' ? null : provider.preset
  const state = !provider.hasKey ? 'warning' : !probe || probe === 'running' ? 'pending' : probe.ok ? 'ok' : 'error'
  const status = !provider.hasKey ? t('ModelProviderSettings.noKey') : probe === 'running' ? t('ModelProviderSettings.running')
    : probe ? (probe.ok ? t('SettingsPage.providerTested') : t('SettingsPage.providerTestFailed')) : t('SettingsPage.providerUntested')
  const remove = async () => {
    const confirmed = await askConfirm({ message: t('ModelProviderSettings.removeNamed', { name: provider.name }) + ' ' + t('ModelProviderSettings.removeWarning'), confirm: t('ChatCommandSettings.delete'), danger: true })
    if (!confirmed) return
    setBusy(true)
    try { await perform((rpc) => rpc.call('modelProviders.remove', { id: provider.id })) } finally { setBusy(false) }
  }
  return <>
    <tr className="collab-row provider-entry">
      <th scope="row">
        <button type="button" className="collab-choice provider-toggle" aria-expanded={open} aria-controls={panelId}
          aria-label={t('ModelProviderSettings.providerDetails', { name: provider.name })} onClick={() => setExpanded(!open)}>
          <ChevronRightIcon /><ChoiceMark choice={provider.preset} />
          <span className="collab-copy"><strong>{provider.name}</strong><small className="mono" title={provider.defaultModel}>{provider.defaultModel}</small></span>
        </button>
      </th>
      <td><span className="collab-cell-label">{t('ModelProviderSettings.availableTo')}</span>{provider.agents.map(agentLabel).join(t('ModelProviderSettings.listSeparator')) || '—'}</td>
      <td><span className="settings-state-pill" role="status" data-state={state}>{status}</span></td>
      <td className="collab-actions-cell"><div className="provider-entry-actions settings-inline-actions">
        <button type="button" className="button" disabled={busy || probe === 'running' || !provider.hasKey} onClick={() => { setExpanded(true); onProbe() }}>{t('McpSettingsSection.testConnection')}</button>
        <button type="button" className="button ghost" disabled={busy} onClick={onEdit}>{t('chatTools.edit')}</button>
      </div></td>
    </tr>
    <tr className="provider-detail" hidden={!open} id={panelId}>
      <td colSpan={4}><div className="provider-entry-panel">
        <ProviderEndpoints {...provider} />
        {probe && <ProbeResult probe={probe} />}
        <div className="provider-entry-tools">
          {preset && <span>{presetNotes(preset)[0]} <a className="provider-link" href={MODEL_PROVIDER_PRESETS[preset].consoleUrl} target="_blank" rel="noreferrer">{t('ModelProviderSettings.console')}</a></span>}
          <button type="button" className="button ghost" disabled={busy} onClick={() => void remove()}>{t('ChatCommandSettings.delete')}</button>
        </div>
      </div></td>
    </tr>
  </>
}

// Third-party coding plans an agent can be started on in place of its own account. Nothing goes into
// the agents' own configuration; the key stays in helico's credentials.
export function ModelProviderSettings() {
  const connected = useCore((s) => s.connection === 'connected')
  const providers = useCore((s) => s.modelProviders)
  const [draft, setDraft] = useState<Draft | null>(null)
  const accountsSupported = useAccountsSupported()
  const probes = useProviderProbes((state) => state.probes)

  if (!connected) return <SettingsEmptyState icon={<CloudIcon />} title={t('SettingsPage.providersDisconnected')}>{t('ChatCommandSettings.connectToHelicoCoreToView')}</SettingsEmptyState>
  if (draft) return <ProviderForm key={draft.id ?? 'new'} initial={draft} onDone={(saved, retest) => { setDraft(null); if (saved && retest) void probeProvider(saved.id); else if (saved) keepProbe(saved.id, saved.revision - 1, saved.revision) }} />
  return (
    <div className="provider-settings">
      {providers.length === 0 ? <>
        <SettingsEmptyState icon={<CloudIcon />} title={t('SettingsPage.providerGetStarted')} actions={<>
          <PlanPicker choices={PLAN_CHOICES} onPick={(choice) => setDraft(draftOfChoice(choice))} />
          <button type="button" className="button" onClick={() => setDraft(draftOfPreset('custom'))}><PlusIcon />{t('SettingsPage.providerCustomAdd')}</button>
        </>}>{t('SettingsPage.providerEmptyHint')}</SettingsEmptyState>
        <div className="provider-account-alternative"><h3>{t('SettingsPage.providerAccountAlternative')}</h3><p>{t('SettingsPage.providerAccountHint')}</p>{accountsSupported && <button type="button" className="link-button" onClick={() => setSettingsOpen(true, 'accounts')}>{t('AgentAccounts.manage')}<ChevronRightIcon /></button>}</div>
      </> : <>
        <div className="settings-section-toolbar"><h3>{t('ModelProviderSettings.configured', { count: providers.length })}</h3><button type="button" className="button primary" onClick={() => setDraft(draftOfPreset(MODEL_PROVIDER_PRESET_IDS[0]))}><PlusIcon />{t('ModelProviderSettings.add')}</button></div>
        <div className="collab-table-wrap provider-directory"><table className="collab-table" aria-label={t('SettingsPage.modelProviders')}>
          <thead><tr><th scope="col">{t('ProviderPicker.provider')}</th><th scope="col">{t('ModelProviderSettings.availableTo')}</th><th scope="col">{t('BrowserActions.status')}</th><th scope="col" className="collab-actions-heading">{t('Collaboration.actions')}</th></tr></thead>
          <tbody>{providers.map((provider) => <ProviderRow key={provider.id} provider={provider} probe={probes[provider.id]?.revision === provider.revision ? probes[provider.id]?.result : undefined} onProbe={() => void probeProvider(provider.id)} onEdit={() => setDraft(draftOf(provider))} />)}
          </tbody></table></div>
        <p className="settings-note">{t('ModelProviderSettings.intro')}</p>
      </>}
    </div>
  )
}
