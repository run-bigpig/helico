import { t, tr } from '../i18n'
import { useCallback, useEffect, useId, useLayoutEffect, useRef, useState } from 'react'
import { DEFAULT_DISCUSSION_REQUIREMENTS, MAX_DISCUSSION_MEMBERS, MAX_DISCUSSION_ROUNDS, MIN_DISCUSSION_MEMBERS, type AgentKind, type ChatPermissionMode, type Discussion, type DiscussionFormat } from '@helico/protocol'
import { closeConversationDraft, selectDiscussion, useCore, useDiscussionFormatsSupported, useDiscussionModelProvidersSupported, useDiscussionRequirementsSupported, type DraftCarry } from '../core-store'
import { composerDraft } from '../composer-drafts'
import { createDiscussion, defaultMemberName, loadDiscussionPosts } from '../discussions'
import { useInstalledAgents } from '../installed-agents'
import { agentLabel } from '../labels'
import { usePreferences } from '../preferences'
import { useChatTypeface } from '../chat-typeface'
import { ChatPicker } from './ChatPicker'
import { ChevronDownIcon, CloseIcon, EnterIcon, PlusIcon } from './icons'
import { ProjectPicker } from './ProjectPicker'
import { DiscussionRequirements } from './DiscussionRequirements'
import { DraftModeSwitch } from './DraftModeSwitch'
import { chosenFormat, defaultRounds, DISCUSSION_FORMATS, discussionTurns, FORMAT_REASON, REASON_OF, recommendFormat, type FormatChoice } from '../discussion-formats'
import { useFormatSuggestion } from '../discussion-format-suggestion'
import { debateStances } from '../discussion-requirements'
import { servingProviders } from '../model-provider-choice'
import { DiscussionDraftMember, type DraftMember as Draft } from './DiscussionDraftMember'
import { DiscussionRosterSuggestion } from './DiscussionRosterSuggestion'
import { DiscussionRosterLibrary } from './DiscussionRosterLibrary'
import { DiscussionRoundRules, DiscussionTopicFields } from './DiscussionMeetingFields'
import { useDiscussionAttachments } from './DiscussionAttachments'
import './discussion-draft.css'

// What the page holds besides what is written, kept while the app runs so switching to one agent
// and back finds the members as they were. rounds: null while the format's own default applies.
type Settings = { choice: FormatChoice; members: Draft[]; chair: number; rounds: number | null; anonymous: boolean; requirements: string }
let kept: Settings | null = null

function membersFor(installed: readonly AgentKind[], carry: DraftCarry | null): Draft[] {
  const first = carry?.agent ?? installed[0] ?? 'claude'
  const second = installed.find((agent) => agent !== first) ?? first
  return [
    {
      key: crypto.randomUUID(), agent: first,
      ...(carry?.modelProvider ? { modelProvider: carry.modelProvider } : {}),
      ...(carry?.model ? { model: carry.model } : {}),
      name: null, role: ''
    },
    { key: crypto.randomUUID(), agent: second, name: second === first ? `${agentLabel(second)} 2` : null, role: '' }
  ]
}

function settingsFrom(from: Discussion): Settings {
  return {
    choice: from.format,
    members: from.members.map((member) => ({
      key: crypto.randomUUID(), agent: member.agent,
      modelProvider: member.modelProvider ?? undefined,
      model: member.model ?? undefined, effort: member.effort ?? undefined,
      name: member.name, role: member.role, permissionMode: member.permissionMode
    })),
    chair: Math.max(0, from.members.findIndex((member) => member.id === from.chairId)),
    rounds: from.maxRounds,
    anonymous: from.anonymous,
    requirements: from.requirements ?? DEFAULT_DISCUSSION_REQUIREMENTS
  }
}


