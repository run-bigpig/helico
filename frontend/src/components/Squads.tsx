import { t, tr } from '../i18n'
import { useId, useRef, useState, type ReactNode } from 'react'
import { forChannels, AgentKind, SquadFields, type Squad, type SquadMember } from '@helico/protocol'
import { useAgentCatalog } from '../agent-models'
import { openConversationDraft, perform, selectSquad, useCore, useSquadsSupported } from '../core-store'
import { useInstalledAgents } from '../installed-agents'
import { agentLabel, reasonText } from '../labels'
import { saveSquad } from '../squads'
import { timeAgo } from '../conversation-state'
import { AgentIcon, PencilIcon, PlusIcon, SquadIcon } from './icons'
import { AgentsPageHeader } from './AgentsPageHeader'
import { AgentModelPicker } from './AgentModelPicker'
import { effortLabel } from './ChatOptionsBar'
import { ChatPicker } from './ChatPicker'
import { Segmented } from './SettingsControls'
import { SquadRoster } from './SquadRoster'
import { SidebarPinnedAgents } from './SidebarPinnedAgents'

const MAX_MEMBERS = 5
const LEADER_DUTY = () => t('Squads.readOnlyLeaderBreaksDownWorkAssignsMembers')

// The squads live on a page of their own, opened from here like the routines; the sidebar keeps
// no list of them.
export function SquadsEntry() {
  const supported = useSquadsSupported()
  const profilesSupported = useCore((state) => state.rpc?.features.includes('agent-profiles') ?? false)
  const open = useCore((state) => state.section === 'squads' && !state.routinesOpen && !state.overviewOpen && !state.worktreesOpen)
  if (!supported && !profilesSupported) return null
  return (
    <>
      <button type="button" className="inbox-entry sidebar-squads" aria-current={open} aria-label={t('Navigation.collaboration')} title={t('Navigation.collaboration')} onClick={() => { selectSquad(null); if (profilesSupported) useCore.setState({ agentProfilesTab: 'profiles' }) }}>
        <SquadIcon />
        <span className="sidebar-navigation-label">{t('Navigation.collaboration')}</span>
      </button>
      {profilesSupported && <SidebarPinnedAgents />}
    </>
  )
}

const leaderOf = (squad: Pick<Squad, 'members' | 'leaderId'>) => squad.members.find((member) => member.id === squad.leaderId) ?? null

// What a member runs on, in a line: the agent, its model (or the agent's default) and effort.
function engineText(member: SquadMember): string {
  return [agentLabel(member.agent), member.model ?? t('ChatPicker.defaultModel'), member.effort ? effortLabel(member.effort) : null].filter(Boolean).join(' · ')
}

function rosterText(squad: Squad): string {
  const others = squad.members.filter((member) => member.id !== squad.leaderId)
  const developers = others.filter((member) => member.capability === 'develop').length
  const readers = others.length - developers
  return [t('SquadLaunchDialog.members', { value1: others.length }), developers ? t('Squads.developers', { developers: developers }) : null, readers ? t('Squads.readOnly', { readers: readers }) : null].filter(Boolean).join(' · ')
}

type Tab = 'active' | 'archived'

function SquadList() {
  const squads = useCore((state) => state.squads)
  const all = Object.values(squads).sort((a, b) => b.updatedAt - a.updatedAt)
  const archived = all.filter((squad) => squad.archivedAt !== null)
  const [tab, setTab] = useState<Tab>('active')
  const tabsId = useId()
  const shown = tab === 'archived' ? archived : all.filter((squad) => squad.archivedAt === null)
  // All update times in the table use the same instant.
  const now = Date.now()
  return (
    <section className="squads-section" aria-label={t('Squads.developmentSquads')}>
      <div className="squads-tabs">
        <span id={tabsId} className="visually-hidden">{t('RoutinesSection.show')}</span>
        <Segmented labelId={tabsId} value={tab} options={[{ value: 'active', label: t('Squads.inUse', { value1: all.length - archived.length }) }, { value: 'archived', label: t('Squads.archived', { value1: archived.length }) }]} onChange={setTab} />
      </div>
      {shown.length === 0 ? <p className="worktrees-empty muted">{t(tab === 'archived' ? 'Squads.noArchivedSquads' : 'Collaboration.teamEmpty')}</p> : <div className="collab-table-wrap">
        <table className="collab-table squad-directory" aria-label={t('Squads.developmentSquads')}>
          <thead><tr><th scope="col">{t('NewTaskDialog.developmentSquad')}</th><th scope="col">{t('Squads.teamMembers')}</th><th scope="col">{t('Collaboration.updated')}</th></tr></thead>
          <tbody>{shown.map((squad) => <SquadRow key={squad.id} squad={squad} now={now} />)}</tbody>
        </table>
      </div>}
    </section>
  )
}

