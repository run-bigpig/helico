import { t, tr } from '../i18n'
import { useState } from 'react'
import { type AgentKind, type ChatPermissionMode, type Discussion } from '@helico/protocol'
import { DiscussionMemberPermission, useDiscussionMemberOptions } from './DiscussionMemberPermission'
import { addDiscussionMember, defaultMemberName } from '../discussions'
import { useInstalledAgents } from '../installed-agents'
import { agentLabel } from '../labels'
import { useCore, useDiscussionModelProvidersSupported } from '../core-store'
import { effortLabel } from '../chat-option-labels'
import { ChatModelPicker, ChatPicker } from './ChatPicker'
import { AgentIcon } from './icons'
import { BoundModelPicker } from './BoundModelPicker'
import { ProviderPicker } from './ProviderPicker'

// A name no member has: the agent's and model's, numbered when another already goes by it.
function freeName(base: string, taken: readonly string[]): string {
  const used = new Set(taken.map((name) => name.toLowerCase()))
  if (!used.has(base.toLowerCase())) return base
  for (let n = 2; ; n++) if (!used.has(`${base} ${n}`.toLowerCase())) return `${base} ${n}`
}

export function DiscussionMemberForm({ discussion, onDone }: { discussion: Discussion; onDone: () => void }) {
  const installed = useInstalledAgents()
  const [agent, setAgent] = useState<AgentKind>(installed[0] ?? 'claude')
  const [modelProvider, setModelProvider] = useState<string | undefined>()
  const [model, setModel] = useState<string | undefined>()
  const [effort, setEffort] = useState<string | undefined>()
  const [name, setName] = useState<string | null>(null)
  const [role, setRole] = useState('')
  const [busy, setBusy] = useState(false)
  const modelBindings = useCore((s) => s.rpc?.features.includes('agent-model-bindings') ?? false)
  const providersSupported = useDiscussionModelProvidersSupported()
  const permissionsSupported = useCore((s) => s.rpc?.features.includes('discussion-member-permissions') ?? false)
  const [permissionMode, setPermissionMode] = useState<ChatPermissionMode>()
  const options = useDiscussionMemberOptions({ agent, model, modelProvider, effort, permissionMode })
  const { catalog, resolved } = options
  const names = discussion.members.map((member) => member.name)
  const shownName = name ?? freeName(defaultMemberName(agent, model ?? null), names)
  const taken = names.some((each) => each.toLowerCase() === shownName.trim().toLowerCase())
  const add = async () => {
    if (busy || taken || !shownName.trim() || (permissionsSupported && options.waiting)) return
    setBusy(true)
    const added = await addDiscussionMember(discussion.id, {
      agent, name: shownName.trim(), role: role.trim(),
      ...(permissionsSupported ? { permissionMode: options.mode } : {}),
      ...(modelProvider ? { modelProvider } : {}),
      ...(model ? { model } : {}), ...(effort ? { effort } : {})
    })
    setBusy(false)
    if (added) onDone()
  }
  return (
    <form className="note-form discussion-member-form" data-provider={(providersSupported && !modelBindings) || undefined} onSubmit={(event) => { event.preventDefault(); void add() }}>
      <p className="note-form-title">{t('DiscussionMemberForm.addAMember')}</p>
      <p className="menu-note">{t('DiscussionMemberForm.theySeeAllEarlierPostsAndJoinFrom')}</p>
      <div className="discussion-member-form-pickers">
        <ChatPicker
          label="Agent"
          value={agent}
          placeholder="Agent"
          placement="below"
          disabled={busy}
          options={installed.map((each) => ({ value: each, label: agentLabel(each), icon: <AgentIcon agent={each} /> }))}
          onChange={(value) => {
            const next = installed.find((each) => each === value)
            if (next) { setAgent(next); setPermissionMode(undefined); setModelProvider(undefined); setModel(undefined); setEffort(undefined) }
          }}
        />
        {providersSupported && !modelBindings && <ProviderPicker
          agent={agent}
          value={modelProvider ?? null}
          placement="below"
          disabled={busy}
          onChange={(next) => { setModelProvider(next ?? undefined); setModel(undefined); setEffort(undefined) }}
        />}
        {modelBindings ? <BoundModelPicker agent={agent} placement="below" disabled={busy} allowProvider={providersSupported} legacyProvider={modelProvider}
          binding={model ? { model, modelProvider: modelProvider ?? null, effort: effort ?? null } : null}
          onChange={(binding) => { setModel(binding?.model); setModelProvider(binding?.modelProvider ?? undefined); setEffort(binding?.effort ?? undefined) }} />
        : catalog?.models.length ? (
          <ChatModelPicker
            align="start"
            placement="below"
            models={catalog.models.map((each) => ({ value: each.id, label: each.label, description: each.description, efforts: each.efforts.map((one) => ({ value: one, label: effortLabel(one) })) }))}
            model={resolved.model?.id ?? null}
            effort={resolved.effort ?? null}
            disabled={busy}
            onModel={setModel}
            onEffort={setEffort}
          />
        ) : null}
      </div>
      <label className="discussion-member-form-field">
        <span>{t('DiscussionDraft.nameForMentions')}</span>
        <input className="input" value={shownName} maxLength={60} disabled={busy} onChange={(event) => setName(event.target.value)} />
      </label>
      <label className="discussion-member-form-field">
        <span>{t('DiscussionDraft.positionOrPerspective')}</span>
        <input className="input" value={role} maxLength={2000} placeholder={t('DiscussionMemberForm.optionalEGCritic')} disabled={busy} onChange={(event) => setRole(event.target.value)} />
      </label>
      {permissionsSupported && <div className="discussion-member-form-field">
        <span>{t('ChatHandoff.permissionMode')}</span>
        <DiscussionMemberPermission agent={agent} options={options} picked={permissionMode} disabled={busy} onChange={setPermissionMode} />
      </div>}
      {taken && <p className="discussion-draft-error">{tr('DiscussionMemberForm.aMemberNamedAlreadyExistsChooseAnotherName', { value1: shownName.trim() })}</p>}
      <div className="note-form-actions">
        <button type="button" className="button ghost" disabled={busy} onClick={onDone}>{t('ChatCommandSettings.cancel')}</button>
        <button type="submit" className="button primary" disabled={busy || taken || !shownName.trim() || (permissionsSupported && options.waiting)}>{t('DiscussionMemberForm.join')}</button>
      </div>
    </form>
  )
}
