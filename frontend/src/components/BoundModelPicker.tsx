import { useEffect, useMemo, useState } from 'react'
import { accountsSupported, activeAccount, type AgentKind, type AgentModelBinding, type ChatCatalog, type ChatModel, type RpcConnection } from '@helico/protocol'
import { accountName } from '../agent-accounts'
import { useCore } from '../core-store'
import { t } from '../i18n'
import { catalogKey, servingProviders } from '../model-provider-choice'
import { effortLabel } from '../chat-option-labels'
import { ChatModelPicker, modelMeta, type ModelOption, type PickerSize } from './ChatPicker'

const defaultChoice = 'default'
const knownCatalogs = new WeakMap<RpcConnection, Record<string, ChatCatalog | null>>()

type ModelSource = { id: string | null; name: string; key: string; account?: string }
type Entry = { source: ModelSource; model: ChatModel }

export function BoundModelPicker({ agent, binding, onChange, size, disabled, settingDefault, allowProvider = true, placement, legacyProvider, legacyAccount, selectedAccount, allowAccounts = false, separateEffort = false, reportedModel }: {
  agent: AgentKind
  binding: AgentModelBinding | null
  onChange: (binding: AgentModelBinding | null, account?: string) => void | Promise<unknown>
  size?: PickerSize
  disabled?: boolean
  settingDefault?: boolean
  allowProvider?: boolean
  placement?: 'above' | 'below'
  legacyProvider?: string | null
  legacyAccount?: string | null
  selectedAccount?: string | null
  allowAccounts?: boolean
  separateEffort?: boolean
  reportedModel?: { label?: string; effort: string | null }
}) {
  const rpc = useCore((s) => s.rpc)
  const providers = useCore((s) => s.modelProviders)
  const accounts = useCore((s) => s.accounts)
  const defaultModel = accounts?.defaultModels?.[agent]
  const legacyAccountEntry = accounts?.accounts.find((account) => account.agent === agent && account.id === legacyAccount)
  const activeId = activeAccount(accounts, agent)
  const active = accounts?.accounts.find((account) => account.agent === agent && account.id === activeId)
  const nativeName = active ? accountName(active) : t(accountsSupported(agent) ? 'AccountPicker.label' : 'AgentModelBinding.native')
  const pinAccounts = allowAccounts && Boolean(rpc?.features.includes('account-model-catalog')) && accountsSupported(agent)
  const signedOutSelection = accounts?.accounts.find((account) => account.agent === agent && account.id === selectedAccount && !account.signedIn)?.id
  const [catalogs, setCatalogs] = useState<Record<string, ChatCatalog | null>>(() => rpc ? knownCatalogs.get(rpc) ?? {} : {})
  const sources = useMemo<[ModelSource, ...ModelSource[]]>(() => [
    { id: null, name: nativeName, key: `${agent}/${activeId}`, account: pinAccounts ? activeId : undefined },
    ...(pinAccounts ? (accounts?.accounts ?? []).filter((account) => account.agent === agent && account.id !== activeId && (account.signedIn || account.id === signedOutSelection))
      .map((account) => ({ id: null, name: accountName(account), key: `${agent}/${account.id}`, account: account.id })) : []),
    ...(allowProvider ? servingProviders(providers, agent).map((provider) => ({ id: provider.id, name: provider.name, key: catalogKey(agent, provider) })) : [])
  ], [agent, activeId, accounts, signedOutSelection, nativeName, pinAccounts, providers, allowProvider])

  useEffect(() => {
    if (!rpc) return
    let active = true
    for (const source of sources) {
      void rpc.call('conversations.chatCatalog', { agent, ...(source.id ? { modelProvider: source.id } : source.account ? { account: source.account } : {}) })
        .catch(() => null).then((catalog) => {
          if (!active) return
          // The composer remounts after the first send. Keep names available while it refreshes.
          knownCatalogs.set(rpc, { ...knownCatalogs.get(rpc), [source.key]: catalog })
          setCatalogs((current) => ({ ...current, [source.key]: catalog }))
        })
    }
    return () => { active = false }
  }, [agent, rpc, sources])

  const entries = new Map<string, Entry>()
  const options: ModelOption[] = []
  for (const source of sources) {
    for (const model of catalogs[source.key]?.models ?? []) {
      const key = modelKey(source.id, model.id, source.account)
      entries.set(key, { source, model })
      const selected = binding?.model === model.id && binding.modelProvider === source.id
        && (!source.account || source.account === (selectedAccount ?? activeId))
      options.push({ value: key, label: model.label, group: source.name, groupKey: source.key,
        triggerLabel: separateEffort ? (selected ? reportedModel?.label : undefined) : `${source.name} / ${model.label}`, description: model.description,
        suffix: modelMeta(model), efforts: model.efforts.map((value) => ({ value, label: effortLabel(value) })) })
    }
  }
  const legacySource = legacyProvider ? sources.find((source) => source.id === legacyProvider) : null
  const legacyCatalog = legacySource ?? sources.find((source) => source.account === legacyAccount)
  const legacyModel = legacyCatalog && catalogs[legacyCatalog.key]?.models.find((model) => model.isDefault)
  const nativeAccount = pinAccounts ? selectedAccount ?? activeId : undefined
  const selected = binding ? modelKey(binding.modelProvider, binding.model, binding.modelProvider ? undefined : nativeAccount) : legacyProvider || legacyAccount ? 'legacy' : defaultChoice
  if (selected === 'legacy') {
    const name = legacySource?.name ?? legacyProvider ?? (legacyAccountEntry && accountName(legacyAccountEntry)) ?? legacyAccount ?? sources[0]?.name
    const modelLabel = reportedModel?.label ?? legacyModel?.label ?? t('ChatPicker.defaultModel')
    options.push({ value: selected, label: separateEffort ? modelLabel : `${name} / ${legacyModel?.label ?? t('AgentModelBinding.default')}`,
      efforts: separateEffort ? legacyModel?.efforts.map((value) => ({ value, label: effortLabel(value) })) ?? [] : [] })
  }
  const inherited = defaultModel && entries.get(modelKey(defaultModel.modelProvider, defaultModel.model, defaultModel.modelProvider ? undefined : sources[0]?.account))
  const nativeDefault = catalogs[sources[0].key]?.models.find((model) => model.isDefault)
  const defaultEntry = defaultModel ? inherited : nativeDefault && { source: sources[0], model: nativeDefault }
  const draftDefault = reportedModel?.label ?? defaultEntry?.model.label ?? defaultModel?.model ?? t('ChatPicker.defaultModel')
  const defaultEfforts = separateEffort ? defaultEntry?.model.efforts.map((value) => ({ value, label: effortLabel(value) })) ?? [] : []
  const defaultLabel = t(settingDefault ? 'AgentModelBinding.native' : 'AgentModelBinding.follow')
  const inheritedLabel = !settingDefault && defaultModel
    ? `${inherited?.source.name ?? defaultModel.modelProvider ?? sources[0]?.name} / ${inherited?.model.label ?? defaultModel.model}` : null
  options.unshift({ value: defaultChoice, label: defaultLabel, efforts: defaultEfforts, description: inheritedLabel,
    triggerLabel: separateEffort ? draftDefault : inheritedLabel ? `${defaultLabel} · ${inheritedLabel}` : undefined })
  if (binding && !entries.has(selected)) {
    const name = sources.find((source) => source.id === binding.modelProvider)?.name ?? binding.modelProvider
    options.push({ value: selected, label: separateEffort ? reportedModel?.label ?? binding.model : [name, binding.model].filter(Boolean).join(' / '),
      description: t('AgentModelBinding.unavailable'), disabled: true, efforts: [] })
  }
  return <ChatModelPicker
    models={options}
    model={selected}
    effort={reportedModel ? reportedModel.effort : binding?.effort ?? (separateEffort && selected === defaultChoice ? defaultModel?.effort ?? null : null)}
    size={size}
    separateEffort={separateEffort}
    placement={placement ?? (size === 'field' ? 'below' : 'above')}
    disabled={disabled || !rpc}
    onModel={(value) => {
      if (value === defaultChoice) return void onChange(null)
      const entry = entries.get(value)
      if (entry) void onChange({ model: entry.model.id, modelProvider: entry.source.id, effort: null }, entry.source.account)
    }}
    onEffort={(effort) => {
      if (binding) return onChange({ ...binding, effort }, !pinAccounts || binding.modelProvider ? undefined : selectedAccount ?? undefined)
      if (separateEffort && selected === defaultChoice && defaultEntry) {
        return onChange({ model: defaultEntry.model.id, modelProvider: defaultEntry.source.id, effort }, defaultEntry.source.account)
      }
      if (selected === 'legacy' && legacyCatalog && legacyModel) {
        return onChange({ model: legacyModel.id, modelProvider: legacyCatalog.id, effort }, legacyCatalog.account)
      }
    }}
  />
}

function modelKey(provider: string | null, model: string, account?: string): string {
  return JSON.stringify([provider, model, account])
}