// A squad at a glance: its name, what it is for, its members leader first, and when it last changed.
function SquadRow({ squad, now }: { squad: Squad; now: number }) {
  const leader = leaderOf(squad)
  const ordered = leader ? [leader, ...squad.members.filter((member) => member !== leader)] : squad.members
  return <tr className="collab-row">
    <th scope="row"><button type="button" className="collab-choice" onClick={() => selectSquad(squad.id)}>
      <span className="collab-avatar"><SquadIcon /></span>
      <span className="collab-copy"><strong>{squad.name}</strong>{squad.description && <small title={squad.description}>{squad.description}</small>}</span>
    </button></th>
    <td><div className="collab-tags">{ordered.map((member) => <span key={member.id} className="squad-card-member" data-lead={member === leader || undefined} title={`${member.name} · ${engineText(member)}`}>
      <AgentIcon agent={member.agent} /><span>{member.name}</span>{member === leader && <small>{t('SquadWorkPanel.leader')}</small>}
    </span>)}</div><small className="collab-updated">{rosterText(squad)}</small></td>
    <td><span className="collab-cell-label">{t('Collaboration.updated')}</span><time dateTime={new Date(squad.updatedAt).toISOString()}>{timeAgo(squad.updatedAt, now)}</time></td>
  </tr>
}

function OverviewActions({ squad, onEdit }: { squad: Squad; onEdit: () => void }) {
  const [busy, setBusy] = useState(false)
  const archived = squad.archivedAt !== null
  const archive = async () => {
    setBusy(true)
    const changed = await perform((rpc) => rpc.call('squads.archive', { id: squad.id, archived: !archived }))
    if (changed) useCore.setState((state) => ({ squads: { ...state.squads, [changed.id]: changed } }))
    setBusy(false)
  }
  return (
    <div className="squad-header-actions">
      {archived && <span className="squad-tag">{t('ConversationList.archived')}</span>}
      <button type="button" className="button ghost" disabled={busy} onClick={() => void archive()}>{archived ? t('Squads.restoreSquad') : t('Squads.archiveSquad')}</button>
      {!archived && <button type="button" className="button" onClick={onEdit}>{tr('Squads.edit', { value1: <PencilIcon /> })}</button>}
    </div>
  )
}

function SquadOverview({ squad }: { squad: Squad }) {
  return (
    <div className="squad-page-body">
      <section className="squad-block" aria-label={t('Squads.teamMembers')}>
        <h3>{t('Squads.teamMembers')} <span className="muted">{squad.members.length}</span></h3>
        <p className="muted squad-block-hint">{LEADER_DUTY()} {t('Squads.developmentAndTestingRunSequentiallyReadOnlyAnalysis')}</p>
        <SquadRoster members={squad.members} leaderId={squad.leaderId} />
      </section>
      <section className="squad-block" aria-label={t('Squads.instructionsForTheLeader')}>
        <h3>{t('Squads.instructionsForTheLeader')}</h3>
        {squad.instructions ? <p className="squad-instructions">{squad.instructions}</p> : <p className="muted squad-block-hint">{t('Squads.noneTheLeaderAssignsWorkBasedOnThe')}</p>}
      </section>
      <p className="muted squad-footnote">{t('Squads.runningTasksKeepTheirStartupConfigurationChangesHere')}</p>
    </div>
  )
}

