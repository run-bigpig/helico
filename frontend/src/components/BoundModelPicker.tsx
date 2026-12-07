import { useEffect, useMemo, useState } from 'react'
import { accountsSupported, type AgentKind, type AgentModelBinding, type ChatCatalog, type ChatModel } from '@helico/protocol'
import { accountName } from '../agent-accounts'
import { useCore } from '../core-store'
import { t } from '../i18n'
import { catalogKey, servingProviders } from '../model-provider-choice'
import { effortLabel } from './ChatOptionsBar'
import { ChatModelPicker, modelMeta, type ModelOption, type PickerSize } from './ChatPicker'

const defaultChoice = 'default'

type ModelSource = { id: string | null; name: string; key: string }
type Entry = { source: ModelSource; model: ChatModel }

export function BoundModelPicker({ agent, binding, onChange, size, disabled, settingDefault, allowProvider = true, placement, legacyProvider, legacyAccount }: {
  agent: AgentKind
  binding: AgentModelBinding | null
  onChange: (binding: AgentModelBinding | null) => void | Promise<unknown>
  size?: PickerSize
  disabled?: boolean
  settingDefault?: boolean
  allowProvider?: boolean
  placement?: 'above' | 'below'
  legacyProvider?: string | null
  legacyAccount?: string | null
}) {
  const rpc = useCore((s) => s.rpc)
  const providers = useCore((s) => s.modelProviders)
  const defaultModel = useCore((s) => s.accounts?.defaultModels?.[agent])
  const legacyAccountName = useCore((s) => s.accounts?.accounts.find((account) => account.agent === agent && account.id === legacyAccount))
  const activeAccount = useCore((s) => s.accounts?.accounts.find((account) => account.agent === agent && account.id === s.accounts?.active[agent]))
  const nativeName = activeAccount ? accountName(activeAccount) : t(accountsSupported(agent) ? 'AccountPicker.label' : 'AgentModelBinding.native')
  const [catalogs, setCatalogs] = useState<Record<string, ChatCatalog | null>>({})
  const sources = useMemo<ModelSource[]>(() => [
    { id: null, name: nativeName, key: `${agent}/${activeAccount?.id ?? ''}` },
    ...(allowProvider ? servingProviders(providers, agent).map((provider) => ({ id: provider.id, name: provider.name, key: catalogKey(agent, provider) })) : [])
  ], [agent, activeAccount?.id, nativeName, providers, allowProvider])

  useEffect(() => {
    if (!rpc) return
    let active = true
    for (const source of sources) {
      void rpc.call('conversations.chatCatalog', { agent, ...(source.id ? { modelProvider: source.id } : {}) })
        .catch(() => null).then((catalog) => {
          if (active) setCatalogs((current) => ({ ...current, [source.key]: catalog }))
        })
    }
    return () => { active = false }
  }, [agent, rpc, sources])

  const entries = new Map<string, Entry>()
  const options: ModelOption[] = []
  for (const source of sources) {
    for (const model of catalogs[source.key]?.models ?? []) {
      const key = modelKey(source.id, model.id)
      entries.set(key, { source, model })
      options.push({ value: key, label: model.label, group: source.name, groupKey: source.id ?? '',
        triggerLabel: `${source.name} / ${model.label}`, description: model.description,
        suffix: modelMeta(model), efforts: model.efforts.map((value) => ({ value, label: effortLabel(value) })) })
    }
  }
  const legacySource = legacyProvider ? sources.find((source) => source.id === legacyProvider) : null
  const legacyModel = legacySource && catalogs[legacySource.key]?.models.find((model) => model.isDefault)
  const selected = binding ? modelKey(binding.modelProvider, binding.model) : legacyProvider || legacyAccount ? 'legacy' : defaultChoice
  if (selected === 'legacy') {
    const name = legacySource?.name ?? legacyProvider ?? (legacyAccountName && accountName(legacyAccountName)) ?? legacyAccount ?? sources[0]?.name
    options.push({ value: selected, label: `${name} / ${legacyModel?.label ?? t('AgentModelBinding.default')}`, efforts: [] })
  }
  const inherited = defaultModel && entries.get(modelKey(defaultModel.modelProvider, defaultModel.model))
  const defaultLabel = t(settingDefault ? 'AgentModelBinding.native' : 'AgentModelBinding.follow')
  const inheritedLabel = !settingDefault && defaultModel
    ? `${inherited?.source.name ?? defaultModel.modelProvider ?? sources[0]?.name} / ${inherited?.model.label ?? defaultModel.model}` : null
  options.unshift({ value: defaultChoice, label: defaultLabel, efforts: [], description: inheritedLabel,
    triggerLabel: inheritedLabel ? `${defaultLabel} · ${inheritedLabel}` : undefined })
  if (binding && !entries.has(selected)) {
    const name = sources.find((source) => source.id === binding.modelProvider)?.name ?? binding.modelProvider
    options.push({ value: selected, label: [name, binding.model].filter(Boolean).join(' / '),
      description: t('AgentModelBinding.unavailable'), disabled: true, efforts: [] })
  }
  return <ChatModelPicker
    models={options}
    model={selected}
    effort={binding?.effort ?? null}
    size={size}
    placement={placement ?? (size === 'field' ? 'below' : 'above')}
    disabled={disabled || !rpc}
    onModel={(value) => {
      if (value === defaultChoice) return void onChange(null)
      const entry = entries.get(value)
      if (entry) void onChange({ model: entry.model.id, modelProvider: entry.source.id, effort: null })
    }}
    onEffort={(effort) => binding ? onChange({ ...binding, effort }) : undefined}
  />
}

function modelKey(provider: string | null, model: string): string {
  return JSON.stringify([provider, model])
}
