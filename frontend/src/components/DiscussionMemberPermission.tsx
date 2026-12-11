import { agentDescriptor, ChatPermissionMode, startModes, type AgentKind } from '@helico/protocol'
import { resolveModel, useAgentCatalog } from '../agent-models'
import { useCore } from '../core-store'
import { conversationDraftMode } from '../draft-choices'
import { t } from '../i18n'
import { providerFor } from '../model-provider-choice'
import { usePreferences } from '../preferences'
import { modeLabel, modeOptions, modeTone } from '../chat-option-labels'
import { ChatPicker } from './ChatPicker'

export function useDiscussionMemberOptions(member: {
  agent: AgentKind; model?: string; modelProvider?: string; effort?: string; permissionMode?: ChatPermissionMode
}) {
  const { agent } = member
  const inherited = useCore((s) => s.rpc?.features.includes('agent-model-bindings') && !member.model && !member.modelProvider
    ? s.accounts?.defaultModels?.[agent] : undefined)
  const providers = useCore((s) => s.modelProviders)
  const provider = providerFor(providers, member.modelProvider ?? inherited?.modelProvider, agent)
  const catalog = useAgentCatalog(agent, true, provider)
  const resolved = resolveModel(catalog, { model: member.model ?? inherited?.model, effort: member.effort })
  const offered = startModes(agent, resolved.model)
  const preferred = usePreferences((s) => s.defaultConversationPermission)
  const remembered = usePreferences((s) => s.draftChoices[agent]?.mode)
  const defaultMode = conversationDraftMode(agent, offered, undefined, preferred, provider ? undefined : remembered)
  const mode = conversationDraftMode(agent, offered, member.permissionMode, preferred, provider ? undefined : remembered)
  const waiting = catalog === undefined && (member.permissionMode ?? preferred ?? remembered) === 'auto' && agentDescriptor(agent).capabilities.autoMode && !offered.includes('auto')
  return { catalog, resolved, offered, defaultMode, mode, waiting }
}

export function DiscussionMemberPermission({ agent, options, picked, disabled, onChange }: {
  agent: AgentKind; options: ReturnType<typeof useDiscussionMemberOptions>; picked?: ChatPermissionMode
  disabled: boolean; onChange: (mode?: ChatPermissionMode) => void
}) {
  const { offered, defaultMode, mode, waiting } = options
  return <ChatPicker
    size="field" placement="below" label={t('ChatHandoff.permissionMode')} placeholder={t('ChatHandoff.permissionMode')}
    value={picked && offered.includes(picked) ? picked : 'default'} tone={modeTone(mode)} disabled={disabled || waiting}
    options={[{ value: 'default', label: t('DiscussionDraft.followPermission', { mode: modeLabel(agent, defaultMode) }) }, ...modeOptions(agent, offered)]}
    onChange={(value) => onChange(value === 'default' ? undefined : ChatPermissionMode.parse(value))}
  />
}