function MemberFields({ member, leader, agents, disabled, onChange }: {
  member: SquadMember; leader: boolean; agents: readonly AgentKind[]; disabled: boolean; onChange(member: SquadMember): void
}) {
  const catalog = useAgentCatalog(member.agent, true, null)
  const profiles = useCore((state) => state.agentProfiles)
  const profile = member.profileId ? profiles[member.profileId] : null
  const offered = agents.includes(member.agent) ? agents : [...agents, member.agent]
  return (
    <fieldset className="squad-member-fields" disabled={disabled}>
      <label className="squad-field">{t('AgentProfiles.role')}
        <ChatPicker label={t('AgentProfiles.role')} value={member.profileId ?? ''} placeholder={t('AgentProfiles.customMember')} size="field" placement="below"
          options={[{ value: '', label: t('AgentProfiles.customMember') }, ...Object.values(profiles).filter((item) => item.archivedAt === null && !forChannels(item) && (!leader || item.capability === 'readOnly')).map((item) => ({ value: item.id, label: item.name, description: item.description }))]}
          onChange={(id) => {
            const picked = profiles[id]
            onChange(picked ? { ...member, profileId: id, name: picked.name, agent: picked.agent, model: picked.model, effort: picked.effort, capability: leader ? 'readOnly' : picked.capability } : { ...member, profileId: null, profile: undefined })
          }} />
      </label>
      <div className="squad-member-options">
        <label className="squad-field">{tr('Squads.name', { value1: <input className="input" value={member.name} maxLength={60} required onChange={(event) => onChange({ ...member, name: event.target.value })} /> })}</label>
        <div className="squad-field">{t('AgentProfiles.engine')}
          <ChatPicker label={t('AgentProfiles.engine')} disabled={Boolean(profile)} value={member.agent} placeholder={agentLabel(member.agent)} size="field" placement="below"
            options={offered.map((agent) => ({ value: agent, label: agentLabel(agent), icon: <AgentIcon agent={agent} />, description: agents.includes(agent) ? null : t('AgentPicker.notInstalled') }))}
            onChange={(value) => {
              const parsed = AgentKind.safeParse(value)
              if (parsed.success && parsed.data !== member.agent) onChange({ ...member, agent: parsed.data, model: null, effort: null })
            }} />
        </div>
        <div className="squad-field">{tr('Squads.model', { value1: <AgentModelPicker catalog={catalog} choice={{ model: member.model ?? undefined, effort: member.effort ?? undefined }} size="field" disabled={Boolean(profile)}
            onChange={(next) => onChange({ ...member, model: next.model ?? null, effort: next.effort ?? null })} /> })}</div>
        {!leader && <div className="squad-field">{tr('Squads.capability', { value1: <ChatPicker label={t('Squads.capability_1905')} disabled={Boolean(profile)} value={member.capability} placeholder={t('Squads.readOnlyAnalysisReview')} size="field" placement="below"
            options={[
              { value: 'readOnly', label: t('Squads.readOnlyAnalysisReview'), description: t('Squads.readAnalyzeAndReviewCodeWithoutEditingMultiple') },
              { value: 'develop', label: t('Squads.developmentTesting'), description: t('Squads.editCodeAndRunTestsSequentiallyWithOther') }
            ]}
            onChange={(value) => onChange({ ...member, capability: value === 'develop' ? 'develop' : 'readOnly' })} /> })}</div>}
      </div>
      <label className="squad-field">{tr('Squads.roleDescription', { value1: <textarea className="input" value={member.role} maxLength={2000} rows={2} placeholder={t('Squads.responsibilitiesExpertiseAndDeliveryRequirements')} onChange={(event) => onChange({ ...member, role: event.target.value })} /> })}</label>
    </fieldset>
  )
}

