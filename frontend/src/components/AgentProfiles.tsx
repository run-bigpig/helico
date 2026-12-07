import { useId, useState, type ReactNode } from 'react'
import { create } from 'zustand'
import type { AgentProfileFields, AgentProfile } from '@helico/protocol'
import { agentProfileTemplateSeed, type AgentProfileTemplate } from '../agent-profile-templates'
import { perform, selectSquad, useCore } from '../core-store'
import { useInstalledAgents } from '../installed-agents'
import { agentLabel } from '../labels'
import { t } from '../i18n'
import { timeAgo } from '../conversation-state'
import { AgentAvatar } from './AgentAvatar'
import { ArchiveIcon, ChannelPlatformIcon, PencilIcon, PinIcon, PlusIcon, RevertIcon } from './icons'
import { AgentsPageHeader } from './AgentsPageHeader'
import { SquadsView } from './Squads'
import { Segmented } from './SettingsControls'
import { AgentProfileTemplatesDialog } from './AgentProfileTemplates'
import { channelStateText } from './AgentChannels'
import { useChannels } from '../channels'
import { channelPlatform, forChannels, allowsChannels } from '@helico/protocol'
import { usePreferences } from '../preferences'
import { newAgentConversation, pinAgent } from '../pinned-agents'
import { AgentProfileEditor } from './AgentProfileEditor'
import './agent-profiles.css'

const useProfileEditor = create<{ editorKey: string; view: 'list' | 'editor'; templatesOpen: boolean; profile: AgentProfile | null; seed: AgentProfileFields | null; template: AgentProfileTemplate | null }>(() => ({ editorKey: crypto.randomUUID(), view: 'list', templatesOpen: false, profile: null, seed: null, template: null }))
export function openAgentProfile(id: string): void {
  const profile = useCore.getState().agentProfiles[id]
  if (!profile) return
  selectSquad(null)
  useCore.setState({ agentProfilesTab: 'profiles' })
  useProfileEditor.setState({ editorKey: crypto.randomUUID(), view: 'editor', templatesOpen: false, profile, seed: null, template: null })
}
export function editAgentProfile(seed: AgentProfileFields): void {
  selectSquad(null)
  useCore.setState({ agentProfilesTab: 'profiles' })
  useProfileEditor.setState({ editorKey: crypto.randomUUID(), view: 'editor', templatesOpen: false, profile: null, seed, template: null })
}
export function AgentsView() {
  const supported = useCore((state) => state.rpc?.features.includes('agent-profiles') ?? false)
  const squadsSupported = useCore((state) => state.rpc?.features.includes('squads') ?? false)
  const tab = useCore((state) => state.agentProfilesTab)
  if (!supported) return <SquadsView />
  const navigation = (
    <nav className="agents-tabs" aria-label={t('Navigation.collaboration')}>
      <div className="agents-tabs-inner">
        <button type="button" className="button ghost" aria-pressed={tab === 'profiles'} onClick={() => useCore.setState({ agentProfilesTab: 'profiles' })}>{t('AgentProfiles.roles')}</button>
        {squadsSupported && <button type="button" className="button ghost" aria-pressed={tab === 'squads'} onClick={() => useCore.setState({ agentProfilesTab: 'squads' })}>{t('Squads.developmentSquads')}</button>}
      </div>
    </nav>
  )
  return <section className="agents-hub">
    {tab === 'squads' && squadsSupported ? <SquadsView navigation={navigation} /> : <ProfilesView navigation={navigation} />}
  </section>
}

