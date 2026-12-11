import { useLayoutEffect } from 'react'
import type { AgentKind, ChatPermissionMode } from '@helico/protocol'
import { localized, t, tr } from '../i18n'
import { useCore } from '../core-store'
import { defaultMemberName } from '../discussions'
import { agentLabel } from '../labels'
import { providerFor, servingProviders } from '../model-provider-choice'
import { effortLabel, modeLabel } from '../chat-option-labels'
import { ChatModelPicker, ChatPicker, modelMeta } from './ChatPicker'
import { AgentIcon, ChevronDownIcon, CloseIcon } from './icons'
import { BoundModelPicker } from './BoundModelPicker'
import { ProviderPicker } from './ProviderPicker'
import { DiscussionMemberPermission, useDiscussionMemberOptions } from './DiscussionMemberPermission'

// A member as picked: name is null while it follows the agent and model.
export type DraftMember = { key: string; agent: AgentKind; modelProvider?: string; model?: string; effort?: string; name: string | null; role: string; permissionMode?: ChatPermissionMode }

const ROLE_HINTS = localized(() => ([t('DiscussionDraft.supporter'), t('DiscussionDraft.opponent'), t('DiscussionDraft.focusOnSecurityAndRisk'), t('DiscussionDraft.focusOnPerformanceAndCost'), t('DiscussionDraft.critic')]))

