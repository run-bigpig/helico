import type { AgentKind } from '@helico/protocol'
import { useCore } from '../core-store'
import { localized, t } from '../i18n'
import { ChatPicker } from './ChatPicker'
import type { DraftMember } from './DiscussionDraftMember'

const templates = localized(() => [
  { value: 'decision', label: t('DiscussionMeeting.product'), roles: [
    t('DiscussionMeeting.facilitator'), t('DiscussionMeeting.advocate'), t('DiscussionMeeting.challenger')
  ] },
  { value: 'engineering', label: t('DiscussionMeeting.technical'), roles: [
    t('DiscussionMeeting.architect'), t('DiscussionMeeting.verifier'), t('DiscussionMeeting.operator')
  ] }
])

export function DiscussionRosterLibrary({ agents, providers, full, disabled, onAdd, onReplace }: {
  agents: readonly AgentKind[]; providers: boolean; full: boolean; disabled: boolean
  onAdd: (member: DraftMember) => void
  onReplace: (members: DraftMember[], chair: number) => void
}) {
  const profiles = useCore((state) => state.agentProfiles)
  const squads = useCore((state) => state.squads)
  const agentOptions = Object.values(profiles).filter((profile) => profile.archivedAt === null && profile.audience !== 'channels' &&
    agents.includes(profile.agent) && (providers || !profile.modelProvider))
  const teams = Object.values(squads).filter((squad) => squad.archivedAt === null &&
    squad.members.every((member) => agents.includes(member.agent) && (providers || !member.profile?.modelProvider)))
  return <div className="discussion-roster-library">
    {agentOptions.length > 0 && <ChatPicker label={t('DiscussionMeeting.agentLibrary')} value={null} placeholder={t('DiscussionMeeting.agentLibrary')}
      title={t('DiscussionMeeting.importedProfile')} disabled={disabled || full} options={agentOptions.map((profile) => ({ value: profile.id, label: profile.name, description: profile.description }))}
      onChange={(id) => {
        const profile = agentOptions.find((item) => item.id === id)
        if (!profile) return
        onAdd({ key: crypto.randomUUID(), agent: profile.agent, name: profile.name, role: profile.description,
          model: profile.model ?? undefined, effort: profile.effort ?? undefined, modelProvider: profile.modelProvider ?? undefined })
      }} />}
    {agents.length > 0 && <ChatPicker label={t('DiscussionMeeting.useTeam')} value={null} placeholder={t('DiscussionMeeting.useTeam')} disabled={disabled}
      options={[...templates, ...teams.map((team) => ({ value: team.id, label: team.name, description: team.description }))]}
      onChange={(id) => {
        const template = templates.find((item) => item.value === id)
        if (template) {
          onReplace(template.roles.map((role, index) => ({
            key: crypto.randomUUID(), agent: agents[index % agents.length]!, name: role, role
          })), 0)
          return
        }
        const team = teams.find((item) => item.id === id)
        if (!team) return
        const members = team.members.map((member) => ({
          key: crypto.randomUUID(), agent: member.agent, name: member.name, role: member.role || member.profile?.description || '',
          model: member.model ?? member.profile?.model ?? undefined,
          effort: member.effort ?? member.profile?.effort ?? undefined,
          modelProvider: member.profile?.modelProvider ?? undefined
        }))
        onReplace(members, Math.max(0, team.members.findIndex((member) => member.id === team.leaderId)))
      }} />}
  </div>
}