export function DiscussionDraft({ from }: { from: Discussion | null }) {
  const installed = useInstalledAgents()
  const width = usePreferences((p) => p.chatWidth)
  const typeface = useChatTypeface()
  const requirementsSupported = useDiscussionRequirementsSupported()
  const providersSupported = useDiscussionModelProvidersSupported()
  const providers = useCore((s) => s.modelProviders)
  // From one agent's draft: what was written, its projects, and its agent as the first member.
  const [carry] = useState(() => useCore.getState().conversationDraftCarry)
  const requested = useCore((s) => s.conversationDraftProjects)
  // Going on from what a group chat produced, the format asked for comes along.
  const [settings] = useState<Settings>(() => {
    const base = from ? settingsFrom(from) : kept ?? {
      choice: 'auto', members: membersFor(installed, providersSupported ? carry : carry && { ...carry, modelProvider: null }), chair: 0, rounds: null, anonymous: false, requirements: DEFAULT_DISCUSSION_REQUIREMENTS
    }
    return carry?.format ? { ...base, choice: carry.format, rounds: null } : base
  })
  const [topic, setTopic] = useState(() => carry?.text ?? '')
  const [title, setTitle] = useState('')
  const [background, setBackground] = useState(from?.meeting?.background ?? '')
  const [showRules, setShowRules] = useState(false)
  const rulesId = useId()
  const [sequential, setSequential] = useState(from?.meeting?.order === 'sequential')
  const [recap, setRecap] = useState(from?.meeting?.roundRecap ?? false)
  const [voting, setVoting] = useState(false)
  const [proposal, setProposal] = useState('')
  const [threshold, setThreshold] = useState('80')
  const meetingSupported = useCore((state) => state.rpc?.features.includes('discussion-meeting') ?? false)
  const submitting = useRef(false)
  const [projectPaths, setProjectPaths] = useState<string[]>(() => [...(from?.projectPaths ?? carry?.projects ?? requested?.paths ?? [])])
  const [choice, setChoice] = useState<FormatChoice>(settings.choice)
  const [members, setMembers] = useState<Draft[]>(settings.members)
  const modelBindings = useCore((s) => s.rpc?.features.includes('agent-model-bindings') ?? false)
  const showProviders = !modelBindings && providersSupported && members.some((member) => servingProviders(providers, member.agent).length > 0)
  const permissionsSupported = useCore((s) => s.rpc?.features.includes('discussion-member-permissions') ?? false)
  const [resolvedModes, setResolvedModes] = useState<Record<string, ChatPermissionMode | null>>({})
  const onResolved = useCallback((key: string, mode: ChatPermissionMode | null) => {
    setResolvedModes((current) => current[key] === mode ? current : { ...current, [key]: mode })
  }, [])
  const memberList = useRef<HTMLUListElement>(null)
  const focusMember = useRef<string | undefined>(undefined)
  const membersId = useId()
  useLayoutEffect(() => {
    if (!focusMember.current) return
    const key = CSS.escape(focusMember.current)
    memberList.current?.querySelector<HTMLElement>(`[data-member-key="${key}"] summary`)?.focus()
    focusMember.current = undefined
  }, [members])
  const [chair, setChair] = useState(settings.chair)
  const [roundsPicked, setRoundsPicked] = useState(settings.rounds)
  const [anonymous, setAnonymous] = useState(settings.anonymous)
  const [requirements, setRequirements] = useState(settings.requirements)
  const [busy, setBusy] = useState(false)
  const mediaSupported = useCore((state) => state.rpc?.features.includes('discussion-media') ?? false)
  const attachments = useDiscussionAttachments(meetingSupported, mediaSupported, busy)
  const readingMaterials = attachments.pending
  useEffect(() => { if (!from) kept = { choice, members, chair, rounds: roundsPicked, anonymous, requirements } }, [from, choice, members, chair, roundsPicked, anonymous, requirements])
  const formatsSupported = useDiscussionFormatsSupported()
  const available: readonly DiscussionFormat[] = formatsSupported ? ['roundtable', 'review', 'research'] : ['roundtable']
  // Auto follows what is written: the rule's guess at once, then a member agent's small model's
  // judgement once typing pauses. The format a start runs is what the page shows throughout.
  const quickModels = usePreferences((p) => p.quickModels)
  const suggestion = useFormatSuggestion(topic, members.map((member) => ({ agent: member.agent, ...(quickModels[member.agent] ? { model: quickModels[member.agent] } : {}) })), formatsSupported && choice === 'auto')
  const judged = suggestion.format && available.includes(suggestion.format) ? suggestion.format : null
  const recommended = judged ? { format: judged, reason: REASON_OF[judged] } : recommendFormat(topic, available)
  const format = chosenFormat(choice, recommended.format, available)
  const reviewing = format === 'review'
  // Research runs in three steps, with no rounds to pick.
  const researching = format === 'research'
  // Rounds and revisions are different counts: a pick for one does not carry to the other.
  const shownFormat = useRef(format)
  useEffect(() => {
    if (shownFormat.current !== format) setRoundsPicked(null)
    shownFormat.current = format
  }, [format])
  const rounds = roundsPicked ?? defaultRounds(format)
  const turns = discussionTurns(format, members.length, rounds)
  // A debate also sets who argues which side and who judges; the stances stay the user's to change.
  const pickPreset = (preset: string) => {
    if (preset !== 'debate') return
    const stances = debateStances(members.length)
    setMembers(members.map((member, index) => ({ ...member, role: stances.roles[index] ?? '' })))
    setChair(stances.chair)
  }
  // Switching draft modes leaves the personal draft's attachments with it.
  const [imagesLeft] = useState(() => composerDraft(null).images.length)
  // Names in use more than once would make @ ambiguous.
  const names = members.map((member) => (member.name ?? defaultMemberName(member.agent, member.model ?? null)).trim())
  const clash = names.find((name, index) => names.slice(0, index).some((other) => name.toLowerCase() === other.toLowerCase()))
  const readyMembers = members.length >= MIN_DISCUSSION_MEMBERS && !clash && names.every(Boolean)
    && members.every((member) => installed.includes(member.agent) && (!permissionsSupported || resolvedModes[member.key]))
  const readyTopic = topic.trim() !== '' && !readingMaterials
  const roundtableRules = meetingSupported && format === 'roundtable'
  const percentage = Number(threshold)
  const readyRules = !roundtableRules || !voting || Boolean(proposal.trim()) && Number.isInteger(percentage) && percentage >= 51 && percentage <= 100
  const canStart = !busy && readyTopic && readyMembers && readyRules

  const update = (index: number, next: Draft) => setMembers(members.map((each, at) => (at === index ? next : each)))
  const add = () => {
    const key = crypto.randomUUID()
    const agent = installed.find((kind) => !members.some((member) => member.agent === kind)) ?? installed[0] ?? 'claude'
    focusMember.current = key
    const label = defaultMemberName(agent, null)
    let name = label
    for (let i = 2; names.some((used) => used.toLowerCase() === name.toLowerCase()); i++) name = `${label} ${i}`
    setMembers([...members, { key, agent, name: name === label ? null : name, role: '' }])
  }
  const remove = (index: number) => {
    focusMember.current = (members[index + 1] ?? members[index - 1])?.key
    setMembers(members.filter((_, at) => at !== index))
    setChair((current) => (current === index ? 0 : current > index ? current - 1 : current))
  }
  const first = members[0]
  const toSingle = (): DraftCarry => ({
    text: topic, projects: projectPaths, agent: first?.agent ?? null,
    ...(first?.modelProvider ? { modelProvider: first.modelProvider } : {}),
    model: first?.model ?? null
  })
  const start = async () => {
    if (!canStart || submitting.current) return
    submitting.current = true
    setBusy(true)
    const created = await createDiscussion({
      topic: topic.trim(),
      ...(title.trim() ? { title: title.trim() } : {}),
      ...(meetingSupported ? { meeting: {
        background: background.trim(),
        ...attachments.media,
        ...(roundtableRules && sequential ? { order: 'sequential' } : {}),
        ...(roundtableRules && recap ? { roundRecap: true } : {}),
        ...(roundtableRules && voting ? { consensus: { proposal: proposal.trim(), threshold: percentage } } : {})
      } } : {}),
      ...(requirementsSupported ? { requirements: requirements.trim() } : {}),
      projectPaths,
      members: members.map((member, index) => ({
        agent: member.agent,
        ...(providersSupported && member.modelProvider ? { modelProvider: member.modelProvider } : {}),
        ...(member.model ? { model: member.model } : {}),
        ...(member.effort ? { effort: member.effort } : {}),
        ...(permissionsSupported ? { permissionMode: resolvedModes[member.key]! } : {}),
        name: names[index] ?? agentLabel(member.agent),
        role: member.role.trim()
      })),
      chair,
      maxRounds: rounds,
      anonymous,
      ...(format !== 'roundtable' ? { format } : {})
    })
    submitting.current = false
    setBusy(false)
    if (!created) return
    kept = null
    void loadDiscussionPosts(created.id)
    selectDiscussion(created.id)
  }
  const startText = busy ? t('DiscussionDraft.starting') : reviewing ? t('DiscussionDraft.startReview') : researching ? t('DiscussionDraft.startResearch') : t('DiscussionDraft.createAndStart')
  return (
    <section className="detail terminal-view conversation-view group-chat-draft" aria-label={t('DiscussionDraft.newGroupChat')}>
      <header className="detail-header conversation-header draft-page-header">
        <span className="terminal-view-title">{t('DiscussionDraft.newGroupChat')}</span>
        <DraftModeSwitch mode="group" carry={toSingle} disabled={busy || readingMaterials} />
        <div className="toolbar">
          <button type="button" className="tool-button" aria-label={t('BackdropPicker.close')} disabled={busy} onClick={closeConversationDraft}><CloseIcon /></button>
        </div>
      </header>
      <div className="terminal-body">
        <div className="chat-view" data-width={width} {...typeface}>
          <div className="chat-list group-chat-draft-scroll">
            <div className="group-chat-draft-content">
              <section className="group-chat-draft-section" aria-label={t('DiscussionMeeting.topicStep')}>
                {from && <p className="discussion-draft-from">{tr('DiscussionDraft.reuseMembersProjectsAndSettingsFromEachMember', { value1: from.title })}</p>}
                <DiscussionTopicFields topic={topic} title={title} background={background} attachments={attachments} supported={meetingSupported} busy={busy}
                  onTopic={setTopic} onTitle={setTitle} onBackground={setBackground} />
                <div className="group-chat-draft-projects"><ProjectPicker projects={projectPaths.map((path) => ({ path, worktreePath: null }))} onChange={setProjectPaths} locked={busy} /></div>
                {imagesLeft > 0 && <p className="chat-draft-hint muted">{t('DiscussionDraft.imagesStayBehind', { count: imagesLeft })}</p>}
              </section>
              <section className="group-chat-draft-section discussion-draft-roster" data-provider={showProviders || undefined} aria-labelledby={membersId}>
                <h2 id={membersId}>{t('DiscussionMeeting.membersStep')}</h2>
                <div className="discussion-draft-members-header discussion-roster-tools">
                  {members.length < MAX_DISCUSSION_MEMBERS && (
                    <button type="button" className="button discussion-draft-add" disabled={busy} onClick={add}>
                      <PlusIcon />{t('DiscussionDraft.addMember')}
                    </button>
                  )}
                  <DiscussionRosterLibrary agents={installed} providers={providersSupported} disabled={busy} full={members.length >= MAX_DISCUSSION_MEMBERS}
                    onAdd={(member) => { focusMember.current = member.key; setMembers((current) => [...current, member]) }}
                    onReplace={(next, nextChair) => { setMembers(next); setChair(nextChair) }} />
                  <DiscussionRosterSuggestion key={JSON.stringify([topic.trim(), format, installed, members, chair])}
                    topic={topic} format={format} seats={members} available={installed} disabled={busy}
                    onApply={(roster) => {
                      setMembers(roster.members.map((seat) => ({ ...seat, key: crypto.randomUUID() })))
                      setChair(roster.chair)
                    }} />
                </div>
                <ul ref={memberList} className="discussion-draft-members" aria-labelledby={membersId}>
                  {members.map((member, index) => (
                    <DiscussionDraftMember
                      key={member.key}
                      member={member}
                      index={index}
                      agents={installed}
                      showProviders={showProviders} providersSupported={providersSupported} modelBindings={modelBindings}
                      anonymous={anonymous}
                      nameErrorId={clash && names[index]?.toLowerCase() === clash.toLowerCase() ? `${membersId}-error` : undefined}
                      chair={chair === index}
                      author={reviewing}
                      busy={busy}
                      removable={members.length > MIN_DISCUSSION_MEMBERS} permissionsSupported={permissionsSupported} onResolved={onResolved}
                      onChange={(next) => update(index, next)}
                      onRemove={() => remove(index)}
                      onChair={() => setChair(index)}
                    />
                  ))}
                </ul>
                {clash && <p id={`${membersId}-error`} className="discussion-draft-error" role="status">{tr('DiscussionDraft.twoMembersAreNamedRenameOneSoThey', { clash })}</p>}
              </section>
              <section className="group-chat-draft-section">
                <button type="button" className="button ghost group-chat-rules-toggle" aria-expanded={showRules} aria-controls={rulesId}
                  onClick={() => setShowRules(!showRules)}>
                  <ChevronDownIcon />{t('DiscussionMeeting.settings')}
                </button>
                <div className="discussion-rule-settings" id={rulesId} hidden={!showRules}>
                  <div className="discussion-draft-format">
                    {formatsSupported && (
                      <>
                        <span className="discussion-draft-format-label">{t('discussionFormats.label')}</span>
                        <ChatPicker
                          label={t('discussionFormats.label')}
                          value={choice}
                          placeholder={t('discussionFormats.label')}
                          placement="below"
                          disabled={busy}
                          options={[
                            { value: 'auto', label: topic.trim() ? t('discussionFormats.autoWith', { format: DISCUSSION_FORMATS[recommended.format].label }) : t('discussionFormats.auto'), description: t('discussionFormats.autoDescription') },
                            ...available.map((each) => ({ value: each, label: DISCUSSION_FORMATS[each].label, description: DISCUSSION_FORMATS[each].description }))
                          ]}
                          onChange={(value) => {
                            const next = value === 'auto' ? 'auto' : available.find((each) => each === value)
                            if (next) setChoice(next)
                          }}
                        />
                      </>
                    )}
                    <span className="discussion-draft-format-flow muted">{tr('discussionFormats.flowAndTurns', { flow: <b>{DISCUSSION_FORMATS[format].flow}</b>, turns: turns.least === turns.most ? String(turns.most) : `${turns.least}–${turns.most}` })}</span>
                  </div>
                  {formatsSupported && choice === 'auto' && recommended.reason && (
                    <p className="chat-draft-hint muted">
                      {t('discussionFormats.recommended', { format: DISCUSSION_FORMATS[recommended.format].label, reason: FORMAT_REASON[recommended.reason] })}
                      {suggestion.state === 'asking' && <span className="discussion-draft-judging">{t('discussionFormats.checking')}</span>}
                      {judged && suggestion.model && <span className="discussion-draft-judging">{t('discussionFormats.judgedBy', { model: suggestion.model })}</span>}
                    </p>
                  )}
                  {requirementsSupported && <DiscussionRequirements value={requirements} onChange={setRequirements} disabled={busy} roundtable={format === 'roundtable'} onPreset={pickPreset} />}
                  <div className="discussion-draft-options">
                    {!researching && <span className="discussion-draft-rounds">{tr(reviewing ? 'DiscussionDraft.upToRevisions' : voting && roundtableRules ? 'DiscussionMeeting.roundLimit' : 'DiscussionDraft.upToSummarizeEarlyWhenPositionsRemainUnchanged', { value1: <ChatPicker
                        label={t('DiscussionDraft.maximumRounds')}
                        value={String(rounds)}
                        placeholder={t('DiscussionDraft.rounds', { rounds: rounds })}
                        placement="above"
                        disabled={busy}
                        options={Array.from({ length: MAX_DISCUSSION_ROUNDS }, (_, index) => ({ value: String(index + 1), label: reviewing ? t('DiscussionDraft.revisions', { value1: index + 1 }) : t('DiscussionDraft.rounds_823', { value1: index + 1 }) }))}
                        onChange={(value) => setRoundsPicked(Number(value))}
                      /> })}</span>}
                    <label data-tooltip={t('DiscussionDraft.useMemberABWithoutRevealingAgentOr')}>{tr('DiscussionDraft.anonymousPeerReview', { value1: <input type="checkbox" checked={anonymous} disabled={busy} onChange={(event) => setAnonymous(event.target.checked)} /> })}</label>
                  </div>
                  {roundtableRules && <DiscussionRoundRules order={sequential} recap={recap} voting={voting} proposal={proposal} threshold={threshold}
                    topic={topic} busy={busy} onOrder={setSequential} onRecap={setRecap} onVoting={setVoting}
                    onProposal={setProposal} onThreshold={setThreshold} />}
                </div>
              </section>
            </div>
          </div>
          <footer className="group-chat-draft-footer">
            {!permissionsSupported && <span className="muted" title={t('DiscussionDraft.membersReadOnlyHint')}>{t('DiscussionDraft.membersReadOnly')}</span>}
            {!readyRules && <span role="status" className="discussion-draft-error">{t('DiscussionMeeting.invalidVote')}</span>}
            <span className="chat-dock-spacer" />
            <button type="button" className="button primary" disabled={!canStart} onClick={() => void start()}>{startText}<EnterIcon /></button>
          </footer>
        </div>
      </div>
    </section>
  )
}