function SquadEditor({ squad, onDone }: { squad: Squad | null; onDone: (saved: boolean) => void }) {
  const installed = useInstalledAgents()
  const [name, setName] = useState(squad?.name ?? '')
  const [description, setDescription] = useState(squad?.description ?? '')
  const [instructions, setInstructions] = useState(squad?.instructions ?? '')
  const [members, setMembers] = useState<SquadMember[]>(() => squad?.members ?? [
    { id: crypto.randomUUID(), name: t('SquadWorkPanel.leader'), agent: installed[0] ?? 'claude', model: null, effort: null, role: t('Squads.breakDownWorkCoordinateDevelopmentAndReviewSummarize'), capability: 'readOnly' },
    { id: crypto.randomUUID(), name: t('Squads.development'), agent: installed[0] ?? 'claude', model: null, effort: null, role: t('Squads.implementFeaturesAndRunRelevantChecksAndTests'), capability: 'develop' },
    { id: crypto.randomUUID(), name: t('ConversationChat.review'), agent: installed[1] ?? installed[0] ?? 'claude', model: null, effort: null, role: t('Squads.reviewCorrectnessEdgeCasesAndCodeQualityReport'), capability: 'readOnly' }
  ])
  const [leaderId, setLeaderId] = useState(squad?.leaderId ?? members[0]!.id)
  const [opened, setOpened] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const form = useRef<HTMLFormElement>(null)
  const focusMember = (id: string, target: 'name' | 'toggle') => requestAnimationFrame(() => {
    const row = form.current?.querySelector(`[data-member-id="${CSS.escape(id)}"]`)
    const field = target === 'name' ? row?.nextElementSibling?.querySelector<HTMLInputElement>('input') : row?.querySelector<HTMLButtonElement>('button')
    field?.focus()
  })
  const change = (next: SquadMember) => setMembers(members.map((each) => each.id === next.id ? next : each))
  const remove = (member: SquadMember) => {
    const others = members.filter((item) => item.id !== leaderId)
    const index = others.findIndex((item) => item.id === member.id)
    setMembers(members.filter((item) => item.id !== member.id))
    if (opened === member.id) setOpened(null)
    focusMember(others[index + 1]?.id ?? others[index - 1]?.id ?? leaderId, 'toggle')
  }
  const add = () => {
    let number = members.length
    let name = t('Squads.member', { value1: number })
    while (members.some((item) => item.name.trim().toLowerCase() === name.toLowerCase())) {
      name = t('Squads.member', { value1: ++number })
    }
    const member: SquadMember = { id: crypto.randomUUID(), name, agent: installed[0] ?? 'claude', model: null, effort: null, role: '', capability: 'readOnly' }
    setMembers([...members, member])
    setOpened(member.id)
    focusMember(member.id, 'name')
  }
  const save = async () => {
    const parsed = SquadFields.safeParse({ name, description, instructions, members, leaderId })
    if (!parsed.success) {
      const issue = parsed.error.issues[0]
      const reason: unknown = issue?.code === 'custom' ? issue.params?.reason : undefined
      setError(typeof reason === 'string' ? reasonText(reason, issue?.message ?? '') : issue?.message ?? t('Squads.checkSquadConfiguration'))
      return
    }
    setBusy(true); setError(null)
    const saved = await saveSquad(parsed.data, squad?.id)
    setBusy(false)
    if (saved) onDone(true)
    else setError(useCore.getState().error)
  }
  return (
    <form ref={form} className="squad-page-body squad-editor-form" onSubmit={(event) => { event.preventDefault(); void save() }}>
      <fieldset className="squad-fields squad-identity-fields" disabled={busy}>
        {!squad && <p className="squad-block-hint muted">{t('Squads.createWithAgentHint')}<button type="button" className="link-button" onClick={() => openConversationDraft()}>{t('AgentsPageHeader.openNewConversation')}</button></p>}
        <label className="squad-field">{tr('Squads.squadName', { value1: <input className="input" autoFocus={!squad} value={name} maxLength={200} required placeholder={t('Squads.forExampleWebsiteTeam')} onChange={(event) => setName(event.target.value)} /> })}</label>
        <label className="squad-field">{tr('Squads.shortDescription', { value1: <input className="input" value={description} maxLength={2000} placeholder={t('Squads.whatThisSquadDoesShownInTheSquad')} onChange={(event) => setDescription(event.target.value)} /> })}</label>
      </fieldset>
      <section className="squad-block" aria-label={t('Squads.teamMembers')}>
        <header className="squad-roster-heading">
          <h3>{t('Squads.teamMembers')} <span className="muted">{members.length} / {MAX_MEMBERS}</span></h3>
          <button type="button" className="button small" disabled={busy || members.length >= MAX_MEMBERS} onClick={add}><PlusIcon />{t('Squads.addMember')}</button>
        </header>
        <p className="muted squad-block-hint">{LEADER_DUTY()} {t('Squads.atLeastOneDevelopmentTestingMemberDevelopersRun')}</p>
        <SquadRoster members={members} leaderId={leaderId} editor={{
          opened, toggle: (id) => setOpened(opened === id ? null : id),
          actions: (member) => <div className="squad-member-actions">
            <button type="button" className="link-button" disabled={busy} onClick={() => {
              setLeaderId(member.id)
              change({ ...member, capability: 'readOnly' })
              focusMember(member.id, 'toggle')
            }}>{t('Squads.makeLeader')}</button>
            <button type="button" className="link-button" disabled={busy} aria-label={t('Collaboration.removeMember', { name: member.name })} onClick={() => remove(member)}>{t('ChatQuoteCards.remove')}</button>
          </div>,
          fields: (member) => <MemberFields member={member} leader={member.id === leaderId} agents={installed} disabled={busy} onChange={change} />
        }} />
      </section>
      <section className="squad-block" aria-label={t('Squads.instructionsForTheLeader')}>
        <label className="squad-field"><span><b>{t('Squads.instructionsForTheLeader')}</b> <span className="muted">{t('Squads.optional')}</span></span>
          <textarea className="input" value={instructions} maxLength={10000} rows={3} disabled={busy} placeholder={t('Squads.assignmentRulesCollaborationAndAcceptanceCriteriaReadBy')} onChange={(event) => setInstructions(event.target.value)} />
        </label>
      </section>
      <footer className="squad-editor-footer">
        {error && <p className="modal-error" role="alert">{error}</p>}
        <button type="button" className="button ghost" disabled={busy} onClick={() => onDone(false)}>{t('ChatCommandSettings.cancel')}</button>
        <button className="button primary" type="submit" disabled={busy}>{busy ? t('SourceSettingsSection.saving') : squad ? t('FileEditor.save') : t('Squads.createSquad')}</button>
      </footer>
    </form>
  )
}

