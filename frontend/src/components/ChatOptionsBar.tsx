import { t } from '../i18n'
import { activeAccount, agentDescriptor, helperAllowsMode, isHelper, type ChatItem, type ChatOption, type Conversation } from '@helico/protocol'
import { accountName } from '../agent-accounts'
import { effortLabel, modeOptions, modeTone } from '../chat-option-labels'
import { perform, useCore } from '../core-store'
import { BoundModelPicker } from './BoundModelPicker'
import { ChatModelPicker, ChatPicker, modelMeta } from './ChatPicker'
import { ContextUsage } from './ContextUsage'
import { LockIcon } from './icons'

type StateItem = Extract<ChatItem, { kind: 'state' }>

export { effortLabel, modeLabel, modeOptions, modeTone } from '../chat-option-labels'
// Shared with core, which starts runs nobody watches in them (unattendedPermission), and the phone.
export { defaultStartMode, startModes } from '@helico/protocol'

// A choice the stage reports but does not list (a mode helico has no name for) still shows.
function withCurrent(values: readonly string[], current: string | null): string[] {
  return current && !values.includes(current) ? [current, ...values] : [...values]
}

// The composer's toolbar, inside its box after the ＋: how freely the agent may act on the left; on
// the right, the model and effort it runs beside how full its context is. A click switches each;
// the model and effort change between turns, the mode at any time. With no agent running, the
// choices are for the next start, from what the last stage offered: as chosen since, or as that
// stage left them.
export function ChatOptionsBar({ conversation, state, compact = false, sourceLayout = false, stageAccount }: { conversation: Conversation; state: StateItem | null; compact?: boolean; sourceLayout?: boolean; stageAccount?: string | null }) {
  const { id, agent, chatOptions: next } = conversation
  const managed = Boolean(conversation.squadRunId || conversation.parentConversationId || conversation.workspaceReadOnly)
  const running = conversation.sessionId !== null
  const bindingsSupported = useCore((s) => s.rpc?.features.includes('agent-model-bindings') ?? false)
  const accountBindings = useCore((s) => s.rpc?.features.includes('conversation-model-account') ?? false)
  const accounts = useCore((s) => s.accounts)
  const providers = useCore((s) => s.modelProviders)
  const bindingManaged = managed || Boolean(conversation.profile || conversation.channel || conversation.discussionId || isHelper(conversation))
  const bindingIdle = !running || (!conversation.starting && conversation.chat?.turn === 'idle' && !state?.queued && !state?.queue.length)
  const provider = conversation.route?.reason === 'agent-unsupported' ? null : conversation.modelProvider ?? null
  const inheritedProvider = !provider && !next?.account && !next?.model && !bindingManaged ? accounts?.defaultModels?.[agent]?.modelProvider : null
  const sourceProvider = running && conversation.route?.reason === 'served' ? conversation.route.providerId : provider ?? inheritedProvider
  const accountId = (running ? stageAccount : null) ?? next?.account ?? activeAccount(accounts, agent)
  const account = accounts?.accounts.find((entry) => entry.agent === agent && entry.id === accountId)
  const source = sourceProvider ? providers.find((entry) => entry.id === sourceProvider)?.name ?? conversation.route?.name ?? sourceProvider
    : account ? accountName(account) : (running ? stageAccount : next?.account)
  // Work the agent left in the background runs on between turns, which take a new model as well.
  const idle = !running || conversation.chat?.turn === 'idle' || Boolean(conversation.chat?.betweenTurns)
  const set = (option: ChatOption, value: string) => perform((rpc) => rpc.call('conversations.setOption', { id, option, value }))
  const permissionMode = running ? state?.permissionMode ?? next?.permissionMode ?? null : (next?.permissionMode ?? state?.permissionMode ?? null)
  const modelId = running ? state?.model ?? next?.model ?? null : (next?.model ?? state?.model ?? null)
  // A model picked since takes its own default effort unless one was picked for it too.
  const effort = running ? (state ? state.effort : next?.effort) ?? null : (next?.effort ?? (next?.model && next.model !== state?.model ? null : state?.effort ?? null))
  // The next start offers bypass where the agent has it, even if this one started without; a task
  // that only plans never. A helper never plans.
  const offered = (!state ? [] : running || conversation.planOnly
    ? state.permissionModes
    : [...state.permissionModes.filter((mode) => mode !== 'bypass'), ...(agentDescriptor(agent).capabilities.bypass ? ['bypass'] : [])]
  ).filter((mode) => !isHelper(conversation) || helperAllowsMode(mode))
  const catalog = state?.models ?? []
  const model = catalog.find((each) => each.id === modelId)
  const modes = withCurrent(offered, permissionMode)
  const models = model || !modelId
    ? catalog
    : [{ id: modelId, label: modelId, description: null, efforts: [], isDefault: false }, ...catalog]
  const later = running ? null : t('ChatOptionsBar.appliesWhenYouSendTheNextMessage')
  const permissionOptions = modeOptions(agent, modes, offered).map((option) => ({
    ...option,
    label: conversation.workspaceReadOnly ? t(conversation.squadRunId || conversation.profile ? 'ChatOptionsBar.readOnly' : 'ChatOptionsBar.readOnlyCoordination') : option.label,
    ...(sourceLayout ? { icon: <LockIcon /> } : {})
  }))
  return (
    <>
      {sourceLayout && source && <span className="chat-draft-account" title={source} aria-label={`${t('AccountPicker.label')}：${source}`}>{source}</span>}
      {modes.length > 0 && (
        <ChatPicker
          label={t('ChatHandoff.permissionMode')}
          value={permissionMode}
          placeholder={t('ChatHandoff.permissionMode')}
          options={permissionOptions}
          tone={modeTone(permissionMode)}
          disabled={managed || (!agentDescriptor(agent).capabilities.optionsWhileBusy && !idle)}
          title={managed ? t(conversation.profile ? 'AgentProfiles.fixedConfig' : 'ChatOptionsBar.useThisSquadSConfiguration') : sourceLayout ? permissionOptions.find((option) => option.value === permissionMode)?.label : later ?? undefined}
          onChange={(mode) => set('permissionMode', mode)}
        />
      )}
      {!sourceLayout && <span className="chat-dock-spacer" />}
      {bindingsSupported && !bindingManaged ? (
        <BoundModelPicker agent={agent}
          binding={next?.model ? { model: next.model, modelProvider: provider, effort: next.effort ?? null } : null}
          legacyProvider={provider} legacyAccount={next?.account}
          selectedAccount={sourceLayout ? next?.account ?? (running ? stageAccount : null) : undefined}
          allowAccounts={sourceLayout && accountBindings}
          separateEffort={sourceLayout}
          reportedModel={sourceLayout && running && state?.model ? { label: model?.label, effort } : undefined}
          disabled={!bindingIdle || Boolean(conversation.preparing)}
          onChange={(binding, account) => perform((rpc) => rpc.call('conversations.setModel', { id, binding, ...(account ? { account } : {}) }))} />
      ) : !conversation.authenticationPending && models.length > 0 && (
        <ChatModelPicker
          models={models.map((each) => ({ value: each.id, label: each.label, description: each.description, suffix: modelMeta(each), efforts: each.efforts.map((one) => ({ value: one, label: effortLabel(one) })) }))}
          model={modelId}
          effort={effort}
          separateEffort={sourceLayout}
          disabled={managed || !idle}
          title={managed ? t(conversation.profile ? 'AgentProfiles.fixedConfig' : 'ChatOptionsBar.useThisSquadSConfiguration') : later ?? (idle ? undefined : t('ChatOptionsBar.changeModelAndReasoningEffortAfterThisTurn'))}
          onModel={(value) => set('model', value)}
          onEffort={(value) => set('effort', value)}
        />
      )}
      {!sourceLayout && !compact && !conversation.authenticationPending && state?.context && <ContextUsage context={state.context} />}
    </>
  )
}
