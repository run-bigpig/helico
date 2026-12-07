import { Fragment, useId, type ReactNode } from 'react'
import type { SquadMember } from '@helico/protocol'
import { t } from '../i18n'
import { agentLabel } from '../labels'
import { effortLabel } from './ChatOptionsBar'
import { AgentIcon, ChevronRightIcon } from './icons'
import './collaboration-tables.css'

type RosterEditor = {
  opened: string | null
  toggle(id: string): void
  actions(member: SquadMember): ReactNode
  fields(member: SquadMember): ReactNode
}

export function SquadRoster({ members, leaderId, editor }: { members: readonly SquadMember[]; leaderId: string; editor?: RosterEditor }) {
  const rosterId = useId()
  const ordered = [...members.filter((member) => member.id === leaderId), ...members.filter((member) => member.id !== leaderId)]
  return <div className="collab-table-wrap">
    <table className="collab-table squad-roster" data-editable={Boolean(editor)} aria-label={t('Squads.teamMembers')}>
      <thead><tr>
        <th scope="col">{t('Collaboration.member')}</th>
        <th scope="col">{t('Collaboration.engineModel')}</th>
        <th scope="col">{t('Squads.capability_1905')}</th>
        {editor && <th scope="col" className="collab-actions-heading">{t('Collaboration.actions')}</th>}
      </tr></thead>
      <tbody>{ordered.map((member) => {
        const leader = member.id === leaderId
        const expanded = editor?.opened === member.id
        const name = member.name || t('Squads.untitled')
        const detailsId = `${rosterId}-${member.id}`
        const identity = <>
          <span className="collab-avatar"><AgentIcon agent={member.agent} /></span>
          <span className="collab-copy"><strong>{name}</strong>{member.role && <small title={member.role}>{member.role}</small>}</span>
        </>
        return <Fragment key={member.id}>
          <tr className="collab-row squad-roster-row" data-member-id={member.id} data-expanded={expanded || undefined}>
            <th scope="row">{editor
              ? <button type="button" className="collab-choice squad-roster-toggle" aria-label={t(expanded ? 'Squads.collapse' : 'Squads.expand', { value1: name })} aria-expanded={expanded} aria-controls={expanded ? detailsId : undefined} onClick={() => editor.toggle(member.id)}>
                  <ChevronRightIcon />{identity}
                </button>
              : <span className="collab-identity">{identity}</span>}</th>
            <td><span className="collab-cell-label">{t('Collaboration.engineModel')}</span><span className="collab-copy">{agentLabel(member.agent)}<small>{[member.model ?? t('ChatPicker.defaultModel'), member.effort && effortLabel(member.effort)].filter(Boolean).join(' · ')}</small></span></td>
            <td><span className="squad-tag" data-kind={leader ? 'leader' : member.capability}>{t(leader ? 'Squads.leaderReadOnly' : member.capability === 'develop' ? 'Squads.developmentTesting' : 'Squads.readOnlyAnalysis')}</span></td>
            {editor && <td className="collab-actions-cell">{!leader && editor.actions(member)}</td>}
          </tr>
          {editor && expanded && <tr className="squad-roster-detail" id={detailsId}><td colSpan={4}>{editor.fields(member)}</td></tr>}
        </Fragment>
      })}</tbody>
    </table>
  </div>
}