function ProfilesView({ navigation }: { navigation: ReactNode }) {
  const installed = useInstalledAgents()
  const profiles = useCore((state) => state.agentProfiles)
  const pinned = usePreferences((state) => state.pinnedAgentIds)
  const channels = useChannels()
  const [tab, setTab] = useState<'active' | 'archived'>('active')
  const tabsId = useId()
  const { view, templatesOpen, profile, seed, template, editorKey } = useProfileEditor()
  const editing = view === 'editor'
  const all = Object.values(profiles).sort((a, b) => b.updatedAt - a.updatedAt)
  const archived = all.filter((item) => item.archivedAt !== null)
  const shown = tab === 'archived' ? archived : all.filter((item) => item.archivedAt === null)
  const [busy, setBusy] = useState(false)
  const now = Date.now()
  const create = () => useProfileEditor.setState({ templatesOpen: true })
  const blank = () => useProfileEditor.setState({ editorKey: crypto.randomUUID(), view: 'editor', templatesOpen: false, profile: null, seed: null, template: null })
  const pick = (template: AgentProfileTemplate) => useProfileEditor.setState({ editorKey: crypto.randomUUID(), view: 'editor', templatesOpen: false, profile: null, seed: agentProfileTemplateSeed(template, installed), template })
  const edit = (profile: AgentProfile) => useProfileEditor.setState({ editorKey: crypto.randomUUID(), view: 'editor', templatesOpen: false, profile, seed: null, template: null })
  const leave = () => useProfileEditor.setState({ view: 'list', templatesOpen: false })
  const archive = async (item: AgentProfile) => {
    setBusy(true)
    const saved = await perform((rpc) => rpc.call('agentProfiles.archive', { id: item.id, archived: item.archivedAt === null }))
    if (saved) useCore.setState((state) => ({ agentProfiles: { ...state.agentProfiles, [saved.id]: saved } }))
    setBusy(false)
  }
  return <section className="worktrees-page agents-page agent-profiles-page" data-editing={editing || undefined} aria-label={t('AgentProfiles.roles')}>
    <AgentsPageHeader title={editing ? t(profile ? 'AgentProfiles.configure' : 'AgentProfiles.create') : t('Navigation.collaboration')} description={editing ? null : t('AgentProfiles.roleDescription')} back={editing ? { label: t('AgentProfiles.back'), onClick: leave } : undefined}
      actions={view === 'list' && <button type="button" className="button primary" onClick={create}><PlusIcon />{t('AgentProfiles.create')}</button>} />
    {navigation}
    {editing ? <AgentProfileEditor key={editorKey} profile={profile} seed={seed} template={template} onSaved={(saved) => { const current = useProfileEditor.getState(); if (current.view !== 'editor' || current.editorKey !== editorKey) return; setTab('active'); useProfileEditor.setState({ profile: saved, seed: null, template: null }) }} /> : <section className="agent-profiles-section" aria-label={t('AgentProfiles.roles')}>
      <div className="squads-tabs">
        <span id={tabsId} className="visually-hidden">{t('RoutinesSection.show')}</span>
        <Segmented labelId={tabsId} value={tab} options={[{ value: 'active', label: t('Squads.inUse', { value1: all.length - archived.length }) }, { value: 'archived', label: t('Squads.archived', { value1: archived.length }) }]} onChange={setTab} />
      </div>
      {shown.length === 0 ? <p className="worktrees-empty muted">{t(tab === 'archived' ? 'AgentProfiles.noArchived' : 'AgentTemplates.emptyHint')}</p> : <div className="collab-table-wrap">
        <table className="collab-table profile-directory" aria-label={t('AgentProfiles.roles')}>
          <thead><tr><th scope="col">{t('AgentProfiles.role')}</th><th scope="col">{t('Collaboration.engineModel')}</th><th scope="col">{t('Collaboration.access')}</th><th scope="col" className="collab-actions-heading">{t('Collaboration.actions')}</th></tr></thead>
          <tbody>{shown.map((item) => {
            const owned = channels.filter((channel) => channel.profileId === item.id)
            const active = item.archivedAt === null
            return <tr key={item.id} className="collab-row">
              <th scope="row"><button type="button" className="collab-choice agent-profile-card-main" onClick={() => edit(item)} aria-label={t('Collaboration.configureNamed', { name: item.name })}>
                <span className="collab-avatar"><AgentAvatar id={item.id} /></span>
                <span className="collab-copy"><strong className="squad-card-name">{item.name}<PencilIcon /></strong>{item.description && <small title={item.description}>{item.description}</small>}</span>
              </button></th>
              <td><span className="collab-cell-label">{t('Collaboration.engineModel')}</span><span className="collab-copy">{agentLabel(item.agent)}<small>{item.model || t('ChatPicker.defaultModel')}</small></span></td>
              <td><span className="collab-tags">{!forChannels(item) && <span className="squad-tag" data-kind={item.capability}>{t(item.capability === 'readOnly' ? 'Squads.readOnlyAnalysis' : 'Squads.developmentTesting')}</span>}
                {allowsChannels(item) && owned.length === 0 && <span className="squad-tag">{t('AgentProfiles.audienceChannels')}</span>}
                {owned.map((channel) => <span key={channel.id} className="squad-tag agent-profile-channel" title={t('AgentChannels.onPlatform', { platform: channelPlatform(channel.platform).label, state: channelStateText(channel) })}>
                  <span className="agent-channel-dot" data-state={channel.enabled ? channel.state : 'off'} aria-hidden="true" /><ChannelPlatformIcon platform={channel.platform} />{channelPlatform(channel.platform).label}</span>)}</span></td>
              <td className="collab-actions-cell"><div className="collab-row-actions">
                {active && !forChannels(item) && <>
                  <button type="button" className="button small" onClick={() => newAgentConversation(item.id)}>{t('AgentProfiles.chat')}</button>
                  <button type="button" className="tool-button" aria-label={t(pinned.includes(item.id) ? 'AgentProfiles.unpinFromSidebar' : 'AgentProfiles.pinToSidebar')} data-tooltip={t(pinned.includes(item.id) ? 'AgentProfiles.unpinFromSidebar' : 'AgentProfiles.pinToSidebar')} aria-pressed={pinned.includes(item.id)} onClick={() => pinAgent(item.id, !pinned.includes(item.id))}><PinIcon /></button>
                </>}
                <button type="button" className="tool-button" aria-label={t(active ? 'AgentProfiles.archive' : 'AgentProfiles.restore')} data-tooltip={t(active ? 'AgentProfiles.archive' : 'AgentProfiles.restore')} disabled={busy} onClick={() => void archive(item)}>{active ? <ArchiveIcon /> : <RevertIcon />}</button>
              </div><small className="collab-updated">{t('SourceInboxView.updated', { value1: timeAgo(item.updatedAt, now) })}</small></td>
            </tr>
          })}</tbody>
        </table>
      </div>}

    </section>}
    {templatesOpen && <AgentProfileTemplatesDialog onPick={pick} onBlank={blank} onClose={() => useProfileEditor.setState({ templatesOpen: false })} />}
  </section>
}