export function DiscussionDraftMember({ member, index, agents, showProviders, providersSupported, modelBindings, anonymous, nameErrorId, chair, author, busy, removable, permissionsSupported, onResolved, onChange, onRemove, onChair }: {
  member: DraftMember
  permissionsSupported: boolean
  onResolved: (key: string, mode: ChatPermissionMode | null) => void
  index: number
  agents: readonly AgentKind[]
  showProviders: boolean
  providersSupported: boolean
  modelBindings: boolean
  anonymous: boolean
  nameErrorId?: string
  chair: boolean
  // A review's chair is its author, and the others review.
  author: boolean
  busy: boolean
  removable: boolean
  onChange: (next: DraftMember) => void
  onRemove: () => void
  onChair: () => void
}) {
  const providers = useCore((state) => state.modelProviders)
  const provider = providersSupported ? providerFor(providers, member.modelProvider, member.agent) : null
  const options = useDiscussionMemberOptions(member)
  const { catalog, resolved: { model, effort } } = options
  useLayoutEffect(() => {
    if (permissionsSupported) onResolved(member.key, options.waiting ? null : options.mode)
  }, [member.key, onResolved, permissionsSupported, options.waiting, options.mode])
  const shownName = member.name ?? defaultMemberName(member.agent, member.model ?? null)
  const usesDefault = !member.permissionMode || !options.offered.includes(member.permissionMode)
  const permission = !permissionsSupported || options.waiting ? null
    : usesDefault ? t('DiscussionDraft.followPermission', { mode: modeLabel(member.agent, options.defaultMode) })
    : modeLabel(member.agent, options.mode)
  return (
    <li className="discussion-draft-member" data-member-key={member.key}>
      <details>
        <summary className="group-chat-member-summary" aria-describedby={nameErrorId} data-invalid={Boolean(nameErrorId) || undefined}>
          <span className="group-chat-draft-agent" aria-hidden="true">
            {anonymous && String.fromCharCode(65 + index)}<AgentIcon agent={member.agent} />
          </span>
          <strong title={shownName}>{shownName || defaultMemberName(member.agent, member.model ?? null)}</strong>
          {chair && <span className="group-chat-draft-chair">{t(author ? 'DiscussionView.author' : 'DiscussionView.chair')}</span>}
          <span className="group-chat-draft-role" title={member.role || model?.label}>{member.role || model?.label}</span>
          {permission && <span className="group-chat-draft-permission" title={permission}>{permission}</span>}
          <ChevronDownIcon />
        </summary>
        <div className="group-chat-member-fields">
          <div className="discussion-draft-agent-field">
            <span className="discussion-draft-field-label" aria-hidden="true">Agent</span>
            <div className="discussion-draft-agent-control">
              <ChatPicker
                label="Agent"
                value={member.agent}
                placeholder="Agent"
                size="field"
                placement="below"
                title={agentLabel(member.agent)}
                disabled={busy}
                options={agents.map((agent) => ({ value: agent, label: agentLabel(agent), icon: <AgentIcon agent={agent} /> }))}
                onChange={(value) => {
                  const agent = agents.find((each) => each === value)
                  if (agent) onChange({ ...member, agent, permissionMode: undefined, modelProvider: undefined, model: undefined, effort: undefined })
                }}
              />
            </div>
          </div>
          {showProviders && (
            <div className="discussion-draft-provider" title={provider?.name}>
              <span className="discussion-draft-field-label" aria-hidden="true">{t('ProviderPicker.provider')}</span>
              {servingProviders(providers, member.agent).length > 0 ? (
                <ProviderPicker
                  agent={member.agent}
                  value={member.modelProvider ?? null}
                  disabled={busy}
                  size="field"
                  placement="below"
                  onChange={(modelProvider) => onChange({ ...member, modelProvider: modelProvider ?? undefined, model: undefined, effort: undefined })}
                />
              ) : <span className="discussion-draft-field-value">{t('ProviderPicker.ownAccount', { value1: agentLabel(member.agent) })}</span>}
            </div>
          )}
          <div className="discussion-draft-model">
            <span className="discussion-draft-field-label" aria-hidden="true">{t('AgentModelPicker.model')}</span>
            {modelBindings ? <BoundModelPicker agent={member.agent} size="field" disabled={busy} allowProvider={providersSupported} legacyProvider={member.modelProvider}
              binding={member.model ? { model: member.model, modelProvider: member.modelProvider ?? null, effort: member.effort ?? null } : null}
              onChange={(binding) => onChange({ ...member, model: binding?.model, modelProvider: binding?.modelProvider ?? undefined, effort: binding?.effort ?? undefined })} />
            : catalog ? (
              <ChatModelPicker
                align="start"
                size="field"
                placement="below"
                title={model?.label}
                models={catalog.models.map((each) => ({ value: each.id, label: each.label, description: each.description, suffix: modelMeta(each), efforts: each.efforts.map((one) => ({ value: one, label: effortLabel(one) })) }))}
                model={model?.id ?? null}
                effort={effort ?? null}
                disabled={busy}
                onModel={(value) => {
                  const next = catalog.models.find((each) => each.id === value)
                  if (next) onChange({ ...member, model: next.id, effort: member.effort && next.efforts.includes(member.effort) ? member.effort : undefined })
                }}
                onEffort={(value) => onChange({ ...member, effort: value })}
              />
            ) : <span className="discussion-draft-field-value">{catalog === undefined ? t('AgentModelPicker.loadingModels') : t('ChatPicker.defaultModel')}</span>}
          </div>
          <label className="discussion-draft-name-field">
            <span className="discussion-draft-field-label">{t('DiscussionDraft.nameForMentions')}</span>
            <input
              className="discussion-draft-name"
              aria-label={t('DiscussionDraft.memberSNameUsedToMentionThem', { value1: index + 1 })}
              aria-invalid={Boolean(nameErrorId) || undefined}
              aria-describedby={nameErrorId}
              value={shownName}
              maxLength={60}
              disabled={busy}
              onChange={(event) => onChange({ ...member, name: event.target.value })}
              onBlur={() => { if (member.name !== null && !member.name.trim()) onChange({ ...member, name: null }) }}
            />
          </label>
          <label className="discussion-draft-role-field">
            <span className="discussion-draft-field-label">{t('DiscussionDraft.positionOrPerspective')}</span>
            <input
              className="discussion-draft-role"
              aria-label={t('DiscussionDraft.memberSPositionOrPerspective', { value1: index + 1 })}
              placeholder={t('DiscussionDraft.optionalEG', { value1: ROLE_HINTS[index % ROLE_HINTS.length] })}
              value={member.role}
              maxLength={2000}
              disabled={busy}
              onChange={(event) => onChange({ ...member, role: event.target.value })}
            />
          </label>
          {permissionsSupported && <div className="discussion-draft-permission">
            <span>{t('ChatHandoff.permissionMode')}</span>
            <DiscussionMemberPermission agent={member.agent} options={options} picked={member.permissionMode} disabled={busy}
              onChange={(permissionMode) => onChange({ ...member, permissionMode })} />
          </div>}
          <div className="discussion-draft-member-actions">
            <label className="discussion-draft-chair" data-selected={chair || undefined} data-tooltip={author ? t('DiscussionDraft.theAuthorWritesTheDraft') : t('DiscussionDraft.theChairSummarizesWhenTheDiscussionEnds')}>
              {tr(author ? 'DiscussionDraft.author' : 'DiscussionDraft.chair', { value1: <input type="radio" name="discussion-chair" checked={chair} disabled={busy} onChange={onChair} /> })}
            </label>
            <button type="button" className="icon-button" aria-label={t('DiscussionDraft.removeMember', { value1: index + 1 })} data-tooltip={t('ChatQuoteCards.remove')} disabled={busy || !removable} onClick={onRemove}>
              <CloseIcon />
            </button>
          </div>
        </div>
      </details>
    </li>
  )
}