function SquadPage({ squad, navigation }: { squad: Squad; navigation?: ReactNode }) {
  const [editing, setEditing] = useState(false)
  return (
    <>
      <PageHeader title={editing ? t('Squads.edit_1926', { value1: squad.name }) : squad.name} description={editing ? null : squad.description || null} back
        actions={editing ? null : <OverviewActions squad={squad} onEdit={() => setEditing(true)} />} />
      {navigation}
      {editing ? <SquadEditor squad={squad} onDone={() => setEditing(false)} /> : <SquadOverview squad={squad} />}
    </>
  )
}

function PageHeader({ title, description, back, actions = null }: { title: string; description: string | null; back: boolean; actions?: ReactNode }) {
  return <AgentsPageHeader title={title} description={description} back={back ? { label: t('Squads.backToSquadList'), onClick: () => selectSquad(null) } : undefined} actions={actions} />
}

export function SquadsView({ navigation }: { navigation?: ReactNode } = {}) {
  const selected = useCore((state) => state.selectedSquadId)
  const draft = useCore((state) => state.squadDraft)
  const squad = useCore((state) => (selected ? state.squads[selected] ?? null : null))
  return (
    <section className="worktrees-page agents-page squads-page" aria-label={t('Squads.developmentSquads')}>
      {draft ? (
        <>
          <PageHeader title={t('Squads.newDevelopmentSquad')} description={t('Squads.preFilledWithLeaderDeveloperAndReviewerChange')} back />
          {navigation}
          <SquadEditor key="new" squad={null} onDone={(saved) => { if (!saved) selectSquad(null) }} />
        </>
      ) : squad ? (
        <SquadPage key={squad.id} squad={squad} navigation={navigation} />
      ) : (
        <>
          <PageHeader title={t(navigation ? 'Navigation.collaboration' : 'Squads.developmentSquads')} description={t('Squads.aReadOnlyLeaderCoordinatesMembersBreaksDown')} back={false}
            actions={<button type="button" className="button primary" onClick={() => selectSquad(null, true)}>{tr('Squads.newSquad_1931', { value1: <PlusIcon /> })}</button>} />
          {navigation}
          <SquadList />
        </>
      )}
    </section>
  )
}
